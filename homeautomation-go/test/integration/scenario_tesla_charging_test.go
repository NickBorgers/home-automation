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

func (transport teslaScenarioTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestScenario_TeslaCharging_SteadySolarAcrossChargingPolls(t *testing.T) {
	t.Setenv("TESLA_CLIENT_ID", "test")
	t.Setenv("TESLA_CLIENT_SECRET", "test")
	t.Setenv("TESLA_DOMAIN", "example.test")
	t.Setenv("TESLA_REDIRECT_URI", "https://example.test/callback")
	t.Setenv("TESLA_VIN", "TEST")
	t.Setenv("TESLA_ENERGY_SITE_ID", "1")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "60")
	t.Setenv("POWERWALL_PROXY_URLS", "")
	tokenPath := filepath.Join(t.TempDir(), "tokens.json")
	t.Setenv("TESLA_TOKEN_STORE", tokenPath)
	payload := fmt.Sprintf(`{"aud":[%q]}`, teslaapi.DefaultAudience)
	require.NoError(t, teslaapi.NewTokenStore(tokenPath).Save(&teslaapi.Tokens{
		AccessToken:  "test." + base64.RawStdEncoding.EncodeToString([]byte(payload)) + ".test",
		RefreshToken: "test",
		Expiry:       time.Now().Add(time.Hour),
	}))

	var powerwall, chargeState string
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	http.DefaultTransport = teslaScenarioTransport(func(req *http.Request) (*http.Response, error) {
		var response string
		switch req.URL.Path {
		case "/api/1/vehicles":
			response = `[{"vin":"TEST","state":"online"}]`
		case "/api/1/vehicles/TEST/vehicle_data":
			response = `{"charge_state":` + chargeState + `,"drive_state":{"latitude":10,"longitude":10}}`
		case "/api/1/energy_sites/1/live_status":
			response = powerwall
		default:
			return nil, fmt.Errorf("unexpected Tesla request: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"response":` + response + `}`))}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logger := testlogger.New()
	states := state.NewManager(ha.NewMockClient(), logger, true)
	require.NoError(t, states.SetString("currentEnergyLevel", "green"))
	manager := tesla.NewManager(ctx, logger, true, states, nil, 10, 10)

	for _, step := range []struct {
		story                 string
		solar, home, batteryW int
		houseSOC              int
		carState              string
		carKW                 float64
		wantAction            string
	}{
		{"GIVEN: high house SOC but insufficient surplus", 3000, 2000, -1000, 70, "Stopped", 0, "hold charging"},
		{"WHEN T+0: surplus cannot cover selected speed", 3000, 1700, -1300, 25, "Stopped", 0, "hold charging"},
		{"WHEN T+2m: surplus covers charging at low house SOC", 3000, 950, -2050, 25, "Stopped", 0, "charge"},
		{"THEN T+5m: counting the car in house load must not stop it", 3000, 2870, -130, 25, "Charging", 1.92, "charge"},
		{"THEN T+7m: under steady sun charging stays authorized", 3000, 2870, -130, 25, "Charging", 1.92, "charge"},
		{"THEN T+9m: house battery discharge cannot replace solar", 2200, 2870, 670, 65, "Charging", 1.92, "hold charging"},
	} {
		t.Log(step.story)
		powerwall = fmt.Sprintf(`{"solar_power":%d,"load_power":%d,"battery_power":%d,
			"percentage_charged":%d,"grid_power":0}`,
			step.solar, step.home, step.batteryW, step.houseSOC)
		chargeState = fmt.Sprintf(`{"battery_level":60,"charge_limit_soc":80,"charge_current_request":8,
			"charge_current_request_max":32,"charging_state":%q,"charger_power":%g}`, step.carState, step.carKW)
		manager.PollPowerwall()
		reading := manager.GetShadowState().Outputs.Powerwall
		require.False(t, reading.LastUpdate.IsZero(), reading.LastError)
		manager.Poll()
		outputs := manager.GetShadowState().Outputs
		require.Empty(t, outputs.LastError)
		charging := outputs.EnergyCharging
		assert.Equal(t, step.wantAction, charging.PlannedAction, step.story)
		switch {
		case step.carState == "Stopped" && step.wantAction == "charge":
			assert.Equal(t, "read-only: would start charging", charging.LastAction)
		case step.carState == "Charging" && step.wantAction == "hold charging":
			assert.Equal(t, "read-only: would stop charging", charging.LastAction)
		default:
			assert.Empty(t, charging.CommandResult, "steady-state polling must not issue a command")
		}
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
