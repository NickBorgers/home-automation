package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// Story: "When I walk into the kitchen on a sunny afternoon, the cans brighten as much as they do
// after dark." Daylight lowers the curve's own level, but it must not cancel the presence boost.
func TestScenario_PresenceBoostIgnoresDaylight(t *testing.T) {
	t.Log("GIVEN: a kitchen whose cans boost 300% while occupied in the day phase")
	t.Log("WHEN: someone walks in, once after dark and once in bright daylight")
	dark := boostedKitchen(t, "0")
	sunny := boostedKitchen(t, "5000")

	t.Log("THEN: the cans get the same boosted level in both")
	// The curve gives 10 lux, which is 10% on this linear calibration. 300% of that is 30%.
	require.InDelta(t, 30, dark.GoalBrightnessPct, 0.01)
	require.InDelta(t, dark.GoalBrightnessPct, sunny.GoalBrightnessPct, 0.01,
		"daylight must not reduce the presence boost")

	t.Log("AND: shadow state still records the daylight estimate")
	require.InDelta(t, 10, sunny.DaylightEstimate, 0.01) // 5000 lux outdoors * 0.002
}

// boostedKitchen starts a lighting manager with the given outdoor lux, turns kitchen presence on in
// the day phase, and returns the kitchen's lux shadow state once the boost applies.
func boostedKitchen(t *testing.T, outdoorLux string) shadowstate.LuxControlState {
	t.Helper()
	server, client, stateManager, cleanup := setupTest(t)
	t.Cleanup(cleanup)

	t0 := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: 10, Kelvin: 3000},
				{Anchor: "test.end", Lux: 10, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   3600,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Kitchen",
			Conditions: []lighting.LightingCondition{
				{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
				{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:           lighting.LuxModeActive,
				Cans:           "light.kitchen_cans",
				DaylightFactor: 0.002,
				Calibrated:     true,
				Calibration: []lighting.CalibrationPoint{
					{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100},
				},
				PresenceOverride: &lighting.LuxPresenceOverride{
					Variable:                "isKitchenOccupied",
					Phases:                  []string{"day"},
					BrightnessMultiplierPct: 300,
				},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHomeAndAwake", true))
	require.NoError(t, stateManager.SetBool("isKitchenOccupied", false))
	require.NoError(t, stateManager.SetString("dayPhase", "day"))
	server.SetState("sensor.outdoor_lux", outdoorLux, nil)
	server.SetState("light.kitchen_cans", "on", map[string]interface{}{
		"brightness": 25.5, "color_temp_kelvin": 3000.0,
	})

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		anchors := map[string]time.Time{"test.start": t0.Add(-time.Hour), "test.end": t0.Add(time.Hour)}
		at, ok := anchors[anchor]
		return at, ok
	})
	require.NoError(t, manager.Start())
	t.Cleanup(manager.Stop)

	require.NoError(t, stateManager.SetBool("isKitchenOccupied", true))
	require.Eventually(t, func() bool {
		st := manager.GetShadowState().Outputs.LuxControl["Kitchen"]
		return st.TargetSource == "presence_override" && st.GoalBrightnessPct > 0
	}, time.Second, 10*time.Millisecond)
	return manager.GetShadowState().Outputs.LuxControl["Kitchen"]
}
