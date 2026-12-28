package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Gradual heat
//
// Story: "The house got cold while the app saved energy. When the app wants
// more heat again, the heat pump must warm the house in small steps. One large
// jump can start the auxiliary heat, which drains the battery."
//
// Invariants:
//   - The app never writes a heating target more than two degrees above the
//     room, whichever controller asked for the heat. Preconditioning can add its
//     one-degree step to that.
//   - A schedule target is only visible after the hold is released. If that
//     target is far above the room, the app takes the zone back at once.
//   - The walk ends at the goal, with the hold released when nothing needs it.
//   - Less heat is never delayed: a new outage lowers the target at once.
//   - A change that a person makes at the thermostat is not walked or undone.
//
// The temperatures below are made-up examples.
// ============================================================================

const coldRoom = 56.0

// requireWalkStep waits until every zone is held at the given low target by the walk.
func (f *outageFixture) requireWalkStep(low float64, msg string) {
	f.t.Helper()
	f.eventually(func() bool { return f.held(low) && f.allOwnedBy("gradual_heat") }, msg)
}

// warmPartly raises the room one degree at a time to a point before the end of the walk.
func (f *outageFixture) warmPartly(from, to float64) {
	f.t.Helper()
	for room := from; room <= to; room++ {
		f.sim.setRoom(room)
		f.requireWalkStep(room+2, "the heating target must stay two degrees above the room")
	}
}

// coldOutage starts an outage at yellow and lets the house cool down.
func coldOutage(t *testing.T) *outageFixture {
	t.Helper()
	f := newOutageFixture(t, "yellow", false)
	f.startWithRateLimit(0)
	require.True(t, f.held(outageLow))
	f.sim.setRoom(coldRoom)
	return f
}

func TestScenario_GradualHeat_AfterOutage(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	snapshot := f.server.ServiceCallCount()

	t.Log("WHEN: The grid returns, THEN: the EV charger is on at once and the heat walks up")
	f.grid(true)
	waitForServiceCallWithEntitySince(t, f.server, snapshot, "switch", "turn_on", exampleEVCharger.Switch)
	f.requireWalkStep(coldRoom+2, "the first target must be two degrees above the room")
	assert.Empty(t, thermostatHoldCalls(f.server.GetServiceCallsSince(snapshot), "turn_off"),
		"a released hold would let the schedule jump to its target")

	f.warmTo(coldRoom+1, comfortLow)
	f.eventually(f.windowsFixture.released, "the walk must end released at the comfort target")
	f.assertPaced()
}

func TestScenario_GradualHeat_UnknownComfortUsesSchedule(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	f.sim.setSchedule(comfortLow)

	t.Log("GIVEN: The app restarted during the outage, so it does not know the old target")
	f.ls.Stop()
	f.startWithRateLimit(0)

	t.Log("WHEN: The grid returns, THEN: the app walks to the target that the schedule reports")
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the schedule target must be replaced by a paced one")
	assert.Equal(t, comfortLow-coldRoom, f.sim.scheduleGap(), "the schedule applies its full target until the app reacts")
	f.warmTo(coldRoom+1, comfortLow)
	f.eventually(f.windowsFixture.released, "the walk must end released")
	f.assertPaced()
}

func TestScenario_GradualHeat_ScheduleMovedDuringOutage(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	const laterTarget = comfortLow + 3 // still below the high target
	f.sim.setSchedule(laterTarget)

	t.Log("WHEN: The walk reaches the old target and the schedule now wants more")
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the first target must be two degrees above the room")
	f.warmPartly(coldRoom+1, comfortLow-3)
	f.sim.setRoom(comfortLow - 2)

	t.Log("THEN: The schedule target applies until the app reacts, and the rest is walked too")
	f.warmTo(comfortLow-1, laterTarget)
	assert.Greater(t, f.sim.scheduleGap(), 2.0, "the release applies the new schedule target")
	f.eventually(f.windowsFixture.released, "the walk must end released")
	f.assertPaced()
}

func TestScenario_GradualHeat_WarmerShedBand(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "red", false)
	f.startWithRateLimit(0)
	f.sim.setRoom(coldRoom)

	t.Log("WHEN: The grid returns at red, THEN: the walk goes to the normal shedding band and stays")
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "a warmer band must be paced")
	f.warmTo(coldRoom+1, restrictedLow)
	f.never(func() bool { return !f.held(restrictedLow) }, "shedding keeps the zone held")

	t.Log("WHEN: Green returns, THEN: the walk goes on to the comfort target")
	f.level("green")
	f.warmTo(restrictedLow, comfortLow)
	f.eventually(f.windowsFixture.released, "the walk must end released")
	f.assertPaced()
}

func TestScenario_GradualHeat_NewOutageLowersTargetAtOnce(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the walk has started")

	t.Log("WHEN: The grid fails again during the walk, THEN: the outage target is back, and later the comfort target")
	f.grid(false)
	f.requireHeld(outageLow, "less heat must not wait")
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the walk starts again")
	f.warmTo(coldRoom+1, comfortLow)
	f.eventually(f.windowsFixture.released, "the walk must end released")
}

func TestScenario_GradualHeat_RestartDuringWalk(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the walk has started")
	snapshot := f.server.ServiceCallCount()

	t.Log("WHEN: The app restarts, THEN: the walk goes on without a release")
	f.ls.Stop()
	f.startWithRateLimit(0)
	f.warmPartly(coldRoom+1, comfortLow-3)
	assert.Empty(t, thermostatHoldCalls(f.server.GetServiceCallsSince(snapshot), "turn_off"))
	f.warmTo(comfortLow-2, comfortLow)
	f.eventually(f.windowsFixture.released, "the walk must end released")
	f.assertPaced()
}

func TestScenario_GradualHeat_PreconditioningWaits(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "green", true)
	f.startWithRateLimit(0)
	f.sim.setRoom(60)

	t.Log("WHEN: White asks for extra heat while the room is far below its target")
	f.level("white")

	t.Log("THEN: The room walks to its normal target first, and then preconditioning starts")
	f.requireWalkStep(62, "extra heat must not widen a large gap")
	assert.False(t, f.ls.IsThermalBatteryActive())
	f.warmPartly(61, comfortLow-3)
	f.sim.setRoom(comfortLow - 2)
	f.eventually(f.ls.IsThermalBatteryActive, "preconditioning must start when the walk ends")
	heat, _ := f.sim.gaps()
	assert.LessOrEqual(t, heat, 3.0, "only the one-degree preconditioning step may add to the gap")
}

func TestScenario_GradualHeat_PersonTurnsHeatOff(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the walk has started")

	t.Log("WHEN: Someone turns the thermostats off during the walk, THEN: they stay off")
	f.sim.changeAtThermostat(func(zone *hvacSimZone) { zone.mode = "off" })
	f.eventually(func() bool { return f.allOwnedBy("schedule") && f.comfortRecord() == "" }, "the walk must end")
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return !z.running() && !z.holdOn }) },
		"the app must not turn the heat on again")
}

func TestScenario_GradualHeat_WindowsOpenDuringWalk(t *testing.T) {
	t.Parallel()
	f := coldOutage(t)
	f.grid(true)
	f.requireWalkStep(coldRoom+2, "the walk has started")

	t.Log("WHEN: The windows open during the walk, and the app restarts while they are open")
	f.openWindows()
	f.ls.Stop()
	f.startWithRateLimit(0)
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return !z.running() }) },
		"open windows keep the zones off")

	t.Log("WHEN: The windows close, THEN: heating is on again and walks to the comfort target")
	f.closeWindows()
	f.warmTo(coldRoom, comfortLow)
	f.eventually(f.windowsFixture.released, "recovery must end released, with the heat on")
	f.assertPaced()
}

func TestScenario_GradualHeat_LeavesPeopleAndSchedulesAlone(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "green", true)
	f.startWithRateLimit(0)

	t.Log("WHEN: A person or the thermostat's schedule asks for much more heat")
	f.sim.changeAtThermostat(func(zone *hvacSimZone) { zone.low, zone.room = comfortLow, coldRoom })

	t.Log("THEN: The app does not touch the target")
	f.never(func() bool {
		return !f.sim.all(func(z hvacSimZone) bool { return z.low == comfortLow && !z.holdOn })
	}, "only the app's own changes are walked")
}

// Without the helpers there is no safe place for the goal, so the release is direct.
func TestScenario_GradualHeat_WithoutHelpersReleasesDirectly(t *testing.T) {
	t.Parallel()
	f := &outageFixture{newWindowsFixtureWithHelpers(t, "auto", false)}
	require.NoError(t, f.state.SetBool("isGridAvailable", false))
	require.NoError(t, f.state.SetString("currentEnergyLevel", "yellow"))
	f.startWithRateLimit(0)
	f.requireHeld(outageLow, "shedding does not need the helpers")
	f.sim.setRoom(coldRoom)

	f.grid(true)
	require.Eventually(t, f.released, 2*time.Second, 5*time.Millisecond, "a zone must never stay held at the outage band")
}
