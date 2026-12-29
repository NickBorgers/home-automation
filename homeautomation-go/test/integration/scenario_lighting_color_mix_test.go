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

func TestScenario_ManuallySwitchedFixedColorLightsFollowHouseCurve(t *testing.T) {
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
lux_curve:
  tick_seconds: 60
  points:
    - {anchor: start, lux: 50, kelvin: 4000}
    - {anchor: middle, lux: 50, kelvin: 3500}
    - {anchor: warm, lux: 50, kelvin: 3000}
    - {anchor: cool, lux: 50, kelvin: 4100}
    - {anchor: end, lux: 50, kelvin: 2900}
`), 0600))
	config, err := lighting.LoadConfig(path)
	require.NoError(t, err)
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(start.Add(-time.Minute))
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	manager.SetClock(mockClock)
	manager.SetAnchorResolver(func(anchor string, _ time.Time) (time.Time, bool) {
		offset, ok := map[string]time.Duration{
			"start": 0, "middle": 2 * time.Minute, "warm": 5 * time.Minute,
			"cool": 7 * time.Minute, "end": 9 * time.Minute,
		}[anchor]
		return start.Add(offset), ok
	})
	report := func(entity, power string, brightness float64) {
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
		require.Equal(t, "light", call.Domain)
		require.Equal(t, service, call.Service)
		require.Equal(t, data, call.ServiceData)
	}
	quiet := func() {
		t.Helper()
		previous := seen
		require.Never(t, func() bool {
			return len(server.GetServiceCalls()) > previous
		}, 150*time.Millisecond, 10*time.Millisecond)
	}

	t.Log("GIVEN: both fixed-color lights are off; a curve tick must never turn the room on")
	report(warm, "off", 0)
	report(cool, "off", 0)
	require.NoError(t, manager.Start())
	t.Cleanup(manager.Stop)
	quiet()
	mockClock.Advance(time.Minute)
	quiet()

	t.Log("WHEN: I press Pico on at 4000 K, THEN both lights receive full brightness commands with no fade")
	press("on")
	expect("turn_on", map[string]interface{}{"entity_id": warm, "brightness_pct": float64(100), "transition": float64(0)})
	expect("turn_on", map[string]interface{}{"entity_id": cool, "brightness_pct": float64(100), "transition": float64(0)})
	report(warm, "on", 255)
	report(cool, "on", 255)

	t.Log("WHEN: the curve reaches 3500 K at T+2m, THEN only the cool light dims")
	mockClock.Advance(2 * time.Minute)
	expect("turn_on", map[string]interface{}{"entity_id": cool, "brightness_pct": float64(50)})
	report(cool, "on", 128)

	t.Log("WHEN: the curve reaches 3000 K at T+5m, THEN only the cool light turns off")
	mockClock.Advance(3 * time.Minute)
	expect("turn_off", map[string]interface{}{"entity_id": cool})
	report(cool, "off", 0)

	t.Log("WHEN: the curve cools beyond the configured range, THEN the cool light returns at full")
	mockClock.Advance(2 * time.Minute)
	expect("turn_on", map[string]interface{}{"entity_id": cool, "brightness_pct": float64(100)})
	report(cool, "on", 255)

	t.Log("WHEN: I dim the warm light by hand, THEN the next curve tick leaves both lights alone")
	report(warm, "on", 128)
	mockClock.Advance(time.Minute)
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.LuxControl[warm].Held
	}, time.Second, 10*time.Millisecond)
	quiet()

	t.Log("WHEN: I restore full brightness without reactivating the mix, THEN the next curve tick still leaves both lights alone")
	report(warm, "on", 255)
	mockClock.Advance(time.Minute)
	quiet()

	t.Log("WHEN: I press Pico off, THEN both lights receive a no-fade command and stay off through the next tick")
	press("off")
	expect("turn_off", map[string]interface{}{"entity_id": []interface{}{warm, cool}, "transition": float64(0)})
	report(warm, "off", 0)
	report(cool, "off", 0)
	mockClock.Advance(time.Minute)
	quiet()

	t.Log("WHEN: I turn on the cool light directly below 3000 K, THEN the room switches to warm-only")
	report(cool, "on", 128)
	expect("turn_on", map[string]interface{}{"entity_id": warm, "brightness_pct": float64(100)})
	expect("turn_off", map[string]interface{}{"entity_id": cool})
}
