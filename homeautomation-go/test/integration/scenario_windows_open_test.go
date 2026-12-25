package integration

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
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
		t.Run(mode, func(t *testing.T) { testWindowsRecovery(t, mode, "") })
	}
}

func TestScenario_WindowsOpen_RecoversComfortAfterSheddingAndRestart(t *testing.T) {
	for _, level := range []string{"red", "green"} {
		t.Run(level, func(t *testing.T) { testWindowsRecovery(t, "heat_cool", level) })
	}
}

func testWindowsRecovery(t *testing.T, mode, restartLevel string) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const windows = "input_boolean.hvac_windows_open"
	const heating = "climate.most_of_house_thermostat"
	const cooling = "climate.primary_suite_thermostat"
	const charger = "switch.example_ev"

	// GIVEN: The two zones have different modes and comfort targets.
	server.SetState(windows, "off", nil)
	server.SetState("input_text.hvac_windows_targets", "", nil)
	server.SetState("input_text.hvac_shedding_targets", "", nil)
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

	startManager := func() *loadshedding.Manager {
		manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
			false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{Switch: charger})
		manager.SetThermalBatteryPollIntervalForTesting(100 * time.Millisecond)
		manager.SetRateLimitIntervalForTesting(0)
		require.NoError(t, manager.Start())
		return manager
	}
	manager := startManager()
	defer func() { manager.Stop() }()

	if restartLevel != "" {
		require.NoError(t, state.SetString("currentEnergyLevel", "red"))
		require.Eventually(t, manager.IsLoadSheddingOn, 2*time.Second, 10*time.Millisecond)
		server.SetState(heating, "heat", map[string]interface{}{"temperature": 65.0, "current_temperature": 70.0})
		server.SetState(cooling, mode, map[string]interface{}{
			"target_temp_low": 65.0, "target_temp_high": 80.0, "current_temperature": 74.0,
		})
		require.Eventually(t, func() bool {
			heat, heatErr := client.GetState(heating)
			cool, coolErr := client.GetState(cooling)
			return heatErr == nil && coolErr == nil && heat.Attributes["temperature"] == 65.0 &&
				cool.Attributes["target_temp_high"] == 80.0
		}, 2*time.Second, 10*time.Millisecond)
		manager.Stop()
		var restoresAttempted atomic.Int32
		if restartLevel == "green" {
			server.SetServiceResponder("switch", "turn_on", func(call ServiceCall) (interface{}, error) {
				if call.ServiceData["entity_id"] == charger && restoresAttempted.Add(1) == 1 {
					return nil, fmt.Errorf("charger temporarily unavailable")
				}
				if _, ok := call.ServiceData["entity_id"].([]interface{}); ok {
					return nil, fmt.Errorf("thermostat hold temporarily unavailable")
				}
				return nil, nil
			})
			// Energy recovers and ventilation starts while the controller is down.
			server.SetState(windows, "on", nil)
			server.SetState(cooling, "unavailable", nil)
			require.NoError(t, state.SetString("currentEnergyLevel", "green"))
		}
		manager = startManager()
		if restartLevel == "green" {
			journal, err := client.GetState("input_text.hvac_shedding_targets")
			require.NoError(t, err)
			require.Contains(t, journal.State, "74", "an unavailable zone still needs its comfort snapshot")
			require.Eventually(t, func() bool { return restoresAttempted.Load() >= 2 },
				2*time.Second, 10*time.Millisecond, "retry charging restoration before the thermostat returns")
			chargerCalls := func(action string) int {
				count := 0
				for _, call := range server.GetServiceCalls() {
					if call.Domain == "switch" && call.Service == action && call.ServiceData["entity_id"] == charger {
						count++
					}
				}
				return count
			}
			for range 2 {
				sheds := chargerCalls("turn_off")
				require.NoError(t, state.SetString("currentEnergyLevel", "red"))
				require.Eventually(t, func() bool { return chargerCalls("turn_off") > sheds },
					2*time.Second, 10*time.Millisecond, "red must shed charging even while HVAC handoff is pending")
				restores := chargerCalls("turn_on")
				require.NoError(t, state.SetString("currentEnergyLevel", "green"))
				require.Eventually(t, func() bool { return chargerCalls("turn_on") > restores },
					2*time.Second, 10*time.Millisecond)
			}
			server.SetServiceResponder("switch", "turn_on", nil)
			server.SetState(cooling, mode, map[string]interface{}{
				"target_temp_low": 65.0, "target_temp_high": 80.0, "current_temperature": 74.0,
			})
			require.Eventually(t, func() bool {
				journal, err := client.GetState("input_text.hvac_shedding_targets")
				return err == nil && journal.State == "[]"
			}, 2*time.Second, 10*time.Millisecond, "retire the snapshot after both zones have taken ownership")
		}
	}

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

	if restartLevel != "" {
		journal, err := client.GetState("input_text.hvac_windows_targets")
		require.NoError(t, err)
		require.Contains(t, journal.State, "70")
		require.Contains(t, journal.State, "74")
	}

	// WHEN: The windows close after the rooms have drifted from their targets.
	heatFirst, coolFirst, coolLowFirst := 65.0, 80.0, 65.0
	if restartLevel == "green" {
		heatFirst, coolFirst, coolLowFirst = 66, 79, 68
		server.SetState(heating, "off", map[string]interface{}{"current_temperature": 65.0})
		coolState("off", 80, 80)
		server.SetState(windows, "off", nil)
	} else {
		server.SetState(heating, "off", map[string]interface{}{"temperature": 70.0, "current_temperature": 66.0})
		coolState("off", 74, 78)
		// Restart with a pending journal, closed windows and red energy.
		manager.Stop()
		server.SetState(windows, "off", nil)
		require.NoError(t, state.SetString("currentEnergyLevel", "red"))
		manager = startManager()
	}
	holdBeforeRecovery := func(entity, hold string) bool {
		held := false
		for _, call := range server.GetServiceCalls() {
			if call.Domain == "switch" && call.Service == "turn_on" && call.ServiceData["entity_id"] == hold {
				held = true
			}
			if call.Domain == "climate" && call.Service == "set_temperature" && call.ServiceData["entity_id"] == entity {
				return held
			}
		}
		return false
	}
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
		return heat != nil && heat.ServiceData["temperature"] == heatFirst && heat.ServiceData["hvac_mode"] == "heat" &&
			cool != nil && cool.ServiceData[coolTargetKey] == coolFirst && cool.ServiceData["hvac_mode"] == mode &&
			(mode != "heat_cool" || cool.ServiceData["target_temp_low"] == coolLowFirst)
	}, 2*time.Second, 10*time.Millisecond, "first requests must resume in the saved modes with bounded targets")
	require.True(t, holdBeforeRecovery(heating, "switch.most_of_house_thermostat_hold"))
	require.True(t, holdBeforeRecovery(cooling, "switch.primary_suite_thermostat_hold"))
	if restartLevel != "green" {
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
	}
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
		server.SetState(heating, "heat", map[string]interface{}{"temperature": min(69.0, 65.0+room), "current_temperature": min(69.75, 64.75+room)})
		coolState(mode, 80-room, 80.25-room)
		require.Eventually(t, func() bool {
			heat := climateSetpointForEntity(server.GetServiceCalls(), heating)
			cool := climateSetpointForEntity(server.GetServiceCalls(), cooling)
			return heat.ServiceData["temperature"] == min(70.0, 66.0+room) && cool.ServiceData[coolTargetKey] == 79.0-room
		}, 2*time.Second, 10*time.Millisecond)
	}

	// THEN: The schedule cannot take over before either thermostat confirms its comfort target.
	for _, call := range server.GetServiceCalls() {
		if call.Domain == "switch" && call.Service == "turn_off" {
			require.NotContains(t, fmt.Sprint(call.ServiceData["entity_id"]), "_thermostat_hold")
		}
	}

	// THEN: The saved targets are cleared only once both thermostats report restoration.
	server.SetState(heating, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
	coolState(mode, 74, 74)
	require.Eventually(t, func() bool {
		journal, err := client.GetState("input_text.hvac_windows_targets")
		return err == nil && journal.State == "[]"
	}, 2*time.Second, 10*time.Millisecond)
	require.NotNil(t, server.FindServiceCall("switch", "turn_off", "switch.most_of_house_thermostat_hold"))
	require.NotNil(t, server.FindServiceCall("switch", "turn_off", "switch.primary_suite_thermostat_hold"))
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
	server.SetState("input_text.hvac_shedding_targets", "", nil)
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	server.SetState("climate.primary_suite_thermostat", "off", nil)
	server.SetState(climate, "auto", map[string]interface{}{
		"target_temp_low": 70.0, "target_temp_high": 76.0, "current_temperature": 70.0,
	})
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))

	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{Switch: "switch.example_ev"})
	manager.SetThermalBatteryPollIntervalForTesting(100 * time.Millisecond)
	manager.SetRateLimitIntervalForTesting(0)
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
	require.Equal(t, "auto", call.ServiceData["hvac_mode"])
	require.Equal(t, 67.0, call.ServiceData["target_temp_low"])
	require.Equal(t, 76.0, call.ServiceData["target_temp_high"])

	// The energy update arrives as the final hold release is accepted. The
	// thermostat integration can still report the prior hold state at that point.
	const hold = "switch.most_of_house_thermostat_hold"
	server.SetState(hold, "on", nil)
	server.SetServiceResponder("switch", "turn_off", func(call ServiceCall) (interface{}, error) {
		if call.ServiceData["entity_id"] == hold {
			server.SetState("input_text.current_energy_level", "red", nil)
		}
		return nil, nil
	})
	for step := 68.0; step <= 70; step++ {
		server.SetState(climate, "auto", map[string]interface{}{
			"target_temp_low": step - 1, "target_temp_high": 76.0, "current_temperature": step - 1,
		})
		require.Eventually(t, func() bool {
			call := climateSetpointForEntity(server.GetServiceCalls(), climate)
			return call != nil && call.ServiceData["target_temp_low"] == step
		}, 2*time.Second, 10*time.Millisecond)
	}
	server.SetState(climate, "auto", map[string]interface{}{
		"target_temp_low": 70.0, "target_temp_high": 76.0, "current_temperature": 70.0,
	})
	require.Eventually(t, func() bool {
		for _, call := range server.GetServiceCalls() {
			if call.Domain == "climate" && call.Service == "set_temperature" &&
				call.ServiceData["target_temp_low"] == 65.0 {
				return server.FindServiceCall("switch", "turn_off", "switch.example_ev") != nil
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "red must shed the EV load even while the prior hold still reads on")
}

// A saved snapshot cannot prove that the HVAC and EV commands succeeded.
func TestScenario_WindowsOpen_RestartAfterIncompleteShedding(t *testing.T) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const climate = "climate.most_of_house_thermostat"
	const journal = "input_text.hvac_shedding_targets"
	server.SetState("input_boolean.hvac_windows_open", "off", nil)
	server.SetState("input_text.hvac_windows_targets", "[]", nil)
	server.SetState(journal, "[]", nil)
	server.SetState(climate, "heat", map[string]interface{}{"temperature": 70.0})
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "red"))

	start := func() *loadshedding.Manager {
		manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
			false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{Switch: "switch.example_ev"})
		manager.SetRateLimitIntervalForTesting(0)
		require.NoError(t, manager.Start())
		return manager
	}

	server.SetServiceResponder("switch", "turn_on", func(call ServiceCall) (interface{}, error) {
		return nil, fmt.Errorf("temporarily unavailable")
	})
	manager := start()
	require.False(t, manager.IsLoadSheddingOn())
	saved, err := client.GetState(journal)
	require.NoError(t, err)
	require.Contains(t, saved.State, "70")
	manager.Stop()

	server.SetServiceResponder("switch", "turn_on", func(call ServiceCall) (interface{}, error) { return nil, nil })
	require.NoError(t, state.SetString("currentEnergyLevel", "yellow"))
	manager = start()
	defer manager.Stop()

	require.NoError(t, state.SetString("currentEnergyLevel", "red"))
	require.Eventually(t, func() bool {
		count := 0
		for _, call := range server.GetServiceCalls() {
			if call.Domain == "switch" && call.Service == "turn_off" &&
				call.ServiceData["entity_id"] == "switch.example_ev" {
				count++
			}
		}
		return count >= 2
	}, 2*time.Second, 10*time.Millisecond)
}

func TestScenario_WindowsOpen_StaleSheddingJournalDoesNotReplaceNewComfort(t *testing.T) {
	t.Run("red first", func(t *testing.T) { testStaleSheddingJournal(t, false) })
	t.Run("ventilation first", func(t *testing.T) { testStaleSheddingJournal(t, true) })
}

func testStaleSheddingJournal(t *testing.T, ventilateFirst bool) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const climate = "climate.most_of_house_thermostat"
	const journal = "input_text.hvac_shedding_targets"
	server.SetState("input_boolean.hvac_windows_open", "off", nil)
	server.SetState("input_text.hvac_windows_targets", "[]", nil)
	server.SetState(journal, "[]", nil)
	server.SetState(climate, "heat", map[string]interface{}{"temperature": 70.0})
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "red"))

	start := func() *loadshedding.Manager {
		manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
			false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{Switch: "switch.example_ev"})
		manager.SetThermalBatteryPollIntervalForTesting(100 * time.Millisecond)
		manager.SetRateLimitIntervalForTesting(0)
		require.NoError(t, manager.Start())
		return manager
	}
	manager := start()
	server.SetServiceResponder("input_text", "set_value", func(call ServiceCall) (interface{}, error) {
		if call.ServiceData["entity_id"] == journal {
			return nil, fmt.Errorf("temporarily unavailable")
		}
		return nil, nil
	})
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))
	require.Eventually(t, func() bool { return !manager.IsLoadSheddingOn() }, 2*time.Second, 10*time.Millisecond)
	saved, err := client.GetState(journal)
	require.NoError(t, err)
	require.Contains(t, saved.State, "70")
	manager.Stop()

	// The schedule resumed and has a new target when the controller restarts.
	server.SetServiceResponder("input_text", "set_value", nil)
	server.SetState(climate, "unavailable", nil)
	require.Eventually(t, func() bool {
		current, err := client.GetState(climate)
		return err == nil && current.State == "unavailable"
	}, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, state.SetString("currentEnergyLevel", "yellow"))
	manager = start()
	defer manager.Stop()
	server.SetState(climate, "heat", map[string]interface{}{"temperature": 72.0})
	require.Eventually(t, func() bool {
		current, err := client.GetState(climate)
		return err == nil && current.Attributes["temperature"] == 72.0
	}, 2*time.Second, 10*time.Millisecond)
	if ventilateFirst {
		server.SetState("input_boolean.hvac_windows_open", "on", nil)
		require.Eventually(t, func() bool {
			saved, err := client.GetState("input_text.hvac_windows_targets")
			return err == nil && strings.Contains(saved.State, "72")
		}, 2*time.Second, 10*time.Millisecond, "ventilation must capture the new target before red")
		return
	}
	require.NoError(t, state.SetString("currentEnergyLevel", "red"))
	require.Eventually(t, func() bool {
		saved, err := client.GetState(journal)
		return err == nil && manager.IsLoadSheddingOn() && strings.Contains(saved.State, "72")
	}, 2*time.Second, 10*time.Millisecond)

	// A second failed clear is retried by the worker when HA accepts writes again.
	server.SetServiceResponder("input_text", "set_value", func(call ServiceCall) (interface{}, error) {
		if call.ServiceData["entity_id"] == journal {
			return nil, fmt.Errorf("temporarily unavailable")
		}
		return nil, nil
	})
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))
	require.Eventually(t, func() bool { return !manager.IsLoadSheddingOn() }, 2*time.Second, 10*time.Millisecond)
	saved, err = client.GetState(journal)
	require.NoError(t, err)
	require.Contains(t, saved.State, "72")
	server.SetServiceResponder("input_text", "set_value", nil)
	require.Eventually(t, func() bool {
		saved, err := client.GetState(journal)
		return err == nil && saved.State == "[]"
	}, 2*time.Second, 10*time.Millisecond)

}

func TestScenario_WindowsOpen_RedTransitionDuringStartupHoldCleanup(t *testing.T) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const hold = "switch.most_of_house_thermostat_hold"
	server.SetState(hold, "on", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "on", nil)
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))
	registry := shadowstate.NewSubscriptionRegistry()
	cleanupSubscriptions := make(chan []string, 1)
	server.SetServiceResponder("switch", "turn_off", func(call ServiceCall) (interface{}, error) {
		if !strings.Contains(fmt.Sprint(call.ServiceData["entity_id"]), hold) {
			return nil, nil
		}
		cleanupSubscriptions <- registry.GetStateSubscriptions("loadshedding")
		server.SetState(hold, "off", nil)
		server.SetState("input_text.current_energy_level", "red", nil)
		return nil, nil
	})
	server.SetServiceResponder("switch", "turn_on", func(call ServiceCall) (interface{}, error) {
		server.SetState(hold, "on", nil)
		return nil, nil
	})

	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, registry, nil, config.EVChargerConfig{})
	manager.SetThermalBatteryHoldRevertDelayForTesting(100 * time.Millisecond)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	select {
	case subscriptions := <-cleanupSubscriptions:
		require.NotContains(t, subscriptions, "currentEnergyLevel")
	default:
		t.Fatal("startup did not clear the stale hold")
	}
	require.Eventually(t, func() bool {
		current, err := client.GetState(hold)
		return err == nil && current.State == "on" && manager.IsLoadSheddingOn()
	}, 2*time.Second, 10*time.Millisecond)
}
