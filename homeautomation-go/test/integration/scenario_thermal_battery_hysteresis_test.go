package integration

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Thermal Battery Hysteresis User-Story Integration Tests
//
// Validates the wide-band hysteresis behavior end-to-end through real state
// subscriptions: white→green dip widens setpoints (no HVAC counter-run),
// white recovery resumes the preheat band, yellow drop hard-deactivates.
//
// Reference incident: 2026-05-06 evening saw white→green→white oscillation
// trigger a 16-min AC counter-run on the primary suite zone immediately upon
// the original deactivation. With hysteresis, the green dip should now coast.
// ============================================================================

// setupThermalBatteryHysteresisTest creates a load-shedding manager wired into
// a real mock HA server with thermostats in heat_cool mode and presence flags set.
// Uses the outdoor-temp fallback path for thermal-battery direction (35°F → UP shift)
// because the integration MockHAServer does not support custom forecast responses.
func setupThermalBatteryHysteresisTest(t *testing.T) (*MockHAServer, *loadshedding.Manager, *state.Manager, func()) {
	server, client, manager, baseCleanup := setupTest(t)

	// Seed HA state for thermal battery preconditions
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	// Heat_cool mode with realistic owner setpoints (69/72, 3°F dead band)
	houseAttrs := map[string]interface{}{
		"target_temp_low":     69.0,
		"target_temp_high":    72.0,
		"current_temperature": 70.0,
		"hvac_action":         "idle",
	}
	suiteAttrs := map[string]interface{}{
		"target_temp_low":     69.0,
		"target_temp_high":    72.0,
		"current_temperature": 71.0,
		"hvac_action":         "idle",
	}
	server.SetState("climate.most_of_house_thermostat", "heat_cool", houseAttrs)
	server.SetState("climate.primary_suite_thermostat", "heat_cool", suiteAttrs)
	// Outdoor temp 35°F triggers UP direction via fallback path (no forecast configured)
	server.SetState("sensor.weather_station_temperature", "35.0", nil)

	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetBool("isAnyoneHome", true))
	require.NoError(t, manager.SetBool("isEveryoneAsleep", false))

	logger := testlogger.New()
	registry := shadowstate.NewSubscriptionRegistry()
	ls := loadshedding.NewManager(context.Background(), client, manager, logger, false, registry, nil, config.EVChargerConfig{})
	// Long enough to outlast the test, but bounded so we never hang.
	ls.SetThermalBatteryHysteresisDurationForTesting(30 * time.Second)
	require.NoError(t, ls.Start())

	cleanup := func() {
		ls.Stop()
		baseCleanup()
	}
	return server, ls, manager, cleanup
}

// climateSetpointForEntity returns the most recent climate.set_temperature call
// for the given entity, or nil if none. Used to read the current shifted setpoints.
func climateSetpointForEntity(calls []testutil.ServiceCall, entityID string) *testutil.ServiceCall {
	for i := len(calls) - 1; i >= 0; i-- {
		call := calls[i]
		if call.Domain != "climate" || call.Service != "set_temperature" {
			continue
		}
		if id, ok := call.ServiceData["entity_id"].(string); ok && id == entityID {
			return &call
		}
	}
	return nil
}

// TestScenario_ThermalBatteryHysteresis_GreenDipCoastsThenResumesOnWhite
// validates the user story: a transient white→green→white oscillation should
// NOT cause HVAC counter-runs, and preheat should resume cleanly on recovery.
func TestScenario_ThermalBatteryHysteresis_GreenDipCoastsThenResumesOnWhite(t *testing.T) {
	t.Parallel()
	server, ls, manager, cleanup := setupThermalBatteryHysteresisTest(t)
	defer cleanup()

	// GIVEN: Energy reaches white, thermal battery preheats to 70/73
	t.Log("GIVEN: Energy at white, thermal battery activates with UP shift")
	require.NoError(t, manager.SetString("currentEnergyLevel", "white"))

	require.Eventually(t, func() bool { return ls.IsThermalBatteryActive() },
		5*time.Second, 10*time.Millisecond, "Thermal battery should activate at white")

	// Verify preheat band applied (69/72 → 70/73 after first step)
	t.Log("Verifying preheat band 70/73 applied")
	require.Eventually(t, func() bool {
		call := climateSetpointForEntity(server.GetServiceCalls(), "climate.most_of_house_thermostat")
		if call == nil {
			return false
		}
		low, _ := call.ServiceData["target_temp_low"].(float64)
		high, _ := call.ServiceData["target_temp_high"].(float64)
		return low == 70.0 && high == 73.0
	}, 5*time.Second, 10*time.Millisecond, "Should apply preheat band 70/73")

	snapshot := server.ServiceCallCount()

	// WHEN: Energy dips white→green (transient)
	t.Log("WHEN: Energy drops to green (transient dip)")
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))

	// THEN: Thermal battery enters hysteresis — wide band 69/73, holds remain on
	t.Log("THEN: Wide band 69/73 set, thermal battery still considered active")
	require.Eventually(t, func() bool {
		call := climateSetpointForEntity(server.GetServiceCallsSince(snapshot), "climate.most_of_house_thermostat")
		if call == nil {
			return false
		}
		low, _ := call.ServiceData["target_temp_low"].(float64)
		high, _ := call.ServiceData["target_temp_high"].(float64)
		return low == 69.0 && high == 73.0
	}, 5*time.Second, 10*time.Millisecond, "Should widen band to 69/73 (saved low, shifted high)")

	assert.True(t, ls.IsThermalBatteryActive(),
		"INVARIANT: Thermal battery must remain ACTIVE during hysteresis")

	// Holds must NOT be disabled during hysteresis
	for _, call := range server.GetServiceCallsSince(snapshot) {
		if call.Domain == "switch" && call.Service == "turn_off" {
			if eids, ok := call.ServiceData["entity_id"].([]string); ok {
				for _, e := range eids {
					if e == "switch.most_of_house_thermostat_hold" || e == "switch.primary_suite_thermostat_hold" {
						t.Errorf("INVARIANT VIOLATED: Hold must remain enabled during hysteresis (got turn_off for %s)", e)
					}
				}
			}
		}
	}

	resumeSnapshot := server.ServiceCallCount()

	// WHEN: Energy returns to white during hysteresis
	t.Log("WHEN: Energy returns to white during hysteresis")
	require.NoError(t, manager.SetString("currentEnergyLevel", "white"))

	// THEN: Preheat band 70/73 is re-applied (no fresh capture, no notification re-fire)
	t.Log("THEN: Preheat band 70/73 resumes")
	require.Eventually(t, func() bool {
		call := climateSetpointForEntity(server.GetServiceCallsSince(resumeSnapshot), "climate.most_of_house_thermostat")
		if call == nil {
			return false
		}
		low, _ := call.ServiceData["target_temp_low"].(float64)
		high, _ := call.ServiceData["target_temp_high"].(float64)
		return low == 70.0 && high == 73.0
	}, 5*time.Second, 10*time.Millisecond, "Should resume preheat band 70/73 on white recovery")

	assert.True(t, ls.IsThermalBatteryActive(), "Should remain active after recovery")
	shadow := ls.GetShadowState()
	assert.False(t, shadow.Outputs.ThermalBattery.HysteresisActive,
		"Hysteresis should be cleared after white recovery")
}

// TestScenario_ThermalBatteryHysteresis_YellowDropHardDeactivates
// validates that a real load-shedding signal (yellow) during hysteresis still
// hard-deactivates the thermal battery and reverts setpoints.
func TestScenario_ThermalBatteryHysteresis_YellowDropHardDeactivates(t *testing.T) {
	t.Parallel()
	server, ls, manager, cleanup := setupThermalBatteryHysteresisTest(t)
	defer cleanup()

	// GIVEN: thermal battery active and in hysteresis after a green dip
	require.NoError(t, manager.SetString("currentEnergyLevel", "white"))
	require.Eventually(t, func() bool { return ls.IsThermalBatteryActive() },
		5*time.Second, 10*time.Millisecond)

	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
	require.Eventually(t, func() bool {
		return ls.GetShadowState().Outputs.ThermalBattery.HysteresisActive
	}, 5*time.Second, 10*time.Millisecond, "Hysteresis should engage on green")

	snapshot := server.ServiceCallCount()

	// WHEN: Energy drops to yellow (real load-shedding signal)
	t.Log("WHEN: Energy drops to yellow during hysteresis")
	require.NoError(t, manager.SetString("currentEnergyLevel", "yellow"))

	// THEN: Hard deactivation — setpoints reverted to original 69/72, hysteresis cleared
	t.Log("THEN: Setpoints reverted to original 69/72")
	require.Eventually(t, func() bool {
		call := climateSetpointForEntity(server.GetServiceCallsSince(snapshot), "climate.most_of_house_thermostat")
		if call == nil {
			return false
		}
		low, _ := call.ServiceData["target_temp_low"].(float64)
		high, _ := call.ServiceData["target_temp_high"].(float64)
		return low == 69.0 && high == 72.0
	}, 5*time.Second, 10*time.Millisecond, "Yellow drop should revert to original 69/72")

	require.Eventually(t, func() bool { return !ls.IsThermalBatteryActive() },
		5*time.Second, 10*time.Millisecond, "Yellow drop must hard-deactivate")

	shadow := ls.GetShadowState()
	assert.False(t, shadow.Outputs.ThermalBattery.HysteresisActive)
}

// TestScenario_ThermalBatteryHysteresis_StaleDeferralDoesNotEndCoasting validates the user
// story: when the sun fades I want the house to coast, even if preconditioning first waited
// for the solar tail and then started for another reason.
//
// INVARIANT: once preconditioning has started, by any path, no re-check of the earlier
// deferral may end the coasting period or shift the setpoints. Only white energy may.
func TestScenario_ThermalBatteryHysteresis_StaleDeferralDoesNotEndCoasting(t *testing.T) {
	t.Parallel()
	const recheck = 200 * time.Millisecond
	zones := []string{arbiterHouseClimate, arbiterSuiteClimate}
	forecast := func(call testutil.ServiceCall, entry map[string]interface{}) (interface{}, error) {
		entity, _ := call.ServiceData["entity_id"].(string)
		return map[string]interface{}{
			entity: map[string]interface{}{"forecast": []map[string]interface{}{entry}},
		}, nil
	}

	tests := []struct {
		name string
		// dailyForecast is whether the daily forecast still answers when the hourly one fails.
		dailyForecast bool
		// singleMode switches the zones to heat, which needs no weather data.
		singleMode bool
	}{
		{name: "started from the daily forecast", dailyForecast: true},
		{name: "started from the outdoor temperature"},
		{name: "started because the zones changed to a single mode", singleMode: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server, client, manager, cleanup := setupTest(t)
			defer cleanup()

			// GIVEN: white energy with a lot of sun left, so the activation is deferred
			t.Log("GIVEN: Cold stress is forecast, but the solar tail is far away")
			server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
			server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
			for _, zone := range zones {
				server.SetState(zone, "heat_cool", map[string]interface{}{
					"target_temp_low": 69.0, "target_temp_high": 72.0, "current_temperature": 70.0,
				})
			}
			server.SetState("sensor.weather_station_temperature", "35.0", nil)
			var hourlyDown atomic.Bool
			server.SetServiceResponder("weather", "get_forecasts", func(call testutil.ServiceCall) (interface{}, error) {
				if call.ServiceData["type"] == "hourly" && !hourlyDown.Load() {
					return forecast(call, map[string]interface{}{
						"datetime": time.Now().Add(8 * time.Hour).UTC().Format(time.RFC3339), "temperature": 37.0,
					})
				}
				if call.ServiceData["type"] == "daily" && tt.dailyForecast {
					return forecast(call, map[string]interface{}{"temperature": 45.0, "templow": 25.0})
				}
				return nil, errors.New("forecast unavailable")
			})
			require.NoError(t, manager.SyncFromHA())
			require.NoError(t, manager.SetBool("isAnyoneHome", true))
			require.NoError(t, manager.SetBool("isEveryoneAsleep", false))
			require.NoError(t, manager.SetNumber("remainingSolarGeneration", 99))
			require.NoError(t, manager.SetString("currentEnergyLevel", "green"))

			ls := loadshedding.NewManager(context.Background(), client, manager, testlogger.New(), false,
				shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
			ls.SetThermalBatteryDeferredRecheckIntervalForTesting(recheck)
			ls.SetThermalBatteryHysteresisDurationForTesting(30 * time.Second)
			require.NoError(t, ls.Start())
			defer ls.Stop()
			battery := func() shadowstate.ThermalBatteryState { return ls.GetShadowState().Outputs.ThermalBattery }

			require.NoError(t, manager.SetString("currentEnergyLevel", "white"))
			require.True(t, battery().Deferred, "activation must wait for the solar tail")
			require.False(t, ls.IsThermalBatteryActive())

			// WHEN: a later re-check starts preconditioning without the hourly forecast
			t.Log("WHEN: A re-check starts preconditioning by another path")
			if tt.singleMode {
				for _, zone := range zones {
					server.SetState(zone, "heat", map[string]interface{}{
						"temperature": 68.0, "current_temperature": 70.0,
					})
				}
			} else {
				hourlyDown.Store(true)
			}
			require.Eventually(t, ls.IsThermalBatteryActive, 10*time.Second, 10*time.Millisecond,
				"a re-check should start preconditioning")

			// AND: energy drops to green, so the zones coast
			t.Log("WHEN: Energy drops to green")
			require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
			coastSnapshot := server.ServiceCallCount()

			// THEN: the zones still coast after the next re-checks would have run
			t.Log("THEN: The zones coast, with no second shift")
			assert.Never(t, func() bool { return !battery().HysteresisActive }, 5*recheck, 10*time.Millisecond,
				"INVARIANT: a stale deferral must not end the coasting period")
			for _, zone := range zones {
				assert.Nil(t, climateSetpointForEntity(server.GetServiceCallsSince(coastSnapshot), zone),
					"INVARIANT: no setpoint command while %s coasts at green", zone)
				assert.Equal(t, "preconditioning_coast", ls.GetShadowState().Outputs.ThermostatOwners[zone])
			}

			// AND: white energy still resumes preconditioning
			t.Log("THEN: White energy ends the coasting period")
			require.NoError(t, manager.SetString("currentEnergyLevel", "white"))
			assert.False(t, battery().HysteresisActive)
			assert.True(t, ls.IsThermalBatteryActive())
		})
	}
}
