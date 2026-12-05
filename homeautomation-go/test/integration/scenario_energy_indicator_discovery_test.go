package integration

import (
	"context"
	"testing"

	"homeautomation/internal/plugins/energy"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// TestScenario_EnergyIndicatorDiscoverySurvivesDisplayNameChanges verifies the
// user story: renaming an indicator in Home Assistant must not remove it from
// energy automation.
//
// INVARIANT: Indicator discovery depends on the stable entity ID, never the
// optional friendly_name display attribute.
func TestScenario_EnergyIndicatorDiscoverySurvivesDisplayNameChanges(t *testing.T) {
	t.Parallel()
	server, client, manager, cleanup := setupTest(t)
	defer cleanup()

	config := &energy.EnergyConfig{}
	config.Energy.IndicatorLights.EntityIDPattern = "radar"

	// GIVEN: An indicator has a stable matching entity ID and no friendly_name.
	server.SetState("light.example_radar_rgb", "off", map[string]interface{}{})

	// WHEN: The energy plugin starts and discovers its indicators.
	energyManager := energy.NewManager(context.Background(), client, manager, config, testlogger.New(), false, nil, nil)
	require.NoError(t, energyManager.Start())
	defer energyManager.Stop()
	energyManager.WaitForStartup()

	// THEN: The indicator remains automated regardless of its display name.
	require.Equal(t, []string{"light.example_radar_rgb"},
		energyManager.GetShadowState().Outputs.DiscoveredIndicatorLights)
}
