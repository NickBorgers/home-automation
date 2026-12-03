package loadshedding

import (
	"context"
	"testing"

	"homeautomation/internal/config"
	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testEVCharger is a made-up EV charger used by the tests in this package.
var testEVCharger = config.EVChargerConfig{
	Switch:            "switch.example_ev_charger",
	OverheatSensor:    "binary_sensor.example_ev_charger_overheat_detected",
	OverCurrentSensor: "binary_sensor.example_ev_charger_over_current_detected",
	OverVoltageSensor: "binary_sensor.example_ev_charger_over_voltage_detected",
	PowerSensor:       "sensor.example_ev_charger_electric_consumption_w",
}

// TestLoadShedding_NoEVCharger_SkipsEVStep checks that with no EV charger configured, load shedding
// still runs its thermostat and dehumidifier steps but never sends a single-entity switch call
// other than the dehumidifier.
func TestLoadShedding_NoEVCharger_SkipsEVStep(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil,
		config.EVChargerConfig{})
	ls.SetRateLimitIntervalForTesting(0)
	require.NoError(t, ls.Start())
	defer ls.Stop()

	require.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "red"))
	require.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "green"))
	require.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))

	calls := env.MockHA.GetServiceCalls()
	testutil.AssertServiceCall(t, calls, "climate", "set_temperature") // thermostat step still runs
	for _, c := range calls {
		if c.Domain != "switch" {
			continue
		}
		if id, ok := c.Data["entity_id"].(string); ok {
			assert.Equal(t, dehumidifierSwitch, id, "no EV charger switch call when none is configured")
		}
	}
	assert.False(t, ls.nonHVACLoadsShed, "nothing is recorded as shed without an EV charger")
}
