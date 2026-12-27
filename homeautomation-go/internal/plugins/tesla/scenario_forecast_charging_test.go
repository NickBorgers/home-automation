package tesla

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/state"
	teslaapi "homeautomation/internal/tesla"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenario_TeslaCharging_SteadySolarAcrossChargingPolls(t *testing.T) {
	fleet := &fakeFleet{
		vehicles: []teslaapi.VehicleSummary{{VIN: "BBB", State: "online"}},
		data:     &teslaapi.VehicleData{DriveState: teslaapi.DriveState{Latitude: homeLat, Longitude: homeLon}},
	}
	manager, _, _, scheduled := newChargingManager(fleet, "green")
	manager.readOnly = true
	manager.cfg.EnergySiteIDs = []int64{1}
	cloud := &fakePowerwallCloud{}
	manager.powerwall = cloud

	for _, step := range []struct {
		story                 string
		solar, home, batteryW float64
		houseSOC              float64
		carCharging           bool
		wantAction            string
	}{
		{"GIVEN: high house SOC but insufficient surplus", 3000, 2000, -1000, 70, false, "hold charging"},
		{"WHEN T+0: surplus cannot cover selected speed", 3000, 1700, -1300, 25, false, "hold charging"},
		{"WHEN T+2m: surplus covers charging at low house SOC", 3000, 950, -2050, 25, false, "charge"},
		{"THEN T+5m: counting the car in house load must not stop it", 3000, 2870, -130, 25, true, "charge"},
		{"THEN T+7m: under steady sun charging stays authorized", 3000, 2870, -130, 25, true, "charge"},
		{"THEN T+9m: house battery discharge cannot replace solar", 2200, 2870, 670, 65, true, "hold charging"},
	} {
		t.Log(step.story)
		cloud.status = teslaapi.SiteLiveStatus{
			SolarPower: step.solar, LoadPower: step.home, BatteryPower: step.batteryW, PercentageCharged: step.houseSOC,
		}
		fleet.data.ChargeState = teslaapi.ChargeState{
			BatteryLevel: 60, ChargeLimitSOC: 80, ChargeCurrentRequest: 8,
			ChargeCurrentRequestMax: 32, ChargingState: "Stopped",
		}
		if step.carCharging {
			require.NoError(t, json.Unmarshal([]byte(`{"charging_state":"Charging","charger_power":1,
				"charger_voltage":240,"charger_actual_current":8}`), &fleet.data.ChargeState))
		}
		manager.PollPowerwall()
		reading := manager.GetShadowState().Outputs.Powerwall
		require.False(t, reading.LastUpdate.IsZero(), reading.LastError)
		manager.Poll()
		outputs := manager.GetShadowState().Outputs
		require.Empty(t, outputs.LastError)
		charging := outputs.EnergyCharging
		assert.Equal(t, step.wantAction, charging.PlannedAction, step.story)
		switch {
		case !step.carCharging && step.wantAction == "charge":
			assert.Equal(t, "read-only: would start charging", charging.LastAction)
		case step.carCharging && step.wantAction == "hold charging":
			assert.Equal(t, "read-only: would stop charging", charging.LastAction)
		default:
			assert.Empty(t, charging.CommandResult, "steady-state polling must not issue a command")
		}
	}
	assert.Equal(t, []time.Duration{commandVerificationDelay}, *scheduled)
}

func TestScenario_TeslaCharging_ForecastGreenBeforeHouseBatteryRecovers(t *testing.T) {
	// Polls are synchronous. The test does not start the manager's background loops.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	car := newFakeCar(50)
	car.online = true
	car.amps, car.maxAmps = 8, 8
	cloud := &fakePowerwallCloud{status: teslaapi.SiteLiveStatus{
		GridPower: 2500, LoadPower: 2500, PercentageCharged: 20,
	}}

	tokenPath := filepath.Join(t.TempDir(), "tokens.json")
	require.NoError(t, teslaapi.NewTokenStore(tokenPath).Save(&teslaapi.Tokens{
		AccessToken:  "test",
		RefreshToken: "test",
		Expiry:       time.Now().Add(time.Hour),
	}))
	t.Setenv("TESLA_CLIENT_ID", "test")
	t.Setenv("TESLA_CLIENT_SECRET", "test")
	t.Setenv("TESLA_DOMAIN", "example.test")
	t.Setenv("TESLA_REDIRECT_URI", "https://example.test/callback")
	t.Setenv("TESLA_TOKEN_STORE", tokenPath)
	t.Setenv("TESLA_ENERGY_SITE_ID", "1")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "60")
	t.Setenv("POWERWALL_PROXY_URLS", "")
	t.Setenv("TESLA_VIN", "BBB")
	logger := testlogger.New()
	states := state.NewManager(ha.NewMockClient(), logger, true)
	manager := NewManager(ctx, logger, true, states, nil, homeLat, homeLon)

	manager.client, manager.powerwall = car, cloud

	t.Log("GIVEN: the vehicle is plugged in at its minimum reserve and the house is importing")
	require.NoError(t, states.SetString("currentEnergyLevel", "yellow"))
	manager.PollPowerwall()
	require.False(t, manager.GetShadowState().Outputs.Powerwall.LastUpdate.IsZero(),
		manager.GetShadowState().Outputs.Powerwall.LastError)
	manager.Poll()
	require.Empty(t, manager.GetShadowState().Outputs.LastError)
	require.Equal(t, "hold charging", manager.GetShadowState().Outputs.EnergyCharging.PlannedAction)

	t.Log("WHEN: the forecast turns green with no measured solar production")
	require.NoError(t, states.SetString("currentEnergyLevel", "green"))
	manager.Poll()
	assert.Equal(t, "read-only: would start charging", manager.GetShadowState().Outputs.EnergyCharging.LastAction)

	t.Log("THEN: once the vehicle passes its reserve, it must stop charging")
	car.set(func(c *fakeCar) { c.battery, c.charging = 51, true })
	manager.Poll()
	assert.Equal(t, "read-only: would stop charging", manager.GetShadowState().Outputs.EnergyCharging.LastAction)

	t.Log("WHEN: solar surplus arrives while the house battery is still low")
	car.set(func(c *fakeCar) { c.charging = false })
	cloud.status.SolarPower, cloud.status.GridPower = 7000, -4500
	manager.PollPowerwall()
	manager.Poll()
	assert.Equal(t, "read-only: would start charging", manager.GetShadowState().Outputs.EnergyCharging.LastAction)

	t.Log("WHEN: the house battery recovers but there is no longer enough solar")
	cloud.status.PercentageCharged = 70
	cloud.status.SolarPower, cloud.status.GridPower = 3000, -500
	manager.PollPowerwall()
	manager.Poll()
	assert.Equal(t, "hold charging", manager.GetShadowState().Outputs.EnergyCharging.PlannedAction)

	t.Log("WHEN: Powerwall polling is explicitly disabled")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "0")
	forecastOnly := NewManager(ctx, logger, true, states, nil, homeLat, homeLon)
	forecastOnly.client = car
	forecastOnly.Poll()
	assert.Equal(t, "hold charging", forecastOnly.GetShadowState().Outputs.EnergyCharging.PlannedAction)
	t.Log("WHEN: local Powerwall polling is configured with the Fleet interval set to zero")
	site := powerwallsim.New("Example Garage")
	site.Charge = 45
	server := httptest.NewServer(site)
	t.Cleanup(server.Close)
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "60")
	local := NewManager(ctx, logger, true, states, nil, homeLat, homeLon)
	local.client = car
	local.PollPowerwall()
	require.Equal(t, 45.0, local.GetShadowState().Outputs.Powerwall.Charge)
	for _, level := range []string{"green", "white"} {
		require.NoError(t, states.SetString("currentEnergyLevel", level))
		local.Poll()
		assert.Equal(t, "hold charging", local.GetShadowState().Outputs.EnergyCharging.PlannedAction)
	}
}
