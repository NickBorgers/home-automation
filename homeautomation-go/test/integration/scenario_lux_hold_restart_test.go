package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/state"
	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const kitchenHoldHelper = "input_boolean.lux_hold_kitchen"

// luxHoldFixture is a Kitchen with lux-controlled cans and an under-cabinet strip, and a way to
// start (and restart) the lighting plugin against the same Home Assistant.
type luxHoldFixture struct {
	t            *testing.T
	server       *testutil.MockHAServer
	client       *ha.Client
	stateManager *state.Manager
	start        func() *lighting.Manager
	clock        *clock.MockClock
	logs         *observer.ObservedLogs
	config       *lighting.HueConfig // start reads it, so a test may change it first
}

func newLuxHoldFixture(t *testing.T) *luxHoldFixture {
	t.Helper()
	server, client, stateManager, cleanup := setupTest(t)
	server.SetEventDelay(0)
	t.Cleanup(cleanup)

	t0 := time.Date(2026, 11, 18, 22, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: 20, Kelvin: 3000},
				{Anchor: "test.end", Lux: 20, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Kitchen",
			Conditions: []lighting.LightingCondition{
				{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
				{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:           lighting.LuxModeActive,
				Cans:           "light.kitchen_cans",
				Calibrated:     true,
				Calibration:    []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
				FollowerLights: []lighting.LuxFollower{{Entity: "light.kitchen_main_lights", FloorPct: 20, Gain: 0.8}},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHomeAndAwake", true))
	require.NoError(t, stateManager.SetString("dayPhase", "night"))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState(kitchenHoldHelper, "off", nil)
	// The lights start far from the 20% target, so the first tick always sends a command.
	server.SetState("light.kitchen_cans", "on", map[string]interface{}{"brightness": 204.0, "color_temp_kelvin": 3000.0})
	server.SetState("light.kitchen_main_lights", "on", map[string]interface{}{"brightness": 230.0})

	core, logs := observer.New(zap.InfoLevel)
	start := func() *lighting.Manager {
		m := lighting.NewManager(context.Background(), client, stateManager, config, zap.New(core), false, nil)
		m.SetClock(mockClock)
		m.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
			anchors := map[string]time.Time{"test.start": t0.Add(-time.Hour), "test.end": t0.Add(time.Hour)}
			at, ok := anchors[anchor]
			return at, ok
		})
		require.NoError(t, m.Start())
		return m
	}
	return &luxHoldFixture{t: t, server: server, client: client, stateManager: stateManager, start: start, clock: mockClock,
		config: config, logs: logs}
}

// lightCommands returns the light.turn_on calls to the Kitchen cans and strip since index.
func (f *luxHoldFixture) lightCommands(since int) []ServiceCall {
	var out []ServiceCall
	for _, call := range filterServiceCalls(f.server.GetServiceCallsSince(since), "light", "turn_on") {
		if id := call.ServiceData["entity_id"]; id == "light.kitchen_cans" || id == "light.kitchen_main_lights" {
			out = append(out, call)
		}
	}
	return out
}

func (f *luxHoldFixture) helperState() string {
	if st := f.server.GetState(kitchenHoldHelper); st != nil {
		return st.State
	}
	return ""
}

// holdByHand starts the plugin, waits for its first command, then changes entity by hand.
func (f *luxHoldFixture) holdByHand(entity string, brightness float64) *lighting.Manager {
	f.t.Helper()
	m := f.start()
	require.Eventually(f.t, func() bool { return len(f.lightCommands(0)) >= 2 }, 2*time.Second, 10*time.Millisecond,
		"the plugin drives the cans and the strip")
	f.clock.AdvanceAndProcess(2 * time.Minute) // past the fade
	attrs := map[string]interface{}{"brightness": brightness}
	if entity == "light.kitchen_cans" {
		attrs["color_temp_kelvin"] = 3000.0
	}
	f.server.SetState(entity, "on", attrs)
	require.Eventually(f.t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute) // shadow state records the hold on the next tick
		return m.GetShadowState().Outputs.LuxControl["Kitchen"].Held
	}, 2*time.Second, 50*time.Millisecond, "a hand change holds the Kitchen")
	return m
}

// User story: "If we turn the kitchen lights up, a restart of the automation must not turn them back down."
// Invariant: a room's manual hold is stored in Home Assistant and survives a restart.
func TestScenario_LuxHoldSurvivesRestart(t *testing.T) {
	f := newLuxHoldFixture(t)

	t.Log("GIVEN: someone turned the Kitchen cans up by hand, so the Kitchen is held")
	m := f.holdByHand("light.kitchen_cans", 217)
	require.Eventually(t, func() bool { return f.helperState() == "on" }, 2*time.Second, 10*time.Millisecond,
		"the hold is stored in "+kitchenHoldHelper)

	first := func() *observer.ObservedLogs {
		return f.logs.FilterMessage("nudge").FilterField(zap.String("nudge_phase", "started"))
	}
	require.Eventually(t, func() bool { return first().Len() > 0 }, time.Second, time.Millisecond)
	firstEvents := first().All()
	require.Len(t, firstEvents, 1)
	firstID := firstEvents[0].ContextMap()["nudge_id"]

	t.Log("WHEN: the automation restarts")
	m.Stop()
	since := f.clock.Now().Add(-2 * time.Minute)
	f.server.SetStateAt(kitchenHoldHelper, "on", nil, nil, since)
	require.Eventually(t, func() bool {
		st, err := f.client.GetState(kitchenHoldHelper)
		return err == nil && st != nil && st.LastChanged.Equal(since)
	}, time.Second, time.Millisecond)
	snapshot := f.server.ServiceCallCount()
	m = f.start()
	defer m.Stop()

	t.Log("THEN: the Kitchen is still held and its lights get no command")
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute)
		st := m.GetShadowState().Outputs.LuxControl["Kitchen"]
		return st.Held && st.Decision == "held: manual change, lights left alone"
	}, 2*time.Second, 10*time.Millisecond)
	require.Empty(t, f.lightCommands(snapshot), "a restored hold leaves the lights alone")
	require.Equal(t, "on", f.helperState())
	restored := func() *observer.ObservedLogs {
		return f.logs.FilterMessage("nudge").FilterField(zap.String("trigger_kind", "restored"))
	}
	require.Eventually(t, func() bool { return restored().Len() == 1 }, time.Second, time.Millisecond)
	start := restored().All()[0].ContextMap()
	require.NotEqual(t, firstID, start["nudge_id"])
	require.Equal(t, true, start["partial"])
	require.True(t, start["started_at"].(time.Time).Equal(since))
	require.InDelta(t, 85.1, start["actual_pct"], 0.1)

	t.Log("AND: turning the helper off in Home Assistant releases the hold")
	f.server.SetState(kitchenHoldHelper, "off", nil)
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute)
		return !m.GetShadowState().Outputs.LuxControl["Kitchen"].Held && len(f.lightCommands(snapshot)) > 0
	}, 2*time.Second, 10*time.Millisecond, "the plugin drives the Kitchen again")
	ended := func() *observer.ObservedLogs {
		return f.logs.FilterMessage("nudge").FilterField(zap.String("nudge_phase", "ended"))
	}
	require.Eventually(t, func() bool { return ended().Len() > 0 }, time.Second, time.Millisecond)
	endEvents := ended().All()
	require.Len(t, endEvents, 1)
	require.Equal(t, start["nudge_id"], endEvents[0].ContextMap()["nudge_id"])
}

// User story: "The under-cabinet strip is part of the kitchen. Changing it by hand holds the kitchen."
// Invariant: a hand change to a follower strip holds its whole room, cans included.
func TestScenario_LuxStripHandChangeHoldsTheRoom(t *testing.T) {
	f := newLuxHoldFixture(t)

	t.Log("GIVEN/WHEN: someone dims the Kitchen under-cabinet strip by hand")
	m := f.holdByHand("light.kitchen_main_lights", 10)
	defer m.Stop()

	t.Log("THEN: the Kitchen is held, and the hold is stored in Home Assistant")
	require.Eventually(t, func() bool { return f.helperState() == "on" }, 2*time.Second, 10*time.Millisecond)

	t.Log("AND: a phase change and later ticks do not move the cans or the strip")
	snapshot := f.server.ServiceCallCount()
	require.NoError(t, f.stateManager.SetString("dayPhase", "winddown"))
	f.clock.AdvanceAndProcess(time.Hour)
	require.Eventually(t, func() bool {
		return m.GetShadowState().Outputs.LuxControl["Kitchen"].Decision == "held: manual change, lights left alone"
	}, 2*time.Second, 10*time.Millisecond)
	require.Empty(t, f.lightCommands(snapshot))
}

// User story: "A hold from yesterday evening must not stick after we went to bed, even if the
// automation was down when we did."
// Invariant: at startup a stored hold is kept only while the room's conditions still turn it on.
func TestScenario_LuxHoldClearedAtStartupWhenTheRoomIsOff(t *testing.T) {
	f := newLuxHoldFixture(t)

	t.Log("GIVEN: a stored Kitchen hold, and everyone went to bed while the automation was down")
	f.server.SetState(kitchenHoldHelper, "on", nil)
	require.NoError(t, f.stateManager.SetBool("isAnyoneHomeAndAwake", false))

	t.Log("WHEN: the automation starts")
	m := f.start()
	defer m.Stop()

	t.Log("THEN: the stored hold is cleared")
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute)
		return f.helperState() == "off" && !m.GetShadowState().Outputs.LuxControl["Kitchen"].Held
	}, 2*time.Second, 50*time.Millisecond)
}

// User story: "If we set a scene in the kitchen and the automation restarts after dark, our scene stays."
// Invariant: at startup, every stored hold is restored before the plugin publishes darkness or
// evaluates any room. A darkness change found by the startup sample must not reach a held room.
//
// Regression: the startup darkness sample published isDarkOutside before the stored holds were
// read. The change re-evaluated the room, which activated the phase scene and sent lux commands
// to a room that was about to be restored as held.
func TestScenario_LuxHoldRestoredBeforeStartupDarknessSample(t *testing.T) {
	f := newLuxHoldFixture(t)
	f.config.Rooms[0].Conditions = []lighting.LightingCondition{
		{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
		{Action: "on", Variable: "isDarkOutside", Value: true},
	}
	f.config.Rooms[0].LuxControl.AccentSceneGroup = "Kitchen Accent"
	f.server.SetState("scene.kitchen_accent_night", "scening", nil)

	t.Log("GIVEN: a stored Kitchen hold, and it got dark while the automation was down")
	f.server.SetState(kitchenHoldHelper, "on", nil)
	f.server.SetState("sensor.outdoor_lux", "0", nil)
	require.NoError(t, f.stateManager.SetBool("isDarkOutside", false))

	t.Log("WHEN: the automation starts")
	snapshot := f.server.ServiceCallCount()
	m := f.start()
	defer m.Stop()

	t.Log("THEN: the startup sample finds it dark, and the Kitchen is still held")
	dark, err := f.stateManager.GetBool("isDarkOutside")
	require.NoError(t, err)
	require.True(t, dark, "the startup sample publishes darkness")
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute)
		return m.GetShadowState().Outputs.LuxControl["Kitchen"].Held
	}, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, "on", f.helperState(), "the stored hold is kept")

	t.Log("AND: no scene and no lux command reached the held Kitchen")
	calls := f.server.GetServiceCallsSince(snapshot)
	require.Empty(t, filterServiceCalls(calls, "hue", "activate_scene"), "no scene may override the held room")
	require.Empty(t, filterServiceCalls(calls, "scene", "turn_on"), "no scene may override the held room")
	require.Empty(t, f.lightCommands(snapshot), "a restored hold leaves the lights alone")
}

// A helper turned off during the startup sample must release the hold even if the room stays on.
func TestScenario_LuxHoldReleasedDuringStartupDarknessSample(t *testing.T) {
	f := newLuxHoldFixture(t)
	t.Log("GIVEN: a stored hold and stale darkness")
	f.server.SetState(kitchenHoldHelper, "on", nil)
	require.Eventually(t, func() bool {
		st, err := f.client.GetState(kitchenHoldHelper)
		return err == nil && st != nil && st.State == "on"
	}, time.Second, time.Millisecond)
	require.NoError(t, f.stateManager.SetBool("isDarkOutside", false))

	t.Log("WHEN: the startup sample publishes darkness and someone releases the hold")
	sub, err := f.stateManager.Subscribe("isDarkOutside", func(_ string, _, value interface{}) {
		if value == true {
			f.server.SetState(kitchenHoldHelper, "off", nil)
			assert.Eventually(t, func() bool {
				st, err := f.client.GetState(kitchenHoldHelper)
				return err == nil && st != nil && st.State == "off"
			}, time.Second, time.Millisecond, "HA cache sees the release during the sample")
		}
	})
	require.NoError(t, err)
	defer sub.Unsubscribe()
	snapshot := f.server.ServiceCallCount()
	m := f.start()
	defer m.Stop()

	t.Log("THEN: the room resumes automated lighting")
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute)
		lux, ok := m.GetShadowState().Outputs.LuxControl["Kitchen"]
		return ok && !lux.Held && len(f.lightCommands(snapshot)) > 0
	}, 2*time.Second, 10*time.Millisecond)
}

// A held group can report the automatic target while individual cans are off.
// Reset must restore those cans only when automatic control calls for light.
func TestScenario_LightingResetRestoresPartialLuxGroup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		membership bool
		member     string
		daylight   bool
		roomOff    bool
		wantOn     bool
	}{
		{name: "partial group", membership: true, member: "off", wantOn: true},
		{name: "all on", membership: true, member: "on"},
		{name: "daylight target off", membership: true, member: "off", daylight: true},
		{name: "room off", membership: true, member: "off", roomOff: true},
		{name: "missing member", membership: true},
		{name: "single light"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLuxHoldFixture(t)
			for i := range f.config.LuxCurve.Points {
				f.config.LuxCurve.Points[i].Lux = 100
			}
			f.config.Rooms[0].LuxControl.DaylightFactor = 1

			t.Log("GIVEN: the held cans report the target despite the individual override")
			const cans = "light.kitchen_cans"
			attrs := map[string]interface{}{"brightness": 255.0, "color_temp_kelvin": 3000.0}
			if tc.membership {
				attrs["entity_id"] = []string{"light.example_can_one", "light.example_can_two"}
				f.server.SetState("light.example_can_one", "on", map[string]interface{}{"brightness": 255.0, "color_temp_kelvin": 3000.0})
				if tc.member != "" {
					f.server.SetState("light.example_can_two", tc.member, map[string]interface{}{"brightness": 255.0, "color_temp_kelvin": 3000.0})
				}
			}
			f.server.SetState(cans, "on", attrs)
			f.server.SetState(kitchenHoldHelper, "on", nil)
			if tc.daylight {
				f.server.SetState("sensor.outdoor_lux", "200", nil)
			}
			m := f.start()
			defer m.Stop()
			output := func() string {
				return m.GetShadowState().Outputs.LuxControl["Kitchen"].Decision
			}
			require.Eventually(t, func() bool { return output() == "held: manual change, lights left alone" },
				2*time.Second, 10*time.Millisecond)
			require.Empty(t, f.lightCommands(0))

			t.Log("WHEN: someone presses Lighting Reset")
			if tc.roomOff {
				require.NoError(t, f.stateManager.SetBool("isAnyoneHomeAndAwake", false))
			}
			require.NoError(t, f.stateManager.SetBool("lightingReset", true))
			require.Eventually(t, func() bool { return f.helperState() == "off" },
				2*time.Second, 10*time.Millisecond)
			t.Log("THEN: the hold is cleared and only a partial group with an on target is restored")
			require.Eventually(t, func() bool {
				f.clock.AdvanceAndProcess(300 * time.Millisecond)
				if tc.roomOff {
					return m.GetShadowState().Outputs.Rooms["Kitchen"].TurnedOff
				}
				return !m.GetShadowState().Outputs.LuxControl["Kitchen"].Held
			}, 2*time.Second, 20*time.Millisecond)
			var restored []ServiceCall
			for _, call := range f.lightCommands(0) {
				if call.ServiceData["entity_id"] == cans {
					restored = append(restored, call)
				}
			}
			if tc.wantOn {
				// Home Assistant applies the group command to its members, including the off can.
				require.Len(t, restored, 1)
				require.EqualValues(t, 100, restored[0].ServiceData["brightness_pct"])
				require.EqualValues(t, 60, restored[0].ServiceData["transition"])
			} else {
				require.Empty(t, restored)
			}
		})
	}
}

func TestScenario_LuxNudgeFollowsHold(t *testing.T) {
	f := newLuxHoldFixture(t)
	f.config.LuxCurve.Points[0].Lux = 60
	t.Log("GIVEN a hand change has held the cans while the curve falls")
	m := f.holdByHand("light.kitchen_cans", 26)
	defer m.Stop()
	events := func() *observer.ObservedLogs { return f.logs.FilterMessage("nudge") }
	require.Eventually(t, func() bool { return events().Len() == 1 }, 2*time.Second, 10*time.Millisecond)
	started := events().All()[0].ContextMap()
	require.Equal(t, "started", started["nudge_phase"])
	require.Equal(t, "cans", started["trigger_kind"])
	t.Log("WHEN the person adjusts the cans twice over a forty-minute hold")
	baseline := f.server.ServiceCallCount()
	for _, step := range []struct {
		brightness float64
		minutes    int
	}{{51, 20}, {77, 20}} {
		f.server.SetState("light.kitchen_cans", "on", map[string]interface{}{"brightness": step.brightness})
		require.Eventually(t, func() bool {
			f.client.WaitForHandlers()
			cans, err := f.client.GetState("light.kitchen_cans")
			return err == nil && cans.Attributes["brightness"] == step.brightness
		}, time.Second, time.Millisecond)
		for range step.minutes {
			f.clock.AdvanceAndProcess(time.Minute)
		}
	}
	require.Empty(t, f.lightCommands(baseline))
	samples := events().FilterField(zap.String("nudge_phase", "sample")).All()
	require.Len(t, samples, 2)
	require.Equal(t, 20.0, samples[0].ContextMap()["actual_pct"])
	require.InDelta(t, 30.2, samples[1].ContextMap()["actual_pct"], 0.1)
	require.Greater(t, samples[1].ContextMap()["seq"], samples[0].ContextMap()["seq"])
	require.Greater(t, samples[0].ContextMap()["curve_estimate_pct"], samples[1].ContextMap()["curve_estimate_pct"])
	t.Log("THEN turning the room off preserves the hold until it turns on again")
	require.NoError(t, f.stateManager.SetBool("isAnyoneHomeAndAwake", false))
	require.Eventually(t, func() bool {
		return m.GetShadowState().Outputs.Rooms["Kitchen"].TurnedOff
	}, time.Second, time.Millisecond)
	for range 20 {
		f.clock.AdvanceAndProcess(time.Minute)
	}
	require.Len(t, events().All(), 3)
	require.NoError(t, f.stateManager.SetBool("isAnyoneHomeAndAwake", true))
	ended := func() *observer.ObservedLogs { return events().FilterField(zap.String("nudge_phase", "ended")) }
	require.Eventually(t, func() bool { return ended().Len() == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, "room turned on again", ended().All()[0].ContextMap()["end_reason"])
	require.InDelta(t, 30.2, ended().All()[0].ContextMap()["settled_pct"], 0.1)
	require.EqualValues(t, 2, ended().All()[0].ContextMap()["changes_while_held"])
	require.Equal(t, started["nudge_id"], ended().All()[0].ContextMap()["nudge_id"])
	require.Len(t, events().FilterField(zap.String("nudge_phase", "started")).All(), 1)
}

func TestScenario_LuxNudgeWaitsForCansAfterReconnect(t *testing.T) {
	f := newLuxHoldFixture(t)
	t.Log("GIVEN a manual hold with an observed brightness")
	m := f.holdByHand("light.kitchen_cans", 217)
	defer m.Stop()
	require.Eventually(t, func() bool {
		return f.logs.FilterMessage("nudge").FilterField(zap.String("nudge_phase", "started")).Len() == 1
	}, time.Second, time.Millisecond)

	t.Log("WHEN someone dims the cans while the automation is disconnected")
	f.server.CloseConnections()
	f.server.SetState("light.kitchen_cans", "on", map[string]interface{}{"brightness": 51.0})
	require.Eventually(t, func() bool { return f.client.GetReconnectCount() == 1 }, 5*time.Second, 10*time.Millisecond)

	t.Log("THEN the hold stays but samples wait for a fresh report")
	for range 16 {
		f.clock.AdvanceAndProcess(time.Minute)
	}
	require.True(t, m.GetShadowState().Outputs.LuxControl["Kitchen"].Held)
	samples := func() *observer.ObservedLogs {
		return f.logs.FilterMessage("nudge").FilterField(zap.String("nudge_phase", "sample"))
	}
	require.Empty(t, samples().All())
	f.server.SetState("light.kitchen_cans", "on", map[string]interface{}{"brightness": 77.0})
	require.Eventually(t, func() bool {
		f.clock.AdvanceAndProcess(time.Minute)
		return samples().Len() >= 1
	}, 2*time.Second, 10*time.Millisecond)
	require.InDelta(t, 30.2, samples().All()[0].ContextMap()["actual_pct"], 0.1)
}

func TestScenario_LuxNudgeHandoffDoesNotSettleSkippedReport(t *testing.T) {
	f := newLuxHoldFixture(t)
	room := &f.config.Rooms[0]
	room.Conditions = append([]lighting.LightingCondition{
		{Action: "skip", Variable: "isTVPlaying", Value: true},
	}, room.Conditions...)
	require.NoError(t, f.stateManager.SetBool("isTVPlaying", true))
	m := f.start()
	defer m.Stop()

	t.Log("GIVEN a manual report followed by an automation report during external control")
	const cans = "light.kitchen_cans"
	for _, report := range []struct {
		brightness float64
		context    testutil.StateContext
	}{
		{217, testutil.StateContext{UserID: "synthetic-user"}},
		{51, testutil.StateContext{ParentID: "synthetic-automation"}},
	} {
		f.server.SetStateWithContext(cans, "on", map[string]interface{}{"brightness": report.brightness}, &report.context)
		require.Eventually(t, func() bool {
			current, err := f.client.GetState(cans)
			return err == nil && current != nil && current.Attributes["brightness"] == report.brightness
		}, time.Second, time.Millisecond)
		f.client.WaitForHandlers()
	}

	t.Log("WHEN external control ends and the saved choice starts a hold")
	require.NoError(t, f.stateManager.SetBool("isTVPlaying", false))
	events := func(phase string) *observer.ObservedLogs {
		return f.logs.FilterMessage("nudge").FilterField(zap.String("nudge_phase", phase))
	}
	require.Eventually(t, func() bool { return events("started").Len() == 1 }, 2*time.Second, 10*time.Millisecond)
	require.InDelta(t, 85.1, events("started").All()[0].ContextMap()["actual_pct"], 0.1)

	t.Log("THEN the saved report describes the trigger and supplies no settled level")
	f.server.SetState(kitchenHoldHelper, "off", nil)
	require.Eventually(t, func() bool { return events("ended").Len() == 1 }, 2*time.Second, 10*time.Millisecond)
	require.NotContains(t, events("ended").All()[0].ContextMap(), "settled_pct")
}
