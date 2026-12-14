package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Manual-run user story:
// "When a run is started outside the scheduler, keep its ownership and uncertain accounting visible across
// a restart. Robot status and room visits alone must never become proof that a room was cleaned."
//
// INVARIANTS:
//   - Active map segments identify targets, but do not make an external run scheduler-owned.
//   - Missing or conflicting ownership evidence stays uncertain.
//   - Restart retains the evidence already observed for the same run.
//   - A run the owner started by hand (origin external) is the owner's decision. No person, listener, sleeper
//     or off-limits room pauses it, shortens it or sends it home, with control legacy and with control
//     proximity. This holds for a zone run and for a whole-room (segment) run, and after a restart that
//     restores the origin from the durable record.
//   - Such a run keeps the rules that are not about people: the battery floor, stall and error handling,
//     accounting and the end-of-run rules. A whole-room run that completes credits its rooms. A zone run stays
//     uncertain and credits nothing.
//   - A run found at startup with no matching durable record (origin adopted) and the scheduler's own runs
//     keep the occupancy rules.
//   - The scheduler starts no run of its own while a manual run is going.
//   - A job that goes on after its scheduler run was closed (the robot was freed from an error after
//     stall_timeout, or left the dock after the start grace) is not a manual run. It keeps the occupancy rules.
//     A zone job, or a job of other rooms, started in the same time is a manual run.

func manualRunJSON(t *testing.T, v *vacuumScenario) string {
	t.Helper()
	b, err := json.Marshal(v.out().Run)
	require.NoError(t, err)
	return string(b)
}

func TestScenario_Vacuum_ExternalRunWithActiveSegments(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: an external zone run reports active segments")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetActiveSegments("2", "4")
	v.robot.SetStatus("cleaning", "segment")
	v.moveTo("kitchen", 90)

	t.Log("WHEN: the scheduler observes the run")
	v.tick()

	t.Log("THEN: it is external, with targets from active-segment evidence")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "external", v.out().Run.Origin)
	assert.ElementsMatch(t, []string{"kitchen", "hall"}, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"segment_evidence"`)
}

func TestScenario_Vacuum_ExternalZoneRunWithoutSegmentEvidenceIsUncertain(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: an external zone run has no active-segment evidence")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetStatus("cleaning", "zone")
	v.moveTo("kitchen", 90)

	t.Log("WHEN: the scheduler adopts it")
	v.tick()

	t.Log("THEN: targets and accounting remain explicitly uncertain")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "external", v.out().Run.Origin)
	assert.Empty(t, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"uncertain"`)
}

func TestScenario_Vacuum_RestartRetainsExternalRunEvidence(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: an external run is observed cleaning a target")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetActiveSegments("2")
	v.robot.SetStatus("cleaning", "segment")
	v.moveTo("kitchen", 90)
	v.tick()
	require.Contains(t, v.out().Run.Visited, "kitchen")

	t.Log("WHEN: the service restarts during the run")
	v.restartScheduler()
	v.tick()

	t.Log("THEN: ownership and prior evidence survive the restart")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "external", v.out().Run.Origin)
	assert.Contains(t, v.out().Run.Visited, "kitchen")
}

func TestScenario_Vacuum_AmbiguousSavedOwnershipStaysUncertain(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: durable scheduler ownership conflicts with the robot's active segments")
	v.server.SetState("input_text.vacuum_run_state",
		`{"o":"scheduler","t":"full","g":["hall"],"v":["hall"]}`, map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_run_state", `{"o":"scheduler","t":"full","g":["hall"],"v":["hall"]}`)
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetActiveSegments("2")
	v.robot.SetStatus("cleaning", "segment")
	v.moveTo("kitchen", 90)

	t.Log("WHEN: the service starts against that ambiguous evidence")
	v.restartScheduler()
	v.tick()

	t.Log("THEN: it adopts the observed targets without claiming scheduler ownership")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "adopted", v.out().Run.Origin)
	assert.Equal(t, []string{"kitchen"}, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"uncertain"`)
}

// startManualRun lets the scheduler see the robot idle, and then starts a job in the robot's own UI: a
// whole-room job of the given segments, or a zone job when there are none.
func (v *vacuumScenario) startManualRun(room string, battery int, segments ...string) {
	v.t.Helper()
	v.tick()
	v.setRobotCleaning(room, battery, segments...)
	v.tick()
	require.NotNil(v.t, v.out().Run)
	require.Equal(v.t, "external", v.out().Run.Origin)
	v.robot.ClearCommands()
}

// setRobotCleaning puts the fake robot into a job: a whole-room job of the segments, or a zone job.
func (v *vacuumScenario) setRobotCleaning(room string, battery int, segments ...string) {
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	flag := "zone"
	if len(segments) > 0 {
		v.robot.SetActiveSegments(segments...)
		flag = "segment"
	}
	v.robot.SetStatus("cleaning", flag)
	v.moveTo(room, battery)
}

// assertRobotLeftAlone checks that the scheduler sent the robot nothing: no pause, no home, no fan preset
// and no virtual wall.
func (v *vacuumScenario) assertRobotLeftAlone(why string) {
	v.t.Helper()
	assert.Empty(v.t, v.robot.Commands(), why)
	run := v.out().Run
	require.NotNil(v.t, run, "the run is still tracked")
	assert.False(v.t, run.Aborted, why)
	assert.False(v.t, run.Paused, why)
	assert.Empty(v.t, run.AbortReason, why)
	assert.Nil(v.t, run.Pause, why)
	assert.Empty(v.t, run.RestDropped, why)
	assert.Nil(v.t, run.BlockedReturnAt, why)
	assert.Empty(v.t, run.FencedDoors, why)
}

// finishManualRun lets the robot go home and the run end.
func (v *vacuumScenario) finishManualRun(via string, battery int) {
	v.t.Helper()
	v.robot.SetStatus("returning", "none")
	v.step(via, battery)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", battery)
	v.step("lounge", battery)
	require.NotNil(v.t, v.out().LastRun, "the run ended")
	require.Nil(v.t, v.out().Run)
}

const manualRunWaits = "    route_blocked_wait: 1m\n    blocked_return_after: 2m\n"

// GIVEN the owner started a zone job in the robot's own UI (control legacy)
// WHEN the robot cleans in a room a person walks into, and the person stays
// THEN the robot is not paused and not sent home, and the job completes
// AND a zone run stays uncertain: the visit is recorded, no room is credited
func TestScenario_Vacuum_ManualZoneRunIgnoresOccupancy_Legacy(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, manualRunWaits, nil)
	v.markDirty("kitchen")

	t.Log("GIVEN: a zone job started by hand is cleaning")
	v.startManualRun("lounge", 90)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"uncertain"`)

	t.Log("WHEN: it enters the kitchen, a person walks in there and stays for five minutes")
	v.walkIntoKitchen()
	v.step("kitchen", 89)
	for i := 0; i < 10; i++ {
		v.step("kitchen", 89)
	}

	t.Log("THEN: the scheduler sent the robot nothing")
	v.assertRobotLeftAlone("a manual run is not stopped for a person")
	assert.Contains(t, manualRunJSON(t, v), `"occupancyExempt":true`)
	assert.Equal(t, 1, v.logs.FilterMessageSnippet("occupancy rules do not apply").Len(), "logged once for the run")

	t.Log("AND: the job completes; the visit is recorded, but a zone run credits no room")
	v.finishManualRun("kitchen", 88)
	last := v.out().LastRun
	assert.Equal(t, "external", last.Origin)
	assert.Equal(t, "completed", last.Outcome)
	assert.Empty(t, last.AbortReason)
	assert.Contains(t, last.Visited, "kitchen")
	assert.Empty(t, last.Done)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State)
	assert.Empty(t, v.basicActions())
}

// GIVEN the owner started a whole-room job of the kitchen and the hall in the robot's own UI (control legacy)
// WHEN a person walks into the kitchen, where the robot cleans, and stays
// THEN the robot is not paused and not sent home
// AND the job completes and both rooms are credited, although a person was in one of them
func TestScenario_Vacuum_ManualRoomRunIgnoresOccupancy_Legacy(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, manualRunWaits, nil)
	v.markDirty("kitchen", "hall")

	t.Log("GIVEN: a whole-room job of the kitchen and the hall, started by hand")
	v.startManualRun("kitchen", 90, "2", "4")
	require.Equal(t, []string{"kitchen", "hall"}, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"segment_evidence"`)

	t.Log("WHEN: a person walks into the kitchen and stays for five minutes")
	v.walkIntoKitchen()
	for i := 0; i < 10; i++ {
		v.step("kitchen", 89)
	}

	t.Log("THEN: the scheduler sent the robot nothing")
	v.assertRobotLeftAlone("a manual run is not stopped for a person")
	assert.Contains(t, manualRunJSON(t, v), `"occupancyExempt":true`)

	t.Log("AND: the robot cleans the hall and goes home through the occupied kitchen")
	v.step("hall", 87)
	v.step("hall", 86)
	v.step("hall", 85)
	require.Equal(t, "hall", v.out().Run.Current)
	v.assertRobotLeftAlone("the way home through an occupied room does not pause a manual run")
	v.finishManualRun("kitchen", 84)

	t.Log("THEN: the run completed and both rooms are credited")
	last := v.out().LastRun
	assert.Equal(t, "external", last.Origin)
	assert.Equal(t, "completed", last.Outcome)
	assert.Equal(t, []string{"kitchen", "hall"}, last.Done)
	v.waitClient("input_boolean.vacuum_dirty_kitchen", "off")
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	assert.Empty(t, v.basicActions())
}

// GIVEN the owner started a whole-room job of the hall (control legacy)
// WHEN the sleeper in the bedroom, one door from the hall, falls asleep
// THEN the robot is not sent home
func TestScenario_Vacuum_ManualRunIgnoresSleeper_Legacy(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.startManualRun("hall", 90, "4")

	t.Log("WHEN: master falls asleep in the bedroom")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.tick()
	v.step("hall", 89)

	t.Log("THEN: the scheduler sent the robot nothing")
	v.assertRobotLeftAlone("a sleeper next door does not send a manual run home")
}

// GIVEN the owner started a whole-room job of the hall and the porch (control proximity)
// WHEN a person comes into the hall, where the robot cleans, and stays longer than pause_wait
// THEN the robot is not paused and not sent home, and the rest of the job is not dropped
// AND the job completes and both rooms are credited
func TestScenario_Vacuum_ManualRoomRunIgnoresListener_Proximity(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("hall", "porch")

	t.Log("GIVEN: a whole-room job of the hall and the porch, started by hand")
	v.startManualRun("hall", 90, "4", "6")
	require.Equal(t, []string{"hall", "porch"}, v.out().Run.Targets)
	require.Equal(t, "hall", v.out().Run.Current)

	t.Log("WHEN: a person comes into the hall and the camera keeps seeing them for four minutes")
	v.enterHall()
	v.stayInHall(4 * time.Minute)
	require.True(t, v.listener("presence:hall").Fresh)
	require.Equal(t, "confirmed", v.listener("presence:hall").Confidence)

	t.Log("THEN: the scheduler sent the robot nothing")
	v.assertRobotLeftAlone("a manual run is not paused for a person in its room")
	assert.Equal(t, "cleaning", v.out().Run.Phase)
	assert.Zero(t, v.out().Run.PauseCount)
	assert.Contains(t, manualRunJSON(t, v), `"occupancyExempt":true`)
	assert.Equal(t, 1, v.logs.FilterMessageSnippet("occupancy rules do not apply").Len(), "logged once for the run")

	t.Log("AND: the robot cleans the porch while the person stays, and goes home")
	v.moveTo("porch", 88)
	v.stayInHall(2 * time.Minute)
	require.Equal(t, "porch", v.out().Run.Current)
	v.assertRobotLeftAlone("a person who hears the room does not shorten a manual run")
	v.robot.SetStatus("returning", "none")
	v.moveTo("hall", 87)
	v.stayInHall(30 * time.Second)
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 86)
	v.stayInHall(10 * time.Second)

	t.Log("THEN: the run completed and both rooms are credited")
	last := v.out().LastRun
	require.NotNil(t, last)
	assert.Equal(t, "external", last.Origin)
	assert.Equal(t, "completed", last.Outcome)
	assert.Equal(t, []string{"hall", "porch"}, last.Done)
	assert.Empty(t, v.backoffRooms(), "no room backs off for a manual run")
	assert.Empty(t, v.basicActions())
}

// GIVEN the owner started a zone job in the robot's own UI (control proximity)
// WHEN the robot cleans in the hall, and a person comes into the hall and stays longer than pause_wait
// THEN the robot is not paused and not sent home
// AND a zone run stays uncertain: no room is credited
func TestScenario_Vacuum_ManualZoneRunIgnoresListener_Proximity(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("hall")

	t.Log("GIVEN: a zone job started by hand is cleaning in the hall")
	v.startManualRun("hall", 90)
	for i := 0; i < 5; i++ { // min_dwell: a run without targets takes the room after two minutes in it
		v.step("hall", 90)
	}
	require.Equal(t, "hall", v.out().Run.Current)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"uncertain"`)
	v.robot.ClearCommands()

	t.Log("WHEN: a person comes into the hall and the camera keeps seeing them for four minutes")
	v.enterHall()
	v.stayInHall(4 * time.Minute)
	require.Equal(t, "confirmed", v.listener("presence:hall").Confidence)

	t.Log("THEN: the scheduler sent the robot nothing")
	v.assertRobotLeftAlone("a manual zone run is not paused for a person in its room")
	assert.Contains(t, manualRunJSON(t, v), `"occupancyExempt":true`)

	t.Log("AND: the job completes, and no room is credited")
	v.robot.SetStatus("returning", "none")
	v.moveTo("kitchen", 88)
	v.stayInHall(30 * time.Second)
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 88)
	v.stayInHall(10 * time.Second)
	last := v.out().LastRun
	require.NotNil(t, last)
	assert.Equal(t, "completed", last.Outcome)
	assert.Empty(t, last.Done)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
	assert.Empty(t, v.basicActions())
}

// GIVEN the owner started a whole-room job of the hall and the porch (control proximity), and the config
// makes the porch off limits at night
// WHEN the sleeper next to the hall falls asleep, and later everyone is asleep while the robot is in the porch
// THEN the robot is not sent home, and the scheduler puts no virtual wall on the robot
func TestScenario_Vacuum_ManualRunIgnoresSleeperAndOffLimits_Proximity(t *testing.T) {
	v := setupProximityScenario(t, proximityNightConfig, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")
	v.startManualRun("hall", 90, "4", "6")
	require.Equal(t, "hall", v.out().Run.Current)

	t.Log("WHEN: master falls asleep in the bedroom, one door from the hall")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.tick()
	v.step("hall", 89)

	t.Log("THEN: the scheduler sent the robot nothing")
	v.assertRobotLeftAlone("a sleeper who hears the room does not send a manual run home")

	t.Log("WHEN: the robot cleans the porch, and everyone is asleep: the porch is off limits")
	v.step("porch", 88)
	v.step("porch", 87)
	v.step("porch", 86)
	require.Equal(t, "porch", v.out().Run.Current)
	v.setHomeBool("input_boolean.everyone_asleep", "isEveryoneAsleep", true)
	v.tick()
	require.Contains(t, v.proximity().OffLimits, "porch")
	v.step("porch", 85)

	t.Log("THEN: the scheduler sent the robot nothing, and set no virtual wall")
	v.assertRobotLeftAlone("an off-limits room does not send a manual run home")
	for _, req := range v.robot.Requests() {
		assert.NotContains(t, req, "PUT "+vacuumRestrictionsPath, "no wall for a manual run")
	}
}

// GIVEN a manual whole-room job, and a person in the room the robot cleans
// WHEN the service restarts during the run and finds its durable record
// THEN the run is external again, and it is still not stopped for the person
func TestScenario_Vacuum_RestartKeepsManualRunExemption(t *testing.T) {
	for _, control := range []string{"legacy", "proximity"} {
		t.Run(control, func(t *testing.T) {
			extra := "    control: " + control + "\n"
			v := setupProximityScenario(t, extra, nil)
			v.startManualRun("hall", 90, "4", "6")
			require.Contains(t, v.server.GetState("input_text.vacuum_run_state").State, `"o":"external"`)

			t.Log("WHEN: the service restarts during the run")
			v.restartScheduler(extra)
			v.tick()
			require.NotNil(t, v.out().Run)
			require.Equal(t, "external", v.out().Run.Origin, "the durable record restores the origin")
			v.robot.ClearCommands()

			t.Log("AND: a person comes into the hall and stays for four minutes")
			v.enterHall()
			v.stayInHall(4 * time.Minute)

			t.Log("THEN: the scheduler sent the robot nothing")
			v.assertRobotLeftAlone("the exemption survives a restart")
			assert.Contains(t, manualRunJSON(t, v), `"occupancyExempt":true`)
			assert.Equal(t, 1, v.logs.FilterMessageSnippet("occupancy rules do not apply").Len())
		})
	}
}

// GIVEN a job is found in progress at startup with no durable record: nobody knows who started it
// WHEN a person walks into its next room (legacy), or stays in the room it cleans (proximity)
// THEN the occupancy rules still apply: the robot is sent home, or paused
func TestScenario_Vacuum_AdoptedRunStillFollowsOccupancyRules(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		v := setupVacuumScenario(t, nil, nil)
		v.setRobotCleaning("kitchen", 90, "2", "4")
		v.restartScheduler()
		v.tick()
		require.Equal(t, "adopted", v.out().Run.Origin)
		v.robot.ClearCommands()

		t.Log("WHEN: a person walks into the hall, the next room")
		v.walkIntoHall()
		v.tick()

		t.Log("THEN: the robot is sent home")
		assert.Equal(t, []string{"home"}, v.basicActions())
		assert.True(t, v.out().Run.Aborted)
		assert.NotContains(t, manualRunJSON(t, v), "occupancyExempt")
	})
	t.Run("proximity", func(t *testing.T) {
		v := setupInterruptScenario(t, proximityControl)
		v.setRobotCleaning("hall", 90, "4", "6")
		v.restartScheduler(proximityControl)
		v.tick()
		require.Equal(t, "adopted", v.out().Run.Origin)
		v.robot.ClearCommands()

		t.Log("WHEN: a person comes into the hall and stays")
		v.enterHall()
		v.stayInHall(30 * time.Second)

		t.Log("THEN: the robot is paused")
		assert.Equal(t, []string{"pause"}, v.basicActions())
		require.NotNil(t, v.out().Run.Pause)
		assert.NotContains(t, manualRunJSON(t, v), "occupancyExempt")
		assert.Zero(t, v.logs.FilterMessageSnippet("occupancy rules do not apply").Len())
	})
}

// GIVEN the scheduler's own run
// WHEN a person walks into its next room (legacy), or stays in the room it cleans (proximity)
// THEN the occupancy rules apply as before
func TestScenario_Vacuum_SchedulerRunStillFollowsOccupancyRules(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		v := setupVacuumScenario(t, nil, nil)
		v.markDirty("kitchen", "hall")
		v.startRun()
		v.step("kitchen", 97)
		v.robot.ClearCommands()

		v.walkIntoHall()
		v.tick()

		assert.Equal(t, []string{"home"}, v.basicActions())
		assert.True(t, v.out().Run.Aborted)
		assert.NotContains(t, manualRunJSON(t, v), "occupancyExempt")
	})
	t.Run("proximity", func(t *testing.T) {
		v := setupInterruptScenario(t, proximityControl)
		v.cleaningHall("hall", "porch")

		v.enterHall()
		v.stayInHall(30 * time.Second)

		assert.Equal(t, []string{"pause"}, v.basicActions())
		require.NotNil(t, v.out().Run.Pause)
		assert.NotContains(t, manualRunJSON(t, v), "occupancyExempt")
	})
}

// GIVEN a manual run
// WHEN the battery reaches its floor
// THEN the robot is sent home: that rule is not about people, so it stays
func TestScenario_Vacuum_ManualRunKeepsBatteryFloor(t *testing.T) {
	for _, control := range []string{"legacy", "proximity"} {
		t.Run(control, func(t *testing.T) {
			v := setupProximityScenario(t, "    control: "+control+"\n", nil)
			v.startManualRun("hall", 60, "4")

			t.Log("WHEN: the battery reaches the floor")
			v.step("hall", 30)

			t.Log("THEN: the robot is sent home")
			assert.Equal(t, []string{"home"}, v.basicActions())
			assert.Contains(t, v.out().Run.AbortReason, "battery 30% reached the floor")
		})
	}
}

// GIVEN a manual run
// WHEN the robot stays in error for stall_timeout
// THEN the run ends as error: stall and error handling stay
func TestScenario_Vacuum_ManualRunKeepsStallDetection(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.startManualRun("hall", 90, "4")

	t.Log("WHEN: the robot is in error for 31 minutes")
	v.robot.SetStatus("error", "none")
	for i := 0; i < 62; i++ {
		v.advance(30 * time.Second)
	}

	t.Log("THEN: the run ended as error, and the hall is not credited")
	require.NotNil(t, v.out().LastRun)
	assert.Equal(t, "error", v.out().LastRun.Outcome)
	assert.Empty(t, v.out().LastRun.Done)
}

// GIVEN a manual run is going, and another room is dirty with nobody near it
// WHEN the start gate's wait passes
// THEN the scheduler starts no run of its own
func TestScenario_Vacuum_SchedulerStartsNothingDuringManualRun(t *testing.T) {
	for _, control := range []string{"legacy", "proximity"} {
		t.Run(control, func(t *testing.T) {
			v := setupProximityScenario(t, "    control: "+control+"\n", nil)
			v.startManualRun("hall", 90, "4")
			v.markDirty("study")
			v.tick()
			for i := 0; i < 30; i++ {
				v.step("hall", 90)
			}
			assert.Empty(t, v.segmentCleans(), "no run starts while a manual run is going")
			require.NotNil(t, v.out().Run)
			assert.Equal(t, "external", v.out().Run.Origin)
		})
	}
}

// closedSchedulerRun starts the scheduler's run of the kitchen and the hall, and lets it end as error: the
// robot stands in error in the kitchen for stall_timeout.
func (v *vacuumScenario) closedSchedulerRun() {
	v.t.Helper()
	v.markDirty("kitchen", "hall")
	v.startRun()
	require.Equal(v.t, []string{"kitchen", "hall"}, v.out().Run.Targets)
	v.step("kitchen", 97)
	v.robot.SetStatus("error", "none")
	for i := 0; i < 62; i++ {
		v.advance(30 * time.Second)
	}
	require.Nil(v.t, v.out().Run)
	require.Equal(v.t, "error", v.out().LastRun.Outcome)
	v.robot.ClearCommands()
}

// GIVEN the scheduler's run of the kitchen and the hall ended as error after stall_timeout
// WHEN someone frees the robot and it goes on with the same job
// THEN that is not a run started by hand: it is adopted, and a person in its next room sends it home
func TestScenario_Vacuum_ContinuedSchedulerJobIsNotExempt(t *testing.T) {
	t.Run("after a stall", func(t *testing.T) {
		v := setupVacuumScenario(t, nil, nil)
		v.closedSchedulerRun()

		t.Log("WHEN: the robot is freed and goes on with the job")
		v.robot.SetStatus("cleaning", "segment")
		v.step("kitchen", 96)

		t.Log("THEN: the run is adopted, not external")
		require.NotNil(t, v.out().Run)
		assert.Equal(t, "adopted", v.out().Run.Origin)
		assert.NotContains(t, manualRunJSON(t, v), "occupancyExempt")
		assert.Zero(t, v.logs.FilterMessageSnippet("occupancy rules do not apply").Len())

		t.Log("AND: a person in the hall, its next room, sends it home")
		v.walkIntoHall()
		v.tick()
		assert.Equal(t, []string{"home"}, v.basicActions())
		assert.True(t, v.out().Run.Aborted)
	})
	t.Run("after it left the dock late", func(t *testing.T) {
		v := setupVacuumScenario(t, nil, nil)
		v.markDirty("kitchen", "hall")
		v.startRun()
		v.robot.SetStatus("docked", "none")
		for i := 0; i < 8; i++ { // the robot stays on the dock past the start grace
			v.advance(30 * time.Second)
		}
		require.Nil(t, v.out().Run)
		require.Equal(t, "stopped", v.out().LastRun.Outcome)
		v.robot.ClearCommands()

		t.Log("WHEN: the robot leaves the dock for the job after all")
		v.robot.SetStatus("cleaning", "segment")
		v.step("kitchen", 96)

		t.Log("THEN: the run is adopted, and a person in the hall sends it home")
		require.NotNil(t, v.out().Run)
		assert.Equal(t, "adopted", v.out().Run.Origin)
		v.walkIntoHall()
		v.tick()
		assert.Equal(t, []string{"home"}, v.basicActions())
	})
}

// GIVEN the scheduler's run of the kitchen and the hall ended as error a moment ago
// WHEN the owner starts a job by hand: other rooms, or a zone
// THEN that run is external, and it is not stopped for a person
func TestScenario_Vacuum_ManualRunAfterClosedSchedulerRunIsExempt(t *testing.T) {
	for name, segments := range map[string][]string{"other rooms": {"1"}, "zone": nil} {
		t.Run(name, func(t *testing.T) {
			v := setupVacuumScenario(t, nil, nil)
			v.closedSchedulerRun()
			v.robot.SetStatus("docked", "none")
			v.step("lounge", 96)
			require.Nil(t, v.out().Run)

			t.Log("WHEN: the owner starts a job by hand, and a person walks into the kitchen")
			v.robot.SetActiveSegments() // the old job is over
			v.setRobotCleaning("lounge", 96, segments...)
			v.tick()
			require.NotNil(t, v.out().Run)
			assert.Equal(t, "external", v.out().Run.Origin)
			v.robot.ClearCommands()
			v.walkIntoKitchen()
			v.step("lounge", 95)

			t.Log("THEN: the scheduler sent the robot nothing")
			v.assertRobotLeftAlone("a manual run after a closed scheduler run is still a manual run")
			assert.Contains(t, manualRunJSON(t, v), `"occupancyExempt":true`)
		})
	}
}
