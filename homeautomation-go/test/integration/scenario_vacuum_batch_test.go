package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Scheduler: Seed and Batch, Per-Room Backoff
//
// User story:
//   "Clean the room that has waited longest first, with the rooms next to it,
//    in short runs. When a run is interrupted, leave that room alone for a
//    while, but go on with the others. When I ask for a room, clean it."
//
// The house is the made-up example house of scenario_vacuum_test.go:
//
//   study | hall    | bedroom      The dock is in the lounge. The lounge and
//   ------+---------+              the kitchen are joined by an opening.
//   lounge| kitchen |              Doors: lounge-study, kitchen-hall,
//         (porch north of hall)    hall-bedroom, hall-porch.
//
// INVARIANTS:
//   - The seed of a run is the eligible dirty room with the highest score. On
//     a tie it is the room farther from the dock.
//   - Every other room of the run is in the seed's open region, or one door
//     or opening from a room already in the run.
//   - A run never has more than batch.max_rooms rooms. Its rooms never cost
//     more than batch.max_cost together, except a seed on its own.
//   - A run starts only when battery minus floor is at least
//     battery.cost_margin times trip plus rooms. See
//     TestScenario_Vacuum_BatteryMargin in scenario_vacuum_test.go.
//   - A room whose run ended without credit for it waits retry_backoff,
//     doubling per run, up to retry_backoff_max. Other rooms are not held.
//   - Credit ends a room's backoff. So does the owner turning its taint on.
// ============================================================================

// vacuumEvenCosts gives every room of the example house the same small learned cost, so the caps and the
// battery never decide a test that is about something else.
var vacuumEvenCosts = map[string]float64{
	"lounge": 2, "kitchen": 2, "study": 2, "hall": 2, "bedroom": 2, "porch": 2, "trip": 3,
}

// vacuumDefaultBatch spells out the default caps. The scenario config has a looser cost cap; see
// loadVacuumSchedulerConfig.
const vacuumDefaultBatch = "    batch: {max_rooms: 3, max_cost: 10}\n"

// abortBeforeFirstRoom starts the pending run and ends it while the robot still drives to its first room:
// the given area becomes occupied, the robot goes home, and the area clears again.
func (v *vacuumScenario) abortBeforeFirstRoom(area string) {
	v.t.Helper()
	v.startRun()
	v.step("lounge", 100)
	v.occupy(area)
	v.tick()
	require.True(v.t, v.out().Run.Aborted)
	v.dockAfterAbort()
	require.Empty(v.t, v.out().LastRun.Done)
	v.clearOccupancy()
	v.tick()
}

// backoffOf returns the shadow-state backoff of a room, or nil.
func (v *vacuumScenario) backoffOf(room string) (attempts int, until time.Time, ok bool) {
	for _, b := range v.out().Backoff {
		if b.Room == room {
			return b.Attempts, b.BackoffUntil, true
		}
	}
	return 0, time.Time{}, false
}

// GIVEN every room is dirty and the porch, the room behind two doors, has waited far longer than the others
// WHEN the scheduler plans
// THEN the porch is the seed, and the run is the porch with the rooms on the way to it, not the whole house
func TestScenario_Vacuum_StarvedFarRoomIsSeed(t *testing.T) {
	v := setupVacuumScenarioWith(t, map[string]time.Duration{
		"porch": 96 * time.Hour, "lounge": 30 * time.Hour, "kitchen": 30 * time.Hour, "study": 30 * time.Hour,
		"hall": 26 * time.Hour, "bedroom": 26 * time.Hour,
	}, vacuumEvenCosts, vacuumDefaultBatch, nil)

	t.Log("WHEN: the scheduler plans and the start gate passes")
	v.startRun()

	t.Log("THEN: the most overdue room is the seed, though it is far from the dock")
	plan := v.out().Plan
	require.NotNil(t, plan.Batch)
	assert.Equal(t, "porch", plan.Batch.Seed)

	t.Log("AND: the run is the seed with the rooms next to it, in driving order")
	assert.Equal(t, []string{"kitchen", "hall", "porch"}, v.out().Run.Targets)
	assert.Equal(t, []string{"[2 4 6]"}, v.segmentCleans())
	assert.Contains(t, v.skipReason("study"), "not next to this run's rooms")
	assert.Contains(t, v.skipReason("bedroom"), "this run is full")
}

// GIVEN every room was marked dirty by hand, so all scores are equal
// WHEN the scheduler plans
// THEN the seed is the room farthest from the dock
func TestScenario_Vacuum_SeedTieGoesToFarthestRoom(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, vacuumEvenCosts, "", nil)
	v.markDirty(vacuumRooms...)

	v.tick()

	plan := v.out().Plan
	require.NotNil(t, plan.Batch)
	assert.Equal(t, "bedroom", plan.Batch.Seed, "the bedroom is the longest drive from the dock")
	assert.Equal(t, []string{"hall", "porch", "bedroom"}, plan.Rooms)
}

// GIVEN every room is dirty; the study has waited longest, and the far rooms have waited longer than the
// rooms next to the study
// WHEN the scheduler plans under different caps
// THEN the run grows only through doors and openings from the seed, and stops at the room cap and the cost cap
func TestScenario_Vacuum_BatchIsAdjacentAndCapped(t *testing.T) {
	cleanedAgo := map[string]time.Duration{
		"study": 96 * time.Hour, "porch": 72 * time.Hour, "bedroom": 60 * time.Hour, "hall": 50 * time.Hour,
		"lounge": 30 * time.Hour, "kitchen": 26 * time.Hour,
	}
	costs := func(study float64) map[string]float64 {
		return map[string]float64{"study": study, "lounge": 5, "kitchen": 4, "hall": 2, "bedroom": 2, "porch": 2,
			"trip": 3}
	}

	t.Run("adjacency beats score, and the room cap ends the batch", func(t *testing.T) {
		v := setupVacuumScenarioWith(t, cleanedAgo, costs(4), "    batch: {max_rooms: 3, max_cost: 20}\n", nil)
		v.startRun()

		batch := v.out().Plan.Batch
		require.NotNil(t, batch)
		assert.Equal(t, "study", batch.Seed)
		assert.Equal(t, []string{"lounge", "study", "kitchen"}, v.out().Run.Targets,
			"the lounge is one door from the study and the kitchen is open to the lounge")
		assert.InDelta(t, 13.0, batch.Cost, 0.01)
		assert.Equal(t, 3, batch.MaxRooms)
		assert.Contains(t, v.skipReason("porch"), "not next to this run's rooms",
			"the porch scores higher than the lounge, but it is not next to the study")
		assert.Contains(t, v.skipReason("hall"), "this run is full", "the hall is next to the kitchen, but 3 is the cap")
	})

	t.Run("the cost cap leaves out a room that is next to the batch", func(t *testing.T) {
		v := setupVacuumScenarioWith(t, cleanedAgo, costs(4), vacuumDefaultBatch, nil)
		v.startRun()

		batch := v.out().Plan.Batch
		require.NotNil(t, batch)
		assert.Equal(t, []string{"lounge", "study"}, v.out().Run.Targets)
		assert.InDelta(t, 9.0, batch.Cost, 0.01)
		assert.InDelta(t, 10.0, batch.MaxCost, 0.01)
		assert.Contains(t, v.skipReason("kitchen"), "batch.max_cost")
	})

	t.Run("a seed over the cost cap runs alone", func(t *testing.T) {
		v := setupVacuumScenarioWith(t, cleanedAgo, costs(12), vacuumDefaultBatch, nil)
		v.startRun()

		assert.Equal(t, []string{"study"}, v.out().Run.Targets)
		assert.Contains(t, v.skipReason("lounge"), "batch.max_cost")
	})
}

// GIVEN the hall, the porch and the study are dirty, and a run of the hall and the porch
// WHEN the run is interrupted in the porch after the hall was finished
// THEN only the porch backs off: the hall is credited, the study is cleaned in the meantime, and the porch
// comes back after its wait, which doubles when it is interrupted again
func TestScenario_Vacuum_InterruptedRoomBacksOffOthersProceed(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, vacuumEvenCosts, "", nil)
	v.markDirty("study", "hall", "porch")
	v.startRun()
	require.Equal(t, []string{"hall", "porch"}, v.out().Run.Targets, "the study is not next to the porch")

	t.Log("GIVEN: the robot finished the hall and has been cleaning the porch for a minute")
	v.step("hall", 97)
	v.step("hall", 95)
	v.step("porch", 94)
	v.step("porch", 93)
	v.step("porch", 92)
	require.Equal(t, []string{"hall"}, v.out().Run.Inferred)
	require.Equal(t, "porch", v.out().Run.Current)

	t.Log("WHEN: someone steps onto the porch, the run aborts and the robot goes home")
	v.occupy("porch")
	v.tick()
	require.True(t, v.out().Run.Aborted)
	v.dockAfterAbort()
	interruptedAt := v.clk.Now()
	v.clearOccupancy()
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	v.tick()

	t.Log("THEN: the porch waits 15 minutes; the hall is credited and is in no backoff")
	assert.Equal(t, []string{"hall"}, v.out().LastRun.Done)
	attempts, until, ok := v.backoffOf("porch")
	require.True(t, ok, "the porch is in a backoff: %+v", v.out().Backoff)
	assert.Equal(t, 1, attempts)
	assert.Equal(t, interruptedAt.Add(15*time.Minute), until)
	assert.Len(t, v.out().Backoff, 1)
	assert.Contains(t, v.skipReason("porch"), "backoff until")

	t.Log("AND: the study is planned at once and starts while the porch still waits")
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	v.advance(10 * time.Minute)
	require.NotNil(t, v.out().Run)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
	v.finishRunAt("study")
	assert.Equal(t, "completed", v.out().LastRun.Outcome)

	t.Log("AND: after its wait the porch is planned again")
	v.moveTo("lounge", 100)
	v.waitClient("input_boolean.vacuum_dirty_study", "off")
	v.advance(5 * time.Minute)
	require.Equal(t, []string{"porch"}, v.out().Plan.Rooms)
	assert.Empty(t, v.out().Backoff)

	t.Log("AND: a second interruption doubles the porch's wait")
	v.abortBeforeFirstRoom("porch")
	attempts, until, ok = v.backoffOf("porch")
	require.True(t, ok)
	assert.Equal(t, 2, attempts)
	assert.Equal(t, 30*time.Minute, until.Sub(v.clk.Now()))

	t.Log("AND: a run that cleans the porch ends its backoff")
	v.advance(30 * time.Minute)
	v.startRun()
	v.finishRunAt("porch")
	assert.Equal(t, []string{"porch"}, v.out().LastRun.Done)
	v.tick()
	assert.Empty(t, v.out().Backoff)
}

// GIVEN every room of the house is dirty
// WHEN the scheduler works through them
// THEN no run has more than three rooms, and the house is done in two runs
func TestScenario_Vacuum_LongPlanNeverExceedsBatch(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, vacuumEvenCosts, vacuumDefaultBatch, nil)
	v.markDirty(vacuumRooms...)

	cleaned := map[string]bool{}
	runs := 0
	for ; runs < 6; runs++ {
		v.moveTo("lounge", 100)
		v.tick()
		if len(v.out().Plan.Rooms) == 0 {
			break
		}
		v.startRun()
		targets := v.out().Run.Targets
		t.Logf("run %d: %v", runs+1, targets)
		assert.LessOrEqual(t, len(targets), 3, "a run has at most batch.max_rooms rooms")
		assert.LessOrEqual(t, v.out().Plan.Batch.Cost, 10.0, "a run's rooms cost at most batch.max_cost")
		v.finishRunAt(targets...)
		require.Equal(t, "completed", v.out().LastRun.Outcome)
		require.Equal(t, targets, v.out().LastRun.Done)
		for _, room := range targets {
			assert.False(t, cleaned[room], "%s is cleaned once", room)
			cleaned[room] = true
			v.waitClient("input_boolean.vacuum_dirty_"+room, "off")
		}
	}

	assert.Equal(t, 2, runs, "six rooms take two runs of three")
	assert.Len(t, cleaned, len(vacuumRooms))
	assert.Equal(t, []string{"[4 6 5]", "[1 3 2]"}, v.segmentCleans())
	assert.Equal(t, "nothing is dirty", v.out().Plan.Reason)
}

// GIVEN the hall is in a backoff after an interrupted run
// WHEN the owner turns the hall's taint off and on again
// THEN the backoff ends and the hall is planned at once
func TestScenario_Vacuum_ManualTaintBypassesBackoff(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, vacuumEvenCosts, "", nil)
	v.markDirty("hall")

	t.Log("GIVEN: a run of the hall was interrupted, so the hall waits")
	v.abortBeforeFirstRoom("hall")
	_, _, ok := v.backoffOf("hall")
	require.True(t, ok, "the hall is in a backoff")
	require.Empty(t, v.out().Plan.Rooms)
	require.Contains(t, v.skipReason("hall"), "backoff until")
	v.advance(5 * time.Minute)
	require.Empty(t, v.out().Plan.Rooms, "the hall still waits")

	t.Log("WHEN: the owner turns the taint off and on again")
	v.server.SetState("input_boolean.vacuum_dirty_hall", "off", map[string]interface{}{})
	v.waitClient("input_boolean.vacuum_dirty_hall", "off")
	v.tick()
	v.markDirty("hall")
	v.tick()

	t.Log("THEN: the hall is in no backoff and is planned at once")
	assert.Empty(t, v.out().Backoff)
	require.Equal(t, []string{"hall"}, v.out().Plan.Rooms)
	require.NotNil(t, v.out().Plan.PendingSince)
	v.advance(10 * time.Minute)
	require.NotNil(t, v.out().Run, "the run starts after the normal gate, long before the backoff would end")
	assert.Equal(t, []string{"hall"}, v.out().Run.Targets)
}

// GIVEN the hall is in a backoff after an interrupted full run
// WHEN the hall's vacuum-only taint becomes due and the scheduler turns it on itself
// THEN the hall still waits: only the owner turning a taint on ends a backoff
func TestScenario_Vacuum_SchedulerTaintDoesNotBypassBackoff(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, vacuumEvenCosts, `    rooms:
      lounge:  {segment_id: "1", full: 24h}
      kitchen: {segment_id: "2", full: 24h}
      study:   {segment_id: "3", full: 24h}
      hall:    {segment_id: "4", full: 24h, vacuum: 12h}
      bedroom: {segment_id: "5", full: 24h}
      porch:   {segment_id: "6", full: 24h}
`, nil)
	v.server.SetState("input_boolean.vacuum_dirty_hall_vacuum", "off", map[string]interface{}{})
	v.server.SetState("input_datetime.vacuum_cleaned_hall_vacuum", "", map[string]interface{}{
		"timestamp": float64(vacuumT0.Add(-11*time.Hour - 40*time.Minute).Unix())})
	v.server.SetState("input_number.vacuum_cost_hall_vacuum", "2.0", map[string]interface{}{})
	v.waitClient("input_number.vacuum_cost_hall_vacuum", "2.0")
	v.markDirty("hall")

	t.Log("GIVEN: a full run of the hall is interrupted, so the hall waits")
	v.abortBeforeFirstRoom("hall")
	_, _, ok := v.backoffOf("hall")
	require.True(t, ok, "the hall is in a backoff")

	t.Log("WHEN: the hall's vacuum taint becomes due and the scheduler turns it on")
	v.advance(10 * time.Minute)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_hall_vacuum", "on")
	v.waitClient("input_boolean.vacuum_dirty_hall_vacuum", "on")
	v.tick()

	t.Log("THEN: the hall still waits and no run is planned")
	_, _, ok = v.backoffOf("hall")
	assert.True(t, ok, "the scheduler's own write does not end the backoff")
	assert.Empty(t, v.out().Plan.Rooms)
}

// GIVEN the kitchen and the study are dirty, and a run of the kitchen in which the robot stays in error
// WHEN the run ends as error after stall_timeout and the robot is docked again
// THEN the kitchen stays dirty and waits for its backoff, the study is planned at once, and the kitchen is
// planned again when its wait is over
func TestScenario_Vacuum_StalledRoomWaitsOthersProceed(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, vacuumEvenCosts, "", nil)
	v.markDirty("kitchen", "study")
	v.startRun()
	require.Equal(t, []string{"kitchen"}, v.out().Run.Targets, "the study is not next to the kitchen")

	t.Log("GIVEN: the robot cannot reach the kitchen and stays in error")
	v.robot.SetStatus("error", "none")
	for i := 0; i <= 60; i++ {
		v.advance(30 * time.Second)
	}
	require.Nil(t, v.out().Run)
	require.Equal(t, "error", v.out().LastRun.Outcome)
	endedAt := *v.out().LastRun.EndedAt
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State)

	t.Log("WHEN: the robot is ready at its dock again")
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 100)
	v.tick()

	t.Log("THEN: the kitchen waits; the study is planned without it")
	attempts, until, ok := v.backoffOf("kitchen")
	require.True(t, ok, "the kitchen is in a backoff")
	assert.Equal(t, 1, attempts)
	assert.Equal(t, endedAt.Add(15*time.Minute), until)
	assert.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	assert.Contains(t, v.skipReason("kitchen"), "robot in error")

	t.Log("AND: when the wait is over, the kitchen is planned again: it is the seed, being farther from the dock")
	v.advance(until.Sub(v.clk.Now()))
	assert.Empty(t, v.out().Backoff)
	assert.Equal(t, []string{"kitchen"}, v.out().Plan.Rooms)
}
