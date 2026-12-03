package evcharger

import (
	"context"
	"testing"

	"homeautomation/internal/alert"
	"homeautomation/internal/config"
	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// testEVCharger is a made-up EV charger used by the tests in this package.
var testEVCharger = config.EVChargerConfig{
	Switch:            "switch.example_ev_charger",
	OverheatSensor:    "binary_sensor.example_ev_charger_overheat_detected",
	OverCurrentSensor: "binary_sensor.example_ev_charger_over_current_detected",
	OverVoltageSensor: "binary_sensor.example_ev_charger_over_voltage_detected",
	PowerSensor:       "sensor.example_ev_charger_electric_consumption_w",
}

func TestManager_NotConfigured_DoesNothing(t *testing.T) {
	t.Parallel()

	mockHA := ha.NewMockClient()
	mockAlerter := &alert.MockAlerter{}
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false,
		shadowstate.NewSubscriptionRegistry(), mockAlerter, config.EVChargerConfig{})

	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.NoError(t, manager.Reset())

	assert.Empty(t, mockHA.GetSubscribedEntities(), "an unconfigured plugin subscribes to nothing")
	assert.Empty(t, mockHA.GetServiceCalls(), "an unconfigured plugin never calls a service")
	assert.Empty(t, mockAlerter.Calls())

	s := manager.GetShadowState()
	assert.False(t, s.Outputs.Configured)
	assert.Empty(t, s.Outputs.SwitchEntity)
}

func TestManager_Configured_RecordsSwitchInShadowState(t *testing.T) {
	t.Parallel()

	manager := createTestManager(ha.NewMockClient(), &alert.MockAlerter{})
	s := manager.GetShadowState()
	assert.True(t, s.Outputs.Configured)
	assert.Equal(t, testEVCharger.Switch, s.Outputs.SwitchEntity)
}
