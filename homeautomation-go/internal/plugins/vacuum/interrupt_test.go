package vacuum

import (
	"testing"
	"time"

	"homeautomation/internal/housemap"
	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test house: the dock is in the mud room. mud - pantry - kitchen are joined by doors; the lounge is
// behind a door from the pantry; bed is behind doors from the pantry and the office.

const basicControlPath = "/api/v2/robot/capabilities/BasicControlCapability"

// newInterruptEnv is an active scheduler under control proximity, with someone home, and every area seen by
// a camera and empty.
func newInterruptEnv(t *testing.T, opts ...func(cfg *SchedulerConfig, m *housemap.Map)) *schedEnv {
	t.Helper()
	e := newSchedEnv(t, ModeActive, append([]func(*SchedulerConfig, *housemap.Map){proximityControl}, opts...)...)
	e.start()
	e.home()
	e.areas(nil)
	return e
}

// areas publishes every area as seen by a camera and empty, except the ones given.
func (e *schedEnv) areas(set map[string]occupancy.Status) {
	areas := map[string]occupancy.Status{}
	for _, a := range e.hub.Areas() {
		areas[a] = occupancy.Status{Seen: true}
	}
	for a, st := range set {
		areas[a] = st
	}
	e.hub.Publish(areas)
}

// seenNow is an area where a camera sees a person at this moment.
func (e *schedEnv) seenNow() occupancy.Status {
	return occupancy.Status{Occupied: true, Seen: true, LastSeen: e.clk.Now()}
}

// personStays puts a person in an area and lets a camera see them for 20 seconds, in 5 second polls. After
// it they are confirmed and fresh.
func (e *schedEnv) personStays(area string) {
	for i := 0; i < 5; i++ {
		e.areas(map[string]occupancy.Status{area: e.seenNow()})
		e.tick()
		if i < 4 {
			e.clk.Advance(5 * time.Second)
		}
	}
}

// startSettled makes rooms dirty and lets them settle, so that a run starts for them under control proximity.
func (e *schedEnv) startSettled(rooms ...string) {
	e.t.Helper()
	e.markDirty(rooms...)
	e.tick()
	e.advance(2 * time.Minute)
	require.NotNil(e.t, e.sched().Run, "run started: %+v", e.sched().Plan)
	require.Len(e.t, e.sched().Run.Targets, len(rooms))
}

// cleaning starts a run of rooms and puts the robot in the first one, cleaning.
func (e *schedEnv) cleaning(rooms ...string) {
	e.t.Helper()
	e.startSettled(rooms...)
	e.step(rooms[0], 97)
	require.Equal(e.t, rooms[0], e.sched().Run.Current)
	require.Equal(e.t, phaseCleaning, e.sched().Run.Phase)
	e.robot.ClearCommands()
}

func (e *schedEnv) backoffRooms() []string {
	out := []string{}
	for _, b := range e.sched().Backoff {
		out = append(out, b.Room)
	}
	return out
}

// dockAndEnd puts the robot on the dock and lets the run end.
func (e *schedEnv) dockAndEnd() {
	e.t.Helper()
	e.robot.SetStatus("docked", "none")
	e.moveTo("mud", 90)
	e.tick()
	e.tick()
	// The next run may start on the same tick: under control proximity a settled room is not waited for.
	require.NotNil(e.t, e.sched().LastRun)
	require.NotEmpty(e.t, e.sched().LastRun.Outcome)
}

func TestInterruptConfigDefaultsAndValidation(t *testing.T) {
	cfg := testSchedulerConfig(ModeActive)
	require.NoError(t, cfg.Err)
	assert.Equal(t, 3*time.Minute, cfg.Interrupt.PauseWait)
	assert.Equal(t, 20*time.Second, cfg.Interrupt.ClearAfter)
	assert.Equal(t, 2, cfg.Interrupt.Pauses())

	minusOne, zero := -1, 0
	tests := []struct {
		name string
		in   InterruptConfig
		want string
	}{
		{"bad pause_wait", InterruptConfig{PauseWaitRaw: "soon"}, "scheduler.interrupt.pause_wait"},
		{"negative clear_after", InterruptConfig{ClearAfterRaw: "-5s"}, "scheduler.interrupt.clear_after must be positive"},
		{"clear_after not shorter", InterruptConfig{PauseWaitRaw: "1m", ClearAfterRaw: "1m"},
			"clear_after 1m0s must be shorter than pause_wait 1m0s"},
		{"negative max_pauses", InterruptConfig{MaxPauses: &minusOne}, "max_pauses -1 must not be negative"},
		{"zero max_pauses", InterruptConfig{MaxPauses: &zero}, ""},
		{"own values", InterruptConfig{PauseWaitRaw: "5m", ClearAfterRaw: "30s"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testSchedulerConfig(ModeActive)
			cfg.Interrupt = tt.in
			cfg.applyDefaultsAndValidate()
			if tt.want == "" {
				assert.NoError(t, cfg.Err)
				return
			}
			require.Error(t, cfg.Err)
			assert.Contains(t, cfg.Err.Error(), tt.want)
		})
	}
}

// A robot that drives through a room on its way is not paused for a person there, however sure the
// scheduler is of them. It is paused once it cleans in their room.
func TestInterruptNoPauseInTransit(t *testing.T) {
	e := newInterruptEnv(t)
	e.startSettled("kitchen")
	e.step("pantry", 98)
	require.Equal(t, phaseTravelling, e.sched().Run.Phase)
	e.robot.ClearCommands()

	e.personStays("pantry")
	require.True(t, e.listener("presence:pantry").Fresh)
	assert.Empty(t, e.commandPaths(), "driving through the pantry: the person there does not stop the robot")
	assert.Equal(t, phaseTravelling, e.sched().Run.Phase)

	e.moveTo("kitchen", 97)
	e.areas(map[string]occupancy.Status{"pantry": e.seenNow()})
	e.tick()
	assert.Equal(t, phaseCleaning, e.sched().Run.Phase)
	assert.Empty(t, e.commandPaths(), "the kitchen is the only room of the run: nothing to drop")
	assert.Empty(t, e.sched().Run.RestDropped)
}

// While a person in the robot's space was seen only briefly, the robot is polled fast, so that it is paused
// soon after the person is confirmed.
func TestInterruptPollsFastWhileAPersonIsOnlySighted(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry")
	assert.Equal(t, 30*time.Second, e.interval())

	e.areas(map[string]occupancy.Status{"pantry": e.seenNow()})
	e.tick()
	require.Equal(t, "sighted", e.listener("presence:pantry").Confidence)
	assert.Equal(t, 5*time.Second, e.interval())
	assert.Empty(t, e.commandPaths())

	t.Log("never seen again: after single_sighting_ttl the person no longer counts, and polls are slow again")
	e.advance(61 * time.Second)
	assert.Equal(t, 30*time.Second, e.interval())
	assert.Empty(t, e.commandPaths())

	t.Log("seen again: the sightings now span more than confirm_span, and the robot is paused")
	e.areas(map[string]occupancy.Status{"pantry": e.seenNow()})
	e.tick()
	assert.Equal(t, []string{cmdPause}, e.commandPaths())
	assert.Equal(t, 5*time.Second, e.interval(), "a paused robot is polled fast, to resume soon")
}

// doorwayToken is an area no camera sees, with a token that a camera sighting of seenFor sent in at at.
func doorwayToken(at time.Time, seenFor time.Duration) occupancy.Status {
	return occupancy.Status{Occupied: true, LastSeen: at, SeenSince: at.Add(-seenFor)}
}

// A token in a space no camera sees pauses the robot only when it came after the robot began the room, and
// has stayed for confirm_span.
func TestInterruptPresumedToken(t *testing.T) {
	t.Run("was there before the room began", func(t *testing.T) {
		e := newInterruptEnv(t)
		e.startSettled("kitchen")
		e.step("pantry", 98)
		e.areas(map[string]occupancy.Status{"kitchen": {Occupied: true}})
		e.tick()
		e.robot.ClearCommands()
		e.step("kitchen", 97)
		e.step("kitchen", 96)
		require.Equal(t, "presumed", e.listener("presence:kitchen").Confidence)
		assert.Equal(t, phaseCleaning, e.sched().Run.Phase)
		assert.Empty(t, e.commandPaths(), "a token that was there before says nothing new")
	})
	t.Run("came after the room began", func(t *testing.T) {
		e := newInterruptEnv(t)
		e.areas(map[string]occupancy.Status{"kitchen": {}})
		e.cleaning("kitchen")
		e.areas(map[string]occupancy.Status{"kitchen": {Occupied: true}})
		e.tick()
		assert.Empty(t, e.commandPaths())
		assert.Equal(t, 5*time.Second, e.interval())
		e.advance(10 * time.Second)
		assert.Empty(t, e.commandPaths(), "not there for confirm_span yet")
		e.advance(5 * time.Second)
		assert.Equal(t, []string{cmdPause}, e.commandPaths())
		assert.Equal(t, "presence:kitchen", e.sched().Run.Pause.Listener)
	})
	// A camera in the next room can have the robot in view through the doorway. Room presence then says a
	// person went in. No camera can see that token again, so time must not make it count.
	t.Run("sent in by a short sighting at the doorway", func(t *testing.T) {
		e := newInterruptEnv(t)
		e.areas(map[string]occupancy.Status{"kitchen": {}})
		e.cleaning("kitchen")
		now := e.clk.Now()
		e.areas(map[string]occupancy.Status{"kitchen": doorwayToken(now, 3*time.Second)})
		e.tick()
		l := e.listener("presence:kitchen")
		require.Equal(t, "presumed", l.Confidence)
		assert.True(t, l.Held)
		assert.False(t, l.Counts)
		assert.Contains(t, l.Note, "robot_view_confirm")
		assert.Equal(t, 30*time.Second, e.interval(), "time does not change the token: no fast polls")
		for i := 0; i < 10; i++ {
			e.advance(30 * time.Second)
		}
		assert.Empty(t, e.commandPaths())
		assert.Equal(t, phaseCleaning, e.sched().Run.Phase)
		assert.True(t, e.listener("presence:kitchen").Held)
	})
	t.Run("sent in by a sighting that went on for robot_view_confirm", func(t *testing.T) {
		e := newInterruptEnv(t)
		e.areas(map[string]occupancy.Status{"kitchen": {}})
		e.cleaning("kitchen")
		now := e.clk.Now()
		e.areas(map[string]occupancy.Status{"kitchen": doorwayToken(now, 20*time.Second)})
		e.tick()
		assert.False(t, e.listener("presence:kitchen").Held)
		e.advance(15 * time.Second)
		assert.Equal(t, []string{cmdPause}, e.commandPaths())
	})
	t.Run("robot_view_confirm 0 turns the rule off", func(t *testing.T) {
		e := newInterruptEnv(t, func(cfg *SchedulerConfig, _ *housemap.Map) { cfg.Interrupt.RobotViewConfirm = 0 })
		e.areas(map[string]occupancy.Status{"kitchen": {}})
		e.cleaning("kitchen")
		now := e.clk.Now()
		e.areas(map[string]occupancy.Status{"kitchen": doorwayToken(now, 3*time.Second)})
		e.tick()
		assert.False(t, e.listener("presence:kitchen").Held)
		e.advance(15 * time.Second)
		assert.Equal(t, []string{cmdPause}, e.commandPaths())
	})
}

// An area room presence does not know never pauses a run.
func TestInterruptUnknownAreaNeverPauses(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry", "kitchen")
	e.areas(map[string]occupancy.Status{"pantry": {Unknown: true}, "lounge": {Unknown: true}})
	e.tick()
	e.advance(time.Minute)
	require.Equal(t, "unknown", e.listener("presence:pantry").Confidence)
	assert.Empty(t, e.commandPaths())
	assert.Empty(t, e.sched().Run.RestDropped)
	assert.Equal(t, phaseCleaning, e.sched().Run.Phase)
}

func tvInLounge(cfg *SchedulerConfig, _ *housemap.Map) {
	cfg.Listeners = []ListenerConfig{{Variable: "isTVPlaying", Value: true, Areas: []string{"lounge"}}}
}

// A variable listener who hears the room does not stop the robot: the room is finished, the rest is dropped.
func TestInterruptVariableListenerDropsTheRest(t *testing.T) {
	e := newInterruptEnv(t, tvInLounge)
	e.cleaning("pantry", "kitchen")

	require.NoError(t, e.sm.SetBool("isTVPlaying", true))
	e.tick()
	assert.Empty(t, e.commandPaths(), "the TV in the lounge, one door from the pantry, does not stop the robot")
	assert.Equal(t, "variable:isTVPlaying hears room pantry", e.sched().Run.RestDropped)

	t.Log("the robot is confirmed in the kitchen: the pantry is finished, and the robot goes home")
	e.step("kitchen", 95)
	e.step("kitchen", 94)
	assert.Empty(t, e.commandPaths())
	e.step("kitchen", 93)
	assert.Equal(t, []string{cmdHome}, e.commandPaths())
	e.dockAndEnd()
	assert.Equal(t, outcomeShortened, e.sched().LastRun.Outcome)
	assert.Equal(t, []string{"pantry"}, e.sched().LastRun.Done)
	assert.Empty(t, e.backoffRooms())
}

// While the household is away, a variable listener is ignored: a TV left on is nobody.
func TestInterruptVariableListenerIgnoredWhileAway(t *testing.T) {
	e := newInterruptEnv(t, tvInLounge)
	e.cleaning("pantry", "kitchen")
	require.NoError(t, e.sm.SetBool("isAnyoneHome", false))
	require.NoError(t, e.sm.SetBool("isTVPlaying", true))
	e.tick()
	assert.Empty(t, e.commandPaths())
	assert.Empty(t, e.sched().Run.RestDropped)
}

// The run was to end after the pantry. The robot is seen in the kitchen, the next room, and a person is
// there: it goes home at once. Nothing was finished for sure, and no room backs off.
func TestInterruptPersonInNextRoomAfterRestDropped(t *testing.T) {
	e := newInterruptEnv(t, tvInLounge)
	e.cleaning("pantry", "kitchen")
	require.NoError(t, e.sm.SetBool("isTVPlaying", true))
	e.tick()
	require.NotEmpty(t, e.sched().Run.RestDropped)

	e.personStays("kitchen")
	assert.Empty(t, e.commandPaths(), "the person in the kitchen is one door from the pantry")
	e.moveTo("kitchen", 95)
	e.areas(map[string]occupancy.Status{"kitchen": e.seenNow()})
	e.tick()
	assert.Equal(t, []string{cmdHome}, e.commandPaths(), "no pause: there is nothing to wait for")
	e.dockAndEnd()
	assert.Equal(t, outcomeShortened, e.sched().LastRun.Outcome)
	assert.Empty(t, e.sched().LastRun.Done)
	assert.Empty(t, e.backoffRooms())
}

// With max_pauses 0 the robot never waits for a person.
func TestInterruptMaxPausesZeroGoesHomeAtOnce(t *testing.T) {
	zero := 0
	e := newInterruptEnv(t, func(cfg *SchedulerConfig, _ *housemap.Map) { cfg.Interrupt.MaxPauses = &zero })
	e.cleaning("pantry")
	e.personStays("pantry")
	assert.Equal(t, []string{cmdHome}, e.commandPaths())
	assert.Equal(t, phaseReturning, e.sched().Run.Phase)
}

// A start that fails is tried again on every poll. When the wait is over the robot goes home, and a home
// command that fails is tried again too.
func TestInterruptFailedResumeAndFailedHomeAreRetried(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry")
	e.personStays("pantry")
	require.Equal(t, []string{cmdPause}, e.commandPaths())
	pausedAt := e.clk.Now()

	t.Log("the person leaves, and the robot does not take commands")
	e.areas(nil)
	e.robot.Fail(basicControlPath, 500)
	e.advance(20 * time.Second)
	require.NotNil(t, e.sched().Run.Pause, "start failed: still paused")
	e.advance(5 * time.Second)
	assert.Equal(t, phasePaused, e.sched().Run.Phase)

	t.Log("pause_wait is over: the run is given up, and home fails too")
	e.clk.Set(pausedAt.Add(3 * time.Minute))
	e.tick()
	run := e.sched().Run
	assert.True(t, run.Aborted)
	assert.Nil(t, run.Pause)
	assert.Zero(t, run.HomeCommandAttempts)

	t.Log("the robot takes commands again: home is sent on the next poll")
	e.robot.Fail(basicControlPath, 0)
	e.robot.ClearCommands()
	e.advance(5 * time.Second)
	assert.Equal(t, []string{cmdHome}, e.commandPaths())
	assert.Equal(t, 1, e.sched().Run.HomeCommandAttempts)
}

// A robot that acknowledges home twice and keeps cleaning is paused, so that it is at least quiet.
func TestInterruptHomeNotObservedTwicePausesTheRobot(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry")
	require.NoError(t, e.sm.SetBool("isMasterAsleep", true)) // the bed is one door from the pantry
	e.tick()
	require.Equal(t, []string{cmdHome}, e.commandPaths())

	e.robot.SetStatus("cleaning", "segment")
	e.advance(30 * time.Second)
	require.Equal(t, []string{cmdHome, cmdHome}, e.commandPaths())
	e.robot.SetStatus("cleaning", "segment")
	e.advance(30 * time.Second)
	assert.Equal(t, []string{cmdHome, cmdHome, cmdPause}, e.commandPaths())
	assert.Equal(t, "failed", e.sched().Run.HomeCommandOutcome)
	e.advance(30 * time.Second)
	assert.Equal(t, []string{cmdHome, cmdHome, cmdPause}, e.commandPaths(), "nothing is sent again and again")
}

// Someone sends the paused robot home by hand. The room it was cleaning is not finished: no credit.
func TestInterruptPausedRobotSentHomeByHand(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry")
	e.personStays("pantry")
	require.Equal(t, []string{cmdPause}, e.commandPaths())

	e.robot.SetStatus("returning", "none")
	e.advance(5 * time.Second)
	run := e.sched().Run
	assert.True(t, run.Aborted)
	assert.Nil(t, run.Pause)
	assert.Equal(t, phaseReturning, run.Phase)
	e.dockAndEnd()
	assert.Equal(t, outcomeAborted, e.sched().LastRun.Outcome)
	assert.Empty(t, e.sched().LastRun.Done)
	assert.Equal(t, []string{cmdPause}, e.commandPaths())
	assert.Equal(t, []string{"pantry"}, e.backoffRooms())
}

// A room that becomes off limits while the robot cleans it sends the robot home at once.
func TestInterruptRoomBecomesOffLimits(t *testing.T) {
	e := newInterruptEnv(t, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Household.Asleep.OffLimits = []string{"pantry"}
	})
	e.cleaning("pantry", "kitchen")
	require.NoError(t, e.sm.SetBool("isEveryoneAsleep", true))
	e.tick()
	assert.Equal(t, []string{cmdHome}, e.commandPaths())
	assert.Equal(t, "robot is in pantry, which is off limits (the household is asleep)", e.sched().Run.AbortReason)
	e.dockAndEnd()
	assert.Equal(t, []string{"pantry"}, e.backoffRooms())
}

// The robot is on its way home at the end of its job. A sleeper who falls asleep now does not turn the
// finished run into a failed one.
func TestInterruptSleeperAfterTheJobDoesNotAbort(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry")
	e.robot.SetStatus("returning", "none")
	e.step("pantry", 95)
	require.NoError(t, e.sm.SetBool("isMasterAsleep", true))
	e.tick()
	assert.Equal(t, phaseReturning, e.sched().Run.Phase)
	e.robot.SetStatus("docked", "none")
	e.moveTo("mud", 94)
	e.tick()
	assert.Equal(t, phaseDock, e.sched().Run.Phase)
	e.tick()
	require.Nil(t, e.sched().Run)
	assert.Equal(t, outcomeCompleted, e.sched().LastRun.Outcome)
	assert.Equal(t, []string{"pantry"}, e.sched().LastRun.Done)
	assert.Empty(t, e.commandPaths())
}

// A sleeper who would hear the room the robot is on its way to sends it home before it gets there.
func TestInterruptSleeperHearsTheRoomAhead(t *testing.T) {
	e := newInterruptEnv(t)
	e.startSettled("kitchen", "pantry")
	e.robot.ClearCommands()
	require.NoError(t, e.sm.SetBool("isMasterAsleep", true))
	e.tick()
	assert.Equal(t, []string{cmdHome}, e.commandPaths())
	assert.Equal(t, "sleeper:isMasterAsleep hears room pantry", e.sched().Run.AbortReason)
}

// When the proximity keys do not fit the house map, the model is off and the legacy route check decides.
func TestInterruptModelOffFallsBackToLegacyRouteCheck(t *testing.T) {
	e := newInterruptEnv(t, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Household.Asleep.OffLimits = []string{"attic"}
	})
	t.Log("no run starts while the model is off; this one is found as at startup, so nobody knows who started it")
	e.markDirty("pantry")
	e.tick()
	e.advance(10 * time.Minute)
	require.Nil(t, e.sched().Run)
	e.s.observedIdle = false // as after a restart: the robot was never seen idle
	e.robot.SetActiveSegments("2")
	e.robot.SetStatus("cleaning", "segment")
	e.step("pantry", 97)
	require.NotNil(t, e.sched().Run)
	require.Equal(t, originAdopted, e.sched().Run.Origin)
	assert.Empty(t, e.sched().Run.Phase)
	e.robot.ClearCommands()

	e.areas(map[string]occupancy.Status{"pantry": e.seenNow()})
	e.tick()
	assert.Equal(t, []string{cmdHome}, e.commandPaths(), "the legacy rules send the robot home at once")
	assert.Contains(t, e.sched().Run.AbortReason, "robot is in pantry, which it must not enter")
}

// With control legacy the in-run rules of the proximity model do nothing.
func TestInterruptLegacyControlKeepsTheLegacyRouteCheck(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.home()
	e.areas(nil)
	e.startRun("pantry", "kitchen")
	e.step("pantry", 97)
	e.robot.ClearCommands()

	e.areas(map[string]occupancy.Status{"lounge": e.seenNow()})
	e.tick()
	run := e.sched().Run
	assert.Empty(t, run.Phase)
	assert.Empty(t, run.RestDropped)
	assert.Empty(t, e.commandPaths(), "the lounge is not on the route: the legacy rules carry on")

	e.areas(map[string]occupancy.Status{"kitchen": e.seenNow()})
	e.tick()
	assert.Equal(t, []string{cmdHome}, e.commandPaths())
	assert.Contains(t, e.sched().Run.AbortReason, "occupied or unknown")
	e.dockAndEnd()
	assert.Equal(t, []string{"kitchen", "pantry"}, e.backoffRooms())
}

func TestRobotViewConfigDefaultsAndValidation(t *testing.T) {
	cfg := testSchedulerConfig(ModeActive)
	require.NoError(t, cfg.Err)
	assert.Equal(t, 20*time.Second, cfg.Interrupt.RobotViewConfirm)
	assert.Nil(t, cfg.Interrupt.RobotViewOnlyWhen)

	tests := []struct {
		name string
		in   InterruptConfig
		want string
		d    time.Duration
	}{
		{"zero turns the rule off", InterruptConfig{RobotViewConfirmRaw: "0"}, "", 0},
		{"own value", InterruptConfig{RobotViewConfirmRaw: "45s"}, "", 45 * time.Second},
		{"bad value", InterruptConfig{RobotViewConfirmRaw: "soon"}, "parse scheduler.interrupt.robot_view_confirm", 0},
		{"negative", InterruptConfig{RobotViewConfirmRaw: "-1s"},
			"scheduler.interrupt.robot_view_confirm must not be negative", 0},
		{"condition", InterruptConfig{RobotViewOnlyWhen: &HoldCondition{Variable: "isTVPlaying", Value: true}}, "",
			20 * time.Second},
		{"condition without a variable", InterruptConfig{RobotViewOnlyWhen: &HoldCondition{Value: true}},
			"scheduler.interrupt.robot_view_only_when: variable is required", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testSchedulerConfig(ModeActive)
			cfg.Interrupt = tt.in
			cfg.applyDefaultsAndValidate()
			if tt.want == "" {
				require.NoError(t, cfg.Err)
				assert.Equal(t, tt.d, cfg.Interrupt.RobotViewConfirm)
				return
			}
			require.Error(t, cfg.Err)
			assert.Contains(t, cfg.Err.Error(), tt.want)
		})
	}
}

// seenSince is an area where a camera sees a person at this moment, in an unbroken sighting that began at
// since.
func (e *schedEnv) seenSince(since time.Time) occupancy.Status {
	return occupancy.Status{Occupied: true, Seen: true, LastSeen: e.clk.Now(), SeenSince: since}
}

// Short sightings in the room the robot cleans do not add up, however many there are. Each one is held back,
// and the robot is polled fast while it is.
func TestRobotViewShortSightingsAreHeldBack(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry", "kitchen")

	for i := 0; i < 12; i++ {
		e.areas(map[string]occupancy.Status{"pantry": e.seenSince(e.clk.Now().Add(-2 * time.Second))})
		e.tick()
		l := e.listener("presence:pantry")
		require.NotNil(t, l)
		require.True(t, l.Held, "sighting %d", i)
		require.False(t, l.Counts)
		require.False(t, l.Fresh)
		assert.Equal(t, 5*time.Second, e.interval(), "a held sighting is watched")
		e.clk.Advance(10 * time.Second)
	}
	assert.Empty(t, e.commandPaths())
	assert.Empty(t, e.sched().Run.RestDropped)
	assert.Zero(t, e.sched().Run.PauseCount)
}

// A sighting that goes on without a break pauses the robot once it is as long as robot_view_confirm.
func TestRobotViewUnbrokenSightingCounts(t *testing.T) {
	e := newInterruptEnv(t)
	e.cleaning("pantry")
	since := e.clk.Now()

	for i := 0; i < 4; i++ { // seen at 0, 5, 10 and 15 seconds
		e.areas(map[string]occupancy.Status{"pantry": e.seenSince(since)})
		e.tick()
		require.True(t, e.listener("presence:pantry").Held)
		e.clk.Advance(5 * time.Second)
	}
	assert.Empty(t, e.commandPaths(), "15 seconds: confirm_span is over, robot_view_confirm is not")

	e.areas(map[string]occupancy.Status{"pantry": e.seenSince(since)})
	e.tick()
	assert.Equal(t, []string{cmdPause}, e.commandPaths())
	assert.False(t, e.listener("presence:pantry").Held)
}

// A camera that saw a person in another space a moment ago lets a short sighting in the robot's space count.
// A sighting there from before the robot came into its space does not.
func TestRobotViewSightingElsewhere(t *testing.T) {
	e := newInterruptEnv(t)
	e.areas(map[string]occupancy.Status{"lounge": {Seen: true, LastSeen: e.clk.Now()}})
	e.cleaning("pantry")

	short := func() occupancy.Status { return e.seenSince(e.clk.Now().Add(-2 * time.Second)) }
	e.areas(map[string]occupancy.Status{"pantry": short(), "lounge": {Seen: true, LastSeen: e.clk.Now().Add(-time.Hour)}})
	e.tick()
	require.True(t, e.listener("presence:pantry").Held, "the lounge sighting is old")

	e.clk.Advance(5 * time.Second)
	e.areas(map[string]occupancy.Status{"pantry": short(), "lounge": {Seen: true, LastSeen: e.clk.Now()}})
	e.tick()
	l := e.listener("presence:pantry")
	assert.False(t, l.Held, "a camera saw a person in the lounge a moment ago")
	assert.True(t, l.Counts)
}

// The rule is for a run under control proximity. With no run, and with control legacy, nothing is held back.
func TestRobotViewNeedsARunAndProximityControl(t *testing.T) {
	e := newInterruptEnv(t)
	e.areas(map[string]occupancy.Status{"mud": e.seenSince(e.clk.Now())})
	e.tick()
	l := e.listener("presence:mud")
	require.NotNil(t, l)
	assert.False(t, l.Held, "no run")
	assert.True(t, l.Counts)

	legacy := newSchedEnv(t, ModeActive)
	legacy.start()
	legacy.home()
	legacy.areas(nil)
	legacy.startRun("kitchen")
	legacy.step("pantry", 97)
	legacy.areas(map[string]occupancy.Status{"pantry": legacy.seenSince(legacy.clk.Now())})
	legacy.tick()
	l = legacy.listener("presence:pantry")
	require.NotNil(t, l)
	assert.False(t, l.Held, "control legacy")
}

// A condition variable that cannot be read turns the rule off: the sighting counts, and a warning says so.
func TestRobotViewOnlyWhenVariableUnreadable(t *testing.T) {
	e := newInterruptEnv(t, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Interrupt.RobotViewOnlyWhen = &HoldCondition{Variable: "isNoSuchVariable", Value: true}
	})
	e.cleaning("pantry")
	e.areas(map[string]occupancy.Status{"pantry": e.seenSince(e.clk.Now())})
	e.tick()
	assert.False(t, e.listener("presence:pantry").Held)
	assert.True(t, e.hasWarning("robot_view_only_when"))
}
