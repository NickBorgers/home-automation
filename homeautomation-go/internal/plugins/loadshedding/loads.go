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

// restoreNonHVACLoads turns on the EV charger.
// Called at green/white energy levels to restore loads shed by red-level load shedding.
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

	// Turn on EV charger
	if err := m.haClient.CallService(m.ctx, "switch", "turn_on", map[string]interface{}{
		"entity_id": m.evChargerSwitch,
	}); err != nil {
		m.logger.Error("Failed to turn on EV charger", zap.Error(err))
	} else {
		m.logger.Info("✓ Successfully turned on EV charger")
	}

	m.nonHVACLoadsShed = false

	m.logger.Info("=== NON-HVAC LOADS RESTORED ===",
		zap.String("action", "EV charger re-enabled"))
}
