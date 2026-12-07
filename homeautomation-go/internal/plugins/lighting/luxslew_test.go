package lighting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for imperceptible lux changes: lights already on fade after a restart or reset,
// and no command moves a lit room more than one slew step. See docs/flows/LUX_LIGHTING.md.

// darkOutsideFixture is the lux fixture at noon with no daylight: the goal is 100% at 5000 K.
func darkOutsideFixture(t *testing.T) *luxFixture {
	t.Helper()
	f := newLuxFixture(t, LuxModeActive, false)
	f.setOutdoor("0")
	return f
}

func TestLux_RestartWithCansOnFadesFromTheirCurrentState(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		state      string
		brightness float64
		kelvin     float64
		wantPct    int
		wantKelvin int
		wantSecs   float64
	}{
		{"cans on at 50% and 3000 K fade", "on", 128, 3000, 75, 3400, float64(luxTransitionUp / time.Second)},
		{"cans on at 98% and 4900 K close the small gap (a rise under the minimum step keeps 60 s)", "on", 250, 4900, 100, 5000, 60},
		{"cans off turn on directly", "off", 0, 3000, 100, 5000, float64(maxReturnHomeTransition)},
		{"cans on without brightness count as dark", "on", 0, 3000, 100, 5000, float64(maxReturnHomeTransition)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN: the service just restarted (no remembered command) and the cans show tt
			f := darkOutsideFixture(t)
			attrs := map[string]interface{}{"color_temp_kelvin": tt.kelvin}
			if tt.brightness > 0 {
				attrs["brightness"] = tt.brightness
			}
			f.env.MockHA.SetState(luxTestCans, tt.state, attrs)

			// WHEN: the first tick runs
			f.manager.luxTick()

			// THEN: the first command starts from the lights' own state
			calls := f.lightCalls()
			require.Len(t, calls, 1)
			assert.Equal(t, tt.wantPct, calls[0].Data["brightness_pct"])
			assert.Equal(t, tt.wantKelvin, calls[0].Data["color_temp_kelvin"])
			assert.Equal(t, tt.wantSecs, calls[0].Data["transition"])
		})
	}
}

func TestLux_LargeGapClosesOverSeveralTicksAndEndsAtTheGoal(t *testing.T) {
	t.Parallel()
	// GIVEN: cans on at 50% and 3000 K, goal 100% at 5000 K
	f := darkOutsideFixture(t)
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 128.0, "color_temp_kelvin": 3000.0})

	// WHEN: the loop ticks once a minute
	prevPct, prevKelvin := 50, 3000
	var steps int
	for i := 0; i < 20; i++ {
		f.env.MockHA.ClearServiceCalls()
		f.manager.luxTick()
		f.clock.Advance(time.Minute)
		calls := f.lightCalls()
		if len(calls) == 0 {
			break
		}
		steps++
		// THEN: no command moves more than one step, and brightening ones fade up quickly
		pct, kelvin := calls[0].Data["brightness_pct"].(int), calls[0].Data["color_temp_kelvin"].(int)
		assert.LessOrEqual(t, pct-prevPct, int(maxBrightnessStep))
		assert.LessOrEqual(t, kelvin-prevKelvin, maxKelvinStep)
		wantSecs := 60.0 // a command that only moves color keeps the long transition
		if pct > prevPct {
			wantSecs = float64(luxTransitionUp / time.Second)
		}
		assert.Equal(t, wantSecs, calls[0].Data["transition"])
		prevPct, prevKelvin = pct, kelvin
	}

	// AND: the room ends within the minimum step of the goal (the curve drifts a little meanwhile)
	assert.GreaterOrEqual(t, steps, 3, "the gap closed over several ticks")
	st := f.manager.GetShadowState().Outputs.LuxControl["Living Room"]
	assert.InDelta(t, st.GoalBrightnessPct, float64(prevPct), minBrightnessDelta)
	assert.InDelta(t, st.TargetKelvin, prevKelvin, minKelvinDelta)
	assert.Contains(t, st.Decision, "no change")
}

func TestLux_ShadowShowsCommandedAndGoalBrightness(t *testing.T) {
	t.Parallel()
	// GIVEN: cans at 50%, goal 100%
	f := darkOutsideFixture(t)
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 128.0, "color_temp_kelvin": 5000.0})

	// WHEN: the first tick runs
	f.manager.luxTick()

	// THEN: BrightnessPct is the clamped command and GoalBrightnessPct the unclamped goal
	st := f.manager.GetShadowState().Outputs.LuxControl["Living Room"]
	assert.InDelta(t, 75, st.BrightnessPct, 0.6)
	assert.Equal(t, 100.0, st.GoalBrightnessPct)
}

func TestLux_RestartWithCansOnDoesNotTripManualHold(t *testing.T) {
	t.Parallel()
	// GIVEN: a restart with the cans on at 50% and 3000 K, and a first (slewed) command
	f := darkOutsideFixture(t)
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 128.0, "color_temp_kelvin": 3000.0})
	f.manager.luxTick()
	f.env.MockHA.ClearServiceCalls()

	// WHEN: the lights report their own state during and after the fade, and the next tick runs
	f.clock.Advance(5 * time.Second)
	f.manager.handleCansChange(f.room, canReport("on", 140, 3100)) // mid-fade
	f.clock.Advance(time.Minute)
	f.manager.handleCansChange(f.room, canReport("on", 191, 3400)) // 75%, as commanded
	f.manager.luxTick()

	// THEN: the room is not held and the plugin keeps fading
	assert.False(t, f.manager.luxHeld(f.room))
	assert.NotContains(t, f.decision(), "held")
	assert.NotEmpty(t, f.lightCalls())
}

func TestLux_RestartWithCansOnStillCatchesALaterManualChange(t *testing.T) {
	t.Parallel()
	// GIVEN: a restart where the cans already sit at the goal (no command is sent)
	f := darkOutsideFixture(t)
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 255.0, "color_temp_kelvin": 5000.0})
	f.manager.luxTick()
	require.Empty(t, f.lightCalls())
	f.clock.Advance(time.Minute)

	// WHEN: a person turns the cans down
	f.changeByHand(canReport("on", 100, 5000))

	// THEN: the adopted state is the baseline, so the change holds the room
	assert.True(t, f.manager.luxHeld(f.room))
}

func TestLux_ResetFadesLitCansInsteadOfPopping(t *testing.T) {
	t.Parallel()
	// GIVEN: a room that has been running, whose cans now show 50% at 3000 K
	f := darkOutsideFixture(t)
	f.manager.luxTick()
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 128.0, "color_temp_kelvin": 3000.0})
	f.manager.clearLuxHold(f.room, "reset")
	f.env.MockHA.ClearServiceCalls()
	f.clock.Advance(time.Minute)

	// WHEN: the next tick runs after the hold and last command were cleared
	f.manager.luxTick()

	// THEN: the cans fade from where they are
	calls := f.lightCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, 75, calls[0].Data["brightness_pct"])
	assert.Equal(t, float64(luxTransitionUp/time.Second), calls[0].Data["transition"])
}

func TestLux_FollowersGetTheClampedValueAndFadeWhenAlreadyOn(t *testing.T) {
	t.Parallel()
	// GIVEN: a strip following the cans; after a restart both are on (cans 50%, strip 60%)
	f := darkOutsideFixture(t)
	const strip = "light.living_strip"
	f.room.LuxControl.FollowerLights = []LuxFollower{{Entity: strip, FloorPct: 20, Gain: 0.8}}
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 128.0, "color_temp_kelvin": 5000.0})
	f.env.MockHA.SetState(strip, "on", map[string]interface{}{"brightness": 153.0})

	// WHEN: the first tick runs
	f.manager.luxTick()

	// THEN: the strip is derived from the clamped 75%, not the 100% goal, with the fast fade-up transition
	calls := callsTo(f.env.MockHA, "turn_on", strip)
	require.Len(t, calls, 1)
	assert.Equal(t, 80, calls[0].Data["brightness_pct"], "20 + 0.8 * 75")
	assert.Equal(t, float64(luxTransitionUp/time.Second), calls[0].Data["transition"])
	assert.Equal(t, 80.0, f.manager.GetShadowState().Outputs.LuxControl["Living Room"].Followers[strip].Pct)
}

func TestLux_DarkStripStillLightsWithTheShortTransition(t *testing.T) {
	t.Parallel()
	// GIVEN: cans on and a dark strip
	f := darkOutsideFixture(t)
	const strip = "light.living_strip"
	f.room.LuxControl.FollowerLights = []LuxFollower{{Entity: strip, FloorPct: 20, Gain: 0.8}}
	f.env.MockHA.SetState(luxTestCans, "on", map[string]interface{}{"brightness": 128.0, "color_temp_kelvin": 5000.0})
	f.env.MockHA.SetState(strip, "off", nil)

	// WHEN: the first tick runs
	f.manager.luxTick()

	// THEN: the strip turns on with the short transition
	calls := callsTo(f.env.MockHA, "turn_on", strip)
	require.Len(t, calls, 1)
	assert.Equal(t, float64(maxReturnHomeTransition), calls[0].Data["transition"])
}

func TestLux_StepConstantsStayAboveTheMinimumStep(t *testing.T) {
	t.Parallel()
	assert.GreaterOrEqual(t, maxBrightnessStep, minBrightnessDelta)
	assert.GreaterOrEqual(t, maxKelvinStep, minKelvinDelta)
}

// Story: "When I walk into a dim room that brightens for presence, it reaches the brighter level in one
// fade, not over several minutes." The slew limit keeps curve changes invisible. A person walking in
// expects the room to respond, so a presence boost going up is not limited. Going down still is.
func TestLux_PresenceBoostRisesInOneFade(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: a dim, lit room that boosts 4x while occupied, and nobody in it")
	f := darkOutsideFixture(t)
	f.room.LuxControl.LuxScale = 0.1
	f.room.LuxControl.PresenceOverride = &LuxPresenceOverride{
		Variable: "isKitchenOccupied", Phases: []string{"day"}, BrightnessMultiplierPct: 400,
	}
	require.NoError(t, f.env.StateMgr.SetString("dayPhase", "day"))
	require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", false))
	f.manager.luxTick()
	emptyPct := f.manager.GetShadowState().Outputs.LuxControl["Living Room"].BrightnessPct
	f.clock.Advance(2 * time.Minute)
	f.env.MockHA.ClearServiceCalls()

	t.Log("WHEN: someone walks in")
	require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", true))
	f.manager.handleLuxPresenceChange(f.room, "isKitchenOccupied", false, true)

	t.Log("THEN: one command goes straight to the boosted goal with the quick fade up")
	st := f.manager.GetShadowState().Outputs.LuxControl["Living Room"]
	require.Equal(t, "presence_override", st.TargetSource)
	require.Greater(t, st.GoalBrightnessPct-emptyPct, maxBrightnessStep, "the boost is bigger than one slew step")
	calls := f.lightCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, int(st.GoalBrightnessPct), calls[0].Data["brightness_pct"])
	assert.Equal(t, float64(luxTransitionUp/time.Second), calls[0].Data["transition"])
	boostedPct := st.GoalBrightnessPct

	t.Log("AND: when the room empties, the cans still dim by at most one slew step per command")
	f.clock.Advance(2 * time.Minute)
	f.env.MockHA.ClearServiceCalls()
	require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", false))
	f.manager.handleLuxPresenceChange(f.room, "isKitchenOccupied", true, false)
	calls = f.lightCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, int(boostedPct-maxBrightnessStep), calls[0].Data["brightness_pct"])
	t.Logf("empty %.0f%%, boosted %.0f%%", emptyPct, boostedPct)
}

// Story: "When I walk into the room on a sunny afternoon, the boost brightens the cans as much as it
// does after dark." Daylight still lowers the curve's own level, but it does not cancel the boost.
func TestLux_PresenceBoostIgnoresDaylight(t *testing.T) {
	t.Parallel()
	boostedGoal := func(outdoorLux string) (goalPct, daylight float64) {
		f := newLuxFixture(t, LuxModeActive, false)
		f.setOutdoor(outdoorLux)
		f.room.LuxControl.LuxScale = 0.1
		f.room.LuxControl.PresenceOverride = &LuxPresenceOverride{
			Variable: "isKitchenOccupied", Phases: []string{"day"}, BrightnessMultiplierPct: 400,
		}
		require.NoError(t, f.env.StateMgr.SetString("dayPhase", "day"))
		require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", true))
		f.manager.luxTick()
		st := f.manager.GetShadowState().Outputs.LuxControl["Living Room"]
		require.Equal(t, "presence_override", st.TargetSource)
		return st.GoalBrightnessPct, st.DaylightEstimate
	}

	t.Log("GIVEN: a room that boosts 4x while occupied, with someone in it")
	t.Log("WHEN: the boost runs once after dark and once in bright daylight")
	darkPct, _ := boostedGoal("0")
	sunnyPct, daylight := boostedGoal("5000")

	t.Log("THEN: the cans reach the same boosted level in both")
	assert.Equal(t, darkPct, sunnyPct)
	assert.Greater(t, sunnyPct, 50.0, "the boost is visible")
	t.Log("AND: the daylight estimate is still recorded in shadow state")
	assert.InDelta(t, 100, daylight, 0.001)
}
