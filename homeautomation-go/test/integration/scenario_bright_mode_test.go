package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Bright mode
//
// User story: "When I need to see well (cleaning, looking for something), I flip
// the 'Bright' toggle on. Every room whose lights are on goes to its Bright scene.
// When I flip it off, rooms go back to the scene for the time of day."
//
// INVARIANTS:
// - While input_boolean.bright is on, each room the lighting plugin turns on
//   recalls scene.<group>_bright (and scene.<companion>_bright) when that scene
//   exists. A room without one keeps its normal scene, or its Christmas variant.
// - Bright wins over Christmas mode.
// - In a lux-controlled room the cans go to 100%, and the accent group recalls
//   scene.<accent group>_bright.
// - Changing the mode re-applies scenes at once, but only in rooms whose
//   conditions say "on". Rooms that are off or skipped (TV playing) are untouched.
//
// All group names are made-up examples.
// ============================================================================

// The test reuses christmasTestConfig's five made-up rooms. With the scenes set up below:
//   - Example Den: has a Bright scene and a Christmas variant; its companion has a Bright scene
//   - Example Study: has no Bright scene
//   - Example Lounge: lux-controlled; its accent group has a Bright scene
//   - Example Media: skipped while the TV plays
//   - Example Guest: off while there are no guests

// cansTurnOnPcts returns the brightness_pct of each light.turn_on call to entity since snapshot.
func cansTurnOnPcts(server *MockHAServer, snapshot int, entity string) []float64 {
	var pcts []float64
	for _, c := range filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_on") {
		if c.ServiceData["entity_id"] != entity {
			continue
		}
		var pct float64
		if _, err := fmt.Sscan(fmt.Sprint(c.ServiceData["brightness_pct"]), &pct); err == nil {
			pcts = append(pcts, pct)
		}
	}
	return pcts
}

func TestScenario_UserStory_BrightModeUsesBrightScenes(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	// Scenes in Home Assistant. Bright scenes have no day phase in their name.
	for _, id := range []string{
		"scene.example_den_evening", "scene.example_den_evening_christmas", "scene.example_den_bright",
		"scene.example_den_lamp_evening", "scene.example_den_lamp_bright",
		"scene.example_study_evening",
		"scene.example_lounge_accent_evening", "scene.example_lounge_accent_bright",
		"scene.example_media_evening", "scene.example_media_bright",
		"scene.example_guest_evening", "scene.example_guest_bright",
	} {
		server.SetState(id, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	}
	server.SetState("sensor.example_outdoor_lux", "0", nil)
	server.SetState("light.example_lounge_cans", "on", map[string]interface{}{
		"brightness": 128.0, "color_temp_kelvin": 3000.0,
	})

	t.Log("GIVEN: Evening, someone is home, the TV plays, no guests, Christmas mode on, Bright off")
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.tv_playing", "on", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	server.SetState("input_boolean.christmas", "on", nil)
	server.SetState("input_boolean.bright", "off", nil)
	server.SetState("input_text.day_phase", "evening", nil)
	require.NoError(t, stateManager.SyncFromHA())

	logger := testlogger.New()
	lightingManager := lighting.NewManager(context.Background(), client, stateManager,
		christmasTestConfig(), logger, false, nil)
	t0 := time.Now()
	lightingManager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		switch anchor {
		case "test.start":
			return t0.Add(-time.Hour), true
		case "test.end":
			return t0.Add(time.Hour), true
		}
		return time.Time{}, false
	})
	require.NoError(t, lightingManager.Start())
	defer lightingManager.Stop()
	client.WaitForHandlers()

	t.Log("WHEN: Bright mode is turned on")
	snapshot := server.ServiceCallCount()
	server.SetState("input_boolean.bright", "on", nil)

	t.Log("THEN: Rooms that are on switch at once to their Bright scenes, or keep their scene without one")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_bright", "scene.example_den_lamp_bright",
			"scene.example_study_evening", "scene.example_lounge_accent_bright")
	}, "Bright scenes should be activated right after the mode turns on")

	t.Log("THEN: The lux room's cans go to full brightness")
	waitForCondition(t, func() bool {
		pcts := cansTurnOnPcts(server, snapshot, "light.example_lounge_cans")
		return len(pcts) > 0 && pcts[len(pcts)-1] == 100
	}, "the cans should be driven to 100% while Bright mode is on")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)

	ids := sceneCallsSince(server, snapshot)
	assert.NotContains(t, ids, "scene.example_den_evening_christmas", "Bright must win over the Christmas variant")
	assert.NotContains(t, ids, "scene.example_den_evening", "a room with a Bright scene must not get the normal one")
	assert.NotContains(t, ids, "scene.example_lounge_accent_evening", "the accent Bright scene replaces the phase scene")
	for _, id := range ids {
		assert.NotContains(t, id, "example_media", "a room skipped while the TV plays must not change")
		assert.NotContains(t, id, "example_guest", "a room that should be off must not be turned on")
	}
	for _, c := range filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_on") {
		assert.NotContains(t, fmt.Sprint(c.ServiceData["entity_id"]), "example_guest",
			"a room that should be off must not be turned on")
	}

	t.Log("THEN: Lighting shadow state shows the mode and the chosen Bright scene")
	shadow := lightingManager.GetShadowState()
	assert.Equal(t, "scene.example_den_bright", shadow.Outputs.Rooms["Example Den"].SceneEntityID)
	assert.Equal(t, true, shadow.Inputs.Current["isBrightMode"], "isBrightMode should be a captured input")
	assert.Equal(t, "bright_mode", shadow.Outputs.LuxControl["Example Lounge"].TargetSource,
		"the lux decision should say Bright mode set the target")

	t.Log("WHEN: The lux loop ticks again while Bright is on")
	t.Log("THEN: The cans stay at 100%, not back to the curve")
	snapshot = server.ServiceCallCount()
	server.SetState("input_text.sun_event", "example_event", nil)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
	for _, pct := range cansTurnOnPcts(server, snapshot, "light.example_lounge_cans") {
		assert.Equal(t, 100.0, pct, "the cans must stay at full brightness while Bright mode is on")
	}
	assert.Contains(t, sceneCallsSince(server, snapshot), "scene.example_den_bright",
		"a re-evaluation while Bright is on keeps the Bright scene")

	t.Log("WHEN: Bright mode is turned off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.bright", "off", nil)

	t.Log("THEN: Rooms go back to their phase scene (the Christmas variant where one exists) at once")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_evening_christmas", "scene.example_den_lamp_evening",
			"scene.example_study_evening", "scene.example_lounge_accent_evening")
	}, "phase scenes should come back right after the mode turns off")

	t.Log("THEN: The cans go straight back to the lux curve (50% here), not in slow steps")
	waitForCondition(t, func() bool {
		pcts := cansTurnOnPcts(server, snapshot, "light.example_lounge_cans")
		return len(pcts) > 0 && pcts[len(pcts)-1] == 50
	}, "the cans should return to the curve's level after Bright mode turns off")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
	for _, id := range sceneCallsSince(server, snapshot) {
		assert.NotContains(t, id, "_bright", "no Bright scene after the mode turns off")
	}
}

func TestScenario_UserStory_LightingResetExitsBrightMode(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	for _, id := range []string{
		"scene.example_den_evening", "scene.example_den_bright",
		"scene.example_den_lamp_evening", "scene.example_den_lamp_bright",
	} {
		server.SetState(id, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	}

	t.Log("GIVEN: Evening lighting is in Bright mode")
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.bright", "on", nil)
	server.SetState("input_boolean.lighting_reset", "off", nil)
	server.SetState("input_text.day_phase", "evening", nil)
	require.NoError(t, stateManager.SyncFromHA())

	lightingManager := lighting.NewManager(context.Background(), client, stateManager,
		christmasTestConfig(), testlogger.New(), false, nil)
	t0 := time.Now()
	lightingManager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		switch anchor {
		case "test.start":
			return t0.Add(-time.Hour), true
		case "test.end":
			return t0.Add(time.Hour), true
		}
		return time.Time{}, false
	})
	require.NoError(t, lightingManager.Start())
	defer lightingManager.Stop()
	client.WaitForHandlers()

	t.Log("WHEN: Lighting Reset is pressed while Bright mode is on")
	snapshot := server.ServiceCallCount()
	server.SetState("input_boolean.lighting_reset", "on", nil)

	t.Log("THEN: Reset exits Bright mode before restoring normal phase scenes")
	waitForBoolState(t, stateManager, "isBrightMode", false, "Lighting Reset should turn Bright mode off")
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot),
			"scene.example_den_evening", "scene.example_den_lamp_evening")
	}, "reset should restore the normal evening scenes")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
	for _, id := range sceneCallsSince(server, snapshot) {
		assert.NotContains(t, id, "_bright", "reset must not re-apply a Bright scene")
	}

	t.Log("WHEN: Lighting Reset is pressed again while Bright mode is already off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.lighting_reset", "on", nil)

	t.Log("THEN: Reset remains idempotent and restores the same normal phase scenes")
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot),
			"scene.example_den_evening", "scene.example_den_lamp_evening")
	}, "reset with Bright mode off should still restore the normal evening scenes")
	assert.False(t, mustGetBool(t, stateManager, "isBrightMode"))
}
