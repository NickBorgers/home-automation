package lighting

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestColorMixValidateRejectsIncompleteLuxSettings(t *testing.T) {
	full := []CalibrationPoint{{BrightnessPct: 50, Lux: 40}, {BrightnessPct: 100, Lux: 100}}
	valid := func() *ColorMixConfig {
		return &ColorMixConfig{
			WarmLight: "light.example_warm", CoolLight: "light.example_cool", WarmKelvin: 3000, CoolKelvin: 4000,
			PicoDeviceID: "example-pico", LuxScale: 1, WarmCalibration: full, CoolCalibration: full,
			TaskLight: &ColorMixTaskConfig{WarmPct: 50},
		}
	}
	assert.NoError(t, valid().validate())
	for name, change := range map[string]func(*ColorMixConfig){
		"one table":           func(c *ColorMixConfig) { c.CoolCalibration = nil },
		"table stops early":   func(c *ColorMixConfig) { c.WarmCalibration = full[:1] },
		"table falls":         func(c *ColorMixConfig) { c.WarmCalibration = []CalibrationPoint{full[1], full[0]} },
		"negative scale":      func(c *ColorMixConfig) { c.LuxScale = -1 },
		"scale without table": func(c *ColorMixConfig) { c.WarmCalibration, c.CoolCalibration, c.TaskLight = nil, nil, nil },
		"task without Pico":   func(c *ColorMixConfig) { c.PicoDeviceID = "" },
		"task is off":         func(c *ColorMixConfig) { c.TaskLight.WarmPct = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			c := valid()
			change(c)
			assert.Error(t, c.validate())
		})
	}
}

func TestColorMixLevelsNeverTurnTheWarmLightOff(t *testing.T) {
	table := []CalibrationPoint{{BrightnessPct: 100, Lux: 1000}}
	c := &ColorMixConfig{WarmKelvin: 3000, CoolKelvin: 4000, WarmCalibration: table, CoolCalibration: table}
	warm, cool := c.levels(curveTarget{Lux: 1, Kelvin: 3000})
	assert.Equal(t, 1, warm)
	assert.Equal(t, 0, cool)
}
