package integration

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

func TestScenario_LightingAllNight(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	const alcove = "light.alcove_alcove_alcove_ceiling"
	const hallTop = "light.back_hall_top"
	const cans = "light.living_cans"
	server.SetRegistries([]map[string]interface{}{
		{"entity_id": alcove, "area_id": "living"},
		{"entity_id": cans, "area_id": "living"},
		{"entity_id": hallTop, "area_id": "back_hall"},
		{"entity_id": "light.example_hall_down", "area_id": "back_hall"},
	}, nil)
	config, err := lighting.LoadConfig(filepath.Join(repoConfigDir, "hue_config.yaml"))
	require.NoError(t, err)
	config.Rooms = slices.DeleteFunc(config.Rooms, func(room lighting.RoomConfig) bool {
		return room.HueGroup != "Living" && room.HueGroup != "Back Hall"
	})
	config.LuxCurve.Points = []lighting.LuxCurvePoint{
		{Anchor: "test.start", Lux: 80, Kelvin: 3000}, {Anchor: "test.end", Lux: 80, Kelvin: 3000},
	}
	config.LuxCurve.TickSeconds = 3600
	now := time.Date(2026, 1, 1, 22, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(now)
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		if anchor == "test.start" {
			return now.Add(-time.Hour), true
		}
		return now.Add(time.Hour), anchor == "test.end"
	})

	t.Log("GIVEN: someone is home and awake before scheduled night")
	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	require.NoError(t, stateManager.SetBool("isAnyoneHomeAndAwake", true))
	require.NoError(t, stateManager.SetString("dayPhase", "winddown"))
	require.NoError(t, manager.Start())
	defer manager.Stop()
	waitForServiceCallWithEntitySince(t, server, 0, "light", "turn_on", cans)
	waitForServiceCallQuiescenceSince(t, server, 0, 200*time.Millisecond)

	checkNightLights := func(since int, wantOn bool) {
		t.Helper()
		lit := map[string]bool{}
		for _, call := range server.GetServiceCallsSince(since) {
			if call.Domain != "light" {
				continue
			}
			if call.Service == "turn_off" {
				require.Nil(t, call.ServiceData["area_id"], "area turn-offs must exclude night lights")
			}
			for _, entity := range []string{alcove, hallTop} {
				if slices.Contains(serviceEntities(call), entity) {
					require.Equal(t, "turn_on", call.Service, "night lights must never turn off overnight")
					brightness, ok := call.ServiceData["brightness"].(float64)
					require.True(t, ok && brightness > 0 && brightness <= 3, "night brightness must be about 1%% or less")
					require.NotContains(t, call.ServiceData, "color_temp_kelvin")
					lit[entity] = true
				}
			}
		}
		if wantOn {
			require.True(t, lit[alcove] && lit[hallTop], "both lights must turn on at the minimum")
		}
	}

	t.Log("WHEN: night starts while someone is still awake")
	snapshot := server.ServiceCallCount()
	require.NoError(t, stateManager.SetString("dayPhase", "night"))
	waitForServiceCallWithEntitySince(t, server, snapshot, "light", "turn_on", hallTop)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	t.Log("THEN: both night lights take the minimum, even while the living cans run")
	checkNightLights(snapshot, true)
	followedCurve := false
	for _, call := range filterServiceCalls(server.GetServiceCallsSince(0)[:snapshot], "light", "turn_on") {
		if call.ServiceData["entity_id"] == alcove {
			require.Positive(t, call.ServiceData["brightness_pct"])
			require.NotContains(t, call.ServiceData, "color_temp_kelvin")
			followedCurve = true
		}
	}
	require.True(t, followedCurve, "before night the alcove should run as a brightness-only lux follower")

	t.Log("WHEN: someone brightens the room before going to sleep")
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetBool("isBrightMode", true))
	waitForServiceCallWithEntitySince(t, server, snapshot, "light", "turn_on", cans)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	checkNightLights(snapshot, false)

	t.Log("WHEN: two minutes later, everyone goes to sleep")
	mockClock.Advance(2 * time.Minute)
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetBool("isAnyoneHomeAndAwake", false))
	waitForServiceCallSince(t, server, snapshot, "light", "turn_off", "other room lights turn off at bedtime")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	checkNightLights(snapshot, false)
	require.NoError(t, stateManager.SetBool("isBrightMode", false))

	t.Log("WHEN: three minutes later, nobody is home and lighting re-evaluates")
	mockClock.Advance(3 * time.Minute)
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetBool("isAnyoneHome", false))
	require.NoError(t, stateManager.SetString("sunevent", "night"))
	waitForServiceCallSince(t, server, snapshot, "light", "turn_off", "other room lights can still turn off")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	checkNightLights(snapshot, false)

	t.Log("THEN: at morning, both night lights are released and normal lux control can resume")
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetString("dayPhase", "morning"))
	waitForCondition(t, func() bool {
		for _, call := range filterServiceCalls(server.GetServiceCallsSince(snapshot), "light", "turn_off") {
			if slices.Contains(serviceEntities(call), alcove) && slices.Contains(serviceEntities(call), hallTop) {
				return true
			}
		}
		return false
	}, "both night lights should be released")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetBool("isAnyoneHomeAndAwake", true))
	waitForServiceCallWithEntitySince(t, server, snapshot, "light", "turn_on", alcove)
}
