package integration

import (
	"testing"
	"time"

	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Scheduler: Interrupted Runs
//
// User story:
//   "When a run is interrupted, keep the rooms the robot already finished. Do
//    not clean them again on the retry, do not let them stop the rest of the
//    run, and do not retry forever when nothing gets finished."
//
// The house is the made-up example house of scenario_vacuum_test.go.
//
// INVARIANTS:
//   - A room the robot finished and left for a later target is credited when
//     the run is interrupted. The room in progress and the rooms not reached
//     stay dirty.
//   - The live route check tests only the room in progress, the rooms still
//     to do and the way home. A person in a room the robot already finished
//     does not end the run.
//   - Interrupted runs that finish no room back off: the retry delay doubles
//     per run, up to retry_backoff_max. A run that finishes a room resets it.
// ============================================================================

// occupy publishes one area as occupied and every other area as empty.
func (v *vacuumScenario) occupy(area string) {
	areas := map[string]occupancy.Status{}
	for _, a := range v.hub.Areas() {
		areas[a] = occupancy.Status{}
	}
	areas[area] = occupancy.Status{Occupied: true}
	v.hub.Publish(areas)
}

// dockAfterAbort puts the robot back on its dock and lets the run end.
func (v *vacuumScenario) dockAfterAbort() {
	v.t.Helper()
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 100)
	v.tick()
	v.tick()
	require.Nil(v.t, v.out().Run, "the run ended")
	require.Equal(v.t, "aborted", v.out().LastRun.Outcome)
}

// GIVEN a run of the study, the hall and the porch, with the study finished and the hall in progress
// WHEN someone walks onto the porch and the run aborts
// THEN the study is credited, the hall and the porch stay dirty, and the next plan leaves the study out
func TestScenario_Vacuum_InterruptedRunCreditsFinishedRooms(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("study", "hall", "porch")
	v.startRun()
	require.Equal(t, []string{"study", "hall", "porch"}, v.out().Run.Targets)

	t.Log("GIVEN: the robot finished the study and has been cleaning the hall for a minute")
	v.step("study", 97)
	v.step("study", 93)
	v.step("hall", 92)
	v.step("hall", 91)
	v.step("hall", 90)
	require.Equal(t, []string{"study"}, v.out().Run.Inferred)
	require.Equal(t, "hall", v.out().Run.Current)

	t.Log("WHEN: the porch becomes occupied, the run aborts and the robot goes home")
	v.occupy("porch")
	v.tick()
	require.True(t, v.out().Run.Aborted)
	assert.Contains(t, v.out().Run.AbortReason, "porch")
	v.dockAfterAbort()

	t.Log("THEN: the finished room is credited; the room in progress and the room not reached stay dirty")
	assert.Equal(t, []string{"study"}, v.out().LastRun.Done)
	assert.ElementsMatch(t, []string{"hall", "porch"}, v.out().LastRun.Uncertain)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_study", "off")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_porch").State)
	assert.Zero(t, v.out().InterruptedRuns, "a run that finished a room does not count towards the backoff")
	assert.Nil(t, v.out().RetryBackoffUntil)

	t.Log("AND: the next plan does not clean the study again; the interrupted hall goes last")
	v.clearOccupancy()
	v.waitClient("input_boolean.vacuum_dirty_study", "off")
	v.tick()
	require.NotNil(t, v.out().Plan)
	assert.Equal(t, []string{"porch", "hall"}, v.out().Plan.Rooms)
}

// GIVEN a run of the study, the hall and the porch, with the study finished and the hall in progress
// WHEN someone walks into the study, which is neither still to clean nor on the way home
// THEN the run goes on and completes
func TestScenario_Vacuum_PersonInFinishedRoomDoesNotAbort(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("study", "hall", "porch")
	v.startRun()
	require.Equal(t, []string{"study", "hall", "porch"}, v.out().Run.Targets)

	t.Log("GIVEN: the robot finished the study and is cleaning the hall")
	v.step("study", 97)
	v.step("study", 93)
	v.step("hall", 92)
	v.step("hall", 91)
	v.step("hall", 90)
	require.Equal(t, []string{"study"}, v.out().Run.Inferred)
	v.robot.ClearCommands()

	t.Log("WHEN: a person is in the study")
	v.occupy("study")
	v.tick()

	t.Log("THEN: nothing is sent to the robot and the run is not aborted")
	assert.Empty(t, v.basicActions(), "no pause, no return")
	require.NotNil(t, v.out().Run)
	assert.False(t, v.out().Run.Aborted)
	assert.Empty(t, v.out().Run.AbortReason)

	t.Log("AND: the run completes and every room is credited")
	v.step("porch", 88)
	v.step("porch", 87)
	v.step("porch", 86)
	v.robot.SetStatus("returning", "none")
	v.step("hall", 85)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 84)
	v.step("lounge", 84)
	require.Nil(t, v.out().Run)
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"study", "hall", "porch"}, v.out().LastRun.Done)
}

// GIVEN a run of the study and the hall that is interrupted again and again before any room is finished
// WHEN the scheduler plans the retry
// THEN the first retry keeps the normal gate, and every further retry waits twice as long as the one before
func TestScenario_Vacuum_RepeatedInterruptionBacksOff(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, "    retry_backoff: 20m\n    retry_backoff_max: 1h\n", nil)
	v.markDirty("study", "hall")

	// abortBeforeAnyRoom starts the pending run and ends it while the robot still drives to its first room.
	abortBeforeAnyRoom := func() {
		t.Helper()
		v.startRun()
		v.step("lounge", 100)
		v.occupy("study")
		v.tick()
		require.True(t, v.out().Run.Aborted)
		v.dockAfterAbort()
		require.Empty(t, v.out().LastRun.Done)
		v.clearOccupancy()
		v.tick()
	}

	t.Log("GIVEN: the first interrupted run that finished no room")
	abortBeforeAnyRoom()
	assert.Equal(t, 1, v.out().InterruptedRuns)
	assert.Nil(t, v.out().RetryBackoffUntil, "one interruption does not delay the retry")
	require.NotNil(t, v.out().Plan.PendingSince, "the retry is pending behind the normal gate")

	t.Log("WHEN: the retry is interrupted too")
	abortBeforeAnyRoom()

	t.Log("THEN: the next retry waits for retry_backoff, and the shadow state says until when and why")
	out := v.out()
	assert.Equal(t, 2, out.InterruptedRuns)
	require.NotNil(t, out.RetryBackoffUntil)
	assert.Equal(t, 20*time.Minute, out.RetryBackoffUntil.Sub(v.clk.Now()))
	assert.Contains(t, out.RetryBackoffReason, "2 interrupted runs")
	assert.Empty(t, out.Plan.Rooms)
	assert.Contains(t, out.Plan.Reason, "retry backoff")
	cleans := len(v.segmentCleans())
	v.advance(19 * time.Minute)
	assert.Nil(t, v.out().Run)
	assert.Nil(t, v.out().Plan.PendingSince, "no plan is pending during the backoff")
	assert.Len(t, v.segmentCleans(), cleans, "no run starts during the backoff")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_study").State)

	t.Log("AND: after the backoff the plan is pending again, and a third interruption doubles the wait")
	v.advance(time.Minute)
	require.NotNil(t, v.out().Plan.PendingSince)
	abortBeforeAnyRoom()
	out = v.out()
	assert.Equal(t, 3, out.InterruptedRuns)
	require.NotNil(t, out.RetryBackoffUntil)
	assert.Equal(t, 40*time.Minute, out.RetryBackoffUntil.Sub(v.clk.Now()))

	t.Log("AND: the wait never grows past retry_backoff_max")
	v.advance(40 * time.Minute)
	abortBeforeAnyRoom()
	out = v.out()
	assert.Equal(t, 4, out.InterruptedRuns)
	require.NotNil(t, out.RetryBackoffUntil)
	assert.Equal(t, time.Hour, out.RetryBackoffUntil.Sub(v.clk.Now()))
}
