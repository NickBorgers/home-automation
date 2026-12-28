package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/plugins/vacuum"
	"homeautomation/internal/testlogger"
	"homeautomation/internal/tts"
	"homeautomation/pkg/plugin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Out-Of-Water Scenario Tests
//
// User story:
//   "When we are away for a weekend, the mop dock's clean water runs out on
//    the first day. The robot should keep vacuuming until someone refills
//    the tank, instead of sitting in error until we get home."
//
// Same example house as scenario_vacuum_test.go. The dock is in the lounge.
//
// INVARIANTS:
//   - When the error sensor reports the clean water tank empty, the run ends
//     at once. It does not wait for stall_timeout.
//   - input_boolean.vacuum_water_empty turns on and stays on until someone puts
//     the tank back, stable dock component evidence supports recovery, or someone turns it off by hand after a refill.
//   - While it is on, every run is vacuum only, even while the robot still
//     reports the water error.
//   - A room due for a full clean gets one vacuum pass per full interval. It
//     stays dirty for its full clean, and its last full clean time does not
//     change.
// ============================================================================

const (
	waterHelper      = "input_boolean.vacuum_water_empty"
	vacuumErrSensor  = "sensor.valetudo_mellowslimyloris_error"
	freshwaterSensor = "sensor.valetudo_mellowslimyloris_freshwater_dock_component"
	waterEmptyText   = "Mop Dock Clean Water Tank empty"
)

const freshwaterConfig = `
    freshwater_component_entity: "sensor.valetudo_mellowslimyloris_freshwater_dock_component"
    freshwater_component_ok: "ok"
    freshwater_stable_for: "10m"
`

// setWaterError sets the robot's error sensor and waits until the app sees it.
func (v *vacuumScenario) setWaterError(text string) {
	v.t.Helper()
	v.server.SetState(vacuumErrSensor, text, map[string]interface{}{})
	v.flushWaterEvents()
	v.waitClient(vacuumErrSensor, text)
}

func (v *vacuumScenario) flushWaterEvents() {
	v.t.Helper()
	_, err := v.client.GetAllStates()
	require.NoError(v.t, err)
	v.client.WaitForHandlers()
}

func (v *vacuumScenario) setFreshwater(value string) {
	v.t.Helper()
	v.server.SetState(freshwaterSensor, value, map[string]interface{}{})
	v.flushWaterEvents()
}

// finishRunAt lets the robot clean the given rooms in order and dock for good.
func (v *vacuumScenario) finishRunAt(rooms ...string) {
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
	require.NotNil(v.t, v.out().LastRun)
	require.Equal(v.t, v.clk.Now(), *v.out().LastRun.EndedAt, "the run ended")
}

// GIVEN nobody is home and the hall and the porch are dirty
// WHEN the clean water runs out during a full run
// THEN the run ends at once, the next runs vacuum only with one pass per room per full interval, and the next
// full run waits for recovery
func TestScenario_Vacuum_OutOfWaterVacuumsOnly(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	require.NoError(t, v.sm.SetBool("isAnyoneHome", false))
	hallCleaned := v.server.GetState("input_datetime.vacuum_cleaned_hall").Attributes["timestamp"]

	t.Log("GIVEN: nobody is home, and the hall and the porch are dirty")
	v.markDirty("hall", "porch")
	v.startRun()
	require.Equal(t, "full", v.out().Run.Treatment)

	t.Log("WHEN: the robot cleans the hall, docks to wash its mop, and the clean water tank is empty")
	v.step("hall", 97)
	v.step("hall", 95)
	v.robot.SetStatus("error", "none")
	v.setWaterError(waterEmptyText)
	v.moveTo("lounge", 95)
	v.advance(30 * time.Second)

	t.Log("THEN: the run ends at once, without waiting 30 minutes")
	require.NotNil(t, v.out().LastRun, "the run ended")
	assert.Equal(t, "no_water", v.out().LastRun.Outcome)
	assert.Empty(t, v.out().LastRun.Done, "the hall was not finished")
	waitForServerState(t, v.server, waterHelper, "on")

	t.Log("AND: the next run vacuums the hall and the porch, while the robot still reports the error")
	v.startRun()
	assert.Equal(t, "vacuum", v.out().Run.Treatment)
	assert.ElementsMatch(t, []string{"hall", "porch"}, v.out().Run.Targets)
	assert.Equal(t, "vacuum", v.robot.Presets()["operation_mode"])

	t.Log("WHEN: the general error clears during the vacuum-only retry with the freshwater component empty")
	v.setWaterError("No error")
	v.tick()
	require.Equal(t, "vacuum", v.out().Run.Treatment)
	assert.True(t, v.out().WaterEmpty)
	assert.Equal(t, "on", v.server.GetState(waterHelper).State)
	v.finishRunAt("hall", "porch")
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.ElementsMatch(t, []string{"hall", "porch"}, v.out().LastRun.Done)

	t.Log("AND: both rooms still need their full clean, and their last full clean time is unchanged")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_porch").State)
	assert.Equal(t, hallCleaned, v.server.GetState("input_datetime.vacuum_cleaned_hall").Attributes["timestamp"])

	t.Log("AND: no new run starts for those rooms within their full interval (24 hours)")
	v.advance(12 * time.Hour)
	v.tick()
	assert.Nil(t, v.out().Run)
	assert.Empty(t, v.out().Plan.Rooms, "plan: %+v", v.out().Plan)
	assert.Contains(t, v.skipReason("hall"), "vacuumed while out of water")

	t.Log("AND: after 24 hours they get another vacuum pass")
	v.advance(12 * time.Hour)
	v.robot.SetBattery(100)
	v.startRun()
	assert.Equal(t, "vacuum", v.out().Run.Treatment)
	v.finishRunAt("hall", "porch")

	t.Log("WHEN: someone comes home, after the run cooldown is over")
	v.robot.SetBattery(60)      // too low to start a run while the helper is still on
	v.advance(15 * time.Minute) // the rooms are due, not asked for by hand, so the next run waits run_cooldown
	require.NoError(t, v.sm.SetBool("isAnyoneHome", true))
	v.tick()
	require.True(t, v.out().WaterEmpty, "arrival preserves the latch")
	require.Equal(t, "on", v.server.GetState(waterHelper).State)
	t.Log("WHEN: the error clears again while the robot is idle and someone is home")
	v.setWaterError(waterEmptyText)
	v.tick()
	v.setWaterError("No error")
	v.tick()
	require.True(t, v.out().WaterEmpty, "an idle sensor clear preserves the latch")
	require.Equal(t, "on", v.server.GetState(waterHelper).State)

	t.Log("WHEN: the scheduler restarts with a nominal error sensor and the freshwater component still empty")
	v.restartScheduler(freshwaterConfig)
	v.advance(10 * time.Minute)
	require.True(t, v.out().WaterEmpty)
	require.Equal(t, "on", v.server.GetState(waterHelper).State)

	t.Log("WHEN: someone refills the tank and turns off the helper by hand")
	v.server.SetState(waterHelper, "off", nil)
	v.waitClient(waterHelper, "off")
	v.robot.SetBattery(100)

	t.Log("THEN: the helper turns off, and the next run is a full clean")
	v.tick()
	waitForServerState(t, v.server, waterHelper, "off")
	v.startRun()
	assert.Equal(t, "full", v.out().Run.Treatment, "every room is due by now; the run mops again")
}

// GIVEN the clean water ran out and the helper is on
// WHEN someone turns the helper off by hand
// THEN the next run is a full clean
func TestScenario_Vacuum_OutOfWaterClearedByHand(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("study")
	v.robot.SetStatus("error", "none")
	v.setWaterError(waterEmptyText)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "on")
	v.waitClient(waterHelper, "on")

	v.setWaterError("No error")
	v.robot.SetStatus("docked", "none")
	v.server.SetState(waterHelper, "off", map[string]interface{}{})
	v.waitClient(waterHelper, "off")

	v.startRun()
	assert.Equal(t, "full", v.out().Run.Treatment)
}

// GIVEN a water error latched vacuum-only mode while nobody was home
// WHEN the generic error clears transiently, then the dock's freshwater component comes back from unavailable
// as OK, so no one was seen to put the tank back, and stays OK while docked
// THEN an unrelated robot error does not interfere, and full cleaning resumes only after stable confirmation
func TestScenario_Vacuum_StableFreshwaterComponentRestoresFullRuns(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	require.NoError(t, v.sm.SetBool("isAnyoneHome", false))
	v.server.SetState(freshwaterSensor, "empty", map[string]interface{}{})
	v.waitClient(freshwaterSensor, "empty")

	t.Log("GIVEN: a water error latched vacuum-only mode")
	v.robot.SetStatus("error", "none")
	v.setWaterError(waterEmptyText)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "on")

	t.Log("WHEN: the generic error clears briefly, but the component has not recovered")
	v.setWaterError("No error")
	v.robot.SetStatus("docked", "none")
	v.advance(15 * time.Minute)
	v.tick()
	require.Equal(t, "on", v.server.GetState(waterHelper).State,
		"a generic error clear must not prove that water is available")

	t.Log("WHEN: the freshwater component becomes OK while the robot is docked")
	v.setFreshwater("unavailable")
	v.setFreshwater("ok")
	v.tick()
	v.advance(5 * time.Minute)
	v.tick()
	assert.Equal(t, "on", v.server.GetState(waterHelper).State,
		"the component must remain OK for the full debounce interval")
	v.setFreshwater("empty")
	v.tick()
	v.setFreshwater("unavailable")
	v.setFreshwater("ok")
	v.tick()

	t.Log("AND: a separate route error occurs during confirmation")
	v.advance(5 * time.Minute)
	v.setWaterError("Cannot reach target")
	v.advance(5 * time.Minute)
	v.tick()

	t.Log("THEN: stable component recovery clears vacuum-only mode")
	waitForServerState(t, v.server, waterHelper, "off")
	v.setWaterError("No error")
	v.robot.SetStatus("docked", "none")
	v.markDirty("study")
	v.startRun()
	assert.Equal(t, "full", v.out().Run.Treatment)
}

// GIVEN a water error latched vacuum-only mode and a later route error cleared
// WHEN the freshwater component comes back from unavailable as OK and stays OK while the robot is paused
// THEN stable confirmation clears both the helper and shadow latch, and full cleaning resumes
func TestScenario_Vacuum_StableFreshwaterComponentRecoversWhilePaused(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	require.NoError(t, v.sm.SetBool("isAnyoneHome", false))
	v.server.SetState(freshwaterSensor, "empty", map[string]interface{}{})
	v.waitClient(freshwaterSensor, "empty")

	t.Log("GIVEN: a water error latched vacuum-only mode, followed by an unrelated route error")
	v.robot.SetStatus("error", "none")
	v.setWaterError(waterEmptyText)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "on")
	v.setWaterError("Cannot reach target")

	t.Log("WHEN: the route error clears and the freshwater component stays OK while the robot is paused")
	v.setWaterError("No error")
	v.robot.SetStatus("cleaning", "segment")
	v.setFreshwater("unavailable")
	v.setFreshwater("ok")
	v.tick()
	v.advance(9 * time.Minute)
	v.tick()
	require.Equal(t, "on", v.server.GetState(waterHelper).State,
		"the component must remain OK for the full debounce interval")
	v.advance(time.Minute)
	v.robot.SetStatus("paused", "resumable")
	v.tick()

	t.Log("THEN: the helper and shadow latch clear, and the next plan is not vacuum-only")
	waitForServerState(t, v.server, waterHelper, "off")
	require.Eventually(t, func() bool {
		return !v.shadow.GetState().Outputs.Scheduler.WaterEmpty
	}, 5*time.Second, 10*time.Millisecond)
	v.robot.SetStatus("docked", "none")
	v.tick()
	v.markDirty("study")
	v.startRun()
	assert.Equal(t, "full", v.out().Run.Treatment)
}

// GIVEN the freshwater component has been OK for part of its stable interval
// WHEN a new water error latches vacuum-only mode
// THEN the component must stay OK for a full stable interval after the error before full runs resume
func TestScenario_Vacuum_WaterErrorRestartsFreshwaterRecoveryClock(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	require.NoError(t, v.sm.SetBool("isAnyoneHome", false))
	v.server.SetState(freshwaterSensor, "ok", map[string]interface{}{})
	v.waitClient(freshwaterSensor, "ok")
	v.tick()

	t.Log("GIVEN: the docked robot's freshwater component has been OK for five minutes")
	v.advance(5 * time.Minute)
	v.tick()

	t.Log("WHEN: a new water error latches vacuum-only mode")
	v.setWaterError(waterEmptyText)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "on")

	t.Log("THEN: the original recovery deadline does not clear vacuum-only mode")
	v.advance(5 * time.Minute)
	v.tick()
	require.Equal(t, "on", v.server.GetState(waterHelper).State,
		"a water error must restart the freshwater recovery clock")

	t.Log("AND: a full stable interval after the water error clears vacuum-only mode")
	v.advance(5 * time.Minute)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "off")
}

// GIVEN the latch is on and the component already reads OK
// WHEN the scheduler restarts while the robot is docked
// THEN it requires a fresh stable interval before restoring full runs
func TestScenario_Vacuum_FreshwaterRecoverySurvivesRestart(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	v.server.SetState(waterHelper, "on", map[string]interface{}{})
	v.waitClient(waterHelper, "on")
	v.server.SetState(freshwaterSensor, "ok", map[string]interface{}{})
	v.waitClient(freshwaterSensor, "ok")
	v.robot.SetStatus("docked", "none")

	t.Log("WHEN: the scheduler restarts with vacuum-only mode latched")
	v.restartScheduler(freshwaterConfig)
	v.tick()
	v.advance(9 * time.Minute)
	assert.Equal(t, "on", v.server.GetState(waterHelper).State)

	t.Log("THEN: a fresh stable interval clears the latch")
	v.advance(time.Minute)
	waitForServerState(t, v.server, waterHelper, "off")
}

// Story: "When I put the refilled tank back, I want to hear that Casper is satisfied while I am still
// standing there, not ten minutes later."
//
// GIVEN the water error was announced, a vacuum-only run cleared the error, and the robot is docked
// WHEN someone takes the tank out, refills it and puts it back
// THEN nothing is said while the tank is out, and the confirmation plays at once when it returns
func TestScenario_Vacuum_RefillIsConfirmedWhenTheTankReturns(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	require.NoError(t, v.sm.SetBool("isAnyoneHome", true))
	require.NoError(t, v.sm.SetBool("isMasterAsleep", false))

	cfg := &vacuum.Config{}
	cfg.Vacuum.ErrorSensorID = vacuumErrSensor
	cfg.Vacuum.NoErrorValue = "No error"
	cfg.Vacuum.Announcement.MessagePrefix = "Casper needs attention"
	cfg.Vacuum.Announcement.RepeatInterval = 2 * time.Hour
	cfg.Vacuum.ClearAnnouncement.Message = "You have satisfied Casper"
	cfg.Vacuum.ClearAnnouncement.ResolutionConditions = []vacuum.ResolutionCondition{
		{EntityID: waterHelper, ResolvedValue: "off"},
	}
	logger := testlogger.New()
	synth := &tts.MockSynthesizer{URL: "http://test/audio/vacuum.mp3"}
	notifier := notify.NewManager(v.client, v.sm, synth, notify.DefaultConfig(), logger, false)
	announcer := vacuum.NewManager(context.Background(), v.client, v.sm,
		alert.NewManager(ntfy.NewMockClient(), notifier, logger), notifier, cfg, logger, false,
		plugin.FixedTimeProvider{FixedTime: vacuumT0}, nil)
	announcer.SetRepeatCheckIntervalForTest(time.Hour)
	announcer.SetClearConfirmationForTest(30*time.Second, v.clk)
	require.NoError(t, announcer.Start())
	t.Cleanup(announcer.Stop)

	t.Log("GIVEN: the empty tank was announced and latched vacuum-only mode")
	v.robot.SetStatus("error", "none")
	v.setWaterError(waterEmptyText)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "on")
	v.waitClient(waterHelper, "on")
	require.Eventually(t, func() bool { return len(synth.Messages()) == 1 }, stateWaitTimeout, statePollInterval)

	t.Log("AND: a vacuum-only run cleared the error, and the robot is back on the dock")
	v.setWaterError("No error")
	v.robot.SetStatus("docked", "none")
	waitForCondition(t, func() bool { return announcer.GetShadowState().Outputs.RecoveryPending },
		"the cleared error should start recovery verification")
	v.flushWaterEvents()
	v.advance(30 * time.Second)
	waitForCondition(t, func() bool { return !announcer.GetShadowState().Outputs.RecoveryPending },
		"the empty tank should block the recovery")
	v.advance(30 * time.Minute)

	t.Log("WHEN: someone takes the tank out to refill it")
	v.setFreshwater("missing")
	v.tick()
	v.advance(2 * time.Minute)
	assert.Equal(t, "on", v.server.GetState(waterHelper).State, "a missing tank is not a refill")

	assert.Len(t, synth.Messages(), 1)

	t.Log("AND: puts the tank back")
	v.setFreshwater("ok")
	v.tick()

	t.Log("THEN: with no time passing, the latch clears and the confirmation plays")
	waitForServerState(t, v.server, waterHelper, "off")
	require.Eventually(t, func() bool { return len(synth.Messages()) == 2 }, stateWaitTimeout, statePollInterval,
		"the confirmation must not wait for a debounce or another confirmation_delay")
	assert.Equal(t, "You have satisfied Casper", synth.Messages()[1])
}

func TestScenario_Vacuum_ReseatedEmptyTankFallsBackToVacuuming(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, freshwaterConfig, nil)
	require.NoError(t, v.sm.SetBool("isAnyoneHome", false))
	v.markDirty("study")

	t.Log("GIVEN: the robot still reports the water error")
	v.robot.SetStatus("error", "none")
	v.setWaterError(waterEmptyText)
	v.tick()
	waitForServerState(t, v.server, waterHelper, "on")

	t.Log("WHEN: someone reseats the empty tank and a full run fails without a new error update")
	v.setFreshwater("missing")
	v.setFreshwater("ok")
	v.tick()
	waitForServerState(t, v.server, waterHelper, "off")
	v.startRun()
	require.Equal(t, "full", v.out().Run.Treatment)
	v.robot.SetStatus("error", "none")
	v.tick()
	require.NotNil(t, v.out().LastRun)
	require.Equal(t, "no_water", v.out().LastRun.Outcome)

	t.Log("THEN: the helper is on again and the next run vacuums instead of mopping")
	require.True(t, v.out().WaterEmpty, "the full run disproved the refill")
	waitForServerState(t, v.server, waterHelper, "on")
	v.robot.SetStatus("docked", "none")
	v.startRun()
	require.Equal(t, "vacuum", v.out().Run.Treatment)
}
