package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// The names below are made-up examples: a room whose ceiling light is a brightness-only dimmer, with
// two lamps that follow it. One lamp has adjustable white (send_kelvin), the other does not.
const (
	kelvinFollowerRoom     = "Reading Nook"
	kelvinFollowerCans     = "light.reading_nook_dimmer"
	kelvinFollowerLamp     = "light.reading_nook_lamp"
	kelvinFollowerPlain    = "light.reading_nook_plain_lamp"
	kelvinFollowerCurveK   = 3200
	kelvinFollowerCurveLux = 50
)

type kelvinFollowerFixture struct {
	server       *MockHAServer
	clock        *clock.MockClock
	manager      *lighting.Manager
	stateManager *state.Manager
}

// startKelvinFollowerRoom starts a lux-controlled room with brightness-only cans, a follower that
// gets the curve's Kelvin and a follower that does not. The curve is flat at 50 lux and 3200 K.
func startKelvinFollowerRoom(t *testing.T, brightMode bool) *kelvinFollowerFixture {
	t.Helper()
	server, client, stateManager, cleanup := setupTest(t)
	t.Cleanup(cleanup)

	noColorTemp := false
	t0 := time.Date(2026, 11, 18, 18, 55, 0, 0, time.UTC)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.start", Lux: kelvinFollowerCurveLux, Kelvin: kelvinFollowerCurveK},
				{Anchor: "test.end", Lux: kelvinFollowerCurveLux, Kelvin: kelvinFollowerCurveK},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   3600,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: kelvinFollowerRoom,
			Conditions: []lighting.LightingCondition{
				{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:        lighting.LuxModeActive,
				Cans:        kelvinFollowerCans,
				ColorTemp:   &noColorTemp,
				Calibrated:  true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 1, Lux: 1}, {BrightnessPct: 100, Lux: 100}},
				FollowerLights: []lighting.LuxFollower{
					{Entity: kelvinFollowerLamp, Gain: 1, SendKelvin: true},
					{Entity: kelvinFollowerPlain, Gain: 1},
				},
			},
		}},
	}

	require.NoError(t, stateManager.SetBool("isAnyoneHomeAndAwake", true))
	require.NoError(t, stateManager.SetBool("isBrightMode", brightMode))
	require.NoError(t, stateManager.SetString("dayPhase", "dusk"))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("input_boolean.lux_hold_reading_nook", "off", nil)
	for _, e := range []string{kelvinFollowerCans, kelvinFollowerLamp, kelvinFollowerPlain} {
		server.SetState(e, "off", nil)
	}

	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	mockClock := clock.NewMockClock(t0)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		anchors := map[string]time.Time{"test.start": t0.Add(-time.Hour), "test.end": t0.Add(time.Hour)}
		at, ok := anchors[anchor]
		return at, ok
	})
	require.NoError(t, manager.Start())
	t.Cleanup(manager.Stop)
	return &kelvinFollowerFixture{server: server, clock: mockClock, manager: manager, stateManager: stateManager}
}

// turnOnFor waits for the first light.turn_on to each entity and returns the calls by entity.
func (f *kelvinFollowerFixture) turnOnFor(t *testing.T, entities ...string) map[string]ServiceCall {
	t.Helper()
	got := map[string]ServiceCall{}
	require.Eventually(t, func() bool {
		for _, call := range filterServiceCalls(f.server.GetServiceCallsSince(0), "light", "turn_on") {
			id, _ := call.ServiceData["entity_id"].(string)
			if _, seen := got[id]; !seen {
				got[id] = call
			}
		}
		for _, e := range entities {
			if _, ok := got[e]; !ok {
				return false
			}
		}
		return true
	}, 2*time.Second, 10*time.Millisecond, "every light gets a turn_on")
	return got
}

// holdStored reports whether the plugin stored a manual hold for the room in its helper.
func (f *kelvinFollowerFixture) holdStored() bool {
	st := f.server.GetState("input_boolean.lux_hold_reading_nook")
	return st != nil && st.State == "on"
}

// User story: "The lamps beside my brightness-only chandelier should match the time of day's color,
// not whatever color the last scene left them at."
// Invariants:
//   - Brightness-only cans never get a color temperature.
//   - A follower with send_kelvin gets the curve's Kelvin with its brightness, even though the cans
//     it follows have none. In Bright mode it gets the Bright scenes' Kelvin.
//   - A follower without send_kelvin still gets brightness only.
func TestScenario_LuxFollowerWithSendKelvinGetsCurveKelvinBesideBrightnessOnlyCans(t *testing.T) {
	t.Run("curve", func(t *testing.T) {
		t.Log("GIVEN: brightness-only cans, a send_kelvin lamp and a plain lamp; the curve says 50 lux at 3200 K")
		f := startKelvinFollowerRoom(t, false)

		t.Log("WHEN: the room turns on in the dark")
		calls := f.turnOnFor(t, kelvinFollowerCans, kelvinFollowerLamp, kelvinFollowerPlain)

		t.Log("THEN: the cans get brightness only")
		require.NotContains(t, calls[kelvinFollowerCans].ServiceData, "color_temp_kelvin")
		cansPct := calls[kelvinFollowerCans].ServiceData["brightness_pct"]
		require.NotNil(t, cansPct)

		t.Log("AND: the send_kelvin lamp gets the cans' brightness and the curve's 3200 K")
		require.Equal(t, cansPct, calls[kelvinFollowerLamp].ServiceData["brightness_pct"])
		require.EqualValues(t, kelvinFollowerCurveK, calls[kelvinFollowerLamp].ServiceData["color_temp_kelvin"])

		t.Log("AND: the plain lamp gets brightness only")
		require.Equal(t, cansPct, calls[kelvinFollowerPlain].ServiceData["brightness_pct"])
		require.NotContains(t, calls[kelvinFollowerPlain].ServiceData, "color_temp_kelvin")
	})

	t.Run("bright mode", func(t *testing.T) {
		t.Log("GIVEN: the same room with Bright mode on")
		f := startKelvinFollowerRoom(t, true)

		t.Log("WHEN: the room turns on")
		calls := f.turnOnFor(t, kelvinFollowerCans, kelvinFollowerLamp)

		t.Log("THEN: the cans go to 100% without Kelvin, and the send_kelvin lamp gets the Bright Kelvin")
		require.EqualValues(t, 100, calls[kelvinFollowerCans].ServiceData["brightness_pct"])
		require.NotContains(t, calls[kelvinFollowerCans].ServiceData, "color_temp_kelvin")
		require.EqualValues(t, 100, calls[kelvinFollowerLamp].ServiceData["brightness_pct"])
		require.EqualValues(t, 2700, calls[kelvinFollowerLamp].ServiceData["color_temp_kelvin"])
	})
}

// User story: "If I change a lamp's color by hand, the plugin should leave the room alone. It should
// not mistake its own color for my change."
// Invariants:
//   - The send_kelvin lamp reporting the commanded brightness and Kelvin does not hold the room.
//   - The same lamp reporting a different Kelvin afterwards holds the room.
func TestScenario_LuxFollowerWithSendKelvinHoldsOnlyOnAHandColorChange(t *testing.T) {
	t.Log("GIVEN: the room is on and the send_kelvin lamp was commanded")
	f := startKelvinFollowerRoom(t, false)
	calls := f.turnOnFor(t, kelvinFollowerCans, kelvinFollowerLamp, kelvinFollowerPlain)
	var pct float64
	_, err := fmt.Sscan(fmt.Sprint(calls[kelvinFollowerLamp].ServiceData["brightness_pct"]), &pct)
	require.NoError(t, err)
	brightness := pct * 255 / 100

	t.Log("AND: the turn-on fade has settled")
	f.clock.Advance(time.Minute)

	t.Log("WHEN: the lamp reports the commanded brightness and Kelvin")
	f.server.SetState(kelvinFollowerLamp, "on", map[string]interface{}{
		"brightness": brightness, "color_mode": "color_temp", "color_temp_kelvin": float64(kelvinFollowerCurveK),
	})
	waitForProcessing(t, f.stateManager)

	t.Log("THEN: the room is not held")
	require.False(t, f.holdStored(), "the plugin's own Kelvin is not a manual change")

	t.Log("WHEN: someone sets the lamp to 5000 K by hand")
	f.server.SetState(kelvinFollowerLamp, "on", map[string]interface{}{
		"brightness": brightness, "color_mode": "color_temp", "color_temp_kelvin": float64(5000),
	})

	t.Log("THEN: the room is held")
	require.Eventually(t, f.holdStored, 2*time.Second, 10*time.Millisecond,
		"a hand color change to a send_kelvin follower holds the room")
}
