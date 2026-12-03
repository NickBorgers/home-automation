package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// EVChargerConfigFileName is the file in the config directory that names the EV charger entities.
const EVChargerConfigFileName = "ev_charger_config.yaml"

// EVChargerConfig names the Home Assistant entities of an EV charger plug.
// The evcharger plugin watches the safety sensors and turns the switch off on a fault.
// The loadshedding plugin turns the switch off when load shedding starts and on when it ends.
// An empty Switch means no EV charger is configured.
type EVChargerConfig struct {
	Switch            string `yaml:"switch"`
	OverheatSensor    string `yaml:"overheat_sensor"`
	OverCurrentSensor string `yaml:"over_current_sensor"`
	OverVoltageSensor string `yaml:"over_voltage_sensor"`
	PowerSensor       string `yaml:"power_sensor"`
}

// Configured reports whether an EV charger switch is configured.
func (c EVChargerConfig) Configured() bool {
	return c.Switch != ""
}

type evChargerConfigFile struct {
	EVCharger EVChargerConfig `yaml:"ev_charger"`
}

// LoadEVChargerConfig reads the ev_charger block from EVChargerConfigFileName in configDir.
// A missing file, a missing block, or an empty switch gives a zero config (not configured).
// When the switch is set, every sensor must be set too, so safety monitoring is never partial.
func LoadEVChargerConfig(configDir string) (EVChargerConfig, error) {
	path := filepath.Join(configDir, EVChargerConfigFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return EVChargerConfig{}, nil
	}
	if err != nil {
		return EVChargerConfig{}, fmt.Errorf("read %s: %w", path, err)
	}

	var file evChargerConfigFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return EVChargerConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}

	cfg := file.EVCharger
	if !cfg.Configured() {
		return EVChargerConfig{}, nil
	}
	sensors := []struct{ key, value string }{
		{"overheat_sensor", cfg.OverheatSensor},
		{"over_current_sensor", cfg.OverCurrentSensor},
		{"over_voltage_sensor", cfg.OverVoltageSensor},
		{"power_sensor", cfg.PowerSensor},
	}
	for _, s := range sensors {
		if s.value == "" {
			return EVChargerConfig{}, fmt.Errorf("%s: ev_charger.switch is set but ev_charger.%s is empty", path, s.key)
		}
	}
	return cfg, nil
}
