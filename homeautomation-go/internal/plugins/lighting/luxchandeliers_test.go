package lighting

import (
	"sort"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for brightness-only rooms (color_temp: false), such as a Lutron Diva chandelier.
// The rooms are built here, not read from configs/hue_config.yaml, so a deployment that names or
// splits its rooms differently does not change these tests. The tables are handheld-meter readings
// (2026-10-31/11-01); see docs/flows/LUX_LIGHTING.md.

var chandeliers = []struct {
	room   string
	light  string
	factor float64
	points map[int]float64 // measured lux in the dark, by brightness
	// area is the Home Assistant area turn-off targets. Empty means turn-off targets the light.
	// The Entryway uses its area so turn-off also covers the Entryway wall light.
	area string
}{
	{"Entryway", "light.entryway_chandelier", 0.0061, map[int]float64{5: 2, 10: 4.4, 25: 12.9, 50: 48, 100: 111}, "entryway"},
	{"Sitting Chandelier", "light.sitting_chandelier", 0.027, map[int]float64{5: 0.8, 10: 3.9, 25: 23, 50: 99, 100: 155}, ""},
}

// chandelierConfig returns a config with one active, brightness-only room per entry in chandeliers.
// Each room is on whenever someone is home and awake.
func chandelierConfig(t *testing.T) *HueConfig {
	t.Helper()
	cfg := &HueConfig{LuxCurve: luxTestCurve()}
	for _, c := range chandeliers {
		var cal []CalibrationPoint
		for pct, lux := range c.points {
			cal = append(cal, CalibrationPoint{BrightnessPct: pct, Lux: lux})
		}
		sort.Slice(cal, func(i, j int) bool { return cal[i].BrightnessPct < cal[j].BrightnessPct })
		brightnessOnly := false
		transition := 5
		cfg.Rooms = append(cfg.Rooms, RoomConfig{
			HueGroup:   c.room,
			HASSAreaID: c.area,
			Conditions: []LightingCondition{
				{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
				{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true},
			},
			TransitionSeconds: &transition,
			LuxControl: &LuxControlConfig{
				Mode:           LuxModeActive,
				Cans:           c.light,
				ColorTemp:      &brightnessOnly,
				DaylightFactor: c.factor,
				LuxScale:       0.2,
				Calibrated:     true,
				Calibration:    cal,
			},
		})
	}
	require.NoError(t, cfg.validateLux())
	return cfg
}

func newChandelierFixture(t *testing.T) (*Manager, *testutil.Env, *clock.MockClock) {
	t.Helper()
	return newRoomFixture(t, chandelierConfig(t))
}

func TestProductionConfig_OtherRoomsKeepColorTemp(t *testing.T) {
	t.Parallel()
	cfg := loadProductionConfig(t)
	for _, name := range []string{"Living", "Kitchen", "Pantry"} {
		assert.True(t, findRoom(cfg, name).LuxControl.HasColorTemp(), name)
	}
}

func TestChandelierCalibrationMapsSanely(t *testing.T) {
	t.Parallel()
	cfg := chandelierConfig(t)
	for _, want := range chandeliers {
		t.Run(want.room, func(t *testing.T) {
			cal := findRoom(cfg, want.room).LuxControl.Calibration
			// Each measured point maps back to its brightness.
			for pct, lux := range want.points {
				assert.InDelta(t, float64(pct), luxToBrightness(cal, lux), 0.001)
			}
			// Evening targets (winddown 30 lux x 0.2 = 6, dusk 100 x 0.2 = 20) are low but on.
			winddown := luxToBrightness(cal, 6)
			dusk := luxToBrightness(cal, 20)
			assert.Greater(t, winddown, 0.0)
			assert.Less(t, winddown, dusk)
			assert.Less(t, dusk, 50.0, "evening chandelier stays under half")
			assert.True(t, shouldBeOn(cal, 6, false), "winddown target keeps the chandelier on")
			// Brightest daytime target (300 x 0.2 x guests 1.5 = 90) is above the Entryway's 100% (111 lux is
			// the top) only in the Sitting Chandelier's favor: the Entryway reaches about 80%, the Sitting Chandelier about 70%.
			assert.Less(t, luxToBrightness(cal, 90), 100.0)
			// Above the last measured point the table clamps to 100%.
			assert.Equal(t, 100.0, luxToBrightness(cal, want.points[100]*2))
			// Daylight covering the target switches it off.
			assert.False(t, shouldBeOn(cal, 0, true))
		})
	}
}

// Below the first calibration point the table is interpolated from (0%, 0 lux), so a small
// needed lux still maps to a small, nonzero brightness (clamped to at least 1% when sent).
func TestChandelierBelowFirstPointInterpolatesFromZero(t *testing.T) {
	t.Parallel()
	cfg := chandelierConfig(t)
	entryway := findRoom(cfg, "Entryway").LuxControl.Calibration
	assert.InDelta(t, 2.5, luxToBrightness(entryway, 1), 0.001, "half of 2 lux at 5%")
	room := findRoom(cfg, "Sitting Chandelier").LuxControl.Calibration
	assert.InDelta(t, 2.5, luxToBrightness(room, 0.4), 0.001, "half of 0.8 lux at 5%")
	// The 22:00 night target (5 x 0.2 = 1 lux) is above both 1% thresholds (0.4 and 0.16 lux): on, dim.
	// With the phone-app tables the Entryway was off at night (its 1% threshold was 3 lux).
	assert.True(t, shouldBeOn(entryway, 1, false))
	assert.True(t, shouldBeOn(room, 1, false))
	assert.False(t, shouldBeOn(entryway, 0.3, false), "under the 1% threshold the chandelier is off")
}

func TestLuxRooms_ChandeliersSendBrightnessOnlyInTheEvening(t *testing.T) {
	t.Parallel()
	for _, want := range chandeliers {
		t.Run(want.room, func(t *testing.T) {
			m, env, clk := newChandelierFixture(t)
			clk.Set(at(20, 0))
			env.MockHA.SetState(m.config.LuxCurve.OutdoorSensor, "0", nil)
			room := findRoom(m.config, want.room)

			m.evaluateAndActivateRoom(room, "evening", "isAnyoneHomeAndAwake")

			var calls []ha.ServiceCall
			for _, c := range env.MockHA.GetServiceCalls() {
				if c.Domain == "light" && c.Service == "turn_on" && c.Data["entity_id"] == want.light {
					calls = append(calls, c)
				}
			}
			require.Len(t, calls, 1)
			assert.Contains(t, calls[0].Data, "brightness_pct")
			assert.Contains(t, calls[0].Data, "transition")
			assert.NotContains(t, calls[0].Data, "color_temp_kelvin")
			assert.NotContains(t, calls[0].Data, "area_id")
			st := m.GetShadowState().Outputs.LuxControl[want.room]
			assert.Zero(t, st.TargetKelvin, "no kelvin recorded")
			assert.Greater(t, st.BrightnessPct, 0.0)
		})
	}
}

func TestLuxRooms_ChandeliersGoOffWhenDaylightCoversTheTarget(t *testing.T) {
	t.Parallel()
	for _, want := range chandeliers {
		t.Run(want.room, func(t *testing.T) {
			m, env, _ := newChandelierFixture(t) // noon, 7,500 outdoor lux
			// Daylight estimate = 7,500 x factor: Entryway 46 lux (below the 60 lux target), Sitting Chandelier 202 lux
			// (above). Raise to 20,000 so the Entryway's factor covers it too (20,000 x 0.0061 = 122 lux > 60).
			env.MockHA.SetState(m.config.LuxCurve.OutdoorSensor, "20000", nil)
			room := findRoom(m.config, want.room)
			m.evaluateAndActivateRoom(room, "day", "isAnyoneHomeAndAwake")
			for _, c := range env.MockHA.GetServiceCalls() {
				assert.False(t, c.Service == "turn_on" && c.Data["entity_id"] == want.light, "daylight covers 60 lux")
			}
		})
	}
}

func TestLuxRooms_ChandeliersFollowAwakeAndHome(t *testing.T) {
	t.Parallel()
	for _, want := range chandeliers {
		t.Run(want.room, func(t *testing.T) {
			m, env, _ := newChandelierFixture(t)
			room := findRoom(m.config, want.room)
			action, _ := m.evaluateConditions(room)
			assert.Equal(t, "on", action)

			require.NoError(t, env.StateMgr.SetBool("isAnyoneHomeAndAwake", false))
			env.MockHA.ClearServiceCalls()
			action, _ = m.evaluateConditions(room)
			assert.Equal(t, "off", action)
			m.evaluateAndActivateRoom(room, "day", "isAnyoneHomeAndAwake")
			calls := env.MockHA.GetServiceCalls()
			require.Len(t, calls, 1)
			assert.Equal(t, "turn_off", calls[0].Service)
			if want.area != "" {
				assert.Equal(t, want.area, calls[0].Data["area_id"])
				assert.NotContains(t, calls[0].Data, "entity_id")
			} else {
				assert.Equal(t, want.light, calls[0].Data["entity_id"])
				assert.NotContains(t, calls[0].Data, "area_id")
			}
		})
	}
}

func TestLuxRooms_ChandelierManualChangeHoldsOnBrightnessOnly(t *testing.T) {
	t.Parallel()
	m, env, clk := newChandelierFixture(t)
	clk.Set(at(20, 0))
	env.MockHA.SetState(m.config.LuxCurve.OutdoorSensor, "0", nil)
	room := findRoom(m.config, "Sitting Chandelier")
	m.evaluateAndActivateRoom(room, "evening", "isAnyoneHomeAndAwake")
	m.luxMu.Lock()
	cmd := m.luxRoom("Sitting Chandelier").cmd
	m.luxMu.Unlock()
	require.NotNil(t, cmd)
	require.True(t, cmd.on)
	clk.Advance(2 * time.Minute)

	// The light reports the commanded brightness plus a stray kelvin: not manual.
	m.handleCansChange(room, canReport("on", cmd.pct/100*255, 6500))
	assert.False(t, m.luxHeld(room), "kelvin is ignored on a brightness-only light")

	// A different brightness is manual.
	changeCansByHand(m, env, clk, room, canReport("on", 255, 0))
	assert.True(t, m.luxHeld(room))
}

func TestManualChangeReason_BrightnessOnlyIgnoresKelvin(t *testing.T) {
	t.Parallel()
	s := canReport("on", 102, 2000)       // 40%
	later := time.Time{}.Add(time.Minute) // after the command, so no fade is running
	assert.Equal(t, "", manualChangeReason(&luxCommand{on: true, pct: 40}, s, false, later))
	assert.Contains(t, manualChangeReason(&luxCommand{on: true, pct: 40, kelvin: 3000}, s, true, later), "color")
}

func TestManualChangeReason_ColorModes(t *testing.T) {
	t.Parallel()
	cmd := &luxCommand{on: true, pct: 40, kelvin: 3000, fromOn: true, fromPct: 40, fromKelvin: 3000}
	now := time.Time{}.Add(time.Minute)
	for _, tt := range []struct {
		name  string
		attrs map[string]interface{}
		want  bool
	}{
		{"XY", map[string]interface{}{"brightness": 102.0, "color_mode": "xy", "xy_color": []interface{}{0.4, 0.3}}, true},
		{"HS", map[string]interface{}{"brightness": 102.0, "color_mode": "hs", "hs_color": []interface{}{35.0, 67.0}}, true},
		{"missing XY", map[string]interface{}{"brightness": 102.0, "color_mode": "xy"}, false},
		{"null HS", map[string]interface{}{"brightness": 102.0, "color_mode": "hs", "hs_color": nil}, false},
		{"stale XY on white", map[string]interface{}{"brightness": 102.0, "color_mode": "color_temp", "color_temp_kelvin": 3000.0, "xy_color": []interface{}{0.4, 0.3}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &ha.State{State: "on", Attributes: tt.attrs}
			assert.Equal(t, tt.want, manualChangeReason(cmd, s, true, now) != "")
			assert.Equal(t, false, manualChangeReason(cmd, s, false, now) != "", "brightness-only lights ignore color")
		})
	}
}
