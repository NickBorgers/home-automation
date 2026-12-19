package tesla

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setMinimalEnv sets the variables every valid configuration needs.
func setMinimalEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TESLA_CLIENT_ID", "client-id")
	t.Setenv("TESLA_CLIENT_SECRET", "client-secret")
	t.Setenv("TESLA_DOMAIN", "tesla.example.ts.net")
	t.Setenv("TESLA_REDIRECT_URI", "https://home-automation.example.ts.net/api/tesla/callback")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "")
	t.Setenv("TESLA_ENERGY_SITE_ID", "")
}

func TestConfigFromEnvDisabledWithoutClientID(t *testing.T) {
	t.Setenv("TESLA_CLIENT_ID", "")

	cfg, enabled, err := ConfigFromEnv()

	require.NoError(t, err)
	assert.False(t, enabled, "no client ID means the plugin stays idle")
	assert.Equal(t, Config{}, cfg)
}

func TestConfigFromEnvAppliesDefaults(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("TESLA_PRIVATE_KEY", "")
	t.Setenv("TESLA_TOKEN_STORE", "")
	t.Setenv("TESLA_AUTH_BASE", "")
	t.Setenv("TESLA_AUDIENCE", "")
	t.Setenv("TESLA_POLL_MINUTES", "")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "")
	t.Setenv("TESLA_ENERGY_SITE_ID", "")

	cfg, enabled, err := ConfigFromEnv()

	require.NoError(t, err)
	require.True(t, enabled)
	assert.Equal(t, DefaultAuthBase, cfg.AuthBase)
	assert.Equal(t, DefaultAudience, cfg.Audience)
	assert.Equal(t, "/app/tesla/private-key.pem", cfg.PrivateKeyPath)
	assert.Equal(t, "/app/state/tesla-tokens.json", cfg.TokenStorePath)
	assert.Equal(t, DefaultPollInterval, cfg.PollInterval)
	assert.Equal(t, DefaultEnergyPollInterval, cfg.EnergyPollInterval)
	assert.Empty(t, cfg.EnergySiteIDs, "no site id means the plugin finds the sites")
}

func TestConfigFromEnvOverrides(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("TESLA_PRIVATE_KEY", "/keys/private.pem")
	t.Setenv("TESLA_TOKEN_STORE", "/state/tokens.json")
	t.Setenv("TESLA_VIN", "5YJ3E1EA1JF000000")
	t.Setenv("TESLA_POLL_MINUTES", "15")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "10")
	t.Setenv("TESLA_ENERGY_SITE_ID", "1234567890, 987")

	cfg, enabled, err := ConfigFromEnv()

	require.NoError(t, err)
	require.True(t, enabled)
	assert.Equal(t, "/keys/private.pem", cfg.PrivateKeyPath)
	assert.Equal(t, "/state/tokens.json", cfg.TokenStorePath)
	assert.Equal(t, "5YJ3E1EA1JF000000", cfg.VIN)
	assert.Equal(t, 15*time.Minute, cfg.PollInterval)
	assert.Equal(t, 10*time.Minute, cfg.EnergyPollInterval)
	assert.Equal(t, []int64{1234567890, 987}, cfg.EnergySiteIDs)
}

func TestConfigFromEnvEnergyPollZeroTurnsItOff(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "0")

	cfg, enabled, err := ConfigFromEnv()

	require.NoError(t, err)
	require.True(t, enabled)
	assert.Zero(t, cfg.EnergyPollInterval)
}

func TestConfigFromEnvRejectsBadEnergySettings(t *testing.T) {
	cases := []struct{ name, key, raw string }{
		{"negative poll", "TESLA_ENERGY_POLL_MINUTES", "-1"},
		{"word poll", "TESLA_ENERGY_POLL_MINUTES", "often"},
		{"zero site", "TESLA_ENERGY_SITE_ID", "0"},
		{"word site", "TESLA_ENERGY_SITE_ID", "home"},
		{"duplicate site", "TESLA_ENERGY_SITE_ID", "42,042"},
		{"empty site in list", "TESLA_ENERGY_SITE_ID", "1,,2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv(tc.key, tc.raw)

			_, enabled, err := ConfigFromEnv()

			require.Error(t, err)
			assert.False(t, enabled)
			assert.Contains(t, err.Error(), tc.key)
		})
	}
}

func TestConfigFromEnvRejectsBadPollInterval(t *testing.T) {
	setMinimalEnv(t)

	for _, raw := range []string{"0", "-5", "soon"} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("TESLA_POLL_MINUTES", raw)

			_, enabled, err := ConfigFromEnv()

			require.Error(t, err)
			assert.False(t, enabled)
			assert.Contains(t, err.Error(), "TESLA_POLL_MINUTES")
		})
	}
}

func TestConfigFromEnvReportsMissingFields(t *testing.T) {
	t.Setenv("TESLA_CLIENT_ID", "client-id")
	t.Setenv("TESLA_CLIENT_SECRET", "")
	t.Setenv("TESLA_DOMAIN", "")
	t.Setenv("TESLA_REDIRECT_URI", "")

	_, enabled, err := ConfigFromEnv()

	require.Error(t, err)
	assert.False(t, enabled)
	assert.Contains(t, err.Error(), "TESLA_CLIENT_SECRET")
	assert.Contains(t, err.Error(), "TESLA_DOMAIN")
	assert.Contains(t, err.Error(), "TESLA_REDIRECT_URI")
}
