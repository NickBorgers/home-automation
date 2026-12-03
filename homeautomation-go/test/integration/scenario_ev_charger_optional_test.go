package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/config"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/evcharger"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Optional EV charger
//
// Story: "The EV charger is configuration. When none is configured, EV safety
// monitoring and the EV load-shedding step do nothing, and load shedding still
// does everything else. When one is configured, both behave as before."
//
// Invariants:
//   - With no EV charger configured, no switch.turn_on/turn_off call targets an
//     EV charger, at any point of a shed → restore cycle.
//   - With no EV charger configured, the evcharger plugin calls no service and
//     sends no alert, even when a charger-like safety sensor turns on.
//   - With a configured charger, shedding turns its switch off, restoring turns it
//     on, and a safety fault turns it off with an alert.
// ============================================================================

// exampleEVCharger is a made-up charger used only by these tests.
var exampleEVCharger = config.EVChargerConfig{
	Switch:            "switch.example_ev_charger",
	OverheatSensor:    "binary_sensor.example_ev_charger_overheat_detected",
	OverCurrentSensor: "binary_sensor.example_ev_charger_over_current_detected",
	OverVoltageSensor: "binary_sensor.example_ev_charger_over_voltage_detected",
	PowerSensor:       "sensor.example_ev_charger_electric_consumption_w",
}

// loadSheddingDehumidifier is load shedding's only single-entity switch other than an EV charger.
// The thermostat holds are sent as one list-valued call.
const loadSheddingDehumidifier = "switch.barn_dehumidifier_power_control"

// evSwitchCalls returns switch.turn_on/turn_off calls that target a single entity other than
// load shedding's dehumidifier. During a shed/restore cycle these can only be EV charger calls.
func evSwitchCalls(calls []ServiceCall) []ServiceCall {
	var out []ServiceCall
	for _, c := range calls {
		if c.Domain != "switch" || (c.Service != "turn_on" && c.Service != "turn_off") {
			continue
		}
		id, ok := c.ServiceData["entity_id"].(string)
		if !ok || id == loadSheddingDehumidifier {
			continue
		}
		out = append(out, c)
	}
	return out
}

// startLoadShedding seeds thermostat holds off and starts a load-shedding manager with no rate limit.
func startLoadShedding(t *testing.T, server *MockHAServer, client *ha.Client, manager *state.Manager,
	ev config.EVChargerConfig) *loadshedding.Manager {
	t.Helper()
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	require.NoError(t, manager.SyncFromHA())

	ls := loadshedding.NewManager(context.Background(), client, manager, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), nil, ev)
	ls.SetRateLimitIntervalForTesting(0)
	require.NoError(t, ls.Start())
	return ls
}

func TestScenario_EVChargerNotConfigured_LoadSheddingSkipsEVStep(t *testing.T) {
	t.Parallel()
	server, client, manager, cleanup := setupTest(t)
	defer cleanup()

	// GIVEN: no EV charger is configured
	t.Log("GIVEN: load shedding runs with no EV charger configured")
	ls := startLoadShedding(t, server, client, manager, config.EVChargerConfig{})
	defer ls.Stop()

	// WHEN: energy drops to red, load shedding starts
	t.Log("WHEN: energy drops to red")
	require.NoError(t, manager.SetString("currentEnergyLevel", "red"))

	// THEN: the thermostat step runs, and no EV charger switch is touched
	t.Log("THEN: thermostats are restricted, no EV charger call")
	waitForServiceCallSince(t, server, 0, "climate", "set_temperature")
	waitForServiceCallWithEntity(t, server, "switch", "turn_off", loadSheddingDehumidifier)
	assert.Empty(t, evSwitchCalls(server.GetServiceCalls()),
		"INVARIANT: no EV charger switch call when none is configured (shed)")

	// WHEN: energy recovers to green, load shedding ends
	t.Log("WHEN: energy recovers to green")
	snapshot := server.ServiceCallCount()
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))

	// THEN: thermostat holds turn off, still no EV charger call
	t.Log("THEN: thermostat holds are released, still no EV charger call")
	waitForServiceCallSince(t, server, snapshot, "switch", "turn_off")
	waitForServiceCallsToStabilizeSince(t, server, snapshot, 300*time.Millisecond)
	assert.Empty(t, evSwitchCalls(server.GetServiceCalls()),
		"INVARIANT: no EV charger switch call when none is configured (restore)")
}

func TestScenario_EVChargerNotConfigured_SafetyPluginDoesNothing(t *testing.T) {
	t.Parallel()
	server, client, manager, cleanup := setupTest(t)
	defer cleanup()

	// GIVEN: no EV charger is configured, and a charger-like sensor exists in Home Assistant
	t.Log("GIVEN: evcharger runs with no EV charger configured")
	server.SetState(exampleEVCharger.Switch, "on", nil)
	server.SetState(exampleEVCharger.OverheatSensor, "off", nil)
	mockAlerter := &alert.MockAlerter{}
	ev := evcharger.NewManager(context.Background(), client, manager, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), mockAlerter, config.EVChargerConfig{})
	require.NoError(t, ev.Start())
	defer ev.Stop()
	snapshot := server.ServiceCallCount()

	// WHEN: that sensor reports overheat
	t.Log("WHEN: a charger-like overheat sensor turns on")
	server.SetState(exampleEVCharger.OverheatSensor, "on", nil)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)

	// THEN: no service call, no alert, shadow state says not configured
	t.Log("THEN: nothing happens and shadow state reports not configured")
	assert.Empty(t, server.GetServiceCallsSince(snapshot), "INVARIANT: unconfigured evcharger calls no service")
	assert.Empty(t, mockAlerter.Calls(), "INVARIANT: unconfigured evcharger sends no alert")
	assert.False(t, ev.GetShadowState().Outputs.Configured)
}

func TestScenario_EVChargerConfigured_ShedRestoreAndSafetyShutoff(t *testing.T) {
	t.Parallel()
	server, client, manager, cleanup := setupTest(t)
	defer cleanup()

	// GIVEN: an example EV charger is configured and on
	t.Log("GIVEN: an example EV charger is configured and switched on")
	server.SetState(exampleEVCharger.Switch, "on", nil)
	server.SetState(exampleEVCharger.OverheatSensor, "off", nil)
	server.SetState(exampleEVCharger.OverCurrentSensor, "off", nil)
	server.SetState(exampleEVCharger.OverVoltageSensor, "off", nil)
	server.SetState(exampleEVCharger.PowerSensor, "0", nil)

	ls := startLoadShedding(t, server, client, manager, exampleEVCharger)
	defer ls.Stop()

	mockAlerter := &alert.MockAlerter{}
	ev := evcharger.NewManager(context.Background(), client, manager, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), mockAlerter, exampleEVCharger)
	require.NoError(t, ev.Start())
	defer ev.Stop()
	assert.True(t, ev.GetShadowState().Outputs.Configured)

	// WHEN/THEN: red sheds the charger
	t.Log("WHEN: energy drops to red → THEN: the EV charger turns off")
	require.NoError(t, manager.SetString("currentEnergyLevel", "red"))
	waitForServiceCallWithEntity(t, server, "switch", "turn_off", exampleEVCharger.Switch)

	// WHEN/THEN: green restores the charger
	t.Log("WHEN: energy recovers to green → THEN: the EV charger turns back on")
	snapshot := server.ServiceCallCount()
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
	waitForServiceCallWithEntitySince(t, server, snapshot, "switch", "turn_on", exampleEVCharger.Switch)

	// WHEN/THEN: overheat shuts the charger off and alerts
	t.Log("WHEN: the overheat sensor turns on → THEN: emergency shutoff and an alert")
	snapshot = server.ServiceCallCount()
	server.SetState(exampleEVCharger.OverheatSensor, "on", nil)
	waitForServiceCallWithEntitySince(t, server, snapshot, "switch", "turn_off", exampleEVCharger.Switch)
	waitForNtfyNotification(t, mockAlerter, "EV Charger Safety Alert")
}
