package integration

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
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
// Christmas scene for a whole lux-controlled room
//
// User story: "While Christmas mode is on, if my lux-controlled room has a
// Christmas scene for this day phase, use that scene for the whole room,
// including the ceiling cans. When the mode ends, or the phase has no such
// scene, the cans go back to the lux curve."
//
// INVARIANTS:
// - While the room's own Christmas scene applies, the plugin recalls it, then the
//   accent scene (which can hold lights outside the room), and sends the cans nothing.
// - The scene's own light reports never hold the room.
// - When the scene stops applying, the cans get a white command, also when their
//   brightness already matches the target.
// - The lux curve keeps the cans and the follower strip until the room's scene for the
//   current phase has been recalled successfully. The plugin recalls it when the app
//   starts and when the scene comes back after an outage, with no room event.
// - A rejected recall keeps the curve and the accent scene.
// - A lux write that waits in a service retry never lands after the scene's recall.
//
// All names are made-up examples.
// ============================================================================

const (
	exampleLoungeCans        = "light.example_lounge_cans"
	exampleLoungeStrip       = "light.example_lounge_strip"
	exampleLoungeRoomScene   = "scene.example_lounge_evening_christmas"
	exampleLoungeAccentScene = "scene.example_lounge_accent_evening_christmas"
)

// christmasLounge runs lighting for one lux-controlled room. The curve asks for 50% at 3000 K
// in the dark, and for no light when the outdoor sensor reads 500. A follower strip gets the
// cans' brightness. The room has a Christmas scene for "evening" and none for "night".
type christmasLounge struct {
	server  *MockHAServer
	client  *ha.Client
	manager *lighting.Manager
	clock   *clock.MockClock
	scenes  []string // the recalls that give the room its Christmas look, in order
	started int      // the service call count just before the app started
}

// newChristmasLounge starts lighting for the room. Each setup function runs on the server before
// the app starts.
func newChristmasLounge(t *testing.T, accentGroup string, tvPlaying, christmasOn, outdoorLux string,
	setup ...func(*MockHAServer)) *christmasLounge {
	t.Helper()
	server, client, stateManager, cleanup := setupTest(t)
	t.Cleanup(cleanup)
	for _, id := range []string{
		"scene.example_lounge_evening", "scene.example_lounge_evening_christmas", "scene.example_lounge_night",
		"scene.example_lounge_accent_evening", "scene.example_lounge_accent_evening_christmas",
		"scene.example_lounge_accent_night",
	} {
		server.SetState(id, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	}
	server.SetState("sensor.example_outdoor_lux", outdoorLux, nil)
	server.SetState(exampleLoungeCans, "off", nil)
	server.SetState(exampleLoungeStrip, "off", nil)
	server.SetState("input_boolean.lux_hold_example_lounge", "off", nil)
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.tv_playing", tvPlaying, nil)
	server.SetState("input_boolean.christmas", christmasOn, nil)
	server.SetState("input_text.day_phase", "evening", nil)
	for _, f := range setup {
		f(server)
	}
	require.NoError(t, stateManager.SyncFromHA())

	config := christmasTestConfig()
	lounge := config.Rooms[2]
	lounge.Conditions = []lighting.LightingCondition{
		{Action: "skip", Variable: "isTVPlaying", Value: true},
		{Action: "on", Variable: "isAnyoneHome", Value: true},
	}
	lounge.LuxControl.AccentSceneGroup = accentGroup
	lounge.LuxControl.DaylightFactor = 1
	lounge.LuxControl.FollowerLights = []lighting.LuxFollower{{Entity: exampleLoungeStrip, Gain: 1}}
	config.Rooms = []lighting.RoomConfig{lounge}

	now := time.Date(2026, 1, 1, 18, 0, 0, 0, time.UTC)
	l := &christmasLounge{server: server, client: client, clock: clock.NewMockClock(now),
		scenes: []string{exampleLoungeRoomScene}}
	if accentGroup != "" {
		l.scenes = append(l.scenes, exampleLoungeAccentScene)
	}
	l.manager = lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	l.manager.SetClock(l.clock)
	l.manager.SetAnchorResolver(func(string, time.Time) (time.Time, bool) { return now, true })
	l.started = server.ServiceCallCount()
	require.NoError(t, l.manager.Start())
	t.Cleanup(l.manager.Stop)
	waitForCondition(t, func() bool { return l.lux().Decision != "" }, "the first lux tick should run")
	return l
}

func (l *christmasLounge) lux() shadowstate.LuxControlState {
	return l.manager.GetShadowState().Outputs.LuxControl["Example Lounge"]
}

// set changes a Home Assistant state and waits until lighting has handled it.
func (l *christmasLounge) set(entity, value string, attrs map[string]interface{}) {
	l.server.SetState(entity, value, attrs)
	l.client.WaitForHandlers()
}

// reportSceneColor reports the cans in the scene's color, at the brightness the curve asks for.
func (l *christmasLounge) reportSceneColor() {
	l.set(exampleLoungeCans, "on", map[string]interface{}{
		"brightness": 128.0, "color_mode": "xy", "xy_color": []interface{}{0.6, 0.3},
	})
}

// tick runs lux ticks and proves they ran: the recorded outdoor reading is the new one. The
// advance is longer than the outdoor smoothing window and the hold confirmation delay.
func (l *christmasLounge) tick(t *testing.T, outdoorLux string, want float64) {
	t.Helper()
	l.server.SetState("sensor.example_outdoor_lux", outdoorLux, nil)
	l.client.WaitForHandlers()
	l.clock.AdvanceAndProcess(6 * time.Minute)
	waitForCondition(t, func() bool { return l.lux().OutdoorLux == want }, "a lux tick should read the new outdoor level")
}

// assertSceneOwnsRoom checks that since snapshot the room got its Christmas scene, then its accent
// scene, and nothing else.
func (l *christmasLounge) assertSceneOwnsRoom(t *testing.T, snapshot int) {
	t.Helper()
	l.assertOnlyScenes(t, snapshot, l.scenes)
}

// assertOnlyScenes checks that since snapshot the room got the scenes in want, in order, no light
// command from the lux curve, and no hold.
func (l *christmasLounge) assertOnlyScenes(t *testing.T, snapshot int, want []string) {
	t.Helper()
	waitForServiceCallQuiescenceSince(t, l.server, snapshot, 200*time.Millisecond)
	assert.Equal(t, want, sceneCallsSince(l.server, snapshot),
		"the room's Christmas scene comes first, then the accent scene")
	assert.Empty(t, filterServiceCalls(l.server.GetServiceCallsSince(snapshot), "light", "turn_on"),
		"the lux curve must not drive the cans or the strip")
	assert.Empty(t, filterServiceCalls(l.server.GetServiceCallsSince(snapshot), "light", "turn_off"),
		"the lux curve must not drive the cans or the strip")
	assert.Equal(t, "off", l.server.GetState("input_boolean.lux_hold_example_lounge").State,
		"the scene's light reports must not hold the room")
}

// turnOnPcts returns the brightness of each light.turn_on sent to entity since snapshot.
func (l *christmasLounge) turnOnPcts(snapshot int, entity string) []float64 {
	var pcts []float64
	for _, c := range filterServiceCalls(l.server.GetServiceCallsSince(snapshot), "light", "turn_on") {
		if c.ServiceData["entity_id"] == entity {
			pct, _ := c.ServiceData["brightness_pct"].(float64)
			pcts = append(pcts, pct)
		}
	}
	return pcts
}

// assertCurveDrives checks that since snapshot the lux curve sent the cans and the strip pct.
func (l *christmasLounge) assertCurveDrives(t *testing.T, snapshot int, pct float64) {
	t.Helper()
	waitForServiceCallQuiescenceSince(t, l.server, snapshot, 200*time.Millisecond)
	assert.Equal(t, []float64{pct}, l.turnOnPcts(snapshot, exampleLoungeCans), "the lux curve drives the cans")
	assert.Equal(t, []float64{pct}, l.turnOnPcts(snapshot, exampleLoungeStrip), "the strip follows the cans")
	assert.Equal(t, "off", l.server.GetState("input_boolean.lux_hold_example_lounge").State)
}

func TestScenario_UserStory_ChristmasRoomSceneIncludesLuxCans(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, accentGroup, leaveEntity, leaveValue string
		accentAfter                                []string
	}{
		{"mode turns off", "Example Lounge Accent", "input_boolean.christmas", "off",
			[]string{"scene.example_lounge_accent_evening"}},
		{"phase without a room scene", "Example Lounge Accent", "input_text.day_phase", "night",
			[]string{"scene.example_lounge_accent_night"}},
		{"room with no accent group", "", "input_boolean.christmas", "off", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			t.Log("GIVEN: Daylight is enough, so the last lux command turned the cans off")
			l := newChristmasLounge(t, tt.accentGroup, "off", "off", "500")
			require.Contains(t, l.lux().Decision, "off")

			t.Log("WHEN: Christmas mode turns on, the scene colors the cans, and it gets dark outside")
			snapshot := l.server.ServiceCallCount()
			l.set("input_boolean.christmas", "on", nil)
			l.reportSceneColor()
			l.tick(t, "0", 0)

			t.Log("THEN: The scene keeps the whole room, with no lux command and no hold")
			l.assertSceneOwnsRoom(t, snapshot)

			t.Log("WHEN: The room's Christmas scene no longer applies")
			snapshot = l.server.ServiceCallCount()
			l.set(tt.leaveEntity, tt.leaveValue, nil)

			t.Log("THEN: Only the accent scene is recalled, and the cans turn white although their brightness matches")
			waitForServiceCallQuiescenceSince(t, l.server, snapshot, 200*time.Millisecond)
			assert.Equal(t, tt.accentAfter, sceneCallsSince(l.server, snapshot))
			var calls []ServiceCall
			for _, c := range filterServiceCalls(l.server.GetServiceCallsSince(snapshot), "light", "turn_on") {
				if c.ServiceData["entity_id"] == exampleLoungeCans {
					calls = append(calls, c)
				}
			}
			require.Len(t, calls, 1)
			assert.EqualValues(t, 50, calls[0].ServiceData["brightness_pct"])
			assert.EqualValues(t, 3000, calls[0].ServiceData["color_temp_kelvin"])
			assert.Equal(t, []float64{50}, l.turnOnPcts(snapshot, exampleLoungeStrip), "the strip follows the cans again")
		})
	}
}

func TestScenario_UserStory_ChristmasRoomSceneAfterTVStops(t *testing.T) {
	t.Parallel()
	for name, tvAtStart := range map[string]string{"TV starts later": "off", "app starts while the TV plays": "on"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Log("GIVEN: Christmas mode is on, it is dark, and the TV has the room")
			l := newChristmasLounge(t, "Example Lounge Accent", tvAtStart, "on", "0")
			l.set("input_boolean.tv_playing", "on", nil)

			t.Log("WHEN: The TV stops")
			snapshot := l.server.ServiceCallCount()
			l.set("input_boolean.tv_playing", "off", nil)
			l.reportSceneColor()
			l.tick(t, "10", 10)

			t.Log("THEN: The room gets its Christmas scene and the cans stay off the curve, with no hold")
			l.assertSceneOwnsRoom(t, snapshot)
		})
	}
}

func TestScenario_UserStory_ChristmasRoomSceneAtStartup(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: Christmas mode is on, it is dark, and the room's Christmas scene exists")
	t.Log("WHEN: The app starts, with no room event")
	l := newChristmasLounge(t, "Example Lounge Accent", "off", "on", "0")

	t.Log("THEN: The app recalls the room's Christmas scene, then the accent scene, and the curve sends nothing")
	l.assertSceneOwnsRoom(t, l.started)

	t.Log("WHEN: The scene colors the cans and the next tick runs")
	snapshot := l.server.ServiceCallCount()
	l.reportSceneColor()
	l.tick(t, "10", 10)

	t.Log("THEN: The scene keeps the room: no recall, no light command, no hold")
	l.assertOnlyScenes(t, snapshot, nil)
}

func TestScenario_UserStory_ChristmasRoomSceneAfterHueRecovers(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: It is dark, the curve drives the cans and the strip, and the room's Christmas scene is unavailable")
	l := newChristmasLounge(t, "Example Lounge Accent", "off", "off", "0", func(s *MockHAServer) {
		s.SetState(exampleLoungeRoomScene, "unavailable", map[string]interface{}{})
	})
	l.assertCurveDrives(t, l.started, 50)

	t.Log("WHEN: Christmas mode turns on while the room's scene is unavailable, and daylight changes")
	snapshot := l.server.ServiceCallCount()
	l.set("input_boolean.christmas", "on", nil)
	l.tick(t, "20", 20)

	t.Log("THEN: Only the accent scene is recalled, and the curve keeps the cans and the strip")
	l.assertCurveDrives(t, snapshot, 30)
	assert.Equal(t, []string{exampleLoungeAccentScene}, sceneCallsSince(l.server, snapshot))

	t.Log("WHEN: The scene comes back with no room event, and a tick runs")
	snapshot = l.server.ServiceCallCount()
	l.server.SetState(exampleLoungeRoomScene, "2026-01-01T00:00:00+00:00", map[string]interface{}{})
	l.tick(t, "0", 0)

	t.Log("THEN: The tick recalls the room's Christmas scene, then the accent scene, and sends no light command")
	l.assertSceneOwnsRoom(t, snapshot)

	t.Log("WHEN: The scene colors the cans and the next tick runs")
	snapshot = l.server.ServiceCallCount()
	l.reportSceneColor()
	l.tick(t, "10", 10)

	t.Log("THEN: The scene keeps the room")
	l.assertOnlyScenes(t, snapshot, nil)
}

func TestScenario_UserStory_ChristmasRoomSceneRejected(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: It is dark, the curve drives the cans and the strip, and Home Assistant rejects the room's scene")
	var recovered atomic.Bool
	l := newChristmasLounge(t, "Example Lounge Accent", "off", "off", "0", func(s *MockHAServer) {
		s.SetServiceResponder("scene", "turn_on", func(call ServiceCall) (interface{}, error) {
			if call.ServiceData["entity_id"] == exampleLoungeRoomScene && !recovered.Load() {
				return nil, errors.New("scene rejected")
			}
			return nil, nil
		})
	})
	l.assertCurveDrives(t, l.started, 50)

	t.Log("WHEN: Christmas mode turns on")
	snapshot := l.server.ServiceCallCount()
	l.set("input_boolean.christmas", "on", nil)

	t.Log("THEN: The accent scene is still recalled after the rejected room scene")
	waitForServiceCallQuiescenceSince(t, l.server, snapshot, 200*time.Millisecond)
	assert.Equal(t, []string{exampleLoungeRoomScene, exampleLoungeAccentScene}, sceneCallsSince(l.server, snapshot))

	t.Log("WHEN: Daylight changes and a tick runs")
	snapshot = l.server.ServiceCallCount()
	l.tick(t, "20", 20)

	t.Log("THEN: The curve still drives the cans and the strip, and the tick does not retry the rejected scene")
	l.assertCurveDrives(t, snapshot, 30)
	assert.Empty(t, sceneCallsSince(l.server, snapshot))

	t.Log("WHEN: Hue accepts recalls again without a scene state change or another room event")
	recovered.Store(true)
	snapshot = l.server.ServiceCallCount()
	l.tick(t, "30", 30)

	t.Log("THEN: A later tick recalls the scene and gives it the room")
	l.assertSceneOwnsRoom(t, snapshot)
}

func TestScenario_UserStory_ChristmasRoomSceneCanceledDuringReconnect(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: The curve drives the room and its Christmas scene recall will wait to retry")
	var disconnected atomic.Bool
	var failedRecalls atomic.Int32
	accentResponse := make(chan struct{})
	var releaseAccent sync.Once
	release := func() { releaseAccent.Do(func() { close(accentResponse) }) }
	defer release()
	l := newChristmasLounge(t, "Example Lounge Accent", "off", "off", "0", func(s *MockHAServer) {
		s.SetServiceResponder("scene", "turn_on", func(call ServiceCall) (interface{}, error) {
			if call.ServiceData["entity_id"] == exampleLoungeRoomScene && disconnected.Load() {
				failedRecalls.Add(1)
				return nil, errors.New("not connected")
			}
			// Let the scene recover before the replacement evaluation reaches its lux fallback.
			if call.ServiceData["entity_id"] == exampleLoungeAccentScene {
				<-accentResponse
			}
			return nil, nil
		})
	})
	l.assertCurveDrives(t, l.started, 50)
	disconnected.Store(true)
	l.server.SetState("input_boolean.christmas", "on", nil)
	waitForCondition(t, func() bool { return failedRecalls.Load() > 0 }, "the recall enters service retry")

	t.Log("WHEN: A sun event supersedes the pending recall while Hue reports the scene unavailable")
	l.server.SetState(exampleLoungeRoomScene, "unavailable", nil)
	waitForCondition(t, func() bool {
		state, err := l.client.GetState(exampleLoungeRoomScene)
		return err == nil && state != nil && state.State == "unavailable"
	}, "the client observes the unavailable scene")
	snapshot := l.server.ServiceCallCount()
	l.server.SetState("input_text.sun_event", "sunset", nil)
	waitForCondition(t, func() bool {
		return slices.Contains(sceneCallsSince(l.server, snapshot), exampleLoungeAccentScene)
	}, "the superseding evaluation recalls the accent fallback")

	t.Log("WHEN: Hue recovers before the next tick, without another room event")
	disconnected.Store(false)
	l.server.SetState(exampleLoungeRoomScene, "2026-01-01T00:00:00+00:00", nil)
	waitForCondition(t, func() bool {
		state, err := l.client.GetState(exampleLoungeRoomScene)
		return err == nil && state != nil && state.State != "unavailable"
	}, "the client observes that the same scene is available again")

	snapshot = l.server.ServiceCallCount()
	release()
	t.Log("THEN: The canceled recall releases the room, and a later tick can recall the scene")
	l.assertCurveDrives(t, snapshot, 50)
	snapshot = l.server.ServiceCallCount()
	l.tick(t, "20", 20)
	l.assertCurveDrives(t, snapshot, 30)
	assert.Empty(t, sceneCallsSince(l.server, snapshot))

	snapshot = l.server.ServiceCallCount()
	l.tick(t, "30", 30)
	l.assertSceneOwnsRoom(t, snapshot)
}

func TestScenario_UserStory_ChristmasRoomSceneCancelsPendingLuxWrites(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{"cans": exampleLoungeCans, "strip": exampleLoungeStrip} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var failing, recalled atomic.Bool
			var attempts, landed atomic.Int32
			l := newChristmasLounge(t, "Example Lounge Accent", "off", "off", "0", func(s *MockHAServer) {
				s.SetServiceResponder("light", "turn_on", func(call ServiceCall) (interface{}, error) {
					if call.ServiceData["entity_id"] != target {
						return nil, nil
					}
					if failing.Load() {
						attempts.Add(1)
						return nil, errors.New("not connected")
					}
					if recalled.Load() {
						landed.Add(1)
					}
					return nil, nil
				})
				s.SetServiceResponder("scene", "turn_on", func(call ServiceCall) (interface{}, error) {
					if call.ServiceData["entity_id"] == exampleLoungeRoomScene {
						recalled.Store(true)
						failing.Store(false) // the connection is back
					}
					return nil, nil
				})
			})
			l.assertCurveDrives(t, l.started, 50)

			t.Log("GIVEN: Daylight changes, and the new lux write to the " + name + " fails while the connection is down")
			failing.Store(true)
			l.server.SetState("sensor.example_outdoor_lux", "20", nil)
			l.client.WaitForHandlers()
			l.clock.AdvanceAndProcess(6 * time.Minute)
			waitForCondition(t, func() bool { return attempts.Load() > 0 }, "the write fails and waits to retry")

			t.Log("WHEN: The connection returns and Christmas mode turns on, so the room recalls its scene")
			l.set("input_boolean.christmas", "on", nil)
			waitForCondition(t, recalled.Load, "the room's Christmas scene is recalled")

			t.Log("THEN: The pending write never lands after the recall, and the next tick sends nothing")
			snapshot := l.server.ServiceCallCount()
			l.tick(t, "30", 30) // the loop reaches this tick only after the pending write has ended
			assert.Zero(t, landed.Load(), "a retried lux write must not overwrite the recalled scene")
			l.assertOnlyScenes(t, snapshot, nil)
		})
	}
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
