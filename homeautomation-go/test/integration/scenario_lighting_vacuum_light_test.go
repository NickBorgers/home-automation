package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Story: "While everybody is asleep, or nobody is home, light the room the robot vacuum drives through, so the
// indoor cameras can see. Turn the light off again when the robot has gone."
//
// Invariants:
//   - The light turns on once when the robot comes into one of the room's areas. It stays on, without a new
//     command, while the robot moves between them.
//   - It turns off when the robot leaves, and only the vacuum lights turn off.
//   - It does nothing in daylight, or in a room that is on.
//   - Another turn-off of the room does not cover the vacuum light while the robot is near.
func TestScenario_LightingVacuumLight(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	server.SetRegistries([]map[string]interface{}{
		{"entity_id": "light.example_can_a", "area_id": "example_den"},
		{"entity_id": "light.example_can_b", "area_id": "example_den"},
	}, nil)
	server.SetState("scene.example_den_morning", "scening", map[string]interface{}{
		"entity_id": []string{"light.example_can_b"},
	})
	config := &lighting.HueConfig{Rooms: []lighting.RoomConfig{{
		HueGroup: "Example Den", HASSAreaID: "example_den",
		Conditions: []lighting.LightingCondition{
			{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
			{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true},
		},
		AwayNightLight: &lighting.AwayNightLightConfig{Lights: []string{"light.example_can_a"}, BrightnessPct: 1},
		VacuumLight: &lighting.VacuumLightConfig{
			Areas: []string{"den", "nook"}, Lights: []string{"light.example_can_a", "light.example_lamp"},
			BrightnessPct: 25, Kelvin: 3000,
		},
	}}}
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetDebounceDelay(0)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	robot := func(area string) {
		t.Helper()
		require.NoError(t, stateManager.SetString("robotVacuumArea", area))
	}
	lightCalls := func(since int) []ServiceCall {
		return append(filterServiceCalls(server.GetServiceCallsSince(since), "light", "turn_on"),
			filterServiceCalls(server.GetServiceCallsSince(since), "light", "turn_off")...)
	}
	quiet := func(since int, why string) {
		t.Helper()
		time.Sleep(300 * time.Millisecond)
		assert.Empty(t, lightCalls(since), why)
	}

	t.Log("GIVEN: everybody is home and asleep, and it is dark")
	server.SetState("light.example_can_a", "off", nil)
	server.SetState("light.example_lamp", "on", nil)
	server.SetState("input_text.day_phase", "night", nil)
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.anyone_home_and_awake", "off", nil)
	server.SetState("input_boolean.dark_outside", "on", nil)
	waitForProcessing(t, stateManager)

	t.Log("WHEN: the robot drives in a far area, THEN: nothing happens")
	snap := server.ServiceCallCount()
	robot("attic")
	quiet(snap, "the robot is not near this room")

	t.Log("WHEN: the robot comes near, THEN: the vacuum light turns on")
	robot("nook")
	waitForServiceCallSince(t, server, snap, "light", "turn_on", "the vacuum light should turn on")
	assertNightLightOn(t, server.GetServiceCallsSince(snap), "light.example_can_a", 25, 3000)
	for _, call := range filterServiceCalls(server.GetServiceCallsSince(snap), "light", "turn_on") {
		assert.NotContains(t, serviceEntities(call), "light.example_lamp", "arrival leaves the manually lit lamp alone")
	}
	assert.Empty(t, filterServiceCalls(server.GetServiceCallsSince(snap), "light", "turn_off"))

	t.Log("WHEN: it moves between the room's areas, THEN: no new command")
	snap = server.ServiceCallCount()
	robot("den")
	quiet(snap, "the light is on already")

	server.SetState("light.example_can_a", "on", nil)
	t.Log("WHEN: the room is turned off again, THEN: the vacuum light stays on")
	server.SetState("input_text.day_phase", "morning", nil)
	waitForServiceCallSince(t, server, snap, "light", "turn_off", "the room's other lights turn off")
	assertTurnOffCovers(t, server.GetServiceCallsSince(snap), "light.example_can_a", false)
	waitForServiceCallSince(t, server, snap, "light", "turn_on", "the vacuum light is set again")
	assertNightLightOn(t, server.GetServiceCallsSince(snap), "light.example_can_a", 25, 3000)
	for _, call := range filterServiceCalls(server.GetServiceCallsSince(snap), "light", "turn_on") {
		assert.NotContains(t, serviceEntities(call), "light.example_lamp", "do not dim a manually lit lamp")
	}

	t.Log("WHEN: the robot docks, THEN: only the vacuum light turns off")
	time.Sleep(200 * time.Millisecond)
	snap = server.ServiceCallCount()
	robot("")
	waitForServiceCallSince(t, server, snap, "light", "turn_off", "the vacuum light should turn off")
	off := filterServiceCalls(server.GetServiceCallsSince(snap), "light", "turn_off")
	require.Len(t, off, 1)
	assert.Equal(t, []string{"light.example_can_a"}, serviceEntities(off[0]))

	t.Log("WHEN: nobody is home, THEN: the light goes to the vacuum level and back to the away level")
	server.SetState("input_boolean.anyone_home", "off", nil)
	waitForProcessing(t, stateManager)
	time.Sleep(200 * time.Millisecond)
	snap = server.ServiceCallCount()
	robot("den")
	waitForServiceCallSince(t, server, snap, "light", "turn_on", "the vacuum light should turn on")
	assertNightLightOn(t, server.GetServiceCallsSince(snap), "light.example_can_a", 25, 3000)
	snap = server.ServiceCallCount()
	robot("")
	waitForServiceCallSince(t, server, snap, "light", "turn_on", "the away night light comes back")
	on := filterServiceCalls(server.GetServiceCallsSince(snap), "light", "turn_on")
	assert.EqualValues(t, 1, on[0].ServiceData["brightness_pct"])

	t.Log("WHEN: it is light outside, THEN: the robot changes nothing")
	server.SetState("input_boolean.dark_outside", "off", nil)
	waitForProcessing(t, stateManager)
	time.Sleep(200 * time.Millisecond)
	snap = server.ServiceCallCount()
	robot("den")
	quiet(snap, "daylight is enough")

	t.Log("WHEN: people are up and the room is on, THEN: the robot changes nothing")
	robot("")
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.anyone_home_and_awake", "on", nil)
	server.SetState("input_boolean.dark_outside", "on", nil)
	waitForProcessing(t, stateManager)
	time.Sleep(300 * time.Millisecond)
	snap = server.ServiceCallCount()
	robot("den")
	quiet(snap, "the room's own lights are on")
	robot("")
	quiet(snap, "the robot leaving must not turn off a room that is on")

	t.Log("GIVEN: the room turns off and the robot lights a light that the room scene omits")
	snap = server.ServiceCallCount()
	server.SetState("input_boolean.anyone_home_and_awake", "off", nil)
	waitForServiceCallSince(t, server, snap, "light", "turn_off", "the room turns off")
	server.SetState("light.example_can_a", "off", nil)
	waitForProcessing(t, stateManager)
	snap = server.ServiceCallCount()
	robot("den")
	waitForServiceCallSince(t, server, snap, "light", "turn_on", "the vacuum light should turn on")
	assertNightLightOn(t, server.GetServiceCallsSince(snap), "light.example_can_a", 25, 3000)

	t.Log("WHEN: the room turns on, THEN: the vacuum light turns off before the scene runs")
	snap = server.ServiceCallCount()
	server.SetState("input_boolean.anyone_home_and_awake", "on", nil)
	waitForServiceCallSince(t, server, snap, "scene", "turn_on", "the room's morning scene runs")
	calls := server.GetServiceCallsSince(snap)
	if assert.Len(t, calls, 2, "the vacuum light must turn off before the scene runs") {
		assert.Equal(t, "light", calls[0].Domain)
		assert.Equal(t, "turn_off", calls[0].Service)
		assert.Equal(t, []string{"light.example_can_a"}, serviceEntities(calls[0]))
		assert.Equal(t, "scene", calls[1].Domain)
		assert.Equal(t, "turn_on", calls[1].Service)
		assert.Equal(t, []string{"scene.example_den_morning"}, serviceEntities(calls[1]))
	}

	t.Log("WHEN: the robot docks after the scene runs, THEN: the room stays on")
	snap = server.ServiceCallCount()
	robot("")
	quiet(snap, "docking must not turn off the room after the scene runs")
}
