package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// TestScenario_UserStory_TVHandOffPreservesManualLights replays the control ordering from the
// incident: a person dims the cans while Hue Sync owns the room, then playback ends before the
// normal manual-hold detector can act.
//
// INVARIANT: handing a room back from TV control never recalls a scene or sends a cans command
// until an origin-less, stable change has been resolved.
func TestScenario_UserStory_TVHandOffPreservesManualLights(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	now := time.Date(2026, 12, 14, 21, 0, 0, 0, time.FixedZone("CST", -6*60*60))
	mockClock := clock.NewMockClock(now)
	transition := 30
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points:        []lighting.LuxCurvePoint{{Anchor: "test.now", Lux: 44, Kelvin: 3000}},
			OutdoorSensor: "sensor.outdoor_lux",
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup:   "Example Living",
			HASSAreaID: "example_living",
			Conditions: []lighting.LightingCondition{
				{Action: "skip", Variable: "isTVPlaying", Value: true},
				{Action: "on", Variable: "isAnyoneHome", Value: true},
			},
			TransitionSeconds: &transition,
			LuxControl: &lighting.LuxControlConfig{
				Mode: lighting.LuxModeActive, Cans: "light.example_living_cans",
				AccentSceneGroup: "Example Living Accent", Calibrated: true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
			},
		}},
	}

	require.NoError(t, stateManager.SetString("dayPhase", "dusk"))
	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	require.NoError(t, stateManager.SetBool("isTVPlaying", false))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("light.example_living_cans", "off", nil)
	server.SetState("scene.example_living_accent_dusk", "unknown", nil)
	server.SetState("input_boolean.lux_hold_example_living", "off", nil)

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(string, time.Time) (time.Time, bool) { return now, true })
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Example Living"].BrightnessPct > 0
	}, stateWaitTimeout, 10*time.Millisecond)

	t.Log("GIVEN: Hue Sync owns the room and a person has dimmed the cans")
	require.NoError(t, stateManager.SetBool("isTVPlaying", true))
	waitForProcessing(t, stateManager)
	server.ClearServiceCalls()
	server.SetStateWithContext("light.example_living_cans", "on", map[string]interface{}{
		"brightness": 52.0, "color_temp_kelvin": 3000.0,
	}, &StateContext{ID: "bridge-report-without-attribution"})
	client.WaitForHandlers()

	t.Log("WHEN: playback ends before a manual hold has been established")
	require.NoError(t, stateManager.SetBool("isTVPlaying", false))
	waitForProcessing(t, stateManager)

	t.Log("THEN: the handoff sends no scene recall or brighter cans command")
	for _, call := range server.GetServiceCalls() {
		require.NotEqual(t, "scene", call.Domain)
		require.NotEqual(t, "light", call.Domain)
	}
	mockClock.Advance(5 * time.Second)
	require.Eventually(t, func() bool {
		return server.GetState("input_boolean.lux_hold_example_living").State == "on"
	}, stateWaitTimeout, 10*time.Millisecond)
}
