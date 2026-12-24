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
	server.SetState(cooling, "cool", map[string]interface{}{"temperature": 74.0, "current_temperature": 74.0})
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
	server.SetState(cooling, "off", map[string]interface{}{"temperature": 74.0, "current_temperature": 78.0})
	// Restart after pausing to verify the saved targets survive the controller lifecycle.
	manager.Stop()
	require.NoError(t, manager.Start())
	server.SetState(windows, "off", nil)
	require.Eventually(t, func() bool {
		heat := climateSetpointForEntity(server.GetServiceCalls(), heating)
		cool := climateSetpointForEntity(server.GetServiceCalls(), cooling)
		return heat != nil && heat.ServiceData["temperature"] == 67.0 &&
			cool != nil && cool.ServiceData["temperature"] == 77.0
	}, 2*time.Second, 10*time.Millisecond, "first targets should be one degree from room temperature")

	// INVARIANT: A room that has not warmed up or cooled down must not be given a larger demand.
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 67.0, "current_temperature": 66.0})
	server.SetState(cooling, "cool", map[string]interface{}{"temperature": 77.0, "current_temperature": 78.0})
	time.Sleep(250 * time.Millisecond)
	require.Equal(t, 67.0, climateSetpointForEntity(server.GetServiceCalls(), heating).ServiceData["temperature"])
	require.Equal(t, 77.0, climateSetpointForEntity(server.GetServiceCalls(), cooling).ServiceData["temperature"])

	// THEN: Each room advances in one-degree steps as it catches up.
	for step := 1; step <= 3; step++ {
		room := float64(step)
		server.SetState(heating, "heat", map[string]interface{}{"temperature": 66.0 + room, "current_temperature": 66.0 + room})
		server.SetState(cooling, "cool", map[string]interface{}{"temperature": 78.0 - room, "current_temperature": 78.0 - room})
		require.Eventually(t, func() bool {
			heat := climateSetpointForEntity(server.GetServiceCalls(), heating)
			cool := climateSetpointForEntity(server.GetServiceCalls(), cooling)
			return heat.ServiceData["temperature"] == 67.0+room && cool.ServiceData["temperature"] == 77.0-room
		}, 2*time.Second, 10*time.Millisecond)
	}

	// THEN: The saved targets are cleared only once both thermostats report restoration.
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
	server.SetState(cooling, "cool", map[string]interface{}{"temperature": 74.0, "current_temperature": 74.0})
	require.Eventually(t, func() bool {
		journal, err := client.GetState("input_text.hvac_windows_targets")
		return err == nil && journal.State == "[]"
	}, 2*time.Second, 10*time.Millisecond)

}
