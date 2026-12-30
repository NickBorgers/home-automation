package integration

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The entity names are made-up examples.
const brightnessTrackingPair = `
brightness_tracking:
  source_entity: light.example_cans
  target_entity: light.example_nook
`

const brightnessTrackingConfig = brightnessTrackingPair + `
all_night_lights:
  light.example_nook: 2
`

// Story: an extra light matches the ceiling cans, whoever sets them. A scene that lowers the cans
// must lower the extra light too.
func TestScenario_BrightnessTrackingFollowsSceneSetCans(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	path := filepath.Join(t.TempDir(), "hue_config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(brightnessTrackingConfig), 0o600))
	config, err := lighting.LoadConfig(path)
	require.NoError(t, err)

	require.NoError(t, stateManager.SetString("dayPhase", "dusk"))
	server.SetState("light.example_cans", "off", nil)
	server.SetState("light.example_nook", "off", nil)
	waitForProcessing(t, stateManager)
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	waitForServiceCallQuiescenceSince(t, server, server.ServiceCallCount(), 200*time.Millisecond)

	step := func(state string, attrs map[string]interface{}, service string, brightness interface{}) {
		t.Helper()
		snapshot := server.ServiceCallCount()
		server.SetState("light.example_cans", state, attrs)
		waitForServiceCallWithEntitySince(t, server, snapshot, "light", service, "light.example_nook")
		calls := filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", service)
		require.NotEmpty(t, calls)
		assert.Equal(t, brightness, calls[len(calls)-1].ServiceData["brightness"])
	}

	t.Log("GIVEN: the cans go to full brightness, and the extra light follows")
	step("on", map[string]interface{}{"brightness": float64(255)}, "turn_on", float64(255))

	t.Log("WHEN: a scene lowers the cans. THEN: the extra light lowers with them")
	step("on", map[string]interface{}{"brightness": float64(125)}, "turn_on", float64(125))

	t.Log("WHEN: the cans turn off. THEN: the extra light turns off")
	step("off", nil, "turn_off", nil)

	t.Log("WHEN: night starts. THEN: the night level owns the light, and the cans do not change it")
	require.NoError(t, stateManager.SetString("dayPhase", "night"))
	waitForProcessing(t, stateManager)
	waitForServiceCallQuiescenceSince(t, server, server.ServiceCallCount(), 200*time.Millisecond)
	snapshot := server.ServiceCallCount()
	server.SetState("light.example_cans", "on", map[string]interface{}{"brightness": float64(80)})
	waitForProcessing(t, stateManager)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	assert.Empty(t, server.GetServiceCallsSince(snapshot))

	t.Log("WHEN: night ends. THEN: the extra light matches the cans again")
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetString("dayPhase", "morning"))
	require.Eventually(t, func() bool {
		calls := filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_on")
		return len(calls) > 0 && calls[len(calls)-1].ServiceData["brightness"] == float64(80)
	}, 5*time.Second, 20*time.Millisecond)
}

func TestScenario_BrightnessTrackingPreservesManualDimmingAtDawn(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	const fixture = brightnessTrackingPair + `
all_night_lights:
  light.example_path: 2
`
	path := filepath.Join(t.TempDir(), "hue_config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(fixture), 0o600))
	config, err := lighting.LoadConfig(path)
	require.NoError(t, err)

	t.Log("GIVEN: the source and target are on at night, and only a separate light is an all-night light")
	require.NoError(t, stateManager.SetString("dayPhase", "night"))
	server.SetState("light.example_cans", "on", map[string]interface{}{"brightness": float64(80)})
	server.SetState("light.example_nook", "on", map[string]interface{}{"brightness": float64(80)})
	waitForProcessing(t, stateManager)
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	t.Log("WHEN: someone dims the target at night and the source level does not change")
	server.SetState("light.example_nook", "on", map[string]interface{}{"brightness": float64(20)})
	waitForProcessing(t, stateManager)

	t.Log("THEN: dawn releases the all-night light without sending a command to the tracking target")
	snapshot := server.ServiceCallCount()
	require.NoError(t, stateManager.SetString("dayPhase", "morning"))
	waitForProcessing(t, stateManager)
	calls := server.GetServiceCallsSince(snapshot)
	require.NotEmpty(t, filterServiceCalls(calls, "light", "turn_off"), "dawn must release the all-night light")
	for _, call := range calls {
		assert.NotEqual(t, "light.example_nook", call.ServiceData["entity_id"],
			"dawn must not write to the tracking target")
	}
}
