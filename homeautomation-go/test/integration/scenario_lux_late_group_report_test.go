package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/require"
)

func TestScenario_LuxRestartDuringFade(t *testing.T) {
	for _, test := range []struct {
		name string
		user *testutil.StateContext
	}{
		{name: "delayed report"},
		{name: "user adjustment", user: &testutil.StateContext{ID: "slider", UserID: "example-user"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const cans = "light.example_group"
			const helper = "input_boolean.lux_hold_example_room"
			const occupied = "isFrontOfHousePersonPresent"
			f := newLuxHoldFixture(t)
			room := &f.config.Rooms[0]
			room.HueGroup = "Example Room"
			room.LuxControl.Cans = cans
			room.LuxControl.FollowerLights = nil
			room.LuxControl.PresenceOverride = &lighting.LuxPresenceOverride{
				Variable: occupied, Phases: []string{"morning"}, BrightnessMultiplierPct: 152,
			}
			for index := range f.config.LuxCurve.Points {
				f.config.LuxCurve.Points[index].Lux = 50
			}
			members := []string{"light.example_one", "light.example_two", "light.example_three"}
			report := func(entity string, pct float64, ctx *testutil.StateContext) {
				attrs := map[string]interface{}{"brightness": pct * 255 / 100, "color_temp_kelvin": 3000}
				if entity == cans {
					attrs["entity_id"] = members
				}
				f.server.SetStateAt(entity, "on", attrs, ctx, f.clock.Now())
				require.Eventually(t, func() bool {
					state, err := f.client.GetState(entity)
					return err == nil && state != nil && state.Attributes["brightness"] == attrs["brightness"]
				}, time.Second, time.Millisecond)
				f.client.WaitForHandlers()
			}
			checkCommand := func(count, pct, transition int) {
				t.Helper()
				require.Eventually(t, func() bool {
					return len(filterServiceCalls(f.server.GetServiceCalls(), "light", "turn_on")) == count
				}, time.Second, 10*time.Millisecond)
				call := filterServiceCalls(f.server.GetServiceCalls(), "light", "turn_on")[count-1]
				require.Equal(t, cans, call.ServiceData["entity_id"])
				require.EqualValues(t, pct, call.ServiceData["brightness_pct"])
				require.EqualValues(t, transition, call.ServiceData["transition"])
			}

			t.Log("GIVEN: a restarted controller dims the group again before the first fade ends")
			f.server.SetState(helper, "off", nil)
			require.NoError(t, f.stateManager.SetString("dayPhase", "morning"))
			require.NoError(t, f.stateManager.SetBool(occupied, true))
			for _, member := range members {
				report(member, 94, nil)
			}
			report(cans, 94, nil)
			first := f.start()
			t.Cleanup(first.Stop)
			checkCommand(1, 76, 60)
			f.clock.AdvanceAndProcess(2 * time.Second)
			first.Stop()
			require.NoError(t, f.stateManager.SetBool(occupied, false))
			for _, member := range members {
				report(member, 74, nil)
			}
			report(cans, 74, nil)
			second := f.start()
			defer second.Stop()
			checkCommand(2, 50, 60)

			t.Log("WHEN: one member reports an outlying level before the group reports mixed levels")
			f.clock.AdvanceAndProcess(13 * time.Second)
			report(members[0], 91, test.user)
			f.clock.AdvanceAndProcess(23 * time.Second)
			report(members[1], 56, nil)
			report(members[2], 48, nil)
			report(cans, 65, nil)
			require.Eventually(t, func() bool {
				return f.logs.FilterMessageSnippet("reading the cans again before holding").Len() == 1
			}, time.Second, 10*time.Millisecond)
			f.clock.AdvanceAndProcess(4 * time.Second)
			require.NoError(t, f.stateManager.SetBool(occupied, true))
			f.clock.AdvanceAndProcess(time.Second)
			if test.user != nil {
				t.Log("THEN: a report attributed to a user still holds the room")
				require.Equal(t, "on", f.server.GetState(helper).State)
				return
			}

			t.Log("THEN: a delayed report cannot persist a hold; the target applies once the group settles")
			require.Equal(t, "off", f.server.GetState(helper).State)
			f.clock.AdvanceAndProcess(20 * time.Second)
			for _, member := range members {
				report(member, 50, nil)
			}
			report(cans, 50, nil)
			f.clock.AdvanceAndProcess(5 * time.Second)
			checkCommand(3, 76, 30)
			f.clock.AdvanceAndProcess(2 * time.Minute)
			require.Equal(t, "off", f.server.GetState(helper).State)
		})
	}
}

func TestScenario_LuxResetDuringFadeDoesNotHoldRoom(t *testing.T) {
	const cans = "light.example_group"
	const helper = "input_boolean.lux_hold_example_room"
	const occupied = "isFrontOfHousePersonPresent"
	f := newLuxHoldFixture(t)
	room := &f.config.Rooms[0]
	room.HueGroup = "Example Room"
	room.LuxControl.Cans = cans
	room.LuxControl.FollowerLights = nil
	room.LuxControl.PresenceOverride = &lighting.LuxPresenceOverride{
		Variable: occupied, Phases: []string{"night"}, BrightnessMultiplierPct: 200,
	}
	for index := range f.config.LuxCurve.Points {
		f.config.LuxCurve.Points[index].Lux = 65
	}
	members := []string{"light.example_one", "light.example_two", "light.example_three", "light.example_four",
		"light.example_five", "light.example_six", "light.example_seven"}
	report := func(entity string, pct float64, ctx *testutil.StateContext) {
		attrs := map[string]interface{}{"brightness": pct * 255 / 100, "color_temp_kelvin": 3000}
		if entity == cans {
			attrs["entity_id"] = members
		}
		f.server.SetStateAt(entity, "on", attrs, ctx, f.clock.Now())
		f.client.WaitForHandlers()
	}
	commands := func() []ServiceCall {
		return filterServiceCalls(f.server.GetServiceCalls(), "light", "turn_on")
	}
	checkCommand := func(count, pct, transition int) {
		t.Helper()
		require.Eventually(t, func() bool { return len(commands()) == count }, time.Second, 10*time.Millisecond)
		call := commands()[count-1]
		require.Equal(t, cans, call.ServiceData["entity_id"])
		require.EqualValues(t, pct, call.ServiceData["brightness_pct"])
		require.EqualValues(t, transition, call.ServiceData["transition"])
	}

	t.Log("GIVEN: occupancy starts a fade from the unoccupied level")
	require.NoError(t, f.stateManager.SetBool(occupied, false))
	f.server.SetState(helper, "off", nil)
	for _, member := range members {
		report(member, 65, nil)
	}
	report(cans, 65, nil)
	manager := f.start()
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl[room.HueGroup].Decision == "no change: below minimum step"
	}, time.Second, 10*time.Millisecond)
	require.NoError(t, f.stateManager.SetBool(occupied, true))
	checkCommand(1, 100, 30)

	t.Log("WHEN: Lighting Reset reissues the target partway through the fade")
	f.clock.AdvanceAndProcess(14 * time.Second)
	for _, member := range members {
		report(member, 94, nil)
	}
	report(cans, 94, nil)
	require.NoError(t, f.stateManager.SetBool("lightingReset", true))
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(100 * time.Millisecond)
		return len(commands()) >= 2
	}, time.Second, 10*time.Millisecond)
	checkCommand(2, 100, 30)

	t.Log("WHEN: two members report earlier levels, mixed with members already at the target")
	f.clock.AdvanceAndProcess(3 * time.Second)
	report(members[0], 70, nil)
	f.clock.AdvanceAndProcess(13 * time.Second)
	report(members[1], 84, nil)
	for _, member := range members[2:] {
		report(member, 100, nil)
	}
	report(cans, 93, nil)
	require.Eventually(t, func() bool {
		return f.logs.FilterMessageSnippet("reading the cans again before holding").Len() == 1
	}, time.Second, 10*time.Millisecond)
	f.clock.AdvanceAndProcess(5 * time.Second)
	t.Log("THEN: the confirming read must not persist a hold while the original fade explains the reports")
	require.Equal(t, "off", f.server.GetState(helper).State)

	f.clock.AdvanceAndProcess(10 * time.Second)
	for _, member := range members[:2] {
		report(member, 100, nil)
	}
	report(cans, 100, nil)
	f.clock.AdvanceAndProcess(5 * time.Second)
	t.Log("THEN: when occupancy clears, the lights resume the unoccupied target")
	require.NoError(t, f.stateManager.SetBool(occupied, false))
	checkCommand(3, 75, 60)
	f.clock.AdvanceAndProcess(2 * time.Minute)
	checkCommand(4, 65, 60)
	f.clock.AdvanceAndProcess(3 * time.Minute)
	require.Equal(t, "off", f.server.GetState(helper).State)
	require.Len(t, commands(), 4)

	t.Log("WHEN: someone sets a level outside the commanded fades, it still persists a hold")
	manual := &testutil.StateContext{ID: "example-change", UserID: "example-user"}
	for _, member := range members {
		report(member, 30, manual)
	}
	report(cans, 30, manual)
	require.Eventually(t, func() bool {
		return f.logs.FilterMessageSnippet("reading the cans again before holding").Len() == 2
	}, time.Second, 10*time.Millisecond)
	f.clock.AdvanceAndProcess(5 * time.Second)
	require.Equal(t, "on", f.server.GetState(helper).State)
}

// User story: "The lights fade on their own. I did not touch them, so the system must keep
// following the curve. When I do change them, it must leave them alone."
//
// Invariant: a single late brightness report from a light group, off the fade path, does not hold
// the room when a fresh read a few seconds later is back on the path. A change that stays off the
// path still holds the room.
func TestScenario_LuxLateGroupReportDoesNotHoldButManualChangeDoes(t *testing.T) {
	// GIVEN: the plugin faded the cans from 96% to 75% and the fade ended long ago
	t.Log("GIVEN: the plugin's fade to 75% ended two minutes ago")
	server, client, stateManager, baseCleanup := setupTest(t)
	defer baseCleanup()

	t0 := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: 75, Kelvin: 3000},
				{Anchor: "test.end", Lux: 75, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Living Room",
			Conditions: []lighting.LightingCondition{{
				Action: "on", Variable: "isAnyoneHome", Value: true,
			}},
			LuxControl: &lighting.LuxControlConfig{
				Mode:        lighting.LuxModeActive,
				Cans:        "light.living_cans",
				Calibrated:  true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("input_boolean.lux_hold_living_room", "off", nil)
	server.SetState("light.living_cans", "on", map[string]interface{}{"brightness": 245.0, "color_temp_kelvin": 3000.0})

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		anchors := map[string]time.Time{"test.start": t0.Add(-time.Hour), "test.end": t0.Add(time.Hour)}
		at, ok := anchors[anchor]
		return at, ok
	})
	require.NoError(t, manager.Start())
	defer manager.Stop()

	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) >= 1
	}, time.Second, 10*time.Millisecond, "the plugin fades the cans to 75%")
	report := func(brightness float64) {
		server.SetState("light.living_cans", "on", map[string]interface{}{"brightness": brightness, "color_temp_kelvin": 3000.0})
		client.WaitForHandlers()
	}
	report(191) // 75%, as commanded
	mockClock.AdvanceAndProcess(3 * time.Minute)
	held := func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Living Room"].Held
	}
	holdHelperTurnedOn := func() bool {
		for _, call := range filterServiceCalls(server.GetServiceCalls(), "input_boolean", "turn_on") {
			if call.ServiceData["entity_id"] == "input_boolean.lux_hold_living_room" {
				return true
			}
		}
		return false
	}

	// WHEN: one late report lands 8 points past the target, and the light reads 76% a few seconds later
	t.Log("WHEN: a late report shows 83%, then the light settles back to 75%")
	report(212) // 83%: off the fade path
	mockClock.AdvanceAndProcess(3 * time.Second)
	report(194)                                  // 76%: back within tolerance
	mockClock.AdvanceAndProcess(3 * time.Second) // the confirming read
	report(191)
	mockClock.AdvanceAndProcess(time.Minute)

	// THEN: the room is not held
	t.Log("THEN: the room is not held")
	require.False(t, held(), "a late report the light does not confirm must not hold the room")
	require.False(t, holdHelperTurnedOn())

	// WHEN: a person turns the cans down to 40% and leaves them there
	t.Log("WHEN: a person turns the cans down to 40%")
	report(102)
	mockClock.AdvanceAndProcess(6 * time.Second) // the confirming read (> luxHoldConfirmDelay = 5 s)

	// THEN: the room is held, and the hold is stored in Home Assistant
	t.Log("THEN: the room is held")
	require.Eventually(t, func() bool {
		mockClock.AdvanceAndProcess(time.Minute) // shadow state records the hold on the next tick
		return held()
	}, 2*time.Second, 50*time.Millisecond, "a person's change must hold the room")
	require.True(t, holdHelperTurnedOn())
}

// User story: "When I choose a colored scene, leave it alone until the normal room hold ends."
//
// Invariant: valid XY or HS color on a color-temperature-controlled light is not on the path of
// the plugin's white Kelvin fade, even when its brightness is near the commanded target.
func TestScenario_LuxColoredGroupSceneHoldsRoom(t *testing.T) {
	// GIVEN: lux control commanded a four-light group to white at 38% / 3000 K
	t.Log("GIVEN: lux control commanded a four-light group to white at 38% / 3000 K")
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t0 := time.Date(2026, 12, 13, 4, 1, 31, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	members := []string{"light.cans_1", "light.cans_2", "light.cans_3", "light.cans_4"}
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points:        []lighting.LuxCurvePoint{{Anchor: "test.start", Lux: 38, Kelvin: 3000}},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Living Room",
			Conditions: []lighting.LightingCondition{{
				Action: "on", Variable: "isAnyoneHome", Value: true,
			}},
			LuxControl: &lighting.LuxControlConfig{
				Mode: lighting.LuxModeActive, Cans: "light.living_cans", Calibrated: true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("input_boolean.lux_hold_living_room", "off", nil)
	memberIDs := make([]interface{}, len(members))
	for i, id := range members {
		memberIDs[i] = id
		server.SetState(id, "on", map[string]interface{}{
			"brightness": 128.0, "color_mode": "color_temp", "color_temp_kelvin": 3000.0,
		})
	}
	server.SetState("light.living_cans", "on", map[string]interface{}{
		"brightness": 128.0, "color_mode": "color_temp", "color_temp_kelvin": 3000.0, "entity_id": memberIDs,
	})

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(string, time.Time) (time.Time, bool) { return t0, true })
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) == 1
	}, time.Second, 10*time.Millisecond, "the white lux command is sent")

	// WHEN: a scene first reports 48%, then settles near 35% with valid XY on every member
	t.Log("WHEN: a scene reports a transient brightness change, then four colored members near the target")
	server.SetState("light.living_cans", "on", map[string]interface{}{
		"brightness": 122.0, "color_mode": "xy", "xy_color": []interface{}{0.50, 0.38}, "entity_id": memberIDs,
	})
	client.WaitForHandlers()
	for i, id := range members {
		server.SetState(id, "on", map[string]interface{}{
			"brightness": 89.0, "color_mode": "xy",
			"xy_color": []interface{}{0.40 + float64(i)*0.03, 0.30 + float64(i)*0.02},
		})
	}
	server.SetState("light.living_cans", "on", map[string]interface{}{
		"brightness": 89.0, "color_mode": "xy", "xy_color": []interface{}{0.46, 0.36}, "entity_id": memberIDs,
	})
	client.WaitForHandlers()
	mockClock.AdvanceAndProcess(6 * time.Second)

	// THEN: the confirmed colored scene holds, and the next lux tick sends no white command
	t.Log("THEN: the colored scene holds and a later lux tick does not restore white")
	require.Eventually(t, func() bool {
		return server.GetState("input_boolean.lux_hold_living_room").State == "on"
	}, time.Second, 10*time.Millisecond)
	whiteCommands := len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on"))
	mockClock.AdvanceAndProcess(time.Minute)
	require.True(t, manager.GetShadowState().Outputs.LuxControl["Living Room"].Held)
	require.Len(t, filterServiceCalls(server.GetServiceCalls(), "light", "turn_on"), whiteCommands)
}

// User story: "The strip follows the room's fades. I did not touch it, so the system must keep
// following the curve."
//
// Invariant: a follower strip report within the brightness range of overlapping running fades
// does not hold the room, even when it is behind the modeled path.
func TestScenario_LuxFollowerLaggingOverlappingFadesDoesNotHold(t *testing.T) {
	t.Log("GIVEN: the plugin sends overlapping fades for the cans and their follower strip")
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t0 := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: 38, Kelvin: 3000},
				{Anchor: "test.end", Lux: 14, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Living Room",
			Conditions: []lighting.LightingCondition{{
				Action: "on", Variable: "isAnyoneHome", Value: true,
			}},
			LuxControl: &lighting.LuxControlConfig{
				Mode:           lighting.LuxModeActive,
				Cans:           "light.living_cans",
				Calibrated:     true,
				Calibration:    []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
				FollowerLights: []lighting.LuxFollower{{Entity: "light.living_strip", Gain: 1}},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	require.NoError(t, stateManager.SetString("dayPhase", "evening"))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("input_boolean.lux_hold_living_room", "off", nil)
	server.SetState("light.living_cans", "on", map[string]interface{}{"brightness": 161.0, "color_temp_kelvin": 3000.0})
	server.SetState("light.living_strip", "on", map[string]interface{}{"brightness": 161.0})

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		anchors := map[string]time.Time{"test.start": t0, "test.end": t0.Add(34 * time.Second)}
		at, ok := anchors[anchor]
		return at, ok
	})
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) >= 2
	}, time.Second, 10*time.Millisecond, "the first cans and strip fade is sent")

	mockClock.AdvanceAndProcess(34 * time.Second)
	require.NoError(t, stateManager.SetString("dayPhase", "winddown"))
	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) >= 4
	}, time.Second, 10*time.Millisecond, "the second cans and strip fade is sent before the first ends")

	t.Log("WHEN: 44 seconds into the second fade, the strip reports 28%, behind its modeled path")
	mockClock.AdvanceAndProcess(44 * time.Second)
	server.SetState("light.living_strip", "on", map[string]interface{}{"brightness": 71.0})
	client.WaitForHandlers()

	t.Log("THEN: the room is not held because the strip is still within the running fades' range")
	mockClock.AdvanceAndProcess(time.Minute)
	require.False(t, manager.GetShadowState().Outputs.LuxControl["Living Room"].Held)
}

// Each member can start its fade at a different level. A delayed report should not hold
// the group if it fits that member's fade. The same check must still protect an override.
func TestScenario_LuxRetainedMemberStartsDoNotHoldRoom(t *testing.T) {
	for _, tc := range []struct {
		name       string
		member     int
		brightness float64
		both       bool
		user       bool
	}{
		{name: "below both starts", brightness: 51, both: true},
		{name: "inside only another member's range", member: 2, brightness: 155},
		{name: "user adjustment inside its observed range", brightness: 155, user: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runLuxRetainedMemberStarts(t, tc.member, tc.brightness, tc.both, tc.user)
		})
	}
}

func runLuxRetainedMemberStarts(t *testing.T, member int, brightness float64, both, user bool) {
	t.Log("GIVEN: a seven-member group last commanded to 100% reports 50% before a 75% command")
	server, client, stateManager, baseCleanup := setupTest(t)
	defer baseCleanup()

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: 50, Kelvin: 3000},
				{Anchor: "test.before", Lux: 50, Kelvin: 3000},
				{Anchor: "test.end", Lux: 75, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   3600,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Living Room",
			Conditions: []lighting.LightingCondition{{
				Action: "on", Variable: "isAnyoneHome", Value: true,
			}},
			LuxControl: &lighting.LuxControlConfig{
				Mode:        lighting.LuxModeActive,
				Cans:        "light.living_cans",
				Calibrated:  true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	require.NoError(t, stateManager.SetString("dayPhase", "day"))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("input_boolean.lux_hold_living_room", "off", nil)
	members := []string{"light.cans_1", "light.cans_2", "light.cans_3", "light.cans_4", "light.cans_5", "light.cans_6", "light.cans_7"}
	report := func(id string, brightness, kelvin float64, contexts ...*testutil.StateContext) {
		attrs := map[string]interface{}{"brightness": brightness, "color_mode": "color_temp", "color_temp_kelvin": kelvin}
		if id == "light.living_cans" {
			attrs["entity_id"] = members
		}
		var ctx *testutil.StateContext
		if len(contexts) > 0 {
			ctx = contexts[0]
		}
		server.SetStateAt(id, "on", attrs, ctx, mockClock.Now())
		client.WaitForHandlers()
	}
	for _, id := range members {
		report(id, 190, 3000)
	}
	report("light.living_cans", 190, 3000)

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		anchors := map[string]time.Time{
			"test.start": t0, "test.before": t0.Add(3 * time.Minute), "test.end": t0.Add(4 * time.Minute),
		}
		at, ok := anchors[anchor]
		return at, ok
	})
	require.NoError(t, manager.Start())
	defer manager.Stop()

	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) >= 1
	}, time.Second, 10*time.Millisecond)
	mockClock.AdvanceAndProcess(30 * time.Second)
	calls := filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")
	for _, call := range calls {
		require.EqualValues(t, 50, call.ServiceData["brightness_pct"])
	}
	initialCalls := len(calls)
	require.NoError(t, stateManager.SetBool("isBrightMode", true))
	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) == initialCalls+1
	}, time.Second, 10*time.Millisecond)
	calls = filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")
	require.EqualValues(t, 100, calls[initialCalls].ServiceData["brightness_pct"])

	// Reports from the preceding 50% fade arrive after the lights report 100%.
	mockClock.AdvanceAndProcess(30 * time.Second)
	for _, id := range members {
		report(id, 255, 2700)
	}
	report("light.living_cans", 255, 2700)
	mockClock.AdvanceAndProcess(60 * time.Second)
	for _, id := range members {
		report(id, 128, 3000)
	}
	report("light.living_cans", 128, 3000)
	mockClock.AdvanceAndProcess(5 * time.Second)
	require.Equal(t, "off", server.GetState("input_boolean.lux_hold_living_room").State,
		"the preceding 50% fade still explains these reports")
	mockClock.AdvanceAndProcess(114 * time.Second)
	require.NoError(t, stateManager.SetBool("isBrightMode", false))
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Living Room"].Decision ==
			"checking a possible manual change, lights left alone"
	}, time.Second, 10*time.Millisecond)
	mockClock.AdvanceAndProcess(5 * time.Second)
	require.Eventually(t, func() bool {
		return len(filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")) == initialCalls+2
	}, time.Second, 10*time.Millisecond)
	calls = filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")
	require.EqualValues(t, 75, calls[initialCalls+1].ServiceData["brightness_pct"])
	require.EqualValues(t, 60, calls[initialCalls+1].ServiceData["transition"])

	t.Log("WHEN: the group reports 54%, recovers, then reports 69% during the fade")
	mockClock.AdvanceAndProcess(500 * time.Millisecond)
	report("light.living_cans", 138, 3000)
	for _, id := range members {
		report(id, 190, 3000)
	}
	report("light.living_cans", 190, 3000)
	mockClock.AdvanceAndProcess(time.Second)
	report(members[0], 129, 3000)
	report("light.living_cans", 182, 3000)
	mockClock.AdvanceAndProcess(4 * time.Second)
	mockClock.AdvanceAndProcess(9800 * time.Millisecond)
	report(members[1], 144, 3000)
	report("light.living_cans", 175, 3000)
	mockClock.AdvanceAndProcess(5 * time.Second)

	t.Log("THEN: the reports fit the individual fades, and no hold is persisted")
	require.Equal(t, "off", server.GetState("input_boolean.lux_hold_living_room").State)
	t.Log("WHEN: Bright mode changes the target while those reports remain ambiguous")
	require.NoError(t, stateManager.SetBool("isBrightMode", true))
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Living Room"].Decision ==
			"checking a possible manual change, lights left alone"
	}, time.Second, 10*time.Millisecond)
	require.Len(t, filterServiceCalls(server.GetServiceCalls(), "light", "turn_on"), initialCalls+2)

	t.Log("THEN: the wait ends at the current target without re-sending the 75% command")
	mockClock.AdvanceAndProcess(220 * time.Second)
	calls = filterServiceCalls(server.GetServiceCalls(), "light", "turn_on")
	require.Len(t, calls, initialCalls+3)
	require.EqualValues(t, 100, calls[initialCalls+2].ServiceData["brightness_pct"])
	require.Equal(t, "off", server.GetState("input_boolean.lux_hold_living_room").State)
	mockClock.AdvanceAndProcess(2 * time.Second)

	t.Log("WHEN: a member reports an off-path or user-attributed adjustment")
	var ctx *testutil.StateContext
	if user {
		ctx = &testutil.StateContext{ID: "slider-change", UserID: "test-user"}
	}
	report(members[member], brightness, 3000, ctx)
	groupBrightness := (5*190.0 + 129 + 144 + brightness - []float64{129, 144, 190}[member]) / 7
	if both {
		report(members[1], brightness, 3000)
		groupBrightness = (5*190 + 2*brightness) / 7
	}
	report("light.living_cans", groupBrightness, 3000, ctx)
	mockClock.AdvanceAndProcess(5 * time.Second)

	t.Log("THEN: the off-path change persists a hold")
	require.Eventually(t, func() bool {
		return server.GetState("input_boolean.lux_hold_living_room").State == "on"
	}, time.Second, 10*time.Millisecond)
}
