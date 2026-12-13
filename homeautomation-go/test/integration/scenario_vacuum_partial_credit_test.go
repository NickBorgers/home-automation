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
//   - A room whose run ended without credit for it backs off: its wait
//     doubles per run, up to retry_backoff_max. Credit for the room resets it.
//     See scenario_vacuum_batch_test.go for the rooms that are not held back.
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

// GIVEN a run of the kitchen, the hall and the porch, with the kitchen finished and the hall in progress
// WHEN someone walks onto the porch and the run aborts
// THEN the kitchen is credited, the hall and the porch stay dirty, and the next plan leaves the kitchen out
func TestScenario_Vacuum_InterruptedRunCreditsFinishedRooms(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("kitchen", "hall", "porch")
	v.startRun()
	require.Equal(t, []string{"kitchen", "hall", "porch"}, v.out().Run.Targets)

	t.Log("GIVEN: the robot finished the kitchen and has been cleaning the hall for a minute")
	v.step("kitchen", 97)
	v.step("kitchen", 93)
	v.step("hall", 92)
	v.step("hall", 91)
	v.step("hall", 90)
	require.Equal(t, []string{"kitchen"}, v.out().Run.Inferred)
	require.Equal(t, "hall", v.out().Run.Current)

	t.Log("WHEN: the porch becomes occupied, the run aborts and the robot goes home")
	v.occupy("porch")
	v.tick()
	require.True(t, v.out().Run.Aborted)
	assert.Contains(t, v.out().Run.AbortReason, "porch")
	v.dockAfterAbort()

	t.Log("THEN: the finished room is credited; the room in progress and the room not reached stay dirty")
	assert.Equal(t, []string{"kitchen"}, v.out().LastRun.Done)
	assert.ElementsMatch(t, []string{"hall", "porch"}, v.out().LastRun.Uncertain)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_kitchen", "off")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_porch").State)
	t.Log("AND: the room in progress backs off; the room not reached does not, because the run made progress")
	require.Len(t, v.out().Backoff, 1)
	assert.Equal(t, "hall", v.out().Backoff[0].Room)

	t.Log("AND: the next plan does not clean the kitchen again, and goes on with the porch")
	v.clearOccupancy()
	v.waitClient("input_boolean.vacuum_dirty_kitchen", "off")
	v.tick()
	require.NotNil(t, v.out().Plan)
	assert.Equal(t, []string{"porch"}, v.out().Plan.Rooms)
	assert.Contains(t, v.skipReason("hall"), "backoff until")
}

// GIVEN a run of the lounge, the study and the kitchen, with the study finished and the kitchen in progress
// WHEN someone walks into the study, which is neither still to clean nor on the way home
// THEN the run goes on and completes
func TestScenario_Vacuum_PersonInFinishedRoomDoesNotAbort(t *testing.T) {
	v := setupVacuumScenario(t, nil, vacuumEvenCosts)
	v.markDirty("lounge", "study", "kitchen")
	v.startRun()
	require.Equal(t, []string{"lounge", "study", "kitchen"}, v.out().Run.Targets)

	t.Log("GIVEN: the robot finished the lounge and the study and is cleaning the kitchen")
	v.step("lounge", 99)
	v.step("lounge", 98)
	v.step("study", 97)
	v.step("study", 95)
	v.step("study", 93)
	v.step("kitchen", 92)
	v.step("kitchen", 91)
	v.step("kitchen", 90)
	require.Equal(t, []string{"lounge", "study"}, v.out().Run.Inferred)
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
	v.step("kitchen", 88)
	v.robot.SetStatus("returning", "none")
	v.step("kitchen", 85)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 84)
	v.step("lounge", 84)
	require.Nil(t, v.out().Run)
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"lounge", "study", "kitchen"}, v.out().LastRun.Done)
}

// GIVEN a run of the hall and the porch that is interrupted again and again before any room is finished
// WHEN the scheduler plans the retry
// THEN both rooms wait retry_backoff after the first interruption, and twice as long after every further one,
// up to retry_backoff_max
func TestScenario_Vacuum_RepeatedInterruptionDoublesRoomBackoff(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, "    retry_backoff: 20m\n    retry_backoff_max: 1h\n", nil)
	v.markDirty("hall", "porch")

	// wantBackoff checks that both rooms of the run wait d from now, after n runs without credit.
	wantBackoff := func(n int, d time.Duration) {
		t.Helper()
		require.Len(t, v.out().Backoff, 2, "%+v", v.out().Backoff)
		for _, b := range v.out().Backoff {
			assert.Equal(t, n, b.Attempts, b.Room)
			assert.Equal(t, d, b.BackoffUntil.Sub(v.clk.Now()), b.Room)
			assert.Contains(t, b.Reason, "hall")
		}
	}

	t.Log("GIVEN: a run of the hall and the porch is interrupted before it reaches a room")
	v.tick()
	require.Equal(t, []string{"hall", "porch"}, v.out().Plan.Rooms)
	v.abortBeforeFirstRoom("hall")

	t.Log("THEN: both rooms wait retry_backoff: the run credited nothing, so it does not say which room failed")
	wantBackoff(1, 20*time.Minute)
	assert.Empty(t, v.out().Plan.Rooms)
	assert.Equal(t, "no dirty room may be cleaned now", v.out().Plan.Reason)
	assert.Contains(t, v.skipReason("hall"), "backoff until")
	assert.Contains(t, v.skipReason("porch"), "backoff until")
	cleans := len(v.segmentCleans())
	v.advance(19 * time.Minute)
	assert.Nil(t, v.out().Run)
	assert.Nil(t, v.out().Plan.PendingSince, "no plan is pending during the backoff")
	assert.Len(t, v.segmentCleans(), cleans, "no run starts during the backoff")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)

	t.Log("WHEN: the wait is over, the plan is pending again; a second interruption doubles the wait")
	v.advance(time.Minute)
	require.NotNil(t, v.out().Plan.PendingSince)
	v.abortBeforeFirstRoom("hall")
	wantBackoff(2, 40*time.Minute)

	t.Log("AND: the wait never grows past retry_backoff_max")
	v.advance(40 * time.Minute)
	v.abortBeforeFirstRoom("hall")
	wantBackoff(3, time.Hour)
	v.advance(time.Hour)
	v.abortBeforeFirstRoom("hall")
	wantBackoff(4, time.Hour)
}
