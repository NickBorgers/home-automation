package lighting

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// LightingCondition represents a single condition for controlling a room's lighting
// Conditions are evaluated in order - the first matching condition wins
type LightingCondition struct {
	Action   string      `yaml:"action"`   // "on" or "off"
	Variable string      `yaml:"variable"` // state variable name to check
	Value    interface{} `yaml:"value"`    // expected value for the condition to match
}

// RoomConfig represents the configuration for a single room/area
type RoomConfig struct {
	DarkButAwake             bool                `yaml:"dark_but_awake"`
	HueGroup                 string              `yaml:"hue_group"`
	HASSAreaID               string              `yaml:"hass_area_id"`
	TurnOffEntityID          string              `yaml:"turn_off_entity_id"`
	Conditions               []LightingCondition `yaml:"conditions"`                  // Ordered list of conditions (first match wins)
	IncreaseBrightnessIfTrue interface{}         `yaml:"increase_brightness_if_true"` // Can be string or []string
	TransitionSeconds        *int                `yaml:"transition_seconds"`          // Pointer to handle nil/~ values
	// HasDynamics opts the room into two-step scene recall for Hue scenes that
	// have `auto_dynamic: true` (an animated palette). The bridge can fail to
	// start the dynamic palette when bulbs are mid-transition or cold; each
	// affected bulb reverts to its pre-recall state. Two-step recall uses
	// hue.activate_scene first with `dynamic: false` (lights settle at the
	// scene's static colors), waits briefly, then sends it again with
	// `dynamic: true` so the palette starts from a stable known state.
	HasDynamics bool `yaml:"has_dynamics"`

	// CompanionScenes lists extra scene base names to activate right after the
	// room's main scene, for the same day phase. Each entry becomes the entity ID
	// `scene.` + snake_case(entry + " " + dayPhase), e.g. "Kitchen Under Cabinet"
	// in phase "morning" gives scene.kitchen_under_cabinet_morning. Companions use
	// the same transition as the main scene and never undo it if they fail.
	CompanionScenes []string `yaml:"companion_scenes"`

	// LuxControl opts the room's ceiling cans into lux-target control.
	// See docs/flows/LUX_LIGHTING.md. Nil means the room stays on scenes.
	LuxControl *LuxControlConfig `yaml:"lux_control"`

	// AwayNightLight keeps some of the room's lights on at a low level, instead of off, while nobody
	// is home and it is dark outside. Nil means the room turns off as usual.
	AwayNightLight *AwayNightLightConfig `yaml:"away_night_light"`

	// VacuumLight lights the room, while it is off and it is dark outside, when the robot vacuum is in one of
	// the listed areas. Nil means the robot does not change the room's lights.
	VacuumLight *VacuumLightConfig `yaml:"vacuum_light"`
}

// VacuumLightConfig lists lights that are on while the robot vacuum is in or near the room in the dark. Indoor
// cameras without infrared see little in a dark room, and the robot's own headlight makes shadows that a
// detector can take for a person. It applies only when the room's conditions turn the room off.
type VacuumLightConfig struct {
	Areas         []string `yaml:"areas"`          // room presence areas: the room and the areas next to it
	Lights        []string `yaml:"lights"`         // light entities to turn on
	BrightnessPct float64  `yaml:"brightness_pct"` // 1-100
	Kelvin        int      `yaml:"kelvin"`         // color temperature; 0 sends none
}

// AwayNightLightConfig lists lights that stay on at a low level while nobody is home and it is dark
// outside (isAnyoneHome false, isDarkOutside true). It applies only when the room's conditions turn
// the room off. Every other light in the room still turns off. A light group in the room that holds
// a night light is turned off member by member, so the group cannot turn the night light off.
type AwayNightLightConfig struct {
	Lights        []string `yaml:"lights"`         // light entities to keep on
	BrightnessPct float64  `yaml:"brightness_pct"` // 1-100
	Kelvin        int      `yaml:"kelvin"`         // color temperature; 0 sends none
}

// Lux control modes. In log_only mode the plugin computes and records what it would
// send, but scenes still drive the room. In active mode the plugin drives the cans.
const (
	LuxModeLogOnly = "log_only"
	LuxModeActive  = "active"
)

// LuxControlConfig configures lux-target control for one room.
type LuxControlConfig struct {
	Mode             string               `yaml:"mode"`               // log_only | active
	Cans             string               `yaml:"cans"`               // light entity for the ceiling cans
	AccentSceneGroup string               `yaml:"accent_scene_group"` // Hue group whose per-phase scenes drive accents (empty: no accent lights)
	DaylightFactor   float64              `yaml:"daylight_factor"`    // share of outdoor lux that reaches the room
	LuxScale         float64              `yaml:"lux_scale"`          // scales the whole curve for this room (0 means 1)
	GuestFactor      float64              `yaml:"guest_factor"`       // lux multiplier when increase_brightness_if_true holds (0 means 1.5)
	ColorTemp        *bool                `yaml:"color_temp"`         // false for brightness-only lights (omitted means true)
	Calibrated       bool                 `yaml:"calibrated"`         // true once calibration values were measured
	Calibration      []CalibrationPoint   `yaml:"calibration"`        // cans-only lux at night, by brightness
	FollowerLights   []LuxFollower        `yaml:"follower_lights"`    // lights that follow the cans' brightness
	PresenceOverride *LuxPresenceOverride `yaml:"presence_override"`  // optional occupied-room target override
	// TVRoom publishes this room's target lux and calibrated brightness percentage, so the TV plugin
	// can set the TV and Hue Sync box brightness. At most one room may set it.
	TVRoom bool `yaml:"tv_room"`
}

// LuxPresenceOverride multiplies the curve's cans brightness by BrightnessMultiplierPct/100 while a
// configured presence signal is true in one of the listed day phases. Daylight does not reduce the
// boosted level. It never bypasses a manual hold.
type LuxPresenceOverride struct {
	Variable                string   `yaml:"variable"`
	Phases                  []string `yaml:"phases"`
	BrightnessMultiplierPct float64  `yaml:"brightness_multiplier_pct"` // above 100; 300 means 3x the curve's brightness
}

// validDayPhases are the values the dayphase plugin writes to dayPhase.
var validDayPhases = map[string]bool{
	"morning": true, "day": true, "sunset": true, "dusk": true, "winddown": true, "night": true,
}

// LuxFollower is a light (an under-cabinet strip, a lamp) that follows the room's cans. Each time the
// cans get a brightness, the follower gets clamp(floor_pct + gain * cans_pct, 1, 100). It gets no color
// temperature unless send_kelvin is set. It is off whenever the cans are off.
type LuxFollower struct {
	Entity   string  `yaml:"entity"`    // light entity id
	FloorPct float64 `yaml:"floor_pct"` // brightness when the cans are at 0%, 0-100
	Gain     float64 `yaml:"gain"`      // follower percent added per cans percent, 0-2
	// CCTCurve is the strip's measured color temperature by brightness. When set, the strip is never
	// dimmer than the brightness that gives the cans' color temperature, and never brighter: a
	// brighter dim-to-warm strip is a cooler one. Nil means brightness only.
	CCTCurve []StripCCTPoint `yaml:"cct_curve"`
	// SendKelvin also sends the lux curve's color temperature with each brightness, for a follower
	// with adjustable white. It works even when the cans are brightness-only (color_temp: false).
	SendKelvin bool `yaml:"send_kelvin"`
}

// StripCCTPoint is one measured point of a dim-to-warm strip: the color temperature it shows at
// one brightness, matched by eye against the cans.
type StripCCTPoint struct {
	BrightnessPct float64 `yaml:"brightness_pct"`
	Kelvin        float64 `yaml:"kelvin"`
}

// followerPct returns the follower's brightness for a given cans brightness.
func (f LuxFollower) followerPct(cansPct float64) float64 {
	return math.Max(1, math.Min(100, math.Round(f.FloorPct+f.Gain*cansPct)))
}

// cctFloorPct returns the lowest strip brightness that reaches kelvin, by linear interpolation on
// CCTCurve. It is 0 when there is no curve, no target, or the target is at or below the warmest
// measured point (the curve says nothing about dimmer settings). Above the coolest point it is the
// coolest point's brightness.
func (f LuxFollower) cctFloorPct(kelvin int) float64 {
	c := f.CCTCurve
	if len(c) == 0 || kelvin <= 0 || float64(kelvin) <= c[0].Kelvin {
		return 0
	}
	last := c[len(c)-1]
	if float64(kelvin) >= last.Kelvin {
		return last.BrightnessPct
	}
	for i := 1; i < len(c); i++ {
		if float64(kelvin) <= c[i].Kelvin {
			lo, hi := c[i-1], c[i]
			return lo.BrightnessPct + (hi.BrightnessPct-lo.BrightnessPct)*(float64(kelvin)-lo.Kelvin)/(hi.Kelvin-lo.Kelvin)
		}
	}
	return last.BrightnessPct
}

// cctCeilingPct returns the highest strip brightness that is not cooler than kelvin, by linear
// interpolation on CCTCurve. It is 100 when there is no curve or no target. At or below the warmest
// measured point it is that point's brightness, because any brighter setting is cooler.
func (f LuxFollower) cctCeilingPct(kelvin int) float64 {
	c := f.CCTCurve
	if len(c) == 0 || kelvin <= 0 {
		return 100
	}
	if float64(kelvin) <= c[0].Kelvin {
		return c[0].BrightnessPct
	}
	return f.cctFloorPct(kelvin)
}

// estimateKelvin returns the strip's color temperature at a brightness, by linear interpolation on
// CCTCurve, held at the end values outside the measured range. It is 0 when there is no curve.
func (f LuxFollower) estimateKelvin(pct float64) int {
	c := f.CCTCurve
	if len(c) == 0 {
		return 0
	}
	if pct <= c[0].BrightnessPct {
		return int(math.Round(c[0].Kelvin))
	}
	for i := 1; i < len(c); i++ {
		if pct <= c[i].BrightnessPct {
			lo, hi := c[i-1], c[i]
			return int(math.Round(lo.Kelvin + (hi.Kelvin-lo.Kelvin)*(pct-lo.BrightnessPct)/(hi.BrightnessPct-lo.BrightnessPct)))
		}
	}
	return int(math.Round(c[len(c)-1].Kelvin))
}

// HasColorTemp reports whether the light has adjustable color temperature. It defaults to true.
func (c *LuxControlConfig) HasColorTemp() bool { return c.ColorTemp == nil || *c.ColorTemp }

// CalibrationPoint is the lux the cans give at one brightness, measured at night with no daylight.
type CalibrationPoint struct {
	BrightnessPct int     `yaml:"brightness_pct"`
	Lux           float64 `yaml:"lux"`
}

// LuxCurvePoint is one point of the daily target curve.
type LuxCurvePoint struct {
	Anchor string  `yaml:"anchor"` // sun.<event> or schedule.<time>
	Lux    float64 `yaml:"lux"`
	Kelvin int     `yaml:"kelvin"`
}

// LuxCurveConfig is the daily target curve shared by all lux-controlled rooms.
type LuxCurveConfig struct {
	Points           []LuxCurvePoint `yaml:"points"`
	OutdoorSensor    string          `yaml:"outdoor_sensor"`
	SmoothingMinutes int             `yaml:"smoothing_minutes"`
	TickSeconds      int             `yaml:"tick_seconds"`
	DarkBelowLux     float64         `yaml:"dark_below_lux"`
	LightAboveLux    float64         `yaml:"light_above_lux"`
}

// validateLux checks the curve and every lux-controlled room. It returns the first problem.
func (c *HueConfig) validateLux() error {
	controlled := false
	for _, r := range c.Rooms {
		if r.LuxControl != nil {
			controlled = true
			break
		}
	}
	if !controlled && c.ColorMix == nil {
		return nil
	}
	if c.LuxCurve == nil || len(c.LuxCurve.Points) == 0 {
		return fmt.Errorf("lux_control and color_mix require lux_curve points")
	}
	for _, p := range c.LuxCurve.Points {
		if p.Anchor == "" || p.Lux <= 0 || p.Kelvin <= 0 {
			return fmt.Errorf("lux_curve point %q needs an anchor, lux > 0 and kelvin > 0", p.Anchor)
		}
	}
	if !controlled {
		return nil
	}
	if c.LuxCurve.OutdoorSensor == "" {
		return fmt.Errorf("lux_curve.outdoor_sensor is required")
	}
	if c.LuxCurve.darkBelowLux() < 0 || c.LuxCurve.lightAboveLux() <= c.LuxCurve.darkBelowLux() {
		return fmt.Errorf("lux_curve dark_below_lux must be non-negative and below light_above_lux")
	}
	tvRooms := 0
	for _, r := range c.Rooms {
		if r.LuxControl != nil && r.LuxControl.TVRoom {
			tvRooms++
		}
	}
	if tvRooms > 1 {
		return fmt.Errorf("lux_control.tv_room is set on %d rooms; at most one room may set it", tvRooms)
	}
	for _, r := range c.Rooms {
		lc := r.LuxControl
		if lc == nil {
			continue
		}
		if lc.Mode != LuxModeLogOnly && lc.Mode != LuxModeActive {
			return fmt.Errorf("room %q: lux_control.mode must be %q or %q", r.HueGroup, LuxModeLogOnly, LuxModeActive)
		}
		if lc.Cans == "" || lc.DaylightFactor < 0 {
			return fmt.Errorf("room %q: lux_control needs cans and a non-negative daylight_factor", r.HueGroup)
		}
		if p := lc.PresenceOverride; p != nil &&
			(p.Variable == "" || len(p.Phases) == 0 || p.BrightnessMultiplierPct <= 100 || len(lc.Calibration) == 0) {
			return fmt.Errorf("room %q: presence_override needs variable, phases, brightness_multiplier_pct > 100 "+
				"and a calibration table", r.HueGroup)
		}
		if p := lc.PresenceOverride; p != nil {
			for _, phase := range p.Phases {
				if !validDayPhases[phase] {
					return fmt.Errorf("room %q: presence_override phase %q is not a day phase", r.HueGroup, phase)
				}
			}
		}
		seen := map[string]bool{lc.Cans: true}
		for _, f := range lc.FollowerLights {
			if !strings.HasPrefix(f.Entity, "light.") || seen[f.Entity] {
				return fmt.Errorf("room %q: follower_lights entity %q must be a unique light.* id", r.HueGroup, f.Entity)
			}
			seen[f.Entity] = true
			if f.FloorPct < 0 || f.FloorPct > 100 || f.Gain < 0 || f.Gain > 2 {
				return fmt.Errorf("room %q: follower %q needs floor_pct 0-100 and gain 0-2", r.HueGroup, f.Entity)
			}
			if f.SendKelvin && len(f.CCTCurve) > 0 {
				return fmt.Errorf("room %q: follower %q cannot set both send_kelvin and cct_curve", r.HueGroup, f.Entity)
			}
			if len(f.CCTCurve) == 1 {
				return fmt.Errorf("room %q: follower %q cct_curve needs at least 2 points", r.HueGroup, f.Entity)
			}
			prev := StripCCTPoint{}
			for _, p := range f.CCTCurve {
				if p.BrightnessPct <= prev.BrightnessPct || p.BrightnessPct > 100 || p.Kelvin <= prev.Kelvin {
					return fmt.Errorf("room %q: follower %q cct_curve must rise in brightness_pct (1-100) and kelvin",
						r.HueGroup, f.Entity)
				}
				prev = p
			}
		}
		if !calibrationRises(lc.Calibration) {
			return fmt.Errorf("room %q: calibration must rise in brightness_pct (1-100) and lux", r.HueGroup)
		}
		if lc.Mode == LuxModeActive {
			if !lc.Calibrated || len(lc.Calibration) == 0 {
				return fmt.Errorf("room %q: active mode needs calibrated: true and a calibration table", r.HueGroup)
			}
		}
	}
	return nil
}

// calibrationRises reports whether brightness rises within 1-100 and lux never falls.
func calibrationRises(table []CalibrationPoint) bool {
	prevPct, prevLux := 0, 0.0
	for _, cp := range table {
		if cp.BrightnessPct <= prevPct || cp.BrightnessPct > 100 || cp.Lux < prevLux {
			return false
		}
		prevPct, prevLux = cp.BrightnessPct, cp.Lux
	}
	return true
}

func (c *LuxCurveConfig) darkBelowLux() float64 {
	if c.DarkBelowLux == 0 {
		return 30
	}
	return c.DarkBelowLux
}

func (c *LuxCurveConfig) lightAboveLux() float64 {
	if c.LightAboveLux == 0 {
		return 80
	}
	return c.LightAboveLux
}

// GetConditionVariables returns a list of all unique state variable names used in conditions
func (r *RoomConfig) GetConditionVariables() []string {
	seen := make(map[string]bool)
	result := make([]string, 0)

	for _, cond := range r.Conditions {
		if cond.Variable != "" && !seen[cond.Variable] {
			seen[cond.Variable] = true
			result = append(result, cond.Variable)
		}
	}

	return result
}

// GetIncreaseBrightnessIfTrueConditions returns the list of increase_brightness_if_true conditions
func (r *RoomConfig) GetIncreaseBrightnessIfTrueConditions() []string {
	return interfaceToStringSlice(r.IncreaseBrightnessIfTrue)
}

// interfaceToStringSlice converts an interface{} that can be string, []string, or nil to []string
func interfaceToStringSlice(val interface{}) []string {
	if val == nil {
		return []string{}
	}

	switch v := val.(type) {
	case string:
		if v == "" {
			return []string{}
		}
		return []string{v}
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			if str, ok := item.(string); ok && str != "" {
				result = append(result, str)
			}
		}
		return result
	case []string:
		return v
	default:
		return []string{}
	}
}

// valuesMatch compares two interface{} values for equality using string representation
// This matches the pattern used in the music plugin for flexible type comparison
func valuesMatch(a, b interface{}) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// HueConfig represents the Hue lighting configuration
type HueConfig struct {
	Rooms         []RoomConfig         `yaml:"rooms"`
	LuxCurve      *LuxCurveConfig      `yaml:"lux_curve"`
	ColorTracking *ColorTrackingConfig `yaml:"color_tracking"`

	BrightnessTracking *BrightnessTrackingConfig `yaml:"brightness_tracking"`
	ColorMix           *ColorMixConfig           `yaml:"color_mix"`
	AllNightLights     map[string]int            `yaml:"all_night_lights"`
}

// ColorMixConfig follows the house curve with a manually switched pair of fixed-white lights. Without
// calibration tables it follows only the curve's Kelvin, with the warm light at full.
type ColorMixConfig struct {
	WarmLight    string `yaml:"warm_light"`
	CoolLight    string `yaml:"cool_light"`
	WarmKelvin   int    `yaml:"warm_kelvin"`
	CoolKelvin   int    `yaml:"cool_kelvin"`
	PicoDeviceID string `yaml:"pico_device_id"`

	LuxScale        float64             `yaml:"lux_scale"` // scales the curve's lux for this pair (0 means 1)
	WarmCalibration []CalibrationPoint  `yaml:"warm_calibration"`
	CoolCalibration []CalibrationPoint  `yaml:"cool_calibration"`
	TaskLight       *ColorMixTaskConfig `yaml:"task_light"`
}

// ColorMixTaskConfig is the brighter level a Pico on press gives while the lights are already on.
type ColorMixTaskConfig struct {
	WarmPct int `yaml:"warm_pct"`
	CoolPct int `yaml:"cool_pct"`
}

func (c *ColorMixConfig) validate() error {
	if !strings.HasPrefix(c.WarmLight, "light.") || !strings.HasPrefix(c.CoolLight, "light.") ||
		c.WarmLight == c.CoolLight || c.WarmKelvin <= 0 || c.CoolKelvin <= c.WarmKelvin {
		return fmt.Errorf("need distinct light entities and 0 < warm_kelvin < cool_kelvin")
	}
	if (len(c.WarmCalibration) == 0) != (len(c.CoolCalibration) == 0) {
		return fmt.Errorf("warm_calibration and cool_calibration must be set together")
	}
	for _, table := range [][]CalibrationPoint{c.WarmCalibration, c.CoolCalibration} {
		if len(table) == 0 {
			continue
		}
		if !calibrationRises(table) {
			return fmt.Errorf("calibration must rise in brightness_pct (1-100) and lux")
		}
		if last := table[len(table)-1]; last.BrightnessPct != 100 || last.Lux <= 0 {
			return fmt.Errorf("calibration must end at brightness_pct 100 with lux > 0")
		}
	}
	if c.LuxScale < 0 || (c.LuxScale != 0 && len(c.WarmCalibration) == 0) {
		return fmt.Errorf("lux_scale must not be negative and needs calibration tables")
	}
	if t := c.TaskLight; t != nil && (len(c.WarmCalibration) == 0 || c.PicoDeviceID == "" ||
		t.WarmPct < 0 || t.WarmPct > 100 || t.CoolPct < 0 || t.CoolPct > 100 || t.WarmPct+t.CoolPct == 0) {
		return fmt.Errorf("task_light needs calibration tables, pico_device_id, and percents 0-100 with at least one above 0")
	}
	return nil
}

// ColorTrackingConfig copies color, but not brightness or power state, between light groups.
type ColorTrackingConfig struct {
	SourceEntity     string `yaml:"source_entity"`
	TargetEntity     string `yaml:"target_entity"`
	KelvinAdjustment int    `yaml:"kelvin_adjustment"`
}

// BrightnessTrackingConfig copies brightness and power state, but not color, from one light to another.
type BrightnessTrackingConfig struct {
	SourceEntity string `yaml:"source_entity"`
	TargetEntity string `yaml:"target_entity"`
}

// validateBrightnessTracking rejects a target that another feature also commands. An all-night light
// is allowed: tracking yields to it during the night.
func (c *HueConfig) validateBrightnessTracking() error {
	t := c.BrightnessTracking
	if t == nil {
		return nil
	}
	if !strings.HasPrefix(t.SourceEntity, "light.") || !strings.HasPrefix(t.TargetEntity, "light.") ||
		t.SourceEntity == t.TargetEntity {
		return fmt.Errorf("source_entity and target_entity must be two different light entities")
	}
	var taken []string
	if c.ColorTracking != nil {
		taken = append(taken, c.ColorTracking.TargetEntity)
	}
	if c.ColorMix != nil {
		taken = append(taken, c.ColorMix.WarmLight, c.ColorMix.CoolLight)
	}
	for _, r := range c.Rooms {
		taken = append(taken, r.TurnOffEntityID)
		if lc := r.LuxControl; lc != nil {
			taken = append(taken, lc.Cans)
			for _, f := range lc.FollowerLights {
				taken = append(taken, f.Entity)
			}
		}
		if r.AwayNightLight != nil {
			taken = append(taken, r.AwayNightLight.Lights...)
		}
		if r.VacuumLight != nil {
			taken = append(taken, r.VacuumLight.Lights...)
		}
	}
	if slices.Contains(taken, t.TargetEntity) {
		return fmt.Errorf("target_entity %q is already controlled by another feature", t.TargetEntity)
	}
	return nil
}

// LoadConfig loads the Hue configuration from a YAML file
func LoadConfig(path string) (*HueConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var config HueConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, err
	}

	if err := config.validateLux(); err != nil {
		return nil, fmt.Errorf("invalid lux config: %w", err)
	}
	if config.ColorMix != nil {
		if err := config.ColorMix.validate(); err != nil {
			return nil, fmt.Errorf("invalid color_mix config: %w", err)
		}
	}
	if config.ColorTracking != nil &&
		(!strings.HasPrefix(config.ColorTracking.SourceEntity, "light.") ||
			!strings.HasPrefix(config.ColorTracking.TargetEntity, "light.")) {
		return nil, fmt.Errorf("invalid color tracking config: source_entity and target_entity must be light entities")
	}
	if err := config.validateBrightnessTracking(); err != nil {
		return nil, fmt.Errorf("invalid brightness tracking config: %w", err)
	}
	if err := config.validateAwayNightLights(); err != nil {
		return nil, fmt.Errorf("invalid away night light config: %w", err)
	}
	if err := config.validateVacuumLights(); err != nil {
		return nil, fmt.Errorf("invalid vacuum light config: %w", err)
	}
	for light, brightness := range config.AllNightLights {
		if !strings.HasPrefix(light, "light.") || light == "light." || brightness < 1 || brightness > 255 {
			return nil, fmt.Errorf("all_night_lights: %q needs a light entity and brightness 1-255", light)
		}
	}

	return &config, nil
}

// validateVacuumLights checks every room's vacuum_light block. It returns the first problem.
func (c *HueConfig) validateVacuumLights() error {
	owner := map[string]string{} // light -> the room whose vacuum light or away night light lists it
	for _, r := range c.Rooms {
		if r.AwayNightLight != nil {
			for _, light := range r.AwayNightLight.Lights {
				owner[light] = r.HueGroup
			}
		}
	}
	for _, r := range c.Rooms {
		v := r.VacuumLight
		if v == nil {
			continue
		}
		for _, light := range v.Lights {
			if o, ok := owner[light]; ok && o != r.HueGroup {
				return fmt.Errorf("room %q: vacuum_light light %q is also listed by room %q", r.HueGroup, light, o)
			}
			owner[light] = r.HueGroup
		}
		if len(v.Areas) == 0 || slices.Contains(v.Areas, "") {
			return fmt.Errorf("room %q: vacuum_light.areas needs at least one area and no empty name", r.HueGroup)
		}
		if len(v.Lights) == 0 {
			return fmt.Errorf("room %q: vacuum_light.lights is empty", r.HueGroup)
		}
		for _, light := range v.Lights {
			if !strings.HasPrefix(light, "light.") || light == "light." {
				return fmt.Errorf("room %q: vacuum_light light %q is not a light entity", r.HueGroup, light)
			}
			if c.AllNightLights[light] > 0 {
				return fmt.Errorf("room %q: vacuum_light light %q is also an all_night_light", r.HueGroup, light)
			}
		}
		if v.BrightnessPct < 1 || v.BrightnessPct > 100 {
			return fmt.Errorf("room %q: vacuum_light.brightness_pct must be 1-100", r.HueGroup)
		}
		if v.Kelvin < 0 {
			return fmt.Errorf("room %q: vacuum_light.kelvin must not be negative", r.HueGroup)
		}
	}
	return nil
}

// validateAwayNightLights checks every room's away_night_light block. It returns the first problem.
func (c *HueConfig) validateAwayNightLights() error {
	for _, r := range c.Rooms {
		n := r.AwayNightLight
		if n == nil {
			continue
		}
		if len(n.Lights) == 0 {
			return fmt.Errorf("room %q: away_night_light.lights is empty", r.HueGroup)
		}
		for _, light := range n.Lights {
			if !strings.HasPrefix(light, "light.") {
				return fmt.Errorf("room %q: away_night_light light %q is not a light entity", r.HueGroup, light)
			}
		}
		if n.BrightnessPct < 1 || n.BrightnessPct > 100 {
			return fmt.Errorf("room %q: away_night_light.brightness_pct must be 1-100", r.HueGroup)
		}
		if n.Kelvin < 0 {
			return fmt.Errorf("room %q: away_night_light.kelvin must not be negative", r.HueGroup)
		}
	}
	return nil
}
