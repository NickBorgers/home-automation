package loadshedding

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

const (
	windowsOpenHelper    = "input_boolean.hvac_windows_open"
	windowsTargetsHelper = "input_text.hvac_windows_targets"
)

type windowsRecovery struct {
	target shadowstate.SavedSetpoint
	last   shadowstate.SavedSetpoint
	hold   bool
	next   time.Time
}

// runWindowsControl reconciles the helper immediately on changes and retries on
// the recovery interval. The worker reads current state, so queued events cannot
// restart the HVAC based on a stale close event.
func (m *Manager) runWindowsControl(ctx context.Context, wake <-chan struct{}) {
	ticker := time.NewTicker(m.thermalBatteryPollInt)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			return
		}
		m.reconcileWindows(ctx)
	}
}

func (m *Manager) reconcileWindows(ctx context.Context) {
	m.thermalBatteryMu.Lock()
	defer m.thermalBatteryMu.Unlock()

	helper, err := m.haClient.GetState(windowsOpenHelper)
	if err != nil || (helper.State != "on" && helper.State != "off") {
		return
	}
	open := helper.State == "on"
	if !m.loadWindowsTargetsLocked(open) {
		return
	}
	if !open && len(m.windowsRecovery) == 0 {
		m.shadowTracker.RecordWindowsPhase("")
		return
	}
	if open {
		m.shadowTracker.RecordWindowsPhase("open")
	} else {
		m.shadowTracker.RecordWindowsPhase("recovering")
	}
	if m.readOnly {
		return
	}

	if open {
		m.stopThermalBatteryStepping()
		m.stopHysteresisTimer()
	} else {
		m.deactivateThermalBatteryLocked("windows recovery")
	}

	allPaused := true
	for _, zone := range [...]struct{ entity, hold string }{
		{climateHouse, thermostatHoldHouse}, {climateSuite, thermostatHoldSuite},
	} {
		entity := zone.entity
		current, err := m.haClient.GetState(entity)
		if err != nil || current.State == "unavailable" || current.State == "unknown" {
			allPaused = false
			continue
		}
		// The helper may have changed during the previous zone's service call.
		if !m.windowsHelperMatches(helper.State) {
			return
		}
		recovery := m.windowsRecovery[entity]
		if open {
			if recovery != nil {
				recovery.last = shadowstate.SavedSetpoint{}
				recovery.next = time.Time{}
				recovery.hold = false
			}
			if current.State == "off" {
				continue
			}
			allPaused = false
			if recovery == nil {
				saved := shadowstate.SavedSetpoint{EntityID: entity, HVACMode: current.State}
				saved.TargetTemp, _ = current.Attributes["temperature"].(float64)
				saved.TargetLow, _ = current.Attributes["target_temp_low"].(float64)
				saved.TargetHigh, _ = current.Attributes["target_temp_high"].(float64)
				// Recover to the comfort band when ventilation interrupts preconditioning.
				if baseline, ok := m.savedSetpoints[entity]; ok && baseline.HVACMode == current.State {
					saved = baseline
				}
				switch saved.HVACMode {
				case "heat", "cool":
					if saved.TargetTemp == 0 {
						continue
					}
				case "heat_cool", "auto":
					if saved.TargetLow == 0 || saved.TargetHigh <= saved.TargetLow {
						continue
					}
				}
				recovery = &windowsRecovery{target: saved}
				m.windowsRecovery[entity] = recovery
				if !m.saveWindowsTargets(ctx) {
					delete(m.windowsRecovery, entity)
					continue
				}
			}

			if !m.windowsHelperMatches("on") {
				return
			}
			data := map[string]interface{}{"entity_id": entity, "hvac_mode": "off"}
			m.callWindowsService(ctx, "climate", "set_hvac_mode", data)
			continue
		}
		if recovery == nil || time.Now().Before(recovery.next) {
			continue
		}

		target := recovery.target
		level, _ := m.stateManager.GetString("currentEnergyLevel")
		shedding := level == energyStateRed || m.IsLoadSheddingOn()
		if shedding {
			target.TargetLow, target.TargetHigh = tempLowRestricted, tempHighRestricted
			switch target.HVACMode {
			case "heat":
				target.TargetTemp = tempLowRestricted
			case "cool":
				target.TargetTemp = tempHighRestricted
			}
		}
		step := target
		data := map[string]interface{}{"entity_id": entity}
		if current.State != target.HVACMode {
			// Supply mode and the first bounded target in the same HA service call.
			data["hvac_mode"] = target.HVACMode
		}

		room, hasRoom := current.Attributes["current_temperature"].(float64)
		if target.HVACMode == "heat" || target.HVACMode == "cool" ||
			target.HVACMode == "heat_cool" || target.HVACMode == "auto" {
			if !hasRoom || math.IsNaN(room) || math.IsInf(room, 0) {
				continue
			}
		}

		// Round toward the room temperature for thermostats using whole degrees.
		// Subsequent steps are also bounded by the last target we requested.
		heatLimit := math.Floor(room + thermalBatteryStepSize)
		coolLimit := math.Ceil(room - thermalBatteryStepSize)
		last := recovery.last
		if current.State == "off" {
			last = shadowstate.SavedSetpoint{}
		}
		// Allow the next whole-degree step when the room is within half a degree
		// of the previous request, so the thermostat can settle inside its deadband.
		if last.HVACMode != "" {
			const deadbandAllowance = 0.5
			heatLimit = math.Floor(room + thermalBatteryStepSize + deadbandAllowance)
			coolLimit = math.Ceil(room - thermalBatteryStepSize - deadbandAllowance)
		}
		switch target.HVACMode {
		case "heat":
			if target.TargetTemp == 0 {
				continue
			}
			if last.HVACMode != "" {
				heatLimit = math.Min(heatLimit, last.TargetTemp+thermalBatteryStepSize)
			}
			step.TargetTemp = math.Min(target.TargetTemp, heatLimit)
			data["temperature"] = step.TargetTemp
		case "cool":
			if target.TargetTemp == 0 {
				continue
			}
			if last.HVACMode != "" {
				coolLimit = math.Max(coolLimit, last.TargetTemp-thermalBatteryStepSize)
			}
			step.TargetTemp = math.Max(target.TargetTemp, coolLimit)
			data["temperature"] = step.TargetTemp
		case "heat_cool", "auto":
			if target.TargetLow == 0 || target.TargetHigh <= target.TargetLow {
				continue
			}
			if last.HVACMode != "" {
				heatLimit = math.Min(heatLimit, last.TargetLow+thermalBatteryStepSize)
				coolLimit = math.Max(coolLimit, last.TargetHigh-thermalBatteryStepSize)
			}
			step.TargetLow = math.Min(target.TargetLow, heatLimit)
			step.TargetHigh = math.Max(target.TargetHigh, coolLimit)
			data["target_temp_low"] = step.TargetLow
			data["target_temp_high"] = step.TargetHigh
		default:
			// Non-conditioning modes can resume without a temperature ramp.
			if current.State != target.HVACMode {
				if !m.windowsHelperMatches("off") {
					return
				}
				m.callWindowsService(ctx, "climate", "set_hvac_mode", data)
				continue
			}
		}

		// Confirm the requested target through HA state before skipping a retry
		// or deleting the saved original target.
		matches := current.State == step.HVACMode
		for key, value := range data {
			if key != "entity_id" && key != "hvac_mode" {
				matches = matches && current.Attributes[key] == value
			}
		}
		if matches {
			if step == target && !shedding {
				if !m.windowsHelperMatches("off") {
					return
				}
				if !m.callWindowsService(ctx, "switch", "turn_off",
					map[string]interface{}{"entity_id": zone.hold}) {
					continue
				}
				delete(m.windowsRecovery, entity)
				if !m.saveWindowsTargets(ctx) {
					m.windowsRecovery[entity] = recovery
				}
			}
			continue
		}
		if !recovery.hold {
			if !m.callWindowsService(ctx, "switch", "turn_on", map[string]interface{}{"entity_id": zone.hold}) {
				continue
			}
			recovery.hold = true
		}
		if !m.windowsHelperMatches("off") {
			return
		}
		if m.callWindowsService(ctx, "climate", "set_temperature", data) {
			recovery.last = step
			recovery.next = time.Now().Add(m.thermalBatteryPollInt)
		}
	}

	if open {
		if allPaused {
			m.deactivateThermalBatteryLocked("windows-open mode")
		}
	} else if len(m.windowsRecovery) == 0 {
		m.shadowTracker.RecordWindowsPhase("")
	}
}

// loadWindowsTargetsLocked loads the journal before either HVAC policy can write.
func (m *Manager) loadWindowsTargetsLocked(warn bool) bool {
	if m.windowsRecovery != nil {
		return true
	}
	journal, err := m.haClient.GetState(windowsTargetsHelper)
	if err != nil || journal.State == "unavailable" || journal.State == "unknown" {
		if warn {
			m.logger.Warn("Windows-open mode needs an available recovery targets helper")
		}
		return false
	}
	var targets []shadowstate.SavedSetpoint
	if journal.State != "" {
		if err := json.Unmarshal([]byte(journal.State), &targets); err != nil {
			m.logger.Warn("Cannot read saved windows-open targets", zap.Error(err))
			return false
		}
	}
	m.windowsRecovery = make(map[string]*windowsRecovery)
	for _, target := range targets {
		if target.EntityID == climateHouse || target.EntityID == climateSuite {
			m.windowsRecovery[target.EntityID] = &windowsRecovery{target: target}
		}
	}
	return true
}

func (m *Manager) windowsHelperMatches(state string) bool {
	latest, err := m.haClient.GetState(windowsOpenHelper)
	return err == nil && latest.State == state
}

func (m *Manager) callWindowsService(ctx context.Context, domain, service string, data map[string]interface{}) bool {
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := m.haClient.CallService(callCtx, domain, service, data); err != nil {
		m.logger.Warn("Windows-open HVAC service failed", zap.String("service", service), zap.Error(err))
		return false
	}
	return true
}

func (m *Manager) saveWindowsTargets(ctx context.Context) bool {
	targets := make([]shadowstate.SavedSetpoint, 0, len(m.windowsRecovery))
	for _, recovery := range m.windowsRecovery {
		targets = append(targets, recovery.target)
	}
	value, err := json.Marshal(targets)
	if err != nil || len(value) > 255 {
		m.logger.Warn("Cannot encode windows-open recovery targets", zap.Error(err))
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := m.haClient.CallService(callCtx, "input_text", "set_value", map[string]interface{}{
		"entity_id": windowsTargetsHelper, "value": string(value),
	}); err != nil {
		m.logger.Warn("Cannot save windows-open recovery targets", zap.Error(err))
		return false
	}
	return true
}

func (m *Manager) hasWindowsRecovery() bool {
	m.thermalBatteryMu.Lock()
	defer m.thermalBatteryMu.Unlock()
	return len(m.windowsRecovery) != 0
}
