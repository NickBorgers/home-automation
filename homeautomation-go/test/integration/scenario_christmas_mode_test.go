package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/plugins/christmas"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/shadowstate"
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
//   conditions say "on". Rooms that are held, off, or skipped (TV playing) are untouched.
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
	server.SetState("input_boolean.lux_hold_example_lounge", "off", nil)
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

	t.Log("GIVEN: The lux-controlled lounge is held after a manual change")
	server.SetState("input_boolean.lux_hold_example_lounge", "on", nil)
	client.WaitForHandlers()

	t.Log("WHEN: Christmas mode is turned on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.christmas", "on", nil)

	t.Log("THEN: Rooms switch at once; Christmas versions where they exist, normal otherwise")
	waitForCondition(t, func() bool {
		ids := sceneCallsSince(server, snapshot)
		return containsAll(ids, "scene.example_den_evening_christmas", "scene.example_den_lamp_evening_christmas",
			"scene.example_study_evening")
	}, "Christmas scenes should be activated right after the mode turns on")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
	ids := sceneCallsSince(server, snapshot)
	assert.NotContains(t, ids, "scene.example_den_evening", "a room with a Christmas scene must not get the normal one")
	for _, id := range ids {
		assert.NotContains(t, id, "example_lounge", "a lux-held room must not change")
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

	t.Log("AND: The lux hold is released")
	server.SetState("input_boolean.lux_hold_example_lounge", "off", nil)
	client.WaitForHandlers()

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

// ============================================================================
// Holiday lights follow their room
//
// User story: "While Christmas mode is on, the holiday lights in a room come on
// with the room and go off with the other lights in that room. Holiday lights
// that belong to no room come on with the mode. When I turn the mode off, every
// holiday light goes off."
//
// INVARIANTS:
// - A holiday light is a light with the Home Assistant label holiday_light (on the
//   entity or on its device). Its room is the configured room whose hass_area_id
//   equals the light's area (the entity's area, else its device's area).
// - A room that turns off turns its holiday lights off, also when the room turns
//   off by entity (turn_off_entity_id) instead of by area.
// - A room that turns on while the mode is on turns its holiday lights on.
// - Turning the mode on never turns on a holiday light in a room that is off.
// - Turning the mode off turns every holiday light off.
// - While the mode is off, a room turning on leaves its holiday lights off.
//
// All names are made-up examples.
// ============================================================================

// holidayLightsTestConfig returns three made-up rooms:
//   - Example Parlor: on while guests are over, turns off by area
//   - Example Suite: same conditions, turns off by entity (turn_off_entity_id)
//   - Example Attic: always off while someone is home
func holidayLightsTestConfig() *lighting.HueConfig {
	guests := []lighting.LightingCondition{
		{Action: "off", Variable: "isHaveGuests", Value: false},
		{Action: "on", Variable: "isAnyoneHome", Value: true},
	}
	return &lighting.HueConfig{
		Rooms: []lighting.RoomConfig{
			{HueGroup: "Example Parlor", HASSAreaID: "example_parlor", Conditions: guests},
			{HueGroup: "Example Suite", HASSAreaID: "example_suite", TurnOffEntityID: "light.example_suite_group",
				Conditions: guests},
			{HueGroup: "Example Attic", HASSAreaID: "example_attic", Conditions: []lighting.LightingCondition{
				{Action: "off", Variable: "isAnyoneHome", Value: true},
			}},
		},
	}
}

// lightCallCovers reports whether a light service call reaches entityID, which sits in areaID.
// holiday says whether the light carries the holiday_light label, so a label target reaches it.
func lightCallCovers(c ServiceCall, entityID, areaID string, holiday bool) bool {
	has := func(v interface{}, want string) bool {
		switch x := v.(type) {
		case string:
			return x == want
		case []interface{}:
			for _, e := range x {
				if e == want {
					return true
				}
			}
		}
		return false
	}
	for _, m := range []map[string]interface{}{c.ServiceData, c.Target} {
		if m == nil {
			continue
		}
		if has(m["entity_id"], entityID) || (areaID != "" && has(m["area_id"], areaID)) {
			return true
		}
		if holiday && has(m["label_id"], christmas.HolidayLightLabelID) {
			return true
		}
	}
	return false
}

// lightCallsCovering returns the light.<service> calls since snapshot that reach the light.
func lightCallsCovering(server *MockHAServer, snapshot int, service, entityID, areaID string,
	holiday bool) []ServiceCall {
	var out []ServiceCall
	for _, c := range filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", service) {
		if lightCallCovers(c, entityID, areaID, holiday) {
			out = append(out, c)
		}
	}
	return out
}

func TestScenario_UserStory_HolidayLightsFollowTheirRoom(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	holiday := []interface{}{christmas.HolidayLightLabelID}
	server.SetRegistries([]map[string]interface{}{
		{"entity_id": "light.example_parlor_tree", "area_id": "example_parlor", "labels": holiday},
		{"entity_id": "light.example_parlor_lamp", "area_id": "example_parlor", "labels": []interface{}{}},
		// Label on the device, area from the device.
		{"entity_id": "light.example_window_candles", "device_id": "dev_candles", "labels": []interface{}{}},
		// Label on the entity, area from the device.
		{"entity_id": "light.example_suite_garland", "device_id": "dev_garland", "labels": holiday},
		{"entity_id": "light.example_suite_group", "area_id": "example_suite", "labels": []interface{}{}},
		{"entity_id": "light.example_attic_star", "area_id": "example_attic", "labels": holiday},
		// An area that no configured room uses, and a light with no area at all.
		{"entity_id": "light.example_porch_wreath", "area_id": "example_porch", "labels": holiday},
		{"entity_id": "light.example_loose_string", "labels": holiday},
	}, []map[string]interface{}{
		{"id": "dev_candles", "area_id": "example_parlor", "labels": holiday},
		{"id": "dev_garland", "area_id": "example_suite", "labels": []interface{}{}},
	})
	for _, id := range []string{"scene.example_parlor_evening", "scene.example_suite_evening",
		"scene.example_attic_evening"} {
		server.SetState(id, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	}

	type light struct{ entity, area string }
	parlorTree := light{"light.example_parlor_tree", "example_parlor"}
	candles := light{"light.example_window_candles", "example_parlor"}
	garland := light{"light.example_suite_garland", "example_suite"}
	atticStar := light{"light.example_attic_star", "example_attic"}
	porch := light{"light.example_porch_wreath", "example_porch"}
	loose := light{"light.example_loose_string", ""}
	roomLights := []light{parlorTree, candles, garland}
	turnedOn := func(snapshot int, l light) bool {
		return len(lightCallsCovering(server, snapshot, "turn_on", l.entity, l.area, true)) > 0
	}
	turnedOff := func(snapshot int, l light) bool {
		return len(lightCallsCovering(server, snapshot, "turn_off", l.entity, l.area, true)) > 0
	}
	allTurned := func(snapshot int, check func(int, light) bool, lights ...light) func() bool {
		return func() bool {
			for _, l := range lights {
				if !check(snapshot, l) {
					return false
				}
			}
			return true
		}
	}

	t.Log("GIVEN: Someone is home with guests, Christmas mode is off, afternoon")
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.have_guests", "on", nil)
	server.SetState("input_boolean.christmas", "off", nil)
	server.SetState("input_text.day_phase", "afternoon", nil)
	require.NoError(t, stateManager.SyncFromHA())

	logger := testlogger.New()
	christmasManager := christmas.NewManager(context.Background(), client, logger, false, nil)
	require.NoError(t, christmasManager.Start())
	defer christmasManager.Stop()
	lightingManager := lighting.NewManager(context.Background(), client, stateManager,
		holidayLightsTestConfig(), logger, false, nil)
	require.NoError(t, lightingManager.Start())
	defer lightingManager.Stop()

	t.Log("WHEN: Evening starts while the mode is off")
	snapshot := server.ServiceCallCount()
	server.SetState("input_text.day_phase", "evening", nil)
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot), "scene.example_parlor_evening",
			"scene.example_suite_evening")
	}, "rooms should turn on for the evening")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	t.Log("THEN: Rooms turn on but their holiday lights stay off")
	for _, l := range roomLights {
		assert.False(t, turnedOn(snapshot, l), "%s must not turn on while the mode is off", l.entity)
	}

	t.Log("WHEN: Christmas mode is turned on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.christmas", "on", nil)
	t.Log("THEN: Holiday lights in rooms that are on, and holiday lights in no room, turn on")
	waitForCondition(t, allTurned(snapshot, turnedOn, parlorTree, candles, garland, porch, loose),
		"holiday lights in on rooms and in no room should turn on with the mode")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
	assert.False(t, turnedOn(snapshot, atticStar), "a holiday light in a room that is off must stay off")
	assert.Empty(t, lightCallsCovering(server, snapshot, "turn_on", "light.example_parlor_lamp", "example_parlor",
		false), "a light without the holiday label must not be turned on")
	t.Log("THEN: Lighting shadow state records which holiday lights turned on, per room")
	holidayShadow := lightingManager.GetShadowState().Outputs.HolidayLights
	assert.Equal(t, []string{parlorTree.entity, candles.entity}, holidayShadow["Example Parlor"].Lights)
	assert.Equal(t, []string{loose.entity, porch.entity}, holidayShadow[shadowstate.HolidayLightsNoRoom].Lights)

	t.Log("WHEN: The guests leave, so the parlor and suite turn off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.have_guests", "off", nil)
	t.Log("THEN: Their holiday lights turn off with them")
	waitForCondition(t, allTurned(snapshot, turnedOff, roomLights...),
		"holiday lights should turn off with their room, by area or by entity")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	for _, l := range roomLights {
		assert.False(t, turnedOn(snapshot, l), "%s must not turn on while its room turns off", l.entity)
	}

	t.Log("WHEN: The guests come back while the mode is still on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.have_guests", "on", nil)
	t.Log("THEN: The holiday lights turn on again with their rooms")
	waitForCondition(t, allTurned(snapshot, turnedOn, roomLights...),
		"holiday lights should turn on with their room while the mode is on")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	assert.False(t, turnedOn(snapshot, atticStar), "the attic stays off, so its holiday light stays off")

	t.Log("WHEN: Bright mode turns on while the mode is on and the rooms are on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.bright", "on", nil)
	t.Log("THEN: Re-applied rooms are still on, so their holiday lights stay on and none turn off")
	waitForCondition(t, allTurned(snapshot, turnedOn, roomLights...),
		"Bright mode re-applies rooms that are on, and their holiday lights stay on")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	for _, l := range append(append([]light{}, roomLights...), porch, loose) {
		assert.False(t, turnedOff(snapshot, l), "%s must not turn off when Bright mode turns on", l.entity)
	}
	assert.False(t, turnedOn(snapshot, atticStar), "Bright mode never turns on a room that is off")
	server.SetState("input_boolean.bright", "off", nil)
	client.WaitForHandlers()
	waitForServiceCallQuiescenceSince(t, server, server.ServiceCallCount(), 200*time.Millisecond)

	t.Log("WHEN: Christmas mode is turned off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.christmas", "off", nil)
	t.Log("THEN: Every holiday light turns off")
	waitForCondition(t, allTurned(snapshot, turnedOff, parlorTree, candles, garland, atticStar, porch, loose),
		"every holiday light should turn off with the mode")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	for _, l := range roomLights {
		assert.False(t, turnedOn(snapshot, l), "%s must not turn on when the mode turns off", l.entity)
	}

	t.Log("WHEN: The rooms turn off and on again while the mode is off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.have_guests", "off", nil)
	client.WaitForHandlers()
	server.SetState("input_boolean.have_guests", "on", nil)
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot), "scene.example_parlor_evening",
			"scene.example_suite_evening")
	}, "rooms should turn on again")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	t.Log("THEN: The holiday lights stay off")
	for _, l := range roomLights {
		assert.False(t, turnedOn(snapshot, l), "%s must stay off while the mode is off", l.entity)
	}
}
