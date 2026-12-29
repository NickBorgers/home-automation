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
	mu        sync.Mutex
	pico      ha.Subscription
	following bool
	held      bool
	coolPct   int
	appliedAt time.Time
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
		m.applyColorMix(true, true)
	case "off":
		m.colorMix.following, m.colorMix.held = false, true
		m.writeMixLight([]string{cfg.WarmLight, cfg.CoolLight}, 0, true)
	}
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
		m.colorMix.following, m.colorMix.held = false, false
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
	if !warmOn || math.Abs(warmPct-100) > 1 || coolOn != (m.colorMix.coolPct > 0) ||
		math.Abs(coolPct-float64(m.colorMix.coolPct)) > 1 {
		m.colorMix.following, m.colorMix.held = false, warmOn || coolOn
		m.shadowTracker.RecordLuxControl(cfg.WarmLight, shadowstate.LuxControlState{
			Mode: "color_mix", Held: m.colorMix.held, Decision: "reported lights differ from the mix; left alone",
		})
		return
	}
	m.applyColorMix(false, false)
}

func (m *Manager) applyColorMix(activation, immediate bool) {
	cfg := m.config.ColorMix
	now := m.clock.Now()
	points, err := resolveCurve(m.config.LuxCurve, now, m.anchorResolver)
	if err != nil {
		m.logger.Warn("Cannot resolve curve for fixed-color mix", zap.Error(err))
		return
	}
	target, ok := targetAt(points, now)
	if !ok {
		return
	}
	fraction := float64(target.Kelvin-cfg.WarmKelvin) / float64(cfg.CoolKelvin-cfg.WarmKelvin)
	coolPct := int(math.Ceil(100 * min(1, max(0, fraction))))
	if activation {
		if warmPct, warmOn := m.luxLightLevel(cfg.WarmLight); (!warmOn || math.Abs(warmPct-100) > 1) &&
			!m.writeMixLight(cfg.WarmLight, 100, immediate) {
			return
		}
	} else if coolPct == m.colorMix.coolPct {
		return
	}
	if currentPct, coolOn := m.luxLightLevel(cfg.CoolLight); coolOn != (coolPct > 0) ||
		math.Abs(currentPct-float64(coolPct)) > 1 {
		if !m.writeMixLight(cfg.CoolLight, coolPct, immediate) {
			return
		}
	}
	m.colorMix.following, m.colorMix.held = !m.readOnly, false
	m.colorMix.coolPct, m.colorMix.appliedAt = coolPct, now
	m.shadowTracker.RecordLuxControl(cfg.WarmLight, shadowstate.LuxControlState{
		Mode: "color_mix", TargetKelvin: target.Kelvin, BrightnessPct: float64(coolPct), Decision: "fixed-color mix",
	})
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
