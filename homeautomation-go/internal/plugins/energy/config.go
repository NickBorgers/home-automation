package energy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// EnergyState represents a single energy state level
type EnergyState struct {
	ConditionName                       string      `yaml:"condition_name"`
	BatteryMinimumPercentage            float64     `yaml:"battery_minimum_percentage"`
	EnergyProductionMinimumKW           float64     `yaml:"energy_production_minimum_kw"`
	RemainingEnergyProductionMinimumKWH float64     `yaml:"remaining_energy_production_minimum_kwh"`
	LightConfig                         LightConfig `yaml:"light_config"`
}

// LightConfig represents the light configuration for an energy state
type LightConfig struct {
	Red           int `yaml:"red"`
	Green         int `yaml:"green"`
	Blue          int `yaml:"blue"`
	BrightnessPct int `yaml:"brightness_pct"`
}

// BrightnessCurvePoint defines a single point on the lux-to-brightness curve
type BrightnessCurvePoint struct {
	LuxMax        float64 `yaml:"lux_max"`
	BrightnessPct int     `yaml:"brightness_pct"`
}

// AdaptiveBrightnessConfig contains settings for lux-based adaptive brightness
type AdaptiveBrightnessConfig struct {
	// Enabled toggles adaptive brightness (default: false for backward compatibility)
	Enabled bool `yaml:"enabled"`

	// LuxSensorPattern is a substring to match lux sensor entities by entity_id
	// Default: "ltr390_light" (matches Apollo MSR-2 light sensors)
	LuxSensorPattern string `yaml:"lux_sensor_pattern"`

	// BrightnessCurve defines the lux-to-brightness mapping (must be sorted by LuxMax ascending)
	// If empty, uses default curve: 10->20%, 100->40%, 500->60%, 1000->80%
	BrightnessCurve []BrightnessCurvePoint `yaml:"brightness_curve"`

	// DebounceDurationSec is the minimum time between brightness updates per device
	// Default: 5 seconds
	DebounceDurationSec int `yaml:"debounce_duration_sec"`

	// HysteresisPercent is the percentage band around thresholds to prevent oscillation
	// Default: 10 (meaning 10% above/below threshold before changing)
	HysteresisPercent int `yaml:"hysteresis_percent"`

	// BaselineCalibration configures periodic calibration to detect LED self-interference.
	// The LED's own light can overwhelm the lux sensor, so we periodically dim the LED
	// to measure true ambient light levels.
	BaselineCalibration BaselineCalibrationConfig `yaml:"baseline_calibration"`
}

// BaselineCalibrationConfig configures periodic calibration to detect LED self-interference.
// Problem: At high brightness, the LED's own emission (2000+ lux) overwhelms the sensor.
// Solution: Periodically dim the LED, wait for a fresh lux reading, use that as the baseline.
type BaselineCalibrationConfig struct {
	// Enabled toggles baseline calibration (default: false)
	// When enabled, the system periodically dims LEDs to measure true ambient light.
	Enabled bool `yaml:"enabled"`

	// CalibrationIntervalSec is how often to run calibration cycles (default: 1800 = 30 minutes)
	CalibrationIntervalSec int `yaml:"calibration_interval_sec"`

	// CalibrationBrightnessPct is the brightness level during measurement (default: 5)
	// Lower values give more accurate ambient readings but may be noticeable to users.
	CalibrationBrightnessPct int `yaml:"calibration_brightness_pct"`

	// CalibrationWaitSec is how long to wait for a fresh lux reading (default: 65)
	// Should be slightly longer than the lux sensor update interval (~60 seconds).
	CalibrationWaitSec int `yaml:"calibration_wait_sec"`
}

// IndicatorLightsConfig represents the configuration for energy indicator lights
type IndicatorLightsConfig struct {
	// EntityIDPattern is a regex to match stable entity IDs.
	// Default: "radar" (matches Apollo indicator light entity IDs).
	EntityIDPattern string `yaml:"entity_id_pattern"`

	// FriendlyNamePattern is the deprecated configuration key retained for compatibility.
	// Its value is matched against entity IDs, not friendly_name attributes.
	FriendlyNamePattern string `yaml:"friendly_name_pattern"`

	// AdaptiveBrightness configures lux-based brightness adjustment
	AdaptiveBrightness AdaptiveBrightnessConfig `yaml:"adaptive_brightness"`
}

// EnergyConfig represents the energy configuration
type EnergyConfig struct {
	Energy struct {
		IndicatorLights IndicatorLightsConfig `yaml:"indicator_lights"`
		EnergyStates    []EnergyState         `yaml:"energy_states"`
	} `yaml:"energy"`

	// Grid comes from its own file (see LoadGridConfig), so a deployment can replace it alone.
	Grid GridConfig `yaml:"-"`
}

// GridConfigFileName is the file in the config directory that names the grid sensors.
const GridConfigFileName = "grid_config.yaml"

// GridConfig lists the sensors that report whether the utility grid is up.
// With no sensors, isGridAvailable follows only its Home Assistant helper.
type GridConfig struct {
	Sensors []GridSensor `yaml:"sensors"`
}

// GridSensor is one Home Assistant entity that reports the grid state. Any state other
// than the two named here says nothing about the grid.
type GridSensor struct {
	EntityID     string `yaml:"entity_id"`
	OnGridState  string `yaml:"on_grid_state"`
	OffGridState string `yaml:"off_grid_state"`
}

// LoadGridConfig reads the grid block from GridConfigFileName in configDir.
// A missing file or a missing block gives a config with no sensors.
func LoadGridConfig(configDir string) (GridConfig, error) {
	path := filepath.Join(configDir, GridConfigFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return GridConfig{}, nil
	}
	if err != nil {
		return GridConfig{}, fmt.Errorf("read %s: %w", path, err)
	}

	var file struct {
		Grid GridConfig `yaml:"grid"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return GridConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}
	for i, s := range file.Grid.Sensors {
		if s.EntityID == "" || s.OnGridState == "" || s.OffGridState == "" || s.OnGridState == s.OffGridState {
			return GridConfig{}, fmt.Errorf(
				"%s: grid.sensors[%d] needs entity_id and two different states in on_grid_state and off_grid_state", path, i)
		}
	}
	return file.Grid, nil
}

// LoadConfig loads the energy configuration from a YAML file
func LoadConfig(path string) (*EnergyConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var config EnergyConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, err
	}

	return &config, nil
}
