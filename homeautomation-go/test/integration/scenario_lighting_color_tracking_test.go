package integration

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenario_LivingCansColorTracksToBackHall(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	config, err := lighting.LoadConfig(filepath.Join("..", "..", "..", "configs", "hue_config.yaml"))
	require.NoError(t, err)
	require.NotNil(t, config.ColorTracking)
	require.Equal(t, "light.living_cans", config.ColorTracking.SourceEntity,
		"production color tracking must follow the lux-controlled Living cans")
	require.Equal(t, "light.back_hall_bottom", config.ColorTracking.TargetEntity,
		"production color tracking must leave the Back Hall top accent independently controlled")

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	// GIVEN: Back Hall bottom is off while the Living cans settle at their lux-controlled color.
	t.Log("GIVEN: Back Hall bottom is off and Living cans change color temperature")
	server.SetState("light.back_hall_bottom", "off", map[string]interface{}{
		"brightness": float64(90), "min_color_temp_kelvin": float64(1800), "max_color_temp_kelvin": float64(4000),
	})
	server.SetState("light.back_hall_top", "on", map[string]interface{}{
		"color_mode": "xy", "xy_color": []interface{}{0.2, 0.3},
	})
	snapshot := server.ServiceCallCount()
	server.SetState("light.living_cans", "on", map[string]interface{}{
		"color_mode": "color_temp", "color_temp_kelvin": float64(3003), "brightness": float64(200),
	})
	waitForProcessing(t, stateManager)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	assert.Empty(t, server.GetServiceCallsSince(snapshot), "color changes must not turn on Back Hall bottom")
	snapshot = server.ServiceCallCount() // fresh snapshot; WHEN block is uncontaminated

	// WHEN: Back Hall bottom turns on, THEN: the cached cans color is adjusted without brightness or power mirroring.
	t.Log("WHEN: Back Hall bottom turns on")
	server.SetState("light.back_hall_bottom", "on", map[string]interface{}{
		"brightness": float64(90), "min_color_temp_kelvin": float64(1800), "max_color_temp_kelvin": float64(4000),
	})
	waitForServiceCallWithEntitySince(t, server, snapshot, "light", "turn_on", "light.back_hall_bottom")
	calls := filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_on")
	require.Len(t, calls, 1)
	assert.Equal(t, float64(2003), calls[0].ServiceData["color_temp_kelvin"])
	assert.NotContains(t, calls[0].ServiceData, "brightness")
	assert.Equal(t, "light.back_hall_bottom", calls[0].ServiceData["entity_id"])

	// WHEN: The source falls below and rises above the target range, THEN: the reported device limits are respected.
	t.Log("WHEN: Living cans color falls below the bottom light's supported range")
	snapshot = server.ServiceCallCount()
	server.SetState("light.living_cans", "on", map[string]interface{}{
		"color_mode": "color_temp", "color_temp_kelvin": float64(2500), "brightness": float64(230),
	})
	waitForServiceCallWithEntitySince(t, server, snapshot, "light", "turn_on", "light.back_hall_bottom")
	calls = filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_on")
	require.Len(t, calls, 1)
	assert.Equal(t, float64(1800), calls[0].ServiceData["color_temp_kelvin"])

	t.Log("WHEN: Living cans color rises above the bottom light's supported range")
	snapshot = server.ServiceCallCount()
	server.SetState("light.living_cans", "on", map[string]interface{}{
		"color_mode": "color_temp", "color_temp_kelvin": float64(6000), "brightness": float64(230),
	})
	waitForServiceCallWithEntitySince(t, server, snapshot, "light", "turn_on", "light.back_hall_bottom")
	calls = filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_on")
	require.Len(t, calls, 1)
	assert.Equal(t, float64(4000), calls[0].ServiceData["color_temp_kelvin"])
	assert.NotContains(t, calls[0].ServiceData, "brightness")

	for _, call := range server.GetServiceCalls() {
		assert.NotEqual(t, "light.back_hall_top", call.ServiceData["entity_id"],
			"the tracker must never recolor the independently controlled top accent")
	}
}
