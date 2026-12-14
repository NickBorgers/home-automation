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
	require.Len(t, e.sched().Backoff, 1, "only the room in progress backs off")
	assert.Equal(t, "kitchen", e.sched().Backoff[0].Room)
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

func TestBackoffDelay(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.cfg.RetryBackoff, e.cfg.RetryBackoffMax = 15*time.Minute, 4*time.Hour
	for n, want := range map[int]time.Duration{
		0: 0, 1: 15 * time.Minute, 2: 30 * time.Minute, 3: time.Hour, 4: 2 * time.Hour, 5: 4 * time.Hour,
		6: 4 * time.Hour, 500: 4 * time.Hour,
	} {
		assert.Equal(t, want, e.s.backoffDelay(n), "after %d runs without credit", n)
	}
	e.cfg.RetryBackoffMax = 20 * time.Minute
	assert.Equal(t, 20*time.Minute, e.s.backoffDelay(2), "the cap need not be a multiple")
}

// Which rooms back off depends on who started the run, how it ended and what it credited.
func TestNoteRunForBackoff(t *testing.T) {
	targets := []string{"kitchen", "lounge", "office"}
	tests := []struct {
		name    string
		origin  string
		outcome string
		done    []string
		todo    []string
		want    []string
	}{
		{"interrupted before any room: the whole run backs off", originScheduler, outcomeAborted, nil,
			targets, targets},
		{"interrupted after a room was credited: only the room in progress", originScheduler, outcomeStalled,
			[]string{"kitchen"}, []string{"lounge", "office"}, []string{"lounge"}},
		{"never left the dock", originScheduler, outcomeStopped, nil, targets, targets},
		{"completed without evidence for one target", originScheduler, outcomeCompleted,
			[]string{"kitchen", "lounge"}, nil, []string{"office"}},
		{"completed", originScheduler, outcomeCompleted, targets, nil, nil},
		{"the water error is not a failed attempt", originScheduler, outcomeNoWater, nil, targets, nil},
		{"a run started elsewhere", originExternal, outcomeAborted, nil, targets, nil},
		{"an adopted run", originAdopted, outcomeStalled, nil, targets, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newSchedEnv(t, ModeActive)
			r := newRun(tc.origin, TreatmentFull, targets, schedT0, nil)
			for _, room := range tc.done {
				r.done = append(r.done, room)
				r.doneSet[room] = true
			}
			e.s.noteRunForBackoff(schedT0, r, tc.outcome, "", tc.todo)
			assert.ElementsMatch(t, tc.want, sortedKeys(e.s.backoff))
			for _, b := range e.s.backoff {
				assert.Equal(t, 1, b.attempts)
				assert.Equal(t, schedT0.Add(e.cfg.RetryBackoff), b.until)
			}
		})
	}
}

// A room's wait doubles per run without credit and survives the end of the wait; credit forgets it, also
// credit from a run started elsewhere.
func TestRoomBackoffDoublesUntilCredit(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	now := schedT0
	end := func(origin, outcome string, done ...string) {
		r := newRun(origin, TreatmentFull, []string{"kitchen"}, now, nil)
		for _, room := range done {
			r.done = append(r.done, room)
			r.doneSet[room] = true
		}
		e.s.noteRunForBackoff(now, r, outcome, "", r.todo())
	}

	end(originScheduler, outcomeAborted)
	assert.Equal(t, now.Add(15*time.Minute), e.s.backoff["kitchen"].until)
	assert.Contains(t, e.s.backoffReasons(now)["kitchen"], "run ended with outcome aborted")
	assert.False(t, e.s.backoffEnded(now))

	now = now.Add(15 * time.Minute)
	assert.True(t, e.s.backoffEnded(now), "the end of a wait triggers one replan")
	assert.False(t, e.s.backoffEnded(now))
	assert.Empty(t, e.s.backoffReasons(now), "the room may run again")
	assert.Empty(t, e.s.backoffView(now))

	end(originScheduler, outcomeError)
	assert.Equal(t, 2, e.s.backoff["kitchen"].attempts, "the attempts outlive the wait")
	assert.Equal(t, now.Add(30*time.Minute), e.s.backoff["kitchen"].until)

	end(originExternal, outcomeCompleted, "kitchen")
	assert.Empty(t, e.s.backoff, "credit from any run ends the backoff")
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

func TestSchedulerConfigRunCooldown(t *testing.T) {
	cfg := testSchedulerConfig(ModeActive)
	require.NoError(t, cfg.Err)
	assert.Equal(t, 15*time.Minute, cfg.RunCooldown, "the default")

	cfg.RunCooldownRaw = "0"
	cfg.applyDefaultsAndValidate()
	require.NoError(t, cfg.Err)
	assert.Zero(t, cfg.RunCooldown, "0 turns the cooldown off")

	cfg.RunCooldownRaw = "40m"
	cfg.applyDefaultsAndValidate()
	require.NoError(t, cfg.Err)
	assert.Equal(t, 40*time.Minute, cfg.RunCooldown)

	for raw, want := range map[string]string{"-5m": "must not be negative", "soon": "parse scheduler.run_cooldown"} {
		cfg.RunCooldownRaw = raw
		cfg.applyDefaultsAndValidate()
		require.Error(t, cfg.Err, raw)
		assert.Contains(t, cfg.Err.Error(), want)
	}
}
