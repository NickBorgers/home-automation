package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Thermostat arbiter
//
// Story: "Load shedding and preconditioning both change the same thermostats.
// At any moment I can see which one owns them, and a decision that was made for
// an earlier energy level never runs after the level has changed."
//
// Invariants:
//   - Shadow state names the claim that owns each thermostat zone.
//   - A deferred load shedding action that was cancelled never sends a command,
//     even when its timer fired while another decision was still in progress.
// ============================================================================

const (
	arbiterHouseClimate = "climate.most_of_house_thermostat"
	arbiterSuiteClimate = "climate.primary_suite_thermostat"
)

// thermostatHoldCalls returns the switch calls of one service that target the thermostat
// holds. The arbiter sends them as one list-valued call.
func thermostatHoldCalls(calls []ServiceCall, service string) []ServiceCall {
	var out []ServiceCall
	for _, c := range calls {
		if c.Domain != "switch" || c.Service != service {
			continue
		}
		if _, ok := c.ServiceData["entity_id"].([]interface{}); ok {
			out = append(out, c)
		}
	}
	return out
}

func TestScenario_ThermostatArbiter_ShadowShowsOwningClaim(t *testing.T) {
	server, client, manager, cleanup := setupTest(t)
	defer cleanup()

	// GIVEN: Two heat_cool zones on their schedule, someone home and awake, a cold day
	t.Log("GIVEN: Both thermostats follow their own schedule")
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	for _, entity := range []string{arbiterHouseClimate, arbiterSuiteClimate} {
		server.SetState(entity, "heat_cool", map[string]interface{}{
			"target_temp_low": 69.0, "target_temp_high": 72.0, "current_temperature": 70.0,
		})
	}
	server.SetState("sensor.weather_station_temperature", "35.0", nil)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetBool("isAnyoneHome", true))
	require.NoError(t, manager.SetBool("isEveryoneAsleep", false))
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))

	ls := loadshedding.NewManager(context.Background(), client, manager, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	ls.SetRateLimitIntervalForTesting(0)
	ls.SetThermalBatteryHoldRevertDelayForTesting(0)
	ls.SetThermalBatteryHysteresisDurationForTesting(30 * time.Second)
	require.NoError(t, ls.Start())
	defer ls.Stop()

	owners := func() map[string]string { return ls.GetShadowState().Outputs.ThermostatOwners }
	both := func(claim string) map[string]string {
		return map[string]string{arbiterHouseClimate: claim, arbiterSuiteClimate: claim}
	}
	assert.Equal(t, both("schedule"), owners(), "no controller holds the zones at green")

	// WHEN/THEN: Each energy level hands the zones to the expected claim
	t.Log("WHEN: Energy is white, THEN: preconditioning owns the zones")
	require.NoError(t, manager.SetString("currentEnergyLevel", "white"))
	assert.Equal(t, both("preconditioning"), owners())

	t.Log("WHEN: Energy dips to green, THEN: the zones coast")
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
	assert.Equal(t, both("preconditioning_coast"), owners())

	t.Log("WHEN: Energy drops to red, THEN: load shedding owns the zones")
	require.NoError(t, manager.SetString("currentEnergyLevel", "red"))
	assert.Equal(t, both("load_shedding"), owners())

	t.Log("WHEN: Energy is yellow, THEN: load shedding still owns the zones")
	require.NoError(t, manager.SetString("currentEnergyLevel", "yellow"))
	assert.Equal(t, both("load_shedding"), owners())

	t.Log("WHEN: Energy returns to green, THEN: the schedule owns the zones again")
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
	assert.Equal(t, both("schedule"), owners())
}

func TestScenario_ThermostatArbiter_CancelledDeferredActionNeverRuns(t *testing.T) {
	server, client, manager, cleanup := setupTest(t)
	defer cleanup()

	const rateLimit = 300 * time.Millisecond

	// GIVEN: Load shedding is engaged, and a rate-limited "disable" waits on its timer
	t.Log("GIVEN: Shedding is engaged and a deferred disable is pending")
	server.SetState("switch.most_of_house_thermostat_hold", "off", nil)
	server.SetState("switch.primary_suite_thermostat_hold", "off", nil)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))

	ls := loadshedding.NewManager(context.Background(), client, manager, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), nil, config.EVChargerConfig{})
	ls.SetRateLimitIntervalForTesting(rateLimit)
	require.NoError(t, ls.Start())
	defer ls.Stop()

	require.NoError(t, manager.SetString("currentEnergyLevel", "red"))
	require.True(t, ls.IsLoadSheddingOn(), "red engages shedding at once")
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
	require.True(t, ls.IsLoadSheddingOn(), "the disable is rate-limited, so it is deferred")

	// WHEN: Energy drops to red again. The red decision is slow: its first command takes
	// longer than the rest of the rate limit, so the timer of the deferred disable fires
	// while the red decision is still in progress.
	t.Log("WHEN: Red returns, and the deferred disable's timer fires during the red decision")
	server.SetServiceResponder("switch", "turn_off", func(call ServiceCall) (interface{}, error) {
		if id, _ := call.ServiceData["entity_id"].(string); id == loadSheddingDehumidifier {
			time.Sleep(rateLimit + 200*time.Millisecond)
		}
		return nil, nil
	})
	snapshot := server.ServiceCallCount()
	require.NoError(t, manager.SetString("currentEnergyLevel", "red"))
	server.SetServiceResponder("switch", "turn_off", nil)

	// THEN: The cancelled disable sends nothing, and shedding stays engaged at red
	t.Log("THEN: The holds are never released at red")
	assert.Never(t, func() bool {
		return len(thermostatHoldCalls(server.GetServiceCallsSince(snapshot), "turn_off")) > 0 ||
			!ls.IsLoadSheddingOn()
	}, 3*rateLimit, 20*time.Millisecond, "a cancelled deferred disable must not release the holds at red")
}
