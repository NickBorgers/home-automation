package vacuum

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"homeautomation/internal/housemap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test house: the dock is in the mud room. The pantry is one door from the mud room; the kitchen, the bed
// room and the lounge are each one door from the pantry. The office is one door from the mud room.

func proximityControl(cfg *SchedulerConfig, _ *housemap.Map) { cfg.Control = ControlProximity }

func (e *schedEnv) skipReason(room string) string {
	for _, sk := range e.sched().Plan.Skipped {
		if sk.Room == room {
			return sk.Reason
		}
	}
	return ""
}

// presetRequests counts the requests that set a preset, refused ones included.
func (e *schedEnv) presetRequests() int {
	n := 0
	for _, r := range e.robot.Requests() {
		if strings.HasPrefix(r, "PUT ") && strings.HasSuffix(r, "/preset") {
			n++
		}
	}
	return n
}

func TestProximityStartUsesTheModelNotTheLegacyRules(t *testing.T) {
	e := newSchedEnv(t, ModeActive, proximityControl)
	e.start()
	e.home()
	// A person in the lounge hears the lounge and the pantry. The legacy rules keep the robot out of nothing
	// else either, but they would wait stable_for for the plan.
	clearAreas(e.hub, "lounge")
	e.markDirty("pantry", "office")
	e.tick()
	assert.Nil(t, e.sched().Run)
	assert.Equal(t, "within earshot of presence:lounge", e.skipReason("pantry"))
	assert.Equal(t, "eligible for 0s; a room starts after settle 2m", e.skipReason("office"))
	assert.Subset(t, e.sched().Plan.NoClean, []string{"lounge", "pantry", "office"},
		"the plan lists the rooms the model refuses, and the rooms that still settle")

	e.advance(119 * time.Second)
	assert.Nil(t, e.sched().Run)
	e.advance(time.Second)
	require.NotNil(t, e.sched().Run, "the office starts after settle, with no wait for the plan")
	assert.Equal(t, []string{"office"}, e.sched().Run.Targets)
}

func TestProximityStartLegacyControlKeepsTheStartGate(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	e.home()
	e.markDirty("office")
	e.tick()
	e.advance(2 * time.Minute)
	assert.Nil(t, e.sched().Run, "settle is not used with control: legacy")
	require.NotNil(t, e.sched().Plan.StartsAt)
	assert.Equal(t, schedT0.Add(10*time.Minute), *e.sched().Plan.StartsAt)
	e.advance(8 * time.Minute)
	assert.NotNil(t, e.sched().Run)
}

func TestProximityStartRefusedStartWaitsSettle(t *testing.T) {
	e := newSchedEnv(t, ModeActive, proximityControl)
	e.start()
	e.home()
	e.robot.Fail("/api/v2/robot/capabilities/OperationModeControlCapability/preset", http.StatusBadRequest)
	e.markDirty("kitchen")
	e.tick()
	e.advance(2 * time.Minute)
	assert.Nil(t, e.sched().Run)
	assert.Contains(t, e.sched().Robot.LastError, "OperationModeControlCapability")
	tried := e.presetRequests()
	require.Positive(t, tried, "the start was tried")
	require.NotNil(t, e.sched().Plan.StartsAt)
	assert.Equal(t, e.clk.Now().Add(2*time.Minute), *e.sched().Plan.StartsAt)

	e.advance(time.Minute)
	assert.Equal(t, tried, e.presetRequests(), "a refused start is not tried again on the next tick")
	e.advance(time.Minute)
	assert.Greater(t, e.presetRequests(), tried, "it is tried again after settle")
}

func TestProximityStartConfigProblemStartsNothing(t *testing.T) {
	e := newSchedEnv(t, ModeActive, proximityControl, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Household.Asleep.OffLimits = []string{"attic"}
	})
	e.start()
	e.home()
	e.markDirty("kitchen")
	e.tick()
	e.advance(15 * time.Minute)
	assert.Nil(t, e.sched().Run, "the legacy rules do not take over when the model cannot run")
	assert.Zero(t, e.segmentCleans())
	assert.Equal(t, `the proximity model is off: scheduler.household.asleep.off_limits: "attic" is not a room in `+
		`the house map`, e.sched().Plan.Reason)
}

func TestProximityStartOffLimitsRoomIsNotDrivenThrough(t *testing.T) {
	e := newSchedEnv(t, ModeActive, proximityControl, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Household.Awake.OffLimits = []string{"pantry"}
	})
	e.start()
	e.home()
	e.markDirty("kitchen", "office")
	e.tick()
	e.advance(2 * time.Minute)
	require.NotNil(t, e.sched().Run)
	assert.Equal(t, []string{"office"}, e.sched().Run.Targets)
	assert.Equal(t, "way from the dock enters pantry (the household is awake)", e.skipReason("kitchen"))
	assert.Equal(t, []string{"pantry"}, e.sched().Plan.NoEnter)
	assert.Equal(t, []string{"mud_pantry", "pantry_bed"}, e.sched().Run.FencedDoors,
		"walls go across the doors into it from the rooms the robot can reach")
}

func TestProximityStartHoldWhileStillHolds(t *testing.T) {
	e := newSchedEnv(t, ModeActive, proximityControl, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.HoldWhile = []HoldCondition{{Variable: "isTVPlaying", Value: true}}
	})
	e.start()
	e.home()
	require.NoError(t, e.sm.SetBool("isTVPlaying", true))
	e.markDirty("kitchen")
	e.tick()
	e.advance(5 * time.Minute)
	assert.Nil(t, e.sched().Run)
	assert.Equal(t, "held: isTVPlaying is true", e.sched().Plan.Reason)
}

func TestProximityWakeTimerBringsTheTickOnTime(t *testing.T) {
	e := newSchedEnv(t, ModeActive, proximityControl, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Settle = 50 * time.Millisecond
	})
	e.home()
	e.markDirty("kitchen")
	e.s.manualTicks = false // the real loop: its ticker is 30 seconds, so only the wake timer can be on time
	e.start()
	require.Eventually(t, func() bool {
		o := e.sched()
		return o != nil && o.Plan != nil
	}, 2*time.Second, 5*time.Millisecond, "the loop ran its first tick")
	require.Zero(t, e.segmentCleans(), "the room has not settled")
	e.clk.Advance(50 * time.Millisecond)
	require.Eventually(t, func() bool { return e.segmentCleans() == 1 }, 2*time.Second, 5*time.Millisecond,
		"the run starts when settle is over, long before the next poll")
}
