package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Scheduler: Run Cooldown
//
// User story:
//   "Give the house a break between two runs. When a run has ended, do not
//    start the next one straight away. When I ask for a room, clean it."
//
// The house is the made-up example house of scenario_vacuum_test.go:
//
//   study | hall    | bedroom      The dock is in the lounge. The hall and
//   ------+---------+              the study are not next to each other, so
//   lounge| kitchen |              they are never in the same run.
//         (porch north of hall)
//
// INVARIANTS:
//   - After a run the scheduler started has ended, with any outcome, the
//     scheduler starts no run for rooms that are only due until run_cooldown
//     has passed since the run ended.
//   - The plan says why it does not start, and when it may.
//   - The cooldown runs at the same time as stable_for and settle. It is not
//     added to them.
//   - A plan with a room the owner asked for by hand is not held.
//   - run_cooldown 0 turns the cooldown off.
//   - The rule is the same with scheduler.control legacy and proximity.
// ============================================================================

const cooldown15m = "    run_cooldown: \"15m\"\n"

// The hall and the study are due by their interval, the hall first. Nobody asked for them by hand.
var cooldownDue = map[string]time.Duration{"hall": 40 * time.Hour, "study": 30 * time.Hour}

// cleanAndDock lets the robot clean the given rooms, go back to the dock, and the run end. It returns when the
// run ended. It does not say whether another run started since.
func (v *vacuumScenario) cleanAndDock(rooms ...string) time.Time {
	v.t.Helper()
	battery := 95
	for _, room := range rooms {
		for i := 0; i < 4; i++ {
			v.step(room, battery)
			battery--
		}
	}
	v.robot.SetStatus("docked", "none")
	v.step("lounge", battery)
	v.step("lounge", battery)
	last := v.out().LastRun
	require.NotNil(v.t, last, "the run ended")
	require.NotNil(v.t, last.EndedAt, "the run ended")
	require.Equal(v.t, rooms, last.Done)
	return *last.EndedAt
}

// passUntil lets time pass in 30 second polls until the given moment.
func (v *vacuumScenario) passUntil(at time.Time) {
	v.t.Helper()
	for v.clk.Now().Before(at) {
		v.advance(min(30*time.Second, at.Sub(v.clk.Now())))
	}
}

// GIVEN the hall and the study are due, and run_cooldown is 15 minutes
// WHEN the run of the hall has ended
// THEN the run of the study does not start after stable_for, 10 minutes later
// AND the plan says it waits for the cooldown, and until when
// AND the run of the study starts 15 minutes after the first run ended
func TestScenario_Vacuum_RunCooldown_SecondRunWaitsForCooldown(t *testing.T) {
	v := setupVacuumScenarioWith(t, cooldownDue, vacuumEvenCosts, cooldown15m, nil)
	v.startRun()
	require.Equal(t, []string{"hall"}, v.out().Run.Targets)

	t.Log("WHEN: the run of the hall has ended")
	ended := v.cleanAndDock("hall")
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	v.tick()

	t.Log("THEN: the study is planned, but the plan waits for the cooldown")
	require.Nil(t, v.out().Run, "no run starts inside the cooldown")
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	until := ended.Add(15 * time.Minute)
	assert.Equal(t, "cooldown until "+until.Format(time.RFC3339)+" after the last run", v.out().Plan.Reason)
	require.NotNil(t, v.out().CooldownUntil)
	assert.Equal(t, until, *v.out().CooldownUntil)

	t.Log("AND: nothing starts when stable_for has passed")
	v.passUntil(ended.Add(14*time.Minute + 30*time.Second))
	require.Nil(t, v.out().Run, "no run starts inside the cooldown")
	assert.Contains(t, v.out().Plan.Reason, "cooldown until")
	require.NotNil(t, v.out().Plan.StartsAt)
	assert.Equal(t, until, *v.out().Plan.StartsAt)
	assert.Len(t, v.segmentCleans(), 1, "only the first run was sent to the robot")

	t.Log("AND: the study starts when the cooldown is over, with no further wait")
	v.passUntil(until)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
	assert.Nil(t, v.out().CooldownUntil)
}

// GIVEN control is proximity, the hall and the study are due, and run_cooldown is 15 minutes
// WHEN the run of the hall has ended
// THEN the run of the study does not start at once, although the study has long settled
// AND it starts 15 minutes after the first run ended
func TestScenario_Vacuum_RunCooldown_ProximityControlWaitsForCooldown(t *testing.T) {
	v := setupVacuumScenarioOnClock(t, cooldownDue, vacuumEvenCosts, proximityControl+cooldown15m, nil, true)
	v.setHomeBool("input_boolean.anyone_home", "isAnyoneHome", true)
	v.setHomeBool("input_boolean.everyone_asleep", "isEveryoneAsleep", false)
	v.tick()
	v.advance(2 * time.Minute)
	require.NotNil(t, v.out().Run, "the run started after settle: %+v", v.out().Plan)
	require.Equal(t, []string{"hall"}, v.out().Run.Targets)

	t.Log("WHEN: the run of the hall has ended")
	ended := v.cleanAndDock("hall")
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	v.tick()

	t.Log("THEN: the study is planned, but the plan waits for the cooldown")
	until := ended.Add(15 * time.Minute)
	require.Nil(t, v.out().Run, "no run starts inside the cooldown")
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	assert.Equal(t, "cooldown until "+until.Format(time.RFC3339)+" after the last run", v.out().Plan.Reason)
	v.passUntil(until.Add(-30 * time.Second))
	require.Nil(t, v.out().Run, "no run starts inside the cooldown")
	assert.Len(t, v.segmentCleans(), 1, "only the first run was sent to the robot")

	t.Log("AND: the study starts when the cooldown is over")
	v.passUntil(until)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN the hall and the study are due, and run_cooldown is 15 minutes
// WHEN the run of the hall is aborted before the robot reaches the hall
// THEN the hall backs off, and the study, which is in no backoff, still waits for the cooldown
// AND the study starts 15 minutes after the aborted run ended
func TestScenario_Vacuum_RunCooldown_AppliesAfterAbortedRun(t *testing.T) {
	// The hall's backoff is longer than the cooldown, so the two waits cannot be mixed up.
	v := setupVacuumScenarioWith(t, cooldownDue, vacuumEvenCosts, cooldown15m+"    retry_backoff: \"1h\"\n", nil)
	v.startRun()
	require.Equal(t, []string{"hall"}, v.out().Run.Targets)

	t.Log("WHEN: someone steps into the hall, the run aborts and the robot goes home")
	v.step("lounge", 100)
	v.occupy("hall")
	v.tick()
	require.True(t, v.out().Run.Aborted)
	v.dockAfterAbort()
	ended := *v.out().LastRun.EndedAt
	v.clearOccupancy()
	v.tick()

	t.Log("THEN: the hall backs off; the study is planned and waits for the cooldown")
	_, _, ok := v.backoffOf("hall")
	require.True(t, ok, "the hall is in a backoff")
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	assert.Contains(t, v.out().Plan.Reason, "cooldown until")
	v.passUntil(ended.Add(14*time.Minute + 30*time.Second))
	require.Nil(t, v.out().Run, "no run starts inside the cooldown")
	assert.Len(t, v.segmentCleans(), 1, "only the aborted run was sent to the robot")

	t.Log("AND: the study starts when the cooldown is over")
	v.passUntil(ended.Add(15 * time.Minute))
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN a run of the hall has just ended, and run_cooldown is 15 minutes
// WHEN the owner turns the study's taint on by hand
// THEN the plan for the study is not held by the cooldown, and starts after stable_for
func TestScenario_Vacuum_RunCooldown_ManualTaintIsNotDelayed(t *testing.T) {
	v := setupVacuumScenarioWith(t, map[string]time.Duration{"hall": 40 * time.Hour}, vacuumEvenCosts, cooldown15m,
		nil)
	v.startRun()
	require.Equal(t, []string{"hall"}, v.out().Run.Targets)
	ended := v.cleanAndDock("hall")
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	v.tick()
	require.Empty(t, v.out().Plan.Rooms)

	t.Log("WHEN: the owner asks for the study, one minute after the run ended")
	v.advance(time.Minute)
	v.markDirty("study")
	v.tick()

	t.Log("THEN: the plan does not wait for the cooldown")
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	assert.NotContains(t, v.out().Plan.Reason, "cooldown")
	require.NotNil(t, v.out().Plan.StartsAt)
	assert.Equal(t, ended.Add(11*time.Minute), *v.out().Plan.StartsAt)

	t.Log("AND: the run starts after stable_for, inside the cooldown")
	v.passUntil(ended.Add(11 * time.Minute))
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN the hall and the study are due, and run_cooldown is 0
// WHEN the run of the hall has ended
// THEN the run of the study starts after stable_for, as it did before there was a cooldown
func TestScenario_Vacuum_RunCooldown_ZeroTurnsItOff(t *testing.T) {
	v := setupVacuumScenarioWith(t, cooldownDue, vacuumEvenCosts, "    run_cooldown: \"0\"\n", nil)
	v.startRun()
	require.Equal(t, []string{"hall"}, v.out().Run.Targets)
	v.cleanAndDock("hall")
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	v.tick()

	t.Log("THEN: the study is pending with no word of a cooldown, and starts 10 minutes later")
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	assert.Empty(t, v.out().Plan.Reason)
	assert.Nil(t, v.out().CooldownUntil)
	v.advance(10 * time.Minute)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}
