package integration

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestScenario_WindowsOpen_RecoversHeatingAndCooling(t *testing.T) {
	for _, mode := range []string{"cool", "heat_cool"} {
		t.Run(mode, func(t *testing.T) { testWindowsRecovery(t, mode, false, false) })
	}
}

func TestScenario_WindowsOpen_RecoversComfortAfterSheddingAndRestart(t *testing.T) {
	testWindowsRecovery(t, "heat_cool", true, false)
}

func TestScenario_WindowsOpen_SheddingCarriesThroughYellowRestart(t *testing.T) {
	testWindowsRecovery(t, "heat_cool", false, true)
}

func testWindowsRecovery(t *testing.T, mode string, shedFirst, ventilateFirst bool) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const windows = "input_boolean.hvac_windows_open"
	const heating = "climate.most_of_house_thermostat"
	const cooling = "climate.primary_suite_thermostat"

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
			false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
		manager.SetThermalBatteryPollIntervalForTesting(100 * time.Millisecond)
		manager.SetRateLimitIntervalForTesting(0)
		require.NoError(t, manager.Start())
		return manager
	}
	manager := startManager()
	defer func() { manager.Stop() }()

	if shedFirst {
		server.SetServiceResponder("climate", "set_temperature", func(call ServiceCall) (interface{}, error) {
			if _, batch := call.ServiceData["entity_id"].([]interface{}); batch {
				server.SetState(heating, "heat", map[string]interface{}{"temperature": 65.0, "current_temperature": 70.0})
				server.SetState(cooling, mode, map[string]interface{}{
					"target_temp_low": 65.0, "target_temp_high": 80.0, "current_temperature": 74.0,
				})
			}
			return nil, nil
		})
		require.NoError(t, state.SetString("currentEnergyLevel", "red"))
		require.Eventually(t, manager.IsLoadSheddingOn, 2*time.Second, 10*time.Millisecond)
		snapshotIndex, wideningIndex := -1, -1
		for index, call := range server.GetServiceCalls() {
			if call.Domain == "input_text" && call.Service == "set_value" &&
				call.ServiceData["entity_id"] == "input_text.hvac_shedding_targets" {
				snapshotIndex = index
			}
			if call.Domain == "climate" && call.Service == "set_temperature" {
				wideningIndex = index
			}
		}
		require.GreaterOrEqual(t, snapshotIndex, 0)
		require.Greater(t, wideningIndex, snapshotIndex, "snapshot comfort targets before widening")
		require.Eventually(t, func() bool {
			current, err := client.GetState(cooling)
			return err == nil && current.Attributes["target_temp_high"] == 80.0
		}, 2*time.Second, 10*time.Millisecond)
		manager.Stop()
		manager = startManager()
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

	// WHEN: The windows close after the rooms have drifted from their targets.
	server.SetState(heating, "off", map[string]interface{}{"temperature": 70.0, "current_temperature": 66.0})
	coolState("off", 74, 78)
	restartLevel := "red"
	if ventilateFirst {
		require.NoError(t, state.SetString("currentEnergyLevel", "red"))
		require.True(t, manager.IsLoadSheddingOn())
		require.Zero(t, server.CountServiceCalls("climate", "set_temperature"), "both targets belong to ventilation")
		restartLevel = "yellow"
	}
	manager.Stop()
	if !ventilateFirst {
		server.SetState(windows, "off", nil)
	}
	require.NoError(t, state.SetString("currentEnergyLevel", restartLevel))
	manager = startManager()
	if ventilateFirst {
		server.SetState(windows, "off", nil)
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
		return heat != nil && heat.ServiceData["temperature"] == 65.0 && heat.ServiceData["hvac_mode"] == "heat" &&
			cool != nil && cool.ServiceData[coolTargetKey] == 80.0 && cool.ServiceData["hvac_mode"] == mode &&
			(mode != "heat_cool" || cool.ServiceData["target_temp_low"] == 65.0)
	}, 2*time.Second, 10*time.Millisecond, "first requests must resume at the restricted targets")
	require.True(t, holdBeforeRecovery(heating, "switch.most_of_house_thermostat_hold"))
	require.True(t, holdBeforeRecovery(cooling, "switch.primary_suite_thermostat_hold"))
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

	if shedFirst {
		manager.Stop()
		server.SetState(heating, "heat", map[string]interface{}{"temperature": 66.0, "current_temperature": 65.75})
		coolState(mode, 79, 79.25)
		manager = startManager()
	}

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
	if ventilateFirst {
		journal, err := client.GetState("input_text.hvac_shedding_targets")
		require.NoError(t, err)
		require.Equal(t, "[]", journal.State, "green clears the persisted shedding engagement")
	}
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

func TestScenario_WindowsOpen_StartupClearsOnlyUnownedHold(t *testing.T) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const owned = "switch.most_of_house_thermostat_hold"
	const unowned = "switch.primary_suite_thermostat_hold"
	server.SetState("input_boolean.hvac_windows_open", "off", nil)
	server.SetState("input_text.hvac_windows_targets",
		`[{"entityId":"climate.most_of_house_thermostat","hvacMode":"heat","targetTemp":70}]`, nil)
	server.SetState("input_text.hvac_shedding_targets", "", nil)
	server.SetState(owned, "on", nil)
	server.SetState(unowned, "on", nil)
	server.SetState("climate.most_of_house_thermostat", "off", map[string]interface{}{"current_temperature": 66.0})
	server.SetState("climate.primary_suite_thermostat", "unavailable", nil)
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))

	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	manager.SetThermalBatteryHoldRevertDelayForTesting(10 * time.Millisecond)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	clearedUnowned := false
	for _, call := range server.GetServiceCalls() {
		if call.Domain == "switch" && call.Service == "turn_off" {
			entities := fmt.Sprint(call.ServiceData["entity_id"])
			require.NotContains(t, entities, owned)
			clearedUnowned = clearedUnowned || strings.Contains(entities, unowned)
		}
	}
	require.True(t, clearedUnowned)
	require.NotNil(t, server.FindServiceCall("climate", "set_temperature", "climate.most_of_house_thermostat"))
}

func TestScenario_WindowsOpen_CloseBeforePauseStateArrives(t *testing.T) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const windows = "input_boolean.hvac_windows_open"
	const journal = "input_text.hvac_windows_targets"
	const climate = "climate.most_of_house_thermostat"
	const hold = "switch.most_of_house_thermostat_hold"
	server.SetState(windows, "off", nil)
	server.SetState(journal, "", nil)
	server.SetState(climate, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
	server.SetState("climate.primary_suite_thermostat", "off", nil)
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetString("currentEnergyLevel", "green"))
	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	const poll = 50 * time.Millisecond
	manager.SetThermalBatteryPollIntervalForTesting(poll)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	server.SetState(windows, "on", nil)
	require.Eventually(t, func() bool { return server.CountServiceCalls("climate", "set_hvac_mode") > 0 },
		2*time.Second, 5*time.Millisecond)
	_, err := client.GetAllStates()
	require.NoError(t, err)
	server.SetState(windows, "off", nil)
	require.Never(t, func() bool {
		return server.FindServiceCall("switch", "turn_off", hold) != nil
	}, 3*poll, 5*time.Millisecond, "the accepted pause has not reported off yet")

	server.SetState(climate, "off", map[string]interface{}{"current_temperature": 68.0})
	require.Eventually(t, func() bool {
		call := climateSetpointForEntity(server.GetServiceCalls(), climate)
		return call != nil && call.ServiceData["hvac_mode"] == "heat" && call.ServiceData["temperature"] == 69.0
	}, 2*time.Second, 5*time.Millisecond, "resume with the first bounded setpoint")
	server.SetState(climate, "heat", map[string]interface{}{"temperature": 69.0, "current_temperature": 69.0})
	require.Eventually(t, func() bool {
		call := climateSetpointForEntity(server.GetServiceCalls(), climate)
		return call != nil && call.ServiceData["temperature"] == 70.0
	}, 2*time.Second, 5*time.Millisecond)
	server.SetState(climate, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
	require.Eventually(t, func() bool {
		return server.FindServiceCall("switch", "turn_off", hold) != nil
	}, 2*time.Second, 5*time.Millisecond)
}

func TestScenario_WindowsOpen_RechecksWhiteAfterRecovery(t *testing.T) {
	server, client, state, cleanup := setupTest(t)
	defer cleanup()

	const windows = "input_boolean.hvac_windows_open"
	const journal = "input_text.hvac_windows_targets"
	zones := []string{"climate.most_of_house_thermostat", "climate.primary_suite_thermostat"}
	server.SetState(windows, "off", nil)
	server.SetState(journal, "", nil)
	server.SetState("sensor.weather_station_temperature", "35.0", nil)
	attrs := map[string]interface{}{"target_temp_low": 69.0, "target_temp_high": 72.0, "current_temperature": 69.0}
	for _, zone := range zones {
		server.SetState(zone, "heat_cool", attrs)
	}
	require.NoError(t, state.SyncFromHA())
	require.NoError(t, state.SetBool("isAnyoneHome", true))
	require.NoError(t, state.SetBool("isEveryoneAsleep", false))
	require.NoError(t, state.SetString("currentEnergyLevel", "white"))
	manager := loadshedding.NewManager(context.Background(), client, state, testlogger.New(),
		false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	const poll = 50 * time.Millisecond
	manager.SetThermalBatteryPollIntervalForTesting(poll)
	manager.SetThermalBatteryHoldRevertDelayForTesting(10 * time.Millisecond)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.True(t, manager.IsThermalBatteryActive(), "preconditioning is eligible before ventilation")

	server.SetState(windows, "on", nil)
	for _, zone := range zones {
		require.Eventually(t, func() bool {
			return server.FindServiceCall("climate", "set_hvac_mode", zone) != nil
		}, 2*time.Second, 5*time.Millisecond)
		server.SetState(zone, "off", attrs)
	}
	require.Eventually(t, func() bool { return !manager.IsThermalBatteryActive() }, 2*time.Second, 5*time.Millisecond)
	server.ClearServiceCalls()
	server.SetState(windows, "off", nil)
	require.Eventually(t, func() bool { return server.CountServiceCalls("climate", "set_temperature") >= 2 },
		2*time.Second, 5*time.Millisecond)
	require.Never(t, func() bool {
		for _, call := range server.GetServiceCalls() {
			if call.Domain == "climate" && call.Service == "set_temperature" &&
				(call.ServiceData["target_temp_low"] != 69.0 || call.ServiceData["target_temp_high"] != 72.0) {
				return true
			}
		}
		return false
	}, 3*poll, 5*time.Millisecond, "only recovery may write until the thermostats confirm comfort")
	for _, zone := range zones {
		server.SetState(zone, "heat_cool", attrs)
	}
	require.Eventually(t, manager.IsThermalBatteryActive, 2*time.Second, 5*time.Millisecond,
		"persistent white must be reconsidered after the recovery journal clears")
}

func TestScenario_WindowsOpen_ExpiredSheddingActionCannotOverridePolicy(t *testing.T) {
	for _, pending := range []string{"enable", "disable"} {
		t.Run(pending, func(t *testing.T) {
			server, client, state, cleanup := setupTest(t)
			defer cleanup()

			const windows = "input_boolean.hvac_windows_open"
			const climate = "climate.most_of_house_thermostat"
			const charger = "switch.example_ev"
			server.SetState(windows, "off", nil)
			server.SetState("input_text.hvac_windows_targets", "", nil)
			server.SetState("input_text.hvac_shedding_targets", "", nil)
			server.SetState(climate, "heat", map[string]interface{}{"temperature": 70.0, "current_temperature": 70.0})
			server.SetState("climate.primary_suite_thermostat", "off", nil)
			require.NoError(t, state.SyncFromHA())
			require.NoError(t, state.SetString("currentEnergyLevel", "red"))
			core, logs := observer.New(zap.InfoLevel)
			manager := loadshedding.NewManager(context.Background(), client, state, zap.New(core),
				false, shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{Switch: charger})
			manager.SetRateLimitIntervalForTesting(0)
			manager.SetThermalBatteryPollIntervalForTesting(50 * time.Millisecond)
			done := make(chan struct{}, 1)
			manager.SetDeferredActionDoneCallback(func() { done <- struct{}{} })
			require.NoError(t, manager.Start())
			defer manager.Stop()
			queuedLevel, opposingLevel, chargerService := "green", "red", "turn_on"
			if pending == "enable" {
				require.NoError(t, state.SetString("currentEnergyLevel", "green"))
				queuedLevel, opposingLevel, chargerService = "red", "white", "turn_off"
			}
			manager.SetRateLimitIntervalForTesting(750 * time.Millisecond)
			server.SetState(windows, "on", nil)
			require.Eventually(t, func() bool { return server.CountServiceCalls("climate", "set_hvac_mode") > 0 },
				2*time.Second, 5*time.Millisecond)
			server.SetState(climate, "off", map[string]interface{}{"current_temperature": 64.0})
			require.NoError(t, state.SetString("currentEnergyLevel", queuedLevel))
			require.Len(t, logs.FilterMessage("📅 Scheduling deferred action").All(), 1)

			blocked, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var blockOnce sync.Once
			server.SetServiceResponder("climate", "set_temperature", func(call ServiceCall) (interface{}, error) {
				if call.ServiceData["entity_id"] == climate {
					blockOnce.Do(func() { close(blocked); <-release })
				}
				return nil, nil
			})
			server.ClearServiceCalls()
			server.SetState(windows, "off", nil)
			select {
			case <-blocked:
			case <-time.After(2 * time.Second):
				t.Fatal("recovery did not reach the blocked service")
			}
			require.Eventually(t, func() bool {
				return logs.FilterMessage("⏰ Executing deferred action after rate limit expired").Len() == 1
			}, 2*time.Second, 5*time.Millisecond)
			opposingEvents := logs.FilterMessage("Energy level changed").FilterField(zap.String("new_level", opposingLevel))
			previousEvents := opposingEvents.Len()
			server.SetState("input_text.current_energy_level", opposingLevel, nil)
			require.Eventually(t, func() bool {
				return logs.FilterMessage("Energy level changed").FilterField(zap.String("new_level", opposingLevel)).Len() > previousEvents
			}, 2*time.Second, 5*time.Millisecond)
			yellowDone := make(chan error, 1)
			go func() { yellowDone <- state.SetString("currentEnergyLevel", "yellow") }()
			require.Eventually(t, func() bool {
				level, err := state.GetString("currentEnergyLevel")
				return err == nil && level == "yellow"
			}, 2*time.Second, 5*time.Millisecond, "yellow must carry the opposing policy before the lock is released")
			unblock()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("deferred action did not finish")
			}
			select {
			case err := <-yellowDone:
				require.NoError(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("yellow transition did not finish")
			}
			require.Nil(t, server.FindServiceCall("switch", chargerService, charger))
			for _, call := range server.GetServiceCalls() {
				if _, batch := call.ServiceData["entity_id"].([]interface{}); batch {
					require.NotContains(t, fmt.Sprint(call.ServiceData["entity_id"]), "thermostat", "stale HVAC policy write")
				}
			}
			require.Equal(t, pending == "disable", manager.IsLoadSheddingOn())
		})
	}
}
