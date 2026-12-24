package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

func TestScenario_WindowsOpen_RecoversHeatingAndCooling(t *testing.T) {
	for _, mode := range []string{"cool", "heat_cool"} {
		t.Run(mode, func(t *testing.T) { testWindowsRecovery(t, mode) })
	}
}

func testWindowsRecovery(t *testing.T, mode string) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const windows = "input_boolean.hvac_windows_open"
	const heating = "climate.most_of_house_thermostat"
	const cooling = "climate.primary_suite_thermostat"

	// GIVEN: The two zones have different modes and comfort targets.
	server.SetState(windows, "off", nil)
	server.SetState("input_text.hvac_windows_targets", "", nil)
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
	coolState := func(hvacMode string, target, room float64) {
		attrs := map[string]interface{}{"temperature": target, "current_temperature": room}
		if mode == "heat_cool" {
			delete(attrs, "temperature")
			attrs["target_temp_low"] = 68.0
			attrs["target_temp_high"] = target
		}
		server.SetState(cooling, hvacMode, attrs)
	}
	coolTargetKey := "temperature"
	if mode == "heat_cool" {
		coolTargetKey = "target_temp_high"
	}
	coolState(mode, 74, 74)
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))

	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	manager.SetThermalBatteryPollIntervalForTesting(100 * time.Millisecond)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	// WHEN: Ventilation starts.
	server.SetState(windows, "on", nil)

	// THEN: Both zones turn off.
	require.Eventually(t, func() bool {
		for _, entity := range []string{heating, cooling} {
			call := server.FindServiceCall("climate", "set_hvac_mode", entity)
			if call == nil || call.ServiceData["hvac_mode"] != "off" {
				return false
			}
		}
		return true
	}, 2*time.Second, 10*time.Millisecond, "ventilation should pause both zones")

	// WHEN: The windows close after the rooms have drifted from their targets.
	server.SetState(heating, "off", map[string]interface{}{"temperature": 70.0, "current_temperature": 66.0})
	coolState("off", 74, 78)
	// Restart with a pending journal, closed windows and red energy.
	manager.Stop()
	server.SetState(windows, "off", nil)
	require.NoError(t, state.SetString("currentEnergyLevel", "red"))
	manager.SetRateLimitIntervalForTesting(0)
	require.NoError(t, manager.Start())
	first := func(entity string) *ServiceCall {
		for _, call := range server.GetServiceCalls() {
			if call.Domain == "climate" && call.Service == "set_temperature" && call.ServiceData["entity_id"] == entity {
				return &call
			}
		}
		return nil
	}
	require.Eventually(t, func() bool {
		heat, cool := first(heating), first(cooling)
		return heat != nil && heat.ServiceData["temperature"] == 65.0 && heat.ServiceData["hvac_mode"] == "heat" &&
			cool != nil && cool.ServiceData[coolTargetKey] == 80.0 && cool.ServiceData["hvac_mode"] == mode &&
			(mode != "heat_cool" || cool.ServiceData["target_temp_low"] == 65.0)
	}, 2*time.Second, 10*time.Millisecond, "first requests must resume at the restricted targets")
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 65.0, "current_temperature": 66.0})
	coolState(mode, 80, 78)
	require.Never(t, func() bool {
		journal, err := client.GetState("input_text.hvac_windows_targets")
		return err == nil && journal.State == "[]"
	}, 250*time.Millisecond, 10*time.Millisecond, "restricted recovery must retain the journal")

	require.NoError(t, state.SetString("currentEnergyLevel", "green"))
	require.Eventually(t, func() bool {
		heat := climateSetpointForEntity(server.GetServiceCalls(), heating)
		cool := climateSetpointForEntity(server.GetServiceCalls(), cooling)
		return heat != nil && heat.ServiceData["temperature"] == 66.0 &&
			cool != nil && cool.ServiceData[coolTargetKey] == 79.0
	}, 2*time.Second, 10*time.Millisecond)
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 66.0, "current_temperature": 65.0})
	coolState(mode, 79, 80)
	require.Never(t, func() bool {
		for _, call := range server.GetServiceCalls() {
			if call.Domain == "climate" && call.Service == "set_temperature" {
				heat, _ := call.ServiceData["temperature"].(float64)
				cool, _ := call.ServiceData[coolTargetKey].(float64)
				switch call.ServiceData["entity_id"] {
				case heating:
					if heat > 66 {
						return true
					}
				case cooling:
					if cool < 79 {
						return true
					}
				}
			}
		}
		return false
	}, 250*time.Millisecond, 10*time.Millisecond, "the room must approach its step before demand increases")

	// THEN: Each room advances in one-degree steps as it catches up.
	for step := 1; step <= 5; step++ {
		room := float64(step)
		server.SetState(heating, "heat", map[string]interface{}{"temperature": min(70.0, 65.0+room), "current_temperature": min(69.75, 64.75+room)})
		coolState(mode, 80-room, 80.25-room)
		require.Eventually(t, func() bool {
			heat := climateSetpointForEntity(server.GetServiceCalls(), heating)
			cool := climateSetpointForEntity(server.GetServiceCalls(), cooling)
			return heat.ServiceData["temperature"] == min(70.0, 66.0+room) && cool.ServiceData[coolTargetKey] == 79.0-room
		}, 2*time.Second, 10*time.Millisecond)
	}

	// THEN: The saved targets are cleared only once both thermostats report restoration.
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
	coolState(mode, 74, 74)
	require.Eventually(t, func() bool {
		journal, err := client.GetState("input_text.hvac_windows_targets")
		return err == nil && journal.State == "[]"
	}, 2*time.Second, 10*time.Millisecond)
}

// The room cools while HVAC is paused. Resuming an automatic band must send the
// bounded heating target with the mode, even before the thermostat acknowledges either.
func TestScenario_WindowsOpen_ResumesAutomaticHeatingNearRoomTemperature(t *testing.T) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const windows = "input_boolean.hvac_windows_open"
	const climate = "climate.most_of_house_thermostat"
	server.SetState(windows, "off", nil)
	server.SetState("input_text.hvac_windows_targets", "", nil)
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	server.SetState("climate.primary_suite_thermostat", "off", nil)
	server.SetState(climate, "heat_cool", map[string]interface{}{
		"target_temp_low": 70.0, "target_temp_high": 76.0, "current_temperature": 70.0,
	})
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))

	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	require.NoError(t, manager.Start())
	defer manager.Stop()

	server.SetState(windows, "on", nil)
	require.Eventually(t, func() bool {
		call := server.FindServiceCall("climate", "set_hvac_mode", climate)
		return call != nil && call.ServiceData["hvac_mode"] == "off"
	}, 2*time.Second, 10*time.Millisecond)

	server.SetState(climate, "off", map[string]interface{}{"current_temperature": 66.0})
	server.SetState(windows, "off", nil)
	require.Eventually(t, func() bool {
		return server.FindServiceCall("climate", "set_temperature", climate) != nil
	}, 2*time.Second, 10*time.Millisecond)
	call := server.FindServiceCall("climate", "set_temperature", climate)
	require.Equal(t, "heat_cool", call.ServiceData["hvac_mode"])
	require.Equal(t, 67.0, call.ServiceData["target_temp_low"])
	require.Equal(t, 76.0, call.ServiceData["target_temp_high"])
}
