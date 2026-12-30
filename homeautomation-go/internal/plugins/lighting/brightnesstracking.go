package lighting

import (
	"fmt"
	"math"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// brightnessTrackingTransitionSeconds softens each step without trailing far behind the source.
const brightnessTrackingTransitionSeconds = 5

// Brightness tracking copies the brightness and power state that Home Assistant reports for one
// light to another. Unlike a lux follower, it sees every controller of the source: the lux curve,
// a scene, or a person.
func (m *Manager) startBrightnessTracking() error {
	config := m.config.BrightnessTracking
	if config == nil {
		return nil
	}
	if err := m.subHelper.SubscribeToEntity(config.SourceEntity, m.handleBrightnessSourceChange); err != nil {
		return fmt.Errorf("subscribe to source %s: %w", config.SourceEntity, err)
	}
	if err := m.subHelper.SubscribeToEntity(config.TargetEntity, m.handleBrightnessTargetChange); err != nil {
		return fmt.Errorf("subscribe to target %s: %w", config.TargetEntity, err)
	}
	m.updateBrightnessTrackingShadow(nil)
	return nil
}

func (m *Manager) handleBrightnessSourceChange(_ string, oldState, newState *ha.State) {
	// A report that changes only color leaves a hand change on the target alone.
	oldLevel, oldOK := trackedLevel(oldState)
	newLevel, newOK := trackedLevel(newState)
	if !newOK || (oldOK && oldLevel == newLevel) {
		return
	}
	m.applyTrackedBrightness("source brightness changed")
}

func (m *Manager) handleBrightnessTargetChange(_ string, oldState, newState *ha.State) {
	if newState == nil || newState.State != "on" || (oldState != nil && oldState.State == "on") {
		return
	}
	source, err := m.haClient.GetState(m.config.BrightnessTracking.SourceEntity)
	if err != nil {
		return
	}
	want, ok := trackedLevel(source)
	if got, gotOK := trackedLevel(newState); !ok || want == 0 || (gotOK && got == want) {
		return // a source that is off leaves a target that someone turned on
	}
	m.applyTrackedBrightness("target turned on")
}

// trackedLevel returns a light's brightness (0-255), with 0 for off. ok is false when the state
// does not say, for example while the light is unavailable.
func trackedLevel(state *ha.State) (level int, ok bool) {
	if state == nil {
		return 0, false
	}
	switch state.State {
	case "off":
		return 0, true
	case "on":
		b, ok := numberAttr(state.Attributes, "brightness")
		return int(math.Round(b)), ok && b >= 1
	}
	return 0, false
}

// applyTrackedBrightness sets the target from the source's current state. One caller sends at a
// time. A call that arrives meanwhile makes that caller read the source again, so the last command
// matches the latest source state.
func (m *Manager) applyTrackedBrightness(reason string) {
	if m.config.BrightnessTracking == nil {
		return
	}
	m.brightnessTrackingMu.Lock()
	m.brightnessTrackingPending = reason
	if m.brightnessTrackingBusy {
		m.brightnessTrackingMu.Unlock()
		return
	}
	m.brightnessTrackingBusy = true
	for m.brightnessTrackingPending != "" {
		next := m.brightnessTrackingPending
		m.brightnessTrackingPending = ""
		m.brightnessTrackingMu.Unlock()
		m.sendTrackedBrightness(next)
		m.brightnessTrackingMu.Lock()
	}
	m.brightnessTrackingBusy = false
	m.brightnessTrackingMu.Unlock()
}

func (m *Manager) sendTrackedBrightness(reason string) {
	config := m.config.BrightnessTracking
	// The night level owns an all-night light. Tracking resumes when night ends.
	if m.config.AllNightLights[config.TargetEntity] > 0 && m.allNightLightsActive() {
		return
	}
	source, err := m.haClient.GetState(config.SourceEntity)
	if err != nil {
		m.logger.Warn("Failed to read brightness tracking source", zap.Error(err))
		return
	}
	level, ok := trackedLevel(source)
	if !ok {
		return
	}
	service := "turn_off"
	data := map[string]interface{}{"entity_id": config.TargetEntity}
	if level > 0 {
		service = "turn_on"
		data["brightness"] = level
		data["transition"] = brightnessTrackingTransitionSeconds
	}
	if m.readOnly {
		m.logger.Info("Read-only mode: would apply tracked brightness",
			zap.String("service", service), zap.String("reason", reason), zap.Any("data", data))
		return
	}
	if err := m.haClient.CallService(m.ctx, "light", service, data); err != nil {
		m.logger.Error("Failed to apply tracked brightness", zap.String("reason", reason), zap.Error(err))
		return
	}
	m.updateBrightnessTrackingShadow(&level)
	m.shadowTracker.SnapshotInputsForAction()
	m.logger.Info("Applied tracked brightness", zap.String("target", config.TargetEntity),
		zap.Int("brightness", level), zap.String("reason", reason))
}

func (m *Manager) updateBrightnessTrackingShadow(lastApplied *int) {
	m.shadowTracker.UpdateBrightnessTracking(shadowstate.BrightnessTrackingState{
		SourceEntity: m.config.BrightnessTracking.SourceEntity,
		TargetEntity: m.config.BrightnessTracking.TargetEntity,
		LastApplied:  lastApplied,
	})
}
