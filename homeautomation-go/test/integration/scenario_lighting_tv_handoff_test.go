package integration

import (
	"context"
	"math"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// TestScenario_UserStory_TVHandOffPreservesManualLights replays the control ordering from the
// incident: a person dims the cans while Hue Sync owns the room, then playback ends before the
// normal manual-hold detector can act.
//
// INVARIANT: handing a room back from TV control never recalls a scene or sends a cans command
// until an origin-less, stable change has been resolved.
func TestScenario_UserStory_TVHandOffPreservesManualLights(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	now := time.Date(2026, 12, 14, 21, 0, 0, 0, time.FixedZone("CST", -6*60*60))
	mockClock := clock.NewMockClock(now)
	transition := 30
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points:        []lighting.LuxCurvePoint{{Anchor: "test.now", Lux: 44, Kelvin: 3000}},
			OutdoorSensor: "sensor.outdoor_lux",
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup:   "Example Living",
			HASSAreaID: "example_living",
			Conditions: []lighting.LightingCondition{
				{Action: "skip", Variable: "isTVPlaying", Value: true},
				{Action: "on", Variable: "isAnyoneHome", Value: true},
			},
			TransitionSeconds: &transition,
			LuxControl: &lighting.LuxControlConfig{
				Mode: lighting.LuxModeActive, Cans: "light.example_living_cans",
				AccentSceneGroup: "Example Living Accent", Calibrated: true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
			},
		}},
	}

	require.NoError(t, stateManager.SetString("dayPhase", "dusk"))
	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	require.NoError(t, stateManager.SetBool("isTVPlaying", false))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("light.example_living_cans", "off", nil)
	server.SetState("scene.example_living_accent_dusk", "unknown", nil)
	server.SetState("input_boolean.lux_hold_example_living", "off", nil)

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(string, time.Time) (time.Time, bool) { return now, true })
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl["Example Living"].BrightnessPct > 0
	}, stateWaitTimeout, 10*time.Millisecond)

	t.Log("GIVEN: Hue Sync owns the room and a person has dimmed the cans")
	require.NoError(t, stateManager.SetBool("isTVPlaying", true))
	waitForProcessing(t, stateManager)
	server.ClearServiceCalls()
	server.SetStateWithContext("light.example_living_cans", "on", map[string]interface{}{
		"brightness": 52.0, "color_temp_kelvin": 3000.0,
	}, &StateContext{ID: "bridge-report-without-attribution"})
	client.WaitForHandlers()

	t.Log("WHEN: playback ends before a manual hold has been established")
	require.NoError(t, stateManager.SetBool("isTVPlaying", false))
	waitForProcessing(t, stateManager)

	t.Log("THEN: the handoff sends no scene recall or brighter cans command")
	for _, call := range server.GetServiceCalls() {
		require.NotEqual(t, "scene", call.Domain)
		require.NotEqual(t, "light", call.Domain)
	}
	mockClock.Advance(5 * time.Second)
	require.Eventually(t, func() bool {
		return server.GetState("input_boolean.lux_hold_example_living").State == "on"
	}, stateWaitTimeout, 10*time.Millisecond)
}

// A command that lighting sent just before the TV took over can report after it did. That report
// is lighting's own, so it must not look like a choice someone made during playback. A Pico press
// is also an app command, but a person made it, so it must still hold the room.
//
// INVARIANT: a delayed report with the write context cannot hold the room at handoff.
func TestScenario_UserStory_TVHandOffIgnoresLightingsOwnLateReport(t *testing.T) {
	const appUser = "app-user"
	tests := []struct {
		name       string
		pct        float64 // reported level; 0 means the level lighting commanded
		user       string
		after      time.Duration // from the last lighting command to the report
		wantHold   bool
		initialPct float64
		kelvin     float64
		restore    bool
	}{
		{"lighting's own command reports late", 0, appUser, 2 * time.Second, false, 0, 3000, false},
		{"its group loses the write context", 0, "", 2 * time.Second, true, 0, 3000, false},
		{"a Pico press during playback", 65, appUser, 2 * time.Second, true, 0, 3000, false},
		{"a person picks the same level long after", 0, "example-user", time.Hour, true, 0, 3000, false},
		{"manual restore after playback dims the cans", 0, "example-user", 2 * time.Second, true, 0, 3000, true},
		{"manual slider adjustment near the target", 24, "example-user", 2 * time.Second, true, 0, 3000, false},
		{"manual white preset near an adopted state", 20, "example-user", 2 * time.Second, true, 20, 3100, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLuxHoldFixture(t)
			// Exercise the handoff without a periodic tick queued by the clock advances below.
			f.config.LuxCurve.TickSeconds = 2 * 60 * 60
			room := &f.config.Rooms[0]
			room.Conditions = append([]lighting.LightingCondition{
				{Action: "skip", Variable: "isTVPlaying", Value: true},
			}, room.Conditions...)
			require.NoError(t, f.stateManager.SetBool("isTVPlaying", false))

			t.Log("GIVEN: lighting evaluates the room before playback takes control")
			f.server.SetState("light.kitchen_cans", "off", nil)
			if tt.initialPct != 0 {
				f.server.SetState("light.kitchen_cans", "on", map[string]interface{}{
					"brightness": tt.initialPct * 255 / 100, "color_temp_kelvin": 3000.0,
				})
			}
			m := f.start()
			defer m.Stop()
			expected := 2
			if tt.initialPct != 0 {
				expected = 1
			}
			require.Eventually(t, func() bool { return len(f.lightCommands(0)) >= expected }, 2*time.Second, 10*time.Millisecond)
			waitForProcessing(t, f.stateManager)

			pct := tt.pct
			cansWrites := 0
			writeID := ""
			for _, call := range f.server.GetServiceCalls() {
				if call.Domain != "light" || call.ServiceData["entity_id"] != "light.kitchen_cans" {
					continue
				}
				cansWrites++
				writeID = call.ContextID
				if level, ok := call.ServiceData["brightness_pct"].(float64); ok && tt.pct == 0 {
					pct = level
				}
			}
			if tt.initialPct != 0 {
				require.Zero(t, cansWrites, "lighting must have adopted the state without a cans write")
			} else {
				require.Positive(t, cansWrites)
				require.NotEmpty(t, writeID)
			}
			require.NotZero(t, pct)

			reportCans := func(id, user, parent string, brightness, kelvin float64) {
				t.Helper()
				f.server.SetStateWithContext("light.kitchen_cans", "on", map[string]interface{}{
					"brightness": brightness, "color_temp_kelvin": kelvin,
				}, &StateContext{ID: id, UserID: user, ParentID: parent})
				require.Eventually(t, func() bool {
					st, err := f.client.GetState("light.kitchen_cans")
					return err == nil && st.Context != nil && st.Context.ID == id
				}, stateWaitTimeout, statePollInterval)
				f.client.WaitForHandlers()
			}
			brightness := math.RoundToEven(pct * 255 / 100)
			if tt.restore {
				reportCans(writeID, appUser, "", brightness, 3000)
			}
			require.NoError(t, f.stateManager.SetBool("isTVPlaying", true))
			waitForProcessing(t, f.stateManager)
			if tt.restore {
				reportCans("external-dimming", "", "playback", 10, 3000)
			}

			t.Log("WHEN: a report arrives during playback, and playback then ends")
			f.clock.Advance(tt.after)
			reportID := "report-during-playback"
			if !tt.wantHold {
				reportID = writeID
			}
			reportCans(reportID, tt.user, "", brightness, tt.kelvin)
			f.clock.Advance(time.Minute)
			snapshot := f.server.ServiceCallCount()
			require.NoError(t, f.stateManager.SetBool("isTVPlaying", false))

			if tt.wantHold {
				t.Log("THEN: the report follows the normal handoff path and the room is held")
				require.Eventually(t, func() bool { return f.helperState() == "on" }, stateWaitTimeout, statePollInterval)
				waitForProcessing(t, f.stateManager)
				require.Empty(t, f.lightCommands(snapshot))
				return
			}
			t.Log("THEN: nobody touched the lights, so lighting takes the room back")
			require.Eventually(t, func() bool { return len(f.lightCommands(snapshot)) > 0 }, stateWaitTimeout,
				statePollInterval, "lighting must control the room again")
			require.Equal(t, "off", f.helperState(), "lighting's own report must not hold the room")
		})
	}
}
