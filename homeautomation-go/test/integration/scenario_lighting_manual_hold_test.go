package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenario_Lighting_AutomationReportDoesNotCreateManualHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(now)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points:        []lighting.LuxCurvePoint{{Anchor: "noon", Lux: 100, Kelvin: 3386}},
			OutdoorSensor: "sensor.outdoor_lux",
			DarkBelowLux:  10,
			LightAboveLux: 20,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Example Mudroom",
			Conditions: []lighting.LightingCondition{
				{Action: "on", Variable: "isAnyoneHome", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:           lighting.LuxModeActive,
				Cans:           "light.example_mudroom",
				DaylightFactor: 0.25,
				Calibrated:     true,
				Calibration: []lighting.CalibrationPoint{
					{BrightnessPct: 1, Lux: 1},
					{BrightnessPct: 100, Lux: 100},
				},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	server.SetState("sensor.outdoor_lux", "100", nil)
	server.SetState("light.example_mudroom", "off", nil)
	server.SetState("input_boolean.lux_hold_example_mudroom", "off", nil)

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(_ string, _ time.Time) (time.Time, bool) { return now, true })
	require.NoError(t, manager.Start())
	defer manager.Stop()

	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Example Mudroom"].BrightnessPct > 0
	}, stateWaitTimeout, 10*time.Millisecond, "GIVEN: lux control has commanded the room on")

	t.Log("WHEN: a known automation reports the room off after the automated turn-on")
	server.SetStateWithContext("light.example_mudroom", "on",
		map[string]interface{}{"brightness": 191.0, "color_temp_kelvin": 3386.0},
		&StateContext{ID: "automation-on", ParentID: "automation-trigger"})
	mockClock.Advance(2 * time.Minute)
	server.SetStateWithContext("light.example_mudroom", "off", nil,
		&StateContext{ID: "automation-off", ParentID: "automation-trigger"})

	assert.Never(t, func() bool {
		return server.GetState("input_boolean.lux_hold_example_mudroom").State == "on"
	}, 2*time.Second, 10*time.Millisecond,
		"THEN: an automation-originated report must not create a manual hold")

	t.Log("WHEN: the room is on again and a Home Assistant user turns it off")
	server.SetStateWithContext("light.example_mudroom", "on",
		map[string]interface{}{"brightness": 191.0, "color_temp_kelvin": 3386.0},
		&StateContext{ID: "automation-restored", ParentID: "automation-trigger"})
	mockClock.Advance(2 * time.Second)
	server.SetStateWithContext("light.example_mudroom", "off", nil,
		&StateContext{ID: "user-off", UserID: "example-user"})

	assert.Eventually(t, func() bool {
		return server.GetState("input_boolean.lux_hold_example_mudroom").State == "on"
	}, stateWaitTimeout, 10*time.Millisecond,
		"THEN: a genuine user turn-off must create a hold")
}

func TestScenario_Lighting_GroupMemberRetainingPreOffBrightnessDoesNotCreateManualHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(now)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points:        []lighting.LuxCurvePoint{{Anchor: "noon", Lux: 84, Kelvin: 3355}},
			OutdoorSensor: "sensor.outdoor_lux",
			DarkBelowLux:  10,
			LightAboveLux: 20,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Example Mudroom",
			Conditions: []lighting.LightingCondition{
				{Action: "on", Variable: "isAnyoneHome", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:           lighting.LuxModeActive,
				Cans:           "light.example_mudroom",
				DaylightFactor: 1,
				Calibrated:     true,
				Calibration: []lighting.CalibrationPoint{
					{BrightnessPct: 1, Lux: 1},
					{BrightnessPct: 100, Lux: 100},
				},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("light.example_mudroom", "off", map[string]interface{}{
		"entity_id": []interface{}{"light.example_can_1", "light.example_can_2"},
	})
	server.SetState("light.example_can_1", "off", nil)
	server.SetState("light.example_can_2", "off", nil)
	server.SetState("input_boolean.lux_hold_example_mudroom", "off", nil)

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(_ string, _ time.Time) (time.Time, bool) { return now, true })
	require.NoError(t, manager.Start())
	defer manager.Stop()

	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Example Mudroom"].BrightnessPct == 84
	}, stateWaitTimeout, 10*time.Millisecond, "GIVEN: lux control has commanded the group to its previous brightness")
	server.SetState("light.example_can_1", "on", map[string]interface{}{"brightness": 84.0 / 100 * 255})
	server.SetState("light.example_can_2", "on", map[string]interface{}{"brightness": 84.0 / 100 * 255})
	server.SetState("light.example_mudroom", "on", map[string]interface{}{
		"brightness": 84.0 / 100 * 255,
		"entity_id":  []interface{}{"light.example_can_1", "light.example_can_2"},
	})

	t.Log("AND: lux control turned the group off before commanding a lower target")
	require.NoError(t, stateManager.SetBool("isAnyoneHome", false))
	waitForProcessing(t, stateManager)
	server.SetState("light.example_can_1", "off", nil)
	server.SetState("light.example_can_2", "off", nil)
	server.SetState("light.example_mudroom", "off", map[string]interface{}{
		"entity_id": []interface{}{"light.example_can_1", "light.example_can_2"},
	})
	server.SetState("sensor.outdoor_lux", "11", nil)
	mockClock.Advance(2 * time.Minute)
	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Example Mudroom"].BrightnessPct > 0
	}, stateWaitTimeout, 10*time.Millisecond, "GIVEN: lux control has commanded the group back on")
	target := manager.GetShadowState().Outputs.LuxControl["Example Mudroom"].BrightnessPct

	t.Log("WHEN: one member retains the pre-off brightness and the group publishes an unknown-origin average")
	server.SetStateWithContext("light.example_can_1", "on", map[string]interface{}{
		"brightness":        target / 100 * 255,
		"color_temp_kelvin": 3355.0,
	}, &StateContext{ID: "member-1"})
	server.SetStateWithContext("light.example_can_2", "on", map[string]interface{}{
		"brightness":        84.0 / 100 * 255,
		"color_temp_kelvin": 3355.0,
	}, &StateContext{ID: "member-2"})
	server.SetStateWithContext("light.example_mudroom", "on", map[string]interface{}{
		"brightness":        (target + 84) / 2 / 100 * 255,
		"color_temp_kelvin": 3355.0,
		"entity_id":         []interface{}{"light.example_can_1", "light.example_can_2"},
	}, &StateContext{ID: "group-without-parent"})
	time.Sleep(100 * time.Millisecond) // let the WebSocket event schedule its confirmation read
	mockClock.Advance(5 * time.Second)

	assert.Never(t, func() bool {
		return server.GetState("input_boolean.lux_hold_example_mudroom").State == "on"
	}, 2*time.Second, 10*time.Millisecond,
		"THEN: grouped member reporting from the commanded off/on sequence must not create a hold")
}
