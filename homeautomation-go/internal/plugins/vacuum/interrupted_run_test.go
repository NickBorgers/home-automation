package vacuum

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run that ends by stall keeps the room the robot finished and left: its taint clears and its room cost is
// learned. The room in progress stays dirty and the cut-short run teaches no trip cost.
func TestSchedulerStalledRunCreditsFinishedRoom(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.startRun("kitchen", "lounge")
	require.Equal(t, []string{"lounge", "kitchen"}, e.sched().Run.Targets)
	runStart := e.clk.Now()

	step := func(room string, battery int) {
		e.moveTo(room, battery)
		e.advance(30 * time.Second)
	}
	step("pantry", 98)
	step("lounge", 97)
	step("lounge", 93)
	step("pantry", 92)
	step("kitchen", 91)
	step("kitchen", 88)
	step("kitchen", 85)
	require.Equal(t, []string{"lounge"}, e.sched().Run.Inferred)

	e.robot.SetStatus("error", "none")
	e.tick()
	e.advance(30 * time.Minute)
	require.Nil(t, e.sched().Run)
	last := e.sched().LastRun
	assert.Equal(t, "error", last.Outcome)
	assert.Equal(t, []string{"lounge"}, last.Done)
	assert.Equal(t, []string{"kitchen"}, last.Uncertain)
	assert.Equal(t, "off", e.state("input_boolean.vacuum_dirty_lounge"))
	assert.True(t, e.cleanedAt(itemKey{"lounge", TreatmentFull}).After(runStart))
	assert.InDelta(t, 8.2, e.cost("input_number.vacuum_cost_lounge"), 1e-9, "math.Round(10*(9.6+0.3*(5-9.6)))/10 = Round(82.2)/10 = 8.2")
	assert.Equal(t, "on", e.state("input_boolean.vacuum_dirty_kitchen"), "the room in progress stays dirty")
	assert.Equal(t, "0.0", e.state("input_number.vacuum_cost_kitchen"), "no cost sample for an unfinished room")
	assert.Equal(t, "0.0", e.state(tripEntity), "an interrupted run teaches no trip cost")
	assert.Zero(t, e.sched().InterruptedRuns, "a run that finished a room does not back off")
}

func TestRunTodoLeavesOutFinishedRooms(t *testing.T) {
	r := newRun(originScheduler, TreatmentFull, []string{"a", "b", "c", "d"}, schedT0, nil)
	assert.Equal(t, []string{"a", "b", "c", "d"}, r.todo(), "nothing started yet")

	r.inferredSet["a"] = true
	r.current = "b"
	assert.Equal(t, []string{"b", "c", "d"}, r.todo(), "the finished room is gone; the room in progress stays")
	assert.Equal(t, []string{"a", "b", "c", "d"}, r.remaining(), "nothing is credited before the run ends")

	r.inferredSet["b"] = true
	r.current = "d" // the robot took the rooms out of order
	assert.Equal(t, []string{"d", "c"}, r.todo(), "the room in progress comes first")
}

func TestRetryBackoffDelay(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.cfg.RetryBackoff, e.cfg.RetryBackoffMax = 15*time.Minute, 4*time.Hour
	for n, want := range map[int]time.Duration{
		0: 0, 1: 0, 2: 15 * time.Minute, 3: 30 * time.Minute, 4: time.Hour, 5: 2 * time.Hour, 6: 4 * time.Hour,
		7: 4 * time.Hour, 500: 4 * time.Hour,
	} {
		assert.Equal(t, want, e.s.retryBackoffDelay(n), "after %d interrupted runs", n)
	}
	e.cfg.RetryBackoffMax = 20 * time.Minute
	assert.Equal(t, 20*time.Minute, e.s.retryBackoffDelay(3), "the cap need not be a multiple")
}

func TestRetryBackoffCountsOnlySchedulerRunsThatFinishedNothing(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	now := schedT0
	end := func(origin, outcome string, done ...string) {
		r := newRun(origin, TreatmentFull, []string{"kitchen", "lounge"}, now, nil)
		r.done = done
		e.s.noteRunForBackoff(now, r, outcome, "")
	}

	end(originScheduler, outcomeAborted)
	assert.Equal(t, 1, e.s.interruptedRuns)
	assert.True(t, e.s.backoffUntil.IsZero(), "the first interrupted run keeps the normal gate")

	end(originExternal, outcomeAborted)
	end(originAdopted, outcomeStalled)
	end(originScheduler, outcomeNoWater)
	assert.Equal(t, 1, e.s.interruptedRuns, "runs started elsewhere and the water error do not count")

	end(originScheduler, outcomeStopped)
	assert.Equal(t, 2, e.s.interruptedRuns)
	assert.Equal(t, now.Add(e.cfg.RetryBackoff), e.s.backoffUntil)
	assert.Contains(t, e.s.backoffReason, "run ended with outcome stopped")

	end(originScheduler, outcomeAborted, "kitchen")
	assert.Zero(t, e.s.interruptedRuns, "a run that finished a room ends the backoff")
	assert.True(t, e.s.backoffUntil.IsZero())

	end(originScheduler, outcomeError)
	end(originScheduler, outcomeError)
	require.False(t, e.s.backoffUntil.IsZero())
	end(originExternal, outcomeCompleted)
	assert.Zero(t, e.s.interruptedRuns, "a completed run ends the backoff")
	assert.True(t, e.s.backoffUntil.IsZero())
}

func TestSchedulerConfigRetryBackoff(t *testing.T) {
	cfg := testSchedulerConfig(ModeActive)
	require.NoError(t, cfg.Err)
	assert.Equal(t, 15*time.Minute, cfg.RetryBackoff)
	assert.Equal(t, 4*time.Hour, cfg.RetryBackoffMax)

	cfg.RetryBackoffRaw, cfg.RetryBackoffMaxRaw = "2h", "1h"
	cfg.applyDefaultsAndValidate()
	require.Error(t, cfg.Err)
	assert.Contains(t, cfg.Err.Error(), "retry_backoff_max must be at least retry_backoff")
}
