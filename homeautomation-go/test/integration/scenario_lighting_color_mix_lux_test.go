package integration

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// Story: I switch the room on myself. It comes on at the house curve's level and follows the curve.
// When I need to see what I am doing, I press Pico on again for task light, and once more to go back.
// Invariants: a curve tick never turns the room on, and never moves task light or a level set by hand.
func TestScenario_FixedColorMixFollowsLuxCurveWithTaskLight(t *testing.T) {
	const warm, cool, pico = "light.example_warm", "light.example_cool", "example-pico"
	server, client, stateManager, cleanup := setupTest(t)
	t.Cleanup(cleanup)
	path := filepath.Join(t.TempDir(), "lighting.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
color_mix:
  warm_light: light.example_warm
  cool_light: light.example_cool
  warm_kelvin: 3000
  cool_kelvin: 4000
  pico_device_id: example-pico
  lux_scale: 0.5
  warm_calibration: [{brightness_pct: 100, lux: 100}]
  cool_calibration: [{brightness_pct: 100, lux: 200}]
  task_light: {warm_pct: 80, cool_pct: 0}
lux_curve:
  tick_seconds: 60
  points:
    - {anchor: bright, lux: 600, kelvin: 4000}
    - {anchor: half, lux: 300, kelvin: 4000}
    - {anchor: warm, lux: 80, kelvin: 3000}
    - {anchor: night, lux: 20, kelvin: 3000}
`), 0600))
	config, err := lighting.LoadConfig(path)
	require.NoError(t, err)
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(start)
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		offset, ok := map[string]time.Duration{
			"bright": 0, "half": 2 * time.Minute, "warm": 4 * time.Minute, "night": 6 * time.Minute,
		}[anchor]
		return start.Add(offset), ok
	})
	report := func(entity, power string, pct float64) {
		t.Helper()
		brightness := pct * 255 / 100
		server.SetState(entity, power, map[string]interface{}{"brightness": brightness})
		require.Eventually(t, func() bool {
			current, err := client.GetState(entity)
			return err == nil && current.State == power && current.Attributes["brightness"] == brightness
		}, time.Second, 10*time.Millisecond)
	}
	press := func(button string) {
		server.FireEvent("lutron_caseta_button_event", map[string]interface{}{
			"device_id": pico, "button_type": button, "action": "press",
		})
	}
	var seen int
	expect := func(service string, data map[string]interface{}) {
		t.Helper()
		require.Eventually(t, func() bool { return len(server.GetServiceCalls()) > seen }, time.Second, 10*time.Millisecond,
			"expected light.%s with %v", service, data)
		call := server.GetServiceCalls()[seen]
		seen++
		require.Equal(t, service, call.Service)
		require.Equal(t, data, call.ServiceData)
	}
	quiet := func() {
		t.Helper()
		previous := seen
		require.Never(t, func() bool { return len(server.GetServiceCalls()) > previous }, 150*time.Millisecond, 10*time.Millisecond)
	}
	level := func(entity string, pct float64) map[string]interface{} {
		return map[string]interface{}{"entity_id": entity, "brightness_pct": pct}
	}
	now := func(data map[string]interface{}) map[string]interface{} {
		data["transition"] = float64(0)
		return data
	}
	coolOff := func() map[string]interface{} { return map[string]interface{}{"entity_id": cool} }
	allOff := map[string]interface{}{"entity_id": []interface{}{warm, cool}, "transition": float64(0)}

	report(warm, "off", 0)
	report(cool, "off", 0)
	require.NoError(t, manager.Start())
	t.Cleanup(manager.Stop)
	quiet()

	t.Log("WHEN: I press Pico on in the bright part of the day, THEN both lights reach the 300 lux target")
	press("on")
	expect("turn_on", now(level(warm, 100)))
	expect("turn_on", now(level(cool, 100)))
	report(warm, "on", 100)
	report(cool, "on", 100)

	t.Log("WHEN: I press again while the curve is brighter than task light, THEN the room stays on the curve")
	press("on")
	expect("turn_on", now(level(warm, 100)))
	expect("turn_on", now(level(cool, 100)))

	t.Log("WHEN: the target halves at T+2m, THEN both lights dim together")
	mockClock.Advance(2 * time.Minute)
	expect("turn_on", level(warm, 50))
	expect("turn_on", level(cool, 50))
	report(warm, "on", 50)
	report(cool, "on", 50)

	t.Log("WHEN: the target is 40 lux at 3000 K at T+4m, THEN only the warm light stays on")
	mockClock.Advance(2 * time.Minute)
	expect("turn_on", level(warm, 40))
	expect("turn_off", coolOff())
	report(warm, "on", 40)
	report(cool, "off", 0)

	t.Log("WHEN: I press Pico on with the lights already on, THEN I get task light")
	press("on")
	expect("turn_on", now(level(warm, 80)))
	expect("turn_off", now(coolOff()))
	report(warm, "on", 80)

	t.Log("WHEN: the curve falls to its night level at T+6m, THEN task light does not move")
	mockClock.Advance(2 * time.Minute)
	quiet()

	t.Log("WHEN: I press again, THEN the room drops to the night level, even before the lights report")
	press("on")
	expect("turn_on", now(level(warm, 10)))
	expect("turn_off", now(coolOff()))
	press("on")
	expect("turn_on", now(level(warm, 80)))
	expect("turn_off", now(coolOff()))
	press("on")
	expect("turn_on", now(level(warm, 10)))
	expect("turn_off", now(coolOff()))
	report(warm, "on", 10)

	t.Log("WHEN: I press off and quickly on, before the off report, THEN the room starts at the curve, not task light")
	press("off")
	expect("turn_off", allOff)
	press("on")
	expect("turn_on", now(level(warm, 10)))
	expect("turn_off", now(coolOff()))
	quiet()

	t.Log("WHEN: I set a level by hand and press Pico on, THEN I get task light")
	report(warm, "on", 30)
	mockClock.Advance(time.Minute)
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl[warm].Held
	}, time.Second, 10*time.Millisecond)
	quiet()
	press("on")
	expect("turn_on", now(level(warm, 80)))
	expect("turn_off", now(coolOff()))
	report(warm, "on", 80)

	t.Log("WHEN: task light is switched off outside the Pico, THEN ticks leave it off and the next press uses the curve")
	report(warm, "off", 0)
	mockClock.Advance(time.Minute)
	quiet()
	press("on")
	expect("turn_on", now(level(warm, 10)))
	expect("turn_off", now(coolOff()))
	report(warm, "on", 10)

	t.Log("WHEN: a light is switched on at the wall, THEN it goes to the curve level")
	press("off")
	expect("turn_off", allOff)
	report(warm, "off", 0)
	report(warm, "on", 100)
	expect("turn_on", level(warm, 10))
	quiet()
}
