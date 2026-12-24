package integration

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/tesla"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/state"
	teslaapi "homeautomation/internal/tesla"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type teslaScenarioTransport func(*http.Request) (*http.Response, error)

func (f teslaScenarioTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestScenario_TeslaCharging_ForecastGreenBeforeHouseBatteryRecovers(t *testing.T) {
	// Polls are synchronous. The test does not start the manager's background loops.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const vin = "5YJ3E1EA7KF000001"
	const fleetHost = "fleet-api.prd.na.vn.cloud.tesla.com"
	var telemetryMu sync.Mutex
	battery, charging, solar, grid, houseCharge := 50, "Stopped", 0, 2500, 20
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = teslaScenarioTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != fleetHost {
			return transport.RoundTrip(r)
		}
		telemetryMu.Lock()
		defer telemetryMu.Unlock()

		var body string
		switch r.URL.Path {
		case "/api/1/vehicles":
			body = fmt.Sprintf(`{"response":[{"vin":%q,"state":"online"}]}`, vin)
		case "/api/1/vehicles/" + vin + "/vehicle_data":
			body = fmt.Sprintf(`{"response":{"drive_state":{"latitude":10,"longitude":10},
				"charge_state":{"battery_level":%d,"charge_limit_soc":80,"charging_state":%q,
					"charge_current_request":8,"charge_current_request_max":8}}}`, battery, charging)
		case "/api/1/energy_sites/1/live_status":
			body = fmt.Sprintf(`{"response":{"solar_power":%d,"grid_power":%d,"load_power":2500,
				"battery_power":0,"percentage_charged":%d}}`, solar, grid, houseCharge)
		default:
			return nil, fmt.Errorf("unexpected Tesla request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	tokenPath := filepath.Join(t.TempDir(), "tokens.json")
	payload := base64.RawStdEncoding.EncodeToString([]byte(fmt.Sprintf(`{"aud":["https://%s"]}`, fleetHost)))
	require.NoError(t, teslaapi.NewTokenStore(tokenPath).Save(&teslaapi.Tokens{
		AccessToken:  "test." + payload + ".test",
		RefreshToken: "test",
		Expiry:       time.Now().Add(time.Hour),
	}))
	t.Setenv("TESLA_CLIENT_ID", "test")
	t.Setenv("TESLA_CLIENT_SECRET", "test")
	t.Setenv("TESLA_DOMAIN", "example.test")
	t.Setenv("TESLA_REDIRECT_URI", "https://example.test/callback")
	t.Setenv("TESLA_AUTH_BASE", "https://"+fleetHost)
	t.Setenv("TESLA_TOKEN_STORE", tokenPath)
	t.Setenv("TESLA_ENERGY_SITE_ID", "1")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "60")
	t.Setenv("POWERWALL_PROXY_URLS", "")
	t.Setenv("TESLA_VIN", vin)
	logger := testlogger.New()
	states := state.NewManager(ha.NewMockClient(), logger, true)
	manager := tesla.NewManager(ctx, logger, true, states, nil, 10, 10)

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
	telemetryMu.Lock()
	battery, charging = 51, "Charging"
	telemetryMu.Unlock()
	manager.Poll()
	assert.Equal(t, "read-only: would stop charging", manager.GetShadowState().Outputs.EnergyCharging.LastAction)

	t.Log("WHEN: solar surplus arrives while the house battery is still low")
	telemetryMu.Lock()
	solar, grid, charging = 7000, -4500, "Stopped"
	telemetryMu.Unlock()
	manager.PollPowerwall()
	manager.Poll()
	assert.Equal(t, "hold charging", manager.GetShadowState().Outputs.EnergyCharging.PlannedAction)

	t.Log("WHEN: the house battery reaches 60% while the forecast stays green")
	telemetryMu.Lock()
	houseCharge = 60
	telemetryMu.Unlock()
	manager.PollPowerwall()
	manager.Poll()
	assert.Equal(t, "read-only: would start charging", manager.GetShadowState().Outputs.EnergyCharging.LastAction)

	t.Log("WHEN: Powerwall polling is explicitly disabled")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "0")
	forecastOnly := tesla.NewManager(ctx, logger, true, states, nil, 10, 10)
	forecastOnly.Poll()
	assert.Equal(t, "read-only: would start charging", forecastOnly.GetShadowState().Outputs.EnergyCharging.LastAction)
	t.Log("WHEN: local Powerwall polling is configured with the Fleet interval set to zero")
	site := powerwallsim.New("Example Garage")
	site.Charge = 45
	server := httptest.NewServer(site)
	t.Cleanup(server.Close)
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "60")
	local := tesla.NewManager(ctx, logger, true, states, nil, 10, 10)
	local.PollPowerwall()
	require.Equal(t, 45.0, local.GetShadowState().Outputs.Powerwall.Charge)
	for _, level := range []string{"green", "white"} {
		require.NoError(t, states.SetString("currentEnergyLevel", level))
		local.Poll()
		assert.Equal(t, "hold charging", local.GetShadowState().Outputs.EnergyCharging.PlannedAction)
	}
}

func TestScenario_TeslaCharging_AcceptsSlowPowerwallPolling(t *testing.T) {
	t.Setenv("TESLA_CLIENT_ID", "test")
	t.Setenv("TESLA_CLIENT_SECRET", "test")
	t.Setenv("TESLA_DOMAIN", "example.test")
	t.Setenv("TESLA_REDIRECT_URI", "https://example.test/callback")
	t.Setenv("TESLA_TOKEN_STORE", filepath.Join(t.TempDir(), "tokens.json"))

	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("local_polling=%t", local), func(t *testing.T) {
			t.Log("GIVEN: energy-level charging and an hourly Powerwall polling interval")
			t.Setenv("TESLA_ENERGY_POLL_MINUTES", "60")
			t.Setenv("POWERWALL_PROXY_URLS", "")
			if local {
				server := httptest.NewServer(powerwallsim.New("Example Garage"))
				defer server.Close()
				t.Setenv("POWERWALL_PROXY_URLS", server.URL)
				t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "3600")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			logger := testlogger.New()
			states := state.NewManager(ha.NewMockClient(), logger, true)
			manager := tesla.NewManager(ctx, logger, true, states, nil, 10, 10)
			defer manager.Stop()

			t.Log("WHEN: the manager starts")
			err := manager.Start()
			t.Log("THEN: startup preserves the configured cadence")
			require.NoError(t, err)
		})
	}
}
