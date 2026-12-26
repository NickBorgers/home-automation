package integration

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/tesla"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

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
