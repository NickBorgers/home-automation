package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/christmas"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Christmas mode scenes
//
// User story: "In December I flip the 'Christmas' toggle on. While it is on,
// every lighting scene that has a Christmas version uses it. When I flip it off
// in January, scenes go back to normal."
//
// INVARIANTS:
// - input_boolean.christmas is a durable mode. Nothing turns it back off.
// - While the mode is on, each scene the lighting plugin recalls (room scene,
//   companion scene, lux accent scene) uses scene.<id>_christmas when that
//   scene exists, and scene.<id> when it does not.
// - Changing the mode re-applies scenes right away, but only in rooms whose
//   conditions say "on". Rooms that are off or skipped (TV playing) are untouched.
//
// All group names are made-up examples.
// ============================================================================

// christmasTestConfig returns a lighting config with five made-up rooms:
//   - Example Den: has a Christmas variant for its scene and its companion
//   - Example Study: has no Christmas variant
//   - Example Lounge: lux-controlled; its accent scene has a Christmas variant
//   - Example Media: skipped while the TV plays
//   - Example Guest: off while there are no guests
func christmasTestConfig() *lighting.HueConfig {
	on := lighting.LightingCondition{Action: "on", Variable: "isAnyoneHome", Value: true}
	return &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: 50, Kelvin: 3000},
				{Anchor: "test.end", Lux: 50, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.example_outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{
			{
				HueGroup:        "Example Den",
				CompanionScenes: []string{"Example Den Lamp"},
				Conditions:      []lighting.LightingCondition{on},
			},
			{
				HueGroup:   "Example Study",
				Conditions: []lighting.LightingCondition{on},
			},
			{
				HueGroup:   "Example Lounge",
				Conditions: []lighting.LightingCondition{on},
				LuxControl: &lighting.LuxControlConfig{
					Mode:             lighting.LuxModeActive,
					Cans:             "light.example_lounge_cans",
					AccentSceneGroup: "Example Lounge Accent",
					Calibrated:       true,
					Calibration: []lighting.CalibrationPoint{
						{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100},
					},
				},
			},
			{
				HueGroup: "Example Media",
				Conditions: []lighting.LightingCondition{
					{Action: "skip", Variable: "isTVPlaying", Value: true},
					on,
				},
			},
			{
				HueGroup: "Example Guest",
				Conditions: []lighting.LightingCondition{
					{Action: "off", Variable: "isHaveGuests", Value: false},
					on,
				},
			},
		},
	}
}

// sceneCallsSince returns the entity IDs of scene.turn_on calls made since snapshot.
func sceneCallsSince(server *MockHAServer, snapshot int) []string {
	var ids []string
	for _, c := range filterServiceCalls(server.GetServiceCallsSince(snapshot), "scene", "turn_on") {
		if id, ok := c.ServiceData["entity_id"].(string); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func TestScenario_UserStory_ChristmasModeUsesChristmasScenes(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	// Scenes in Home Assistant for the "evening" phase. Only some have a Christmas version.
	for _, id := range []string{
		"scene.example_den_evening", "scene.example_den_evening_christmas",
		"scene.example_den_lamp_evening", "scene.example_den_lamp_evening_christmas",
		"scene.example_study_evening",
		"scene.example_lounge_accent_evening", "scene.example_lounge_accent_evening_christmas",
		"scene.example_media_evening", "scene.example_media_evening_christmas",
		"scene.example_guest_evening", "scene.example_guest_evening_christmas",
	} {
		server.SetState(id, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	}
	server.SetState("sensor.example_outdoor_lux", "0", nil)
	server.SetState("light.example_lounge_cans", "on", map[string]interface{}{
		"brightness": 128.0, "color_temp_kelvin": 3000.0,
	})

	t.Log("GIVEN: Someone is home, the TV plays, no guests, Christmas mode is off")
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.tv_playing", "on", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	server.SetState("input_boolean.christmas", "off", nil)
	server.SetState("input_text.day_phase", "afternoon", nil)
	require.NoError(t, stateManager.SyncFromHA())

	logger := testlogger.New()
	christmasManager := christmas.NewManager(context.Background(), client, logger, false, nil)
	require.NoError(t, christmasManager.Start())
	defer christmasManager.Stop()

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

	t.Log("WHEN: The day phase changes to evening")
	snapshot := server.ServiceCallCount()
	server.SetState("input_text.day_phase", "evening", nil)

	t.Log("THEN: Every room that should be on gets its normal scene")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_evening", "scene.example_den_lamp_evening",
			"scene.example_study_evening", "scene.example_lounge_accent_evening")
	}, "normal evening scenes should be activated while Christmas mode is off")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	for _, id := range sceneCallsSince(server, snapshot) {
		assert.NotContains(t, id, "_christmas", "no Christmas scene while the mode is off")
	}

	t.Log("WHEN: Christmas mode is turned on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.christmas", "on", nil)

	t.Log("THEN: Rooms switch at once; Christmas versions where they exist, normal otherwise")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_evening_christmas", "scene.example_den_lamp_evening_christmas",
			"scene.example_study_evening", "scene.example_lounge_accent_evening_christmas")
	}, "Christmas scenes should be activated right after the mode turns on")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
	ids := sceneCallsSince(server, snapshot)
	assert.NotContains(t, ids, "scene.example_den_evening", "a room with a Christmas scene must not get the normal one")
	assert.NotContains(t, ids, "scene.example_lounge_accent_evening", "the accent Christmas scene replaces the normal one")
	for _, id := range ids {
		assert.NotContains(t, id, "example_media", "a room skipped while the TV plays must not change")
		assert.NotContains(t, id, "example_guest", "a room that should be off must not be turned on")
	}

	t.Log("THEN: The toggle stays on; the christmas plugin does not reset it")
	calls := server.GetServiceCallsSince(snapshot)
	assert.Nil(t, findServiceCallWithData(calls, "input_boolean", "turn_off", "entity_id", "input_boolean.christmas"),
		"the christmas plugin must not turn the mode back off")
	assert.Equal(t, "on", server.GetState("input_boolean.christmas").State)
	waitForBoolState(t, stateManager, "isChristmasMode", true, "isChristmasMode should follow input_boolean.christmas")

	t.Log("THEN: Lighting shadow state records the chosen Christmas scene")
	den := lightingManager.GetShadowState().Outputs.Rooms["Example Den"]
	assert.Equal(t, "scene.example_den_evening_christmas", den.SceneEntityID)

	// The Christmas scene's existence is the per-room, per-phase opt-in. Deleting it
	// (or it going unavailable) must take effect at the next activation, with no restart.
	t.Log("WHEN: One Christmas scene is deleted, another turns unavailable, then scenes are re-applied")
	server.RemoveState("scene.example_den_evening_christmas")
	server.SetState("scene.example_lounge_accent_evening_christmas", "unavailable", map[string]interface{}{})
	client.WaitForHandlers()
	snapshot = server.ServiceCallCount()
	server.SetState("input_text.sun_event", "example_event", nil)

	t.Log("THEN: Those rooms fall back to their normal scenes; the remaining Christmas scene is still used")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_evening", "scene.example_den_lamp_evening_christmas",
			"scene.example_lounge_accent_evening")
	}, "a removed or unavailable Christmas scene should fall back to the normal scene")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	ids = sceneCallsSince(server, snapshot)
	assert.NotContains(t, ids, "scene.example_den_evening_christmas", "a deleted Christmas scene must not be called")
	assert.NotContains(t, ids, "scene.example_lounge_accent_evening_christmas",
		"an unavailable Christmas scene must not be called")

	t.Log("WHEN: Christmas mode is turned off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.christmas", "off", nil)

	t.Log("THEN: Rooms go back to their normal scenes at once")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_evening", "scene.example_den_lamp_evening",
			"scene.example_study_evening", "scene.example_lounge_accent_evening")
	}, "normal scenes should come back right after the mode turns off")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	for _, id := range sceneCallsSince(server, snapshot) {
		assert.NotContains(t, id, "_christmas", "no Christmas scene after the mode turns off")
	}
}

func TestScenario_ChristmasModeChangesBetweenDynamicScenePhases(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	for _, id := range []string{"scene.example_den_evening", "scene.example_den_evening_christmas"} {
		server.SetState(id, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	}
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.christmas", "off", nil)
	server.SetState("input_text.day_phase", "afternoon", nil)
	require.NoError(t, stateManager.SyncFromHA())

	logger := testlogger.New()
	christmasManager := christmas.NewManager(context.Background(), client, logger, false, nil)
	require.NoError(t, christmasManager.Start())
	defer christmasManager.Stop()

	cfg := &lighting.HueConfig{Rooms: []lighting.RoomConfig{{
		HueGroup: "Example Den", HasDynamics: true,
		Conditions: []lighting.LightingCondition{{Action: "on", Variable: "isAnyoneHome", Value: true}},
	}}}
	mockClock := clock.NewMockClock(time.Now())
	lightingManager := lighting.NewManager(context.Background(), client, stateManager, cfg, logger, false, nil)
	lightingManager.SetClock(mockClock)
	lightingManager.SetDebounceDelay(time.Second)
	require.NoError(t, lightingManager.Start())
	defer lightingManager.Stop()

	t.Log("GIVEN: A normal dynamic scene has completed its static phase")
	snapshot := server.ServiceCallCount()
	server.SetState("input_text.day_phase", "evening", nil)
	waitForProcessing(t, stateManager)
	mockClock.AdvanceAndProcess(1100 * time.Millisecond)
	waitForServiceCallSince(t, server, snapshot, "hue", "activate_scene", "static phase should run")
	calls := filterServiceCalls(server.GetServiceCallsSince(snapshot), "hue", "activate_scene")
	require.NotEmpty(t, calls)
	assert.Equal(t, "scene.example_den_evening", calls[len(calls)-1].ServiceData["entity_id"])
	assert.Equal(t, false, calls[len(calls)-1].ServiceData["dynamic"])

	t.Log("WHEN: Christmas mode turns on during the gap before the dynamic phase")
	server.SetState("input_boolean.christmas", "on", nil)
	waitForBoolState(t, stateManager, "isChristmasMode", true, "Christmas mode should update")
	mockClock.AdvanceAndProcess(600 * time.Millisecond)

	t.Log("THEN: The dynamic phase uses the Christmas scene selected at execution time")
	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCallsSince(snapshot), "hue", "activate_scene")) >= 2
	}, stateWaitTimeout, 10*time.Millisecond)
	calls = filterServiceCalls(server.GetServiceCallsSince(snapshot), "hue", "activate_scene")
	dynamicCall := calls[len(calls)-1]
	assert.Equal(t, true, dynamicCall.ServiceData["dynamic"])
	assert.Equal(t, "scene.example_den_evening_christmas", dynamicCall.ServiceData["entity_id"],
		"the dynamic phase must re-resolve the scene after a mode change")
	assert.Equal(t, "scene.example_den_evening_christmas",
		lightingManager.GetShadowState().Outputs.Rooms["Example Den"].SceneEntityID,
		"shadow state must record the same scene sent to Home Assistant")
}

// containsAll reports whether every want is in ids.
func containsAll(ids []string, want ...string) bool {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		seen[id] = true
	}
	for _, w := range want {
		if !seen[w] {
			return false
		}
	}
	return true
}
