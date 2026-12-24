package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/christmas"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/plugins/statetracking"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/lighthold"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenario_UserStory_DarkButAwake(t *testing.T) {
	t.Parallel()
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: Someone is home and awake, with the dark toggle still on after a restart")
	server.SetState("input_boolean.nick_home", "on", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	server.SetState("input_boolean.dark_but_awake", "on", nil)
	server.SetState("input_text.day_phase", "evening", nil)
	server.SetState("scene.example_den_evening", "ready", nil)
	server.SetState("scene.example_den_bright", "ready", nil)
	server.SetState("scene.example_den_dusk", "ready", nil)
	server.SetState("light.primary_suite", "on", nil)
	server.SetState("light.example_den_mixed_group", "on", map[string]interface{}{
		"entity_id": []string{"light.primary_suite", "light.example_den"},
	})
	holiday := []string{christmas.HolidayLightLabelID}
	server.SetRegistries([]map[string]interface{}{
		{"entity_id": "light.example_den", "area_id": "example_den"},
		{"entity_id": "light.example_den_tree", "area_id": "example_den", "labels": holiday},
		{"entity_id": "light.example_den_held", "area_id": "example_den"},
		{"entity_id": "light.example_den_mixed_group", "area_id": "example_den"},
		{"entity_id": "light.primary_suite", "area_id": "example_suite"},
		{"entity_id": "light.example_porch", "area_id": "example_porch"},
	}, nil)
	for _, id := range []string{"light.example_den", "light.example_den_tree", "light.example_den_held", "light.example_porch"} {
		server.SetState(id, "on", nil)
	}
	server.SetState("sensor.example_outdoor_lux", "0", nil)
	server.SetState("light.example_lounge_cans", "on", nil)
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetupComputedStateV2())

	logger := testlogger.New()
	sleepClock := clock.NewMockClock(time.Now())
	tracking := statetracking.NewManager(context.Background(), client, state, logger, false, nil, "", &alert.MockAlerter{})
	tracking.SetClock(sleepClock)
	require.NoError(t, tracking.Start())
	defer tracking.Stop()

	cfg := christmasTestConfig()
	cfg.Rooms = cfg.Rooms[:3]
	cfg.LuxCurve.TickSeconds = 1
	cfg.Rooms[0].DarkButAwake = true
	cfg.Rooms[0].HASSAreaID = "example_den"
	cfg.Rooms[2].DarkButAwake = true
	cfg.Rooms[2].LuxControl.TVRoom = true
	cfg.Rooms[2].LuxControl.DaylightFactor = 1
	for _, i := range []int{0, 2} {
		cfg.Rooms[i].Conditions = []lighting.LightingCondition{
			{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true},
			{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
		}
	}
	cfg.Rooms[2].Conditions = append([]lighting.LightingCondition{
		{Action: "skip", Variable: "isTVPlaying", Value: true},
	}, cfg.Rooms[2].Conditions...)
	holds := lighthold.NewHub()
	holds.Hold("light.example_den_held", "example safety automation", time.Now().Add(time.Hour))
	m := lighting.NewManager(context.Background(), client, state, cfg, logger, false, nil)
	m.SetLightHolds(holds)
	now := time.Now()
	m.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		switch anchor {
		case "test.start":
			return now.Add(-time.Hour), true
		case "test.end":
			return now.Add(time.Hour), true
		}
		return time.Time{}, false
	})
	snapshot := server.ServiceCallCount()
	require.NoError(t, m.Start())
	defer m.Stop()

	t.Log("THEN: The common room, holiday lights and area-less lux room go dark")
	turnedOff := func(id, area string) bool {
		return len(lightCallsCovering(server, snapshot, "turn_off", id, area, false)) > 0
	}
	waitForCondition(t, func() bool {
		return turnedOff("light.example_den", "example_den") &&
			turnedOff("light.example_den_tree", "example_den") && turnedOff("light.example_lounge_cans", "")
	}, "dark mode turns off selected lights")
	for _, id := range []string{"light.example_den_held", "light.example_den_mixed_group"} {
		assert.False(t, turnedOff(id, "example_den"), id)
	}
	assert.False(t, turnedOff("light.primary_suite", "example_suite"))
	assert.False(t, turnedOff("light.example_porch", "example_porch"))
	assert.False(t, mustGetBool(t, state, "isMasterAsleep"))
	assert.True(t, mustGetBool(t, state, "isAnyoneHome"))
	assert.Equal(t, true, m.GetShadowState().Inputs.Current["isDarkButAwake"])

	t.Log("WHEN: Bright, Christmas, and a phase change arrive while dark mode is on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.bright", "on", nil)
	server.SetState("input_boolean.christmas", "on", nil)
	server.SetState("input_text.day_phase", "dusk", nil)
	server.SetState("light.example_den", "off", nil)
	server.SetState("light.example_den", "on", nil)
	waitForCondition(t, func() bool {
		return m.GetShadowState().Outputs.Rooms["Example Den"].ActionType == "suppressed"
	}, "shadow state records why the phase change did not recall a scene")
	waitForServiceCallQuiescenceSince(t, server, snapshot, time.Second)
	assert.Empty(t, sceneCallsSince(server, snapshot))
	assert.Empty(t, lightCallsCovering(server, snapshot, "turn_on", "light.example_den_tree", "example_den", false))
	waitForCondition(t, func() bool {
		return m.GetShadowState().Outputs.LuxControl["Example Lounge"].Decision == "Dark but awake suppressed lux control"
	}, "a lux tick reports the suppression")
	assert.Empty(t, cansTurnOnPcts(server, snapshot, "light.example_lounge_cans"))
	assert.False(t, turnedOff("light.example_den", "example_den"), "manual on should stay on")

	t.Log("WHEN: Playback starts and the ambient light changes while Dark but awake is on")
	require.NoError(t, state.SetBool("isTVPlaying", true))
	waitForCondition(t, func() bool {
		brightness, err := state.GetNumber("tvRoomBrightnessPct")
		return err == nil && brightness == 50
	}, "the TV receives calibrated brightness while room lighting is suppressed")
	server.SetState("sensor.example_outdoor_lux", "100", nil)
	waitForCondition(t, func() bool {
		brightness, err := state.GetNumber("tvRoomBrightnessPct")
		return err == nil && brightness < 50
	}, "the TV brightness follows ambient changes during playback")
	assert.Empty(t, cansTurnOnPcts(server, snapshot, "light.example_lounge_cans"))
	require.NoError(t, state.SetBool("isTVPlaying", false))

	t.Log("WHEN: Dark but awake is switched off")
	server.SetState("input_boolean.dark_but_awake", "off", nil)
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot), "scene.example_den_bright")
	}, "the current mode is applied on exit")

	t.Log("WHEN: Lighting Reset is triggered while dark mode is on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.dark_but_awake", "on", nil)
	waitForCondition(t, func() bool { return turnedOff("light.example_den", "example_den") }, "dark mode reenters")
	server.SetState("input_boolean.lighting_reset", "on", nil)
	waitForBoolState(t, state, "isDarkButAwake", false, "Reset clears the dark toggle")
	waitForBoolState(t, state, "isBrightMode", false, "Reset clears Bright mode")
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot), "scene.example_den_dusk")
	}, "Reset restores the current phase")

	t.Log("WHEN: The house goes away and the dark toggle is switched off")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.dark_but_awake", "on", nil)
	waitForCondition(t, func() bool { return turnedOff("light.example_den", "example_den") }, "dark mode reenters")
	snapshot = server.ServiceCallCount()
	// Use the authoritative, debounced presence output at the end of departure.
	require.NoError(t, state.SetBool("isAnyoneHome", false))
	server.SetState("input_boolean.dark_but_awake", "off", nil)
	waitForBoolState(t, state, "isDarkButAwake", false, "the toggle clears while away")
	waitForServiceCallQuiescenceSince(t, server, snapshot, time.Second)
	assert.Empty(t, sceneCallsSince(server, snapshot))
	assert.Empty(t, cansTurnOnPcts(server, snapshot, "light.example_lounge_cans"))
	require.NoError(t, state.SetBool("isAnyoneHome", true))
	waitForBoolState(t, state, "isAnyoneHomeAndAwake", true, "someone has returned awake")

	t.Log("WHEN: The primary suite is turned off while dark mode is on")
	snapshot = server.ServiceCallCount()
	server.SetState("input_boolean.dark_but_awake", "on", nil)
	waitForCondition(t, func() bool { return turnedOff("light.example_den", "example_den") }, "dark mode reenters")
	snapshot = server.ServiceCallCount()
	server.SetState("light.primary_suite", "off", nil)
	waitForCondition(t, func() bool {
		return tracking.GetShadowState().Outputs.TimerStates.SleepDetectionActive
	}, "primary suite off starts the ordinary sleep timer")
	sleepClock.Advance(59 * time.Second)
	assert.False(t, mustGetBool(t, state, "isMasterAsleep"))
	assert.True(t, mustGetBool(t, state, "isDarkButAwake"))
	sleepClock.Advance(time.Second)
	waitForBoolState(t, state, "isMasterAsleep", true, "sleep is detected at one minute")
	waitForBoolState(t, state, "isDarkButAwake", false, "detected sleep clears the dark toggle")
	waitForServiceCallQuiescenceSince(t, server, snapshot, time.Second)
	assert.Empty(t, sceneCallsSince(server, snapshot))
	assert.Empty(t, cansTurnOnPcts(server, snapshot, "light.example_lounge_cans"))

	t.Log("WHEN: Early wake activates while the primary suite is still asleep")
	server.SetState("input_boolean.early_wake_active", "on", nil)
	waitForCondition(t, func() bool {
		return containsAll(sceneCallsSince(server, snapshot), "scene.example_den_dusk")
	}, "the ordinary wake latch can restore common-area lighting")
	assert.True(t, mustGetBool(t, state, "isMasterAsleep"))
}
