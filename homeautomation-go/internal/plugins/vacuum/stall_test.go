package vacuum

import (
	"testing"
	"time"

	"homeautomation/internal/housemap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// segmentCleans counts the segment cleans the robot was sent.
func (e *schedEnv) segmentCleans() int {
	n := 0
	for _, c := range e.robot.Commands() {
		if c.Path == "/api/v2/robot/capabilities/MapSegmentationCapability" {
			n++
		}
	}
	return n
}

// resumedRunInKitchen finds a run in progress in the given operation mode, with no active segments, and lets
// the robot clean the kitchen long enough for it to be the current room.
func (e *schedEnv) resumedRunInKitchen(mode string) {
	e.t.Helper()
	e.start()
	e.tick()
	e.robot.SetPreset("operation_mode", mode)
	e.robot.SetStatus("cleaning", "segment")
	for i := 0; i < 5; i++ {
		e.moveTo("kitchen", 99-i)
		e.advance(30 * time.Second)
	}
	require.NotNil(e.t, e.sched().Run)
	require.Equal(e.t, "kitchen", e.sched().Run.Current)
}

// A run that makes no progress ends after exactly stall_timeout: error when the robot reported an error, and
// stalled otherwise. The room it was in stays unfinished.
func TestSchedulerStallTimeoutBoundary(t *testing.T) {
	tests := []struct {
		name, status, flag, outcome, reason string
	}{
		{"error", "error", "none", "error", "robot in error for 30m: status error, flag none"},
		{"idle with a job", "idle", "resumable", "stalled", "robot made no progress for 30m: status idle, flag resumable"},
		{"paused by someone", "paused", "resumable", "stalled",
			"robot made no progress for 30m: status paused, flag resumable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSchedEnv(t, ModeLogOnly)
			e.resumedRunInKitchen("vacuum_and_mop")
			e.robot.SetStatus(tt.status, tt.flag)
			e.robot.SetBattery(90)
			e.tick() // the stall begins
			e.advance(30*time.Minute - time.Second)
			require.NotNil(t, e.sched().Run, "one second short of stall_timeout")
			e.advance(time.Second)
			require.Nil(t, e.sched().Run, "stalled for stall_timeout")
			last := e.sched().LastRun
			assert.Equal(t, tt.outcome, last.Outcome)
			assert.Equal(t, tt.reason, last.EndReason)
			assert.Empty(t, last.Done, "the kitchen, where it stalled, is unfinished")
			assert.Equal(t, "", last.Current)
			assert.False(t, e.cleanedAt(itemKey{"kitchen", TreatmentFull}).After(schedT0))
			assert.InDelta(t, 0.0, e.cost(tripEntity), 1e-9, "no trip sample")
		})
	}
}

// A shorter stall_timeout from the config is used.
func TestSchedulerStallTimeoutFromConfig(t *testing.T) {
	e := newSchedEnv(t, ModeLogOnly, func(cfg *SchedulerConfig, _ *housemap.Map) { cfg.StallTimeout = 5 * time.Minute })
	e.resumedRunInKitchen("vacuum")
	e.robot.SetStatus("error", "none")
	e.tick()
	e.advance(5 * time.Minute)
	require.Nil(t, e.sched().Run)
	assert.Equal(t, "robot in error for 5m: status error, flag none", e.sched().LastRun.EndReason)
}

// Progress resets the stall clock: two short errors with cleaning in between do not add up.
func TestSchedulerStallClockResetsOnProgress(t *testing.T) {
	e := newSchedEnv(t, ModeLogOnly)
	e.resumedRunInKitchen("vacuum_and_mop")
	e.robot.SetStatus("error", "none")
	e.tick()
	e.advance(20 * time.Minute)
	e.robot.SetStatus("cleaning", "segment")
	e.advance(30 * time.Second)
	e.robot.SetStatus("error", "none")
	e.advance(20 * time.Minute)
	assert.NotNil(t, e.sched().Run, "each stretch was 20 minutes")
}

// Mop washes, recharges and a pause the live occupancy-routing rules sent are not stalls, however long they last. A
// recharge to resume a job can take hours, so a docked robot with a job in progress is never a stall unless
// the stall began with an error.
func TestSchedulerMopWashAndRechargeDoNotStall(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.startRun("kitchen", "lounge")
	e.moveTo("lounge", 95)
	e.advance(30 * time.Second)
	require.Equal(t, "lounge", e.sched().Run.Current)

	t.Log("a long mop wash with the robot idle or paused on the washing dock")
	e.robot.SetDockStatus("cleaning")
	for _, status := range []string{"idle", "paused", "docked"} {
		e.robot.SetStatus(status, "resumable")
		e.moveTo("mud", 94)
		e.advance(30 * time.Second)
		e.advance(45 * time.Minute)
		require.NotNil(t, e.sched().Run, "%s on a washing dock is not a stall", status)
	}
	e.robot.SetDockStatus("idle")

	t.Log("a three-hour recharge before the job goes on")
	e.robot.SetStatus("docked", "resumable")
	for i := 0; i < 6; i++ {
		e.advance(30 * time.Minute)
	}
	require.NotNil(t, e.sched().Run, "recharging to resume is not a stall")
	assert.Equal(t, "on", e.state("input_boolean.vacuum_dirty_lounge"))

	t.Log("the robot goes on and finishes")
	e.robot.SetStatus("cleaning", "segment")
	e.moveTo("lounge", 100)
	e.advance(30 * time.Second)
	e.moveTo("kitchen", 98)
	e.advance(30 * time.Second)
	e.robot.SetStatus("docked", "none")
	e.moveTo("mud", 97)
	e.advance(30 * time.Second)
	e.advance(30 * time.Second)
	require.Nil(t, e.sched().Run)
	assert.Equal(t, "completed", e.sched().LastRun.Outcome)
	assert.Equal(t, []string{"lounge", "kitchen"}, e.sched().LastRun.Done)
}

// An error that leaves the robot on its dock with the job still resumable keeps counting as a stall.
func TestSchedulerErrorThenDockedResumableStalls(t *testing.T) {
	e := newSchedEnv(t, ModeLogOnly)
	e.resumedRunInKitchen("vacuum_and_mop")
	e.robot.SetStatus("error", "none")
	e.tick()
	e.advance(10 * time.Minute)
	e.robot.SetStatus("docked", "resumable")
	e.advance(19 * time.Minute)
	require.NotNil(t, e.sched().Run)
	e.advance(time.Minute)
	require.Nil(t, e.sched().Run)
	assert.Equal(t, "error", e.sched().LastRun.Outcome)
	assert.Equal(t, "robot in error for 30m: status docked, flag resumable", e.sched().LastRun.EndReason)
}

// The live occupancy-routing rules paused the robot because its return path is blocked. The scheduler still owns the run:
// it is not a stall, and the bounded return attempt is not repeated once the way clears.
func TestSchedulerOccupancyPauseDoesNotStall(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.startRun("kitchen", "lounge")
	e.moveTo("lounge", 97)
	e.advance(30 * time.Second)
	clearAreas(e.hub, "pantry")
	e.s.TickForTest(true)
	require.True(t, e.sched().Run.Paused)
	e.advance(2 * time.Hour)
	require.NotNil(t, e.sched().Run, "waiting for the way home is not a stall")
	assert.Equal(t, []string{cmdPause, cmdHome}, e.commandPaths()[len(e.commandPaths())-2:])

	e.robot.ClearCommands()
	clearAreas(e.hub)
	e.s.TickForTest(true)
	assert.Empty(t, e.commandPaths(), "the successful bounded return command is not repeated")
}

// A recharge in the middle of a job is the same run going on.
func TestSchedulerRechargeKeepsRun(t *testing.T) {
	e := newSchedEnv(t, ModeLogOnly)
	e.resumedRunInKitchen("vacuum")

	e.robot.SetStatus("docked", "resumable")
	e.moveTo("mud", 90)
	e.advance(30 * time.Second)
	e.advance(5 * time.Minute)
	e.robot.SetStatus("cleaning", "segment")
	e.moveTo("kitchen", 90)
	e.advance(30 * time.Second)
	require.NotNil(t, e.sched().Run)
	assert.Nil(t, e.sched().LastRun)
	assert.Equal(t, "kitchen", e.sched().Run.Current)
}

// Our own run in active mode ends in error. The scheduler may plan again, but the planner needs a docked
// robot, so nothing starts while the robot is in error. The run credited no room, so both of its rooms wait in
// a backoff. Once the robot is docked and clear and the backoff is over, a new run starts, and the room it
// stalled in is still dirty.
func TestSchedulerOwnRunStallsThenPlansAgainWhenDocked(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.startRun("kitchen", "lounge")
	require.Equal(t, 1, e.segmentCleans())
	e.moveTo("lounge", 95)
	e.advance(30 * time.Second)
	require.Equal(t, "lounge", e.sched().Run.Current)

	e.robot.SetStatus("error", "none")
	e.tick()
	e.advance(30 * time.Minute)
	require.Nil(t, e.sched().Run)
	assert.Equal(t, "scheduler", e.sched().LastRun.Origin)
	assert.Equal(t, "error", e.sched().LastRun.Outcome)
	assert.Equal(t, "on", e.state("input_boolean.vacuum_dirty_lounge"), "the lounge is unfinished")

	t.Log("the robot is still in error: the plan says why nothing starts")
	e.advance(time.Minute)
	require.NotNil(t, e.sched().Plan)
	assert.Equal(t, "robot is not docked", e.sched().Plan.Reason)
	assert.Len(t, e.sched().Backoff, 2, "the kitchen and the lounge wait: %+v", e.sched().Backoff)
	e.advance(20 * time.Minute)
	assert.Equal(t, 1, e.segmentCleans(), "no new run for a robot in error")

	t.Log("the owner clears the error; the robot is docked")
	e.robot.SetStatus("docked", "none")
	e.moveTo("mud", 95)
	e.s.TickForTest(true)
	require.NotNil(t, e.sched().Plan.PendingSince, "plan: %+v", e.sched().Plan)
	assert.Empty(t, e.sched().Backoff, "the 15 minute backoff is over")
	assert.Equal(t, []string{"kitchen"}, e.sched().Plan.Rooms, "the lounge is not next to the kitchen: it is the next run")
	e.advance(10 * time.Minute)
	require.NotNil(t, e.sched().Run)
	assert.Equal(t, 2, e.segmentCleans(), "a new run started")
}

// Battery used while the robot is stopped in error, idle or paused counts neither for the room nor the trip.
func TestSchedulerStallBatteryIsLeftOut(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.startRun("kitchen")
	step := func(status, flag string, battery int) {
		e.robot.SetStatus(status, flag)
		e.moveTo("kitchen", battery)
		e.advance(30 * time.Second)
	}
	step("cleaning", "segment", 100)
	step("cleaning", "segment", 96) // 4 for the kitchen
	step("error", "none", 93)       // stuck: left out
	step("error", "none", 90)
	step("paused", "resumable", 88) // freed, waits: left out
	step("cleaning", "segment", 88)
	step("cleaning", "segment", 84) // 4 for the kitchen
	e.robot.SetStatus("docked", "none")
	e.moveTo("mud", 84)
	e.advance(30 * time.Second)
	e.advance(30 * time.Second)
	require.Nil(t, e.sched().Run)
	assert.Equal(t, "completed", e.sched().LastRun.Outcome)
	assert.InDelta(t, 9.1, e.cost("input_number.vacuum_cost_kitchen"), 1e-9, "9.6 + 0.3 * (8 - 9.6) = 9.12 -> 9.1")
	assert.InDelta(t, 3.5, e.cost(tripEntity), 1e-9, "trip sample 0: 5 + 0.3 * (0 - 5)")
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Minute:                       "30m",
		4 * time.Hour:                          "4h",
		90 * time.Minute:                       "1h30m",
		30*time.Minute + 30*time.Second:        "30m30s",
		30*time.Minute + 1500*time.Millisecond: "30m1s",
		0:                                      "0s",
	} {
		assert.Equal(t, want, shortDuration(d), d.String())
	}
}
