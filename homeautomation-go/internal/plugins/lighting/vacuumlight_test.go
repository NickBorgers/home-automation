package lighting

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfig_VacuumLight(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ block, wantErr string }{
		"valid":               {"{areas: [den], lights: [light.a], brightness_pct: 25, kelvin: 3000}", ""},
		"no areas":            {"{lights: [light.a], brightness_pct: 25}", "areas"},
		"empty area":          {"{areas: [''], lights: [light.a], brightness_pct: 25}", "areas"},
		"no lights":           {"{areas: [den], brightness_pct: 25}", "lights is empty"},
		"not a light":         {"{areas: [den], lights: [switch.a], brightness_pct: 25}", "not a light entity"},
		"all-night light":     {"{areas: [den], lights: [light.night], brightness_pct: 25}", "all_night_light"},
		"no brightness":       {"{areas: [den], lights: [light.a]}", "brightness_pct"},
		"brightness too high": {"{areas: [den], lights: [light.a], brightness_pct: 101}", "brightness_pct"},
		"negative kelvin":     {"{areas: [den], lights: [light.a], brightness_pct: 25, kelvin: -1}", "kelvin"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "hue.yaml")
			content := "all_night_lights: {light.night: 1}\nrooms:\n  - hue_group: Example\n    vacuum_light: " + tt.block + "\n"
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			cfg, err := LoadConfig(path)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, &VacuumLightConfig{Areas: []string{"den"}, Lights: []string{"light.a"}, BrightnessPct: 25, Kelvin: 3000},
				cfg.Rooms[0].VacuumLight)
		})
	}
}

func TestLoadConfig_VacuumLightSharedBetweenRooms(t *testing.T) {
	t.Parallel()
	for name, other := range map[string]string{
		"vacuum light":     "vacuum_light: {areas: [nook], lights: [light.a], brightness_pct: 25}",
		"away night light": "away_night_light: {lights: [light.a], brightness_pct: 1}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "hue.yaml")
			content := "rooms:\n  - hue_group: Den\n    vacuum_light: {areas: [den], lights: [light.a], brightness_pct: 25}\n" +
				"  - hue_group: Nook\n    " + other + "\n"
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			_, err := LoadConfig(path)
			require.ErrorContains(t, err, "also listed by room")
		})
	}
}
