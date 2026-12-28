package loadshedding

import (
	"go.uber.org/zap"
)

// shedDehumidifier turns the dehumidifier off outside the white energy level.
func (m *Manager) shedDehumidifier(energyLevel string) {
	m.logger.Info("=== DEHUMIDIFIER: OFF ===",
		zap.String("energy_level", energyLevel),
		zap.String("reason", "Dehumidifier runs only at the white energy level"))

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn off dehumidifier",
			zap.String("dehumidifier_entity", dehumidifierSwitch))
		m.dehumidifierOff = true
		return
	}

	if err := m.haClient.CallService(m.ctx, "switch", "turn_off", map[string]interface{}{
		"entity_id": dehumidifierSwitch,
	}); err != nil {
		m.logger.Error("Failed to turn off dehumidifier", zap.Error(err))
		return
	}

	m.logger.Info("✓ Successfully turned off dehumidifier")
	m.dehumidifierOff = true
}

// restoreDehumidifier turns the dehumidifier on at white if it may be off.
func (m *Manager) restoreDehumidifier(energyLevel string) {
	needsRestore := m.dehumidifierOff

	if !needsRestore {
		return
	}

	m.logger.Info("=== DEHUMIDIFIER: ON ===",
		zap.String("energy_level", energyLevel),
		zap.String("reason", "Dehumidifier runs at the white energy level"))

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn on dehumidifier",
			zap.String("dehumidifier_entity", dehumidifierSwitch))
		m.dehumidifierOff = false
		return
	}

	if err := m.haClient.CallService(m.ctx, "switch", "turn_on", map[string]interface{}{
		"entity_id": dehumidifierSwitch,
	}); err != nil {
		m.logger.Error("Failed to turn on dehumidifier", zap.Error(err))
		return
	}

	m.logger.Info("✓ Successfully turned on dehumidifier")
	m.dehumidifierOff = false
}

// shedEVCharger turns the EV charger off. nonHVACLoadsShed changes only when the command
// succeeds, so retryEVCharger can repeat a failed one.
func (m *Manager) shedEVCharger() {
	if m.setEVCharger("turn_off") {
		m.nonHVACLoadsShed = true
	}
}

// restoreEVCharger turns the EV charger on. After a failure the charger counts as shed, also
// when an earlier "off" command seemed to fail, because that command can still have arrived.
func (m *Manager) restoreEVCharger() {
	m.nonHVACLoadsShed = m.evChargerSwitch != "" && !m.setEVCharger("turn_on")
}

// setEVCharger sends one command to the EV charger switch and reports whether it succeeded.
// It sends nothing when no EV charger is configured, or in read-only mode.
func (m *Manager) setEVCharger(service string) bool {
	if m.evChargerSwitch == "" || m.readOnly {
		return false
	}
	m.logger.Info("Executing: EV charger command",
		zap.String("service", service), zap.String("entity", m.evChargerSwitch))
	if err := m.haClient.CallService(m.ctx, "switch", service, map[string]interface{}{
		"entity_id": m.evChargerSwitch,
	}); err != nil {
		m.logger.Error("EV charger command failed", zap.String("service", service), zap.Error(err))
		return false
	}
	m.logger.Info("✓ EV charger command succeeded", zap.String("service", service))
	return true
}

// retryEVCharger repeats a failed EV charger command. During an outage the charger is shed
// even while the thermostats cannot be reached. It is not restored at red.
func (m *Manager) retryEVCharger(level string) {
	wanted := m.loadSheddingOn || m.outageShedding(level)
	switch {
	case wanted && !m.nonHVACLoadsShed:
		m.shedEVCharger()
	case !wanted && level != energyStateRed:
		m.restoreNonHVACLoads(level)
	}
}

// restoreNonHVACLoads turns on the EV charger if it is shed and load shedding is not engaged.
func (m *Manager) restoreNonHVACLoads(energyLevel string) {
	needsRestore := m.nonHVACLoadsShed && !m.loadSheddingOn && m.evChargerSwitch != ""

	if !needsRestore {
		return
	}

	m.logger.Info("=== NON-HVAC LOAD SHEDDING: DISABLE ===",
		zap.String("energy_level", energyLevel),
		zap.String("reason", "Restoring non-essential loads at "+energyLevel+" energy level"))

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn on EV charger",
			zap.String("ev_charger_entity", m.evChargerSwitch))
		m.nonHVACLoadsShed = false
		return
	}
	m.restoreEVCharger()
}
