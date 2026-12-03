package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadEVChargerConfig(t *testing.T) {
	t.Parallel()

	full := `ev_charger:
  switch: switch.example_ev_charger
  overheat_sensor: binary_sensor.example_overheat
  over_current_sensor: binary_sensor.example_over_current
  over_voltage_sensor: binary_sensor.example_over_voltage
  power_sensor: sensor.example_power
`
	tests := []struct {
		name       string
		content    *string // nil means the file is absent
		want       EVChargerConfig
		wantErr    bool
		configured bool
	}{
		{name: "missing file", content: nil},
		{name: "comments only", content: strPtr("---\n# ev_charger:\n#   switch: switch.example_ev_charger\n")},
		{name: "empty switch", content: strPtr("ev_charger:\n  switch: \"\"\n")},
		{
			name:    "full",
			content: &full,
			want: EVChargerConfig{
				Switch:            "switch.example_ev_charger",
				OverheatSensor:    "binary_sensor.example_overheat",
				OverCurrentSensor: "binary_sensor.example_over_current",
				OverVoltageSensor: "binary_sensor.example_over_voltage",
				PowerSensor:       "sensor.example_power",
			},
			configured: true,
		},
		{
			name:    "switch without sensors",
			content: strPtr("ev_charger:\n  switch: switch.example_ev_charger\n"),
			wantErr: true,
		},
		{name: "malformed", content: strPtr("ev_charger: [\n"), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.content != nil {
				require.NoError(t, os.WriteFile(filepath.Join(dir, EVChargerConfigFileName), []byte(*tt.content), 0o600))
			}
			got, err := LoadEVChargerConfig(dir)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.configured, got.Configured())
		})
	}
}

// TestLoadEVChargerConfig_CommittedFile checks that the repository's config file parses.
func TestLoadEVChargerConfig_CommittedFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "..", "configs")
	_, err := os.Stat(filepath.Join(dir, EVChargerConfigFileName))
	require.NoError(t, err)
	_, err = LoadEVChargerConfig(dir)
	require.NoError(t, err)
}

func strPtr(s string) *string { return &s }
