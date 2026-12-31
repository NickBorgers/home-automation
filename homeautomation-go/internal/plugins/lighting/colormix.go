package lighting

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

type colorMixState struct {
	mu         sync.Mutex
	pico       ha.Subscription
	following  bool // the plugin owns the lights, on the curve or at task light
	task       bool // task light is on; curve ticks do not move it
	offPending bool // Pico off was sent; the lights may still report on
	held       bool
	warmPct    int
	coolPct    int
	appliedAt  time.Time
}

func (m *Manager) startColorMix() error {
	cfg := m.config.ColorMix
	if cfg == nil || m.config.LuxCurve == nil || m.anchorResolver == nil {
		return nil
	}
	for _, entity := range []string{cfg.WarmLight, cfg.CoolLight} {
		if err := m.subHelper.SubscribeToEntity(entity, m.handleMixLightChange); err != nil {
			return err
		}
	}
	if cfg.PicoDeviceID != "" {
		sub, err := m.haClient.SubscribeEvents("lutron_caseta_button_event", m.handleMixPico)
		if err != nil {
			return fmt.Errorf("subscribe to Pico presses: %w", err)
		}
		m.colorMix.pico = sub
	}
	return nil
}

func (m *Manager) handleMixPico(_ string, raw json.RawMessage) {
	var event struct {
		DeviceID   string `json:"device_id"`
		ButtonType string `json:"button_type"`
		Action     string `json:"action"`
	}
	cfg := m.config.ColorMix
	if json.Unmarshal(raw, &event) != nil || event.DeviceID != cfg.PicoDeviceID || event.Action != "press" {
		return
	}
	m.colorMix.mu.Lock()
	defer m.colorMix.mu.Unlock()
	switch event.ButtonType {
	case "on":
		if m.mixIsOn() && !m.colorMix.task && m.applyMixTaskLight() {
			return
		}
		m.applyColorMix(true, true)
	case "off":
		m.colorMix.following, m.colorMix.task, m.colorMix.held = false, false, true
		m.colorMix.offPending = m.writeMixLight([]string{cfg.WarmLight, cfg.CoolLight}, 0, true) && !m.readOnly
	}
}

// mixIsOn reports whether the room is on. The plugin's own last command wins over light reports,
// which arrive late.
func (m *Manager) mixIsOn() bool {
	if m.colorMix.following || m.colorMix.offPending {
		return m.colorMix.following
	}
	_, warmOn := m.luxLightLevel(m.config.ColorMix.WarmLight)
	_, coolOn := m.luxLightLevel(m.config.ColorMix.CoolLight)
	return warmOn || coolOn
}

func (m *Manager) handleMixLightChange(entity string, oldState, newState *ha.State) {
	if oldState == nil || newState == nil || oldState.State == newState.State {
		return
	}
	m.colorMix.mu.Lock()
	defer m.colorMix.mu.Unlock()
	cfg := m.config.ColorMix
	other := cfg.WarmLight
	if entity == cfg.WarmLight {
		other = cfg.CoolLight
	}
	_, otherOn := m.luxLightLevel(other)
	if newState.State == "off" && !otherOn {
		m.colorMix.following, m.colorMix.task, m.colorMix.held = false, false, false
		m.colorMix.offPending = false
	}
	if oldState.State == "off" && newState.State == "on" && !m.colorMix.following && (!m.colorMix.held || !otherOn) {
		m.applyColorMix(true, false)
	}
}

func (m *Manager) refreshColorMix() {
	m.colorMix.mu.Lock()
	defer m.colorMix.mu.Unlock()
	if !m.colorMix.following || m.clock.Since(m.colorMix.appliedAt) < 2*time.Second {
		return
	}
	cfg := m.config.ColorMix
	warmPct, warmOn := m.luxLightLevel(cfg.WarmLight)
	coolPct, coolOn := m.luxLightLevel(cfg.CoolLight)
	if warmOn != (m.colorMix.warmPct > 0) || math.Abs(warmPct-float64(m.colorMix.warmPct)) > 1 ||
		coolOn != (m.colorMix.coolPct > 0) || math.Abs(coolPct-float64(m.colorMix.coolPct)) > 1 {
		m.colorMix.following, m.colorMix.task, m.colorMix.held = false, false, warmOn || coolOn
		m.shadowTracker.RecordLuxControl(cfg.WarmLight, shadowstate.LuxControlState{
			Mode: "color_mix", Held: m.colorMix.held, Decision: "reported lights differ from the mix; left alone",
		})
		return
	}
	if m.colorMix.task {
		return
	}
	m.applyColorMix(false, false)
}

// applyColorMix puts the pair on the curve. A tick (activation false) sends only what changed.
func (m *Manager) applyColorMix(activation, immediate bool) {
	target, ok := m.mixTarget()
	if !ok {
		return
	}
	warmPct, coolPct := m.config.ColorMix.levels(target)
	if !activation && warmPct == m.colorMix.warmPct && coolPct == m.colorMix.coolPct {
		return
	}
	m.commandMix(warmPct, coolPct, immediate, target, "fixed-color mix")
}

// applyMixTaskLight switches to task light. It returns false when there is no task light, or when the
// curve is already at least as bright.
func (m *Manager) applyMixTaskLight() bool {
	cfg := m.config.ColorMix
	target, ok := m.mixTarget()
	if cfg.TaskLight == nil || !ok {
		return false
	}
	warmPct, coolPct := cfg.levels(target)
	if cfg.lux(warmPct, coolPct) >= cfg.lux(cfg.TaskLight.WarmPct, cfg.TaskLight.CoolPct) {
		return false
	}
	if m.commandMix(cfg.TaskLight.WarmPct, cfg.TaskLight.CoolPct, true, target, "task light") {
		m.colorMix.task = !m.readOnly
	}
	return true
}

func (m *Manager) mixTarget() (curveTarget, bool) {
	now := m.clock.Now()
	points, err := resolveCurve(m.config.LuxCurve, now, m.anchorResolver)
	if err != nil {
		m.logger.Warn("Cannot resolve curve for fixed-color mix", zap.Error(err))
		return curveTarget{}, false
	}
	return targetAt(points, now)
}

// commandMix sends the pair to the given levels and records them as the plugin's own. Immediate commands
// always go to both lights, because a report from before the last command may still be showing.
func (m *Manager) commandMix(warmPct, coolPct int, immediate bool, target curveTarget, decision string) bool {
	cfg := m.config.ColorMix
	for _, light := range []struct {
		entity string
		pct    int
	}{{cfg.WarmLight, warmPct}, {cfg.CoolLight, coolPct}} {
		current, on := m.luxLightLevel(light.entity)
		if !immediate && on == (light.pct > 0) && math.Abs(current-float64(light.pct)) <= 1 {
			continue
		}
		if !m.writeMixLight(light.entity, light.pct, immediate) {
			return false
		}
	}
	m.colorMix.following, m.colorMix.task, m.colorMix.held = !m.readOnly, false, false
	m.colorMix.offPending = false
	m.colorMix.warmPct, m.colorMix.coolPct, m.colorMix.appliedAt = warmPct, coolPct, m.clock.Now()
	m.shadowTracker.RecordLuxControl(cfg.WarmLight, shadowstate.LuxControlState{
		Mode: "color_mix", TargetLux: target.Lux * cfg.luxScale(), TargetKelvin: target.Kelvin,
		BrightnessPct: float64(warmPct), Decision: fmt.Sprintf("%s: warm %d%%, cool %d%%", decision, warmPct, coolPct),
	})
	return true
}

func (c *ColorMixConfig) luxScale() float64 {
	if c.LuxScale == 0 {
		return 1
	}
	return c.LuxScale
}

// lux returns the light the pair gives together.
func (c *ColorMixConfig) lux(warmPct, coolPct int) float64 {
	return brightnessToLux(c.WarmCalibration, float64(warmPct)) + brightnessToLux(c.CoolCalibration, float64(coolPct))
}

// levels returns each light's brightness for a curve target. Kelvin sets the balance between the lights
// at full output. Then both dim by the same share of their lux, which keeps that balance. The warm light
// never goes below 1%, so a curve update cannot turn the room off.
func (c *ColorMixConfig) levels(target curveTarget) (warmPct, coolPct int) {
	fraction := float64(target.Kelvin-c.WarmKelvin) / float64(c.CoolKelvin-c.WarmKelvin)
	coolPct = int(math.Ceil(100 * min(1, max(0, fraction))))
	if len(c.WarmCalibration) == 0 {
		return 100, coolPct
	}
	share := target.Lux * c.luxScale() / c.lux(100, coolPct)
	if share >= 1 {
		return 100, coolPct
	}
	dim := func(table []CalibrationPoint, pct int) int {
		return int(math.Round(luxToBrightness(table, share*brightnessToLux(table, float64(pct)))))
	}
	return max(1, dim(c.WarmCalibration, 100)), dim(c.CoolCalibration, coolPct)
}

func (m *Manager) writeMixLight(entityID interface{}, pct int, immediate bool) bool {
	service := "turn_off"
	data := map[string]interface{}{"entity_id": entityID}
	if immediate {
		data["transition"] = 0
	}
	if pct > 0 {
		service = "turn_on"
		data["brightness_pct"] = pct
	}
	if m.readOnly {
		m.logger.Info("Read-only mode: would write fixed-color mix", zap.String("service", service), zap.Any("data", data))
		return true
	}
	if err := m.haClient.CallService(m.ctx, "light", service, data); err != nil {
		m.logger.Error("Failed to write fixed-color mix", zap.String("service", service), zap.Error(err))
		return false
	}
	m.shadowTracker.SnapshotInputsForAction()
	return true
}
