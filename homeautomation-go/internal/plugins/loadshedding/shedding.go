package loadshedding

// Load shedding controller. It decides when the restricted band applies and when the
// optional EV charger is shed. The thermostat commands go through the arbiter.
// Every function here expects the caller to hold Manager.mu, except executeDeferredAction,
// which is a timer entry point and takes the lock itself.

import (
	"fmt"
	"time"

	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// deferredAction represents a pending action that was rate-limited
type deferredAction struct {
	actionType  string // "enable" or "disable"
	energyLevel string
	trigger     string
}

// gridDown reports whether the utility grid is down. A failed read counts as grid up,
// which is the normal policy.
func (m *Manager) gridDown() bool {
	available, err := m.stateManager.GetBool("isGridAvailable")
	return err == nil && !available
}

// outageShedding reports whether the outage band applies: the grid is down and the battery
// is not healthy.
func (m *Manager) outageShedding(level string) bool {
	return (level == energyStateYellow || level == energyStateRed) && m.gridDown()
}

// wantedShedLow is the low target that load shedding applies at this energy level.
func (m *Manager) wantedShedLow(level string) float64 {
	if m.outageShedding(level) {
		return tempLowOutage
	}
	return tempLowRestricted
}

// applyYellowShedding decides about load shedding at yellow. Without the grid it sheds. With
// the grid it carries shedding that red started, and ends shedding that only an outage started.
func (m *Manager) applyYellowShedding(trigger string) {
	switch {
	case m.outageShedding(energyStateYellow) || (m.redShed && m.loadSheddingOn):
		m.enableLoadShedding(energyStateYellow, trigger)
	case m.loadSheddingOn && !m.redShed:
		m.disableLoadShedding(energyStateYellow, trigger)
	default:
		m.logger.Info("Energy state is yellow - dehumidifier off, hysteresis carry on other load-shed state, thermal battery off",
			zap.String("reason", "Wide hysteresis band covering normal arbitrage operation"))
	}
}

// applyGridDependentShedding evaluates load shedding again at the levels that depend on the grid.
func (m *Manager) applyGridDependentShedding(level, trigger string) {
	switch level {
	case energyStateRed:
		m.enableLoadShedding(level, trigger)
	case energyStateYellow:
		m.applyYellowShedding(trigger)
	}
}

// retryShedding repeats a load shedding decision whose command failed. An outage can also
// take down the network path to the thermostats, and no new event may follow for hours.
// It does nothing while the applied state matches the policy or a deferred action is pending.
func (m *Manager) retryShedding() {
	if m.readOnly || m.deferredAction != nil {
		return
	}
	level, err := m.stateManager.GetString("currentEnergyLevel")
	if err != nil || (level != energyStateYellow && level != energyStateRed) {
		return
	}
	outage := m.outageShedding(level)
	missing := outage && !m.loadSheddingOn
	wrongBand := m.loadSheddingOn && m.shedLow != m.wantedShedLow(level)
	leftOver := m.loadSheddingOn && level == energyStateYellow && !outage && !m.redShed
	if missing || wrongBand || leftOver {
		m.applyGridDependentShedding(level, "retry")
	}
}

// sheddingReason describes why load shedding is engaged.
func (m *Manager) sheddingReason(energyLevel string) string {
	if m.outageShedding(energyLevel) {
		return fmt.Sprintf("Energy state is %s and the grid is down", energyLevel)
	}
	return fmt.Sprintf("Energy state is %s (low battery)", energyLevel)
}

// restoreReason describes why load shedding ends.
func (m *Manager) restoreReason(energyLevel string) string {
	if energyLevel == energyStateYellow {
		return "Energy state is yellow and the grid is back"
	}
	return fmt.Sprintf("Energy state is %s (battery restored)", energyLevel)
}

// changeShedBand moves engaged load shedding to another low target. It ignores the rate
// limit, because it does not start or end shedding.
func (m *Manager) changeShedBand(low float64, energyLevel, trigger string) {
	m.startGradualHeatToBand(low)
	if err := m.thermostats.setBand(low, tempHighRestricted); err != nil {
		m.logger.Error("Failed to change the load shedding band", zap.Float64("temp_low", low), zap.Error(err))
		return
	}
	m.logger.Info("Load shedding band changed",
		zap.Float64("temp_low", low), zap.Float64("temp_high", tempHighRestricted))
	m.shedLow = low
	m.recordAction(true, "enable", m.sheddingReason(energyLevel)+" - restricting HVAC", true, low, tempHighRestricted, trigger)
}

// anyZoneAtOutageLow reports whether a zone still has the outage target, for example
// because the app restarted after an outage.
func (m *Manager) anyZoneAtOutageLow() bool {
	for _, entity := range m.thermostats.climateEntities() {
		if sp, _, err := m.thermostats.readSetpoint(entity); err == nil &&
			(sp.TargetLow == tempLowOutage || (sp.HVACMode == "heat" && sp.TargetTemp == tempLowOutage)) {
			return true
		}
	}
	return false
}

// enableLoadShedding activates load shedding (red, or yellow without the grid)
func (m *Manager) enableLoadShedding(energyLevel string, trigger string) {
	m.logger.Info("=== LOAD SHEDDING DECISION: ENABLE ===",
		zap.String("energy_level", energyLevel),
		zap.String("trigger", trigger),
		zap.String("reason", m.sheddingReason(energyLevel)))

	// Cancel any pending disable action since we're now enabling
	m.cancelDeferredAction()

	// Check if load shedding is already enabled
	if low := m.wantedShedLow(energyLevel); m.loadSheddingOn && m.shedLow != low {
		m.changeShedBand(low, energyLevel, trigger)
		return
	}
	if m.loadSheddingOn {
		m.logger.Info("⏭  Action skipped: Load shedding already enabled",
			zap.String("reason", "Preventing unnecessary thermostat changes"))
		return
	}

	// During an outage the battery is the only source. Do not trust a hold that is already
	// on, because its targets may be comfortable, and do not wait for the rate limit.
	if m.outageShedding(energyLevel) {
		m.executeEnableLoadShedding(energyLevel, trigger)
		return
	}

	// Check current thermostat hold state
	holdOn, err := m.thermostats.anyHoldOn()
	if err != nil {
		m.logger.Warn("Failed to check thermostat hold state, proceeding with action",
			zap.Error(err))
	} else if holdOn && !m.anyZoneAtOutageLow() {
		m.logger.Info("⏭  Action skipped: Thermostat holds already enabled",
			zap.String("reason", "Thermostats already in desired state"))
		// Update our state tracking to match reality
		m.loadSheddingOn = true
		m.shedLow = tempLowRestricted
		m.thermostats.assign(claimLoadShedding)
		return
	}

	// Check rate limiting - if rate limited, schedule deferred action
	passed, timeRemaining := m.checkRateLimit()
	if !passed {
		m.scheduleDeferredAction("enable", energyLevel, trigger, timeRemaining)
		return
	}

	m.executeEnableLoadShedding(energyLevel, trigger)
}

// executeEnableLoadShedding performs the actual enable action (called directly or deferred)
func (m *Manager) executeEnableLoadShedding(energyLevel string, trigger string) {
	// Re-check if load shedding is already enabled (state may have changed)
	if m.loadSheddingOn {
		m.logger.Info("⏭  Deferred action skipped: Load shedding already enabled",
			zap.String("reason", "State changed while waiting"))
		return
	}
	low := m.wantedShedLow(energyLevel)

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would enable thermostat hold mode and turn off EV charger",
			zap.Strings("thermostat_entities", []string{thermostatHoldHouse, thermostatHoldSuite}),
			zap.String("ev_charger_entity", m.evChargerSwitch))
		// Record shadow state even in read-only mode for consistency
		reason := m.sheddingReason(energyLevel) + " - would restrict HVAC and disable EV charger"
		m.recordAction(true, "enable", reason, true, low, tempHighRestricted, trigger)
		return
	}

	// Remember the targets that the zones have now. Windows-open mode returns to them
	// when the windows open while the restricted band is in place. A hold that is already on
	// (after a restart or a failed attempt) can have shedding targets, so skip those.
	if holdOn, err := m.thermostats.anyHoldOn(); err != nil || !holdOn {
		m.preShedComfort = make(map[string]shadowstate.SavedSetpoint)
		for _, entity := range m.thermostats.climateEntities() {
			if sp, _, err := m.thermostats.readSetpoint(entity); err == nil && sp.HVACMode != "off" {
				m.preShedComfort[entity] = sp
			}
		}
	}

	// Turn on thermostat hold mode
	m.logger.Info("Executing: Enable thermostat hold mode",
		zap.Strings("entities", []string{thermostatHoldHouse, thermostatHoldSuite}))

	if err := m.thermostats.setHolds(true); err != nil {
		m.logger.Error("Failed to enable thermostat hold mode",
			zap.Error(err))
		return
	}

	m.logger.Info("✓ Successfully enabled thermostat hold mode")

	// Set wider temperature range
	m.logger.Info("Executing: Set wider temperature range",
		zap.Float64("temp_low", low),
		zap.Float64("temp_high", tempHighRestricted),
		zap.Strings("entities", []string{climateHouse, climateSuite}))

	m.startGradualHeatToBand(low)
	if err := m.thermostats.setBand(low, tempHighRestricted); err != nil {
		m.logger.Error("Failed to set thermostat temperature range",
			zap.Error(err))
		return
	}

	m.logger.Info("✓ Successfully set wider temperature range")

	// Turn off EV charger to reduce load (skipped when no EV charger is configured)
	evConfigured := m.evChargerSwitch != ""
	if evConfigured {
		m.logger.Info("Executing: Turn off EV charger",
			zap.String("entity", m.evChargerSwitch))

		if err := m.haClient.CallService(m.ctx, "switch", "turn_off", map[string]interface{}{
			"entity_id": m.evChargerSwitch,
		}); err != nil {
			m.logger.Error("Failed to turn off EV charger", zap.Error(err))
			// Continue - thermostat control already succeeded
		} else {
			m.logger.Info("✓ Successfully turned off EV charger")
		}
	}

	m.logger.Info("=== LOAD SHEDDING ACTIVATED ===",
		zap.String("action", "HVAC restricted and EV charger disabled to conserve battery"),
		zap.Bool("ev_charger_configured", evConfigured))

	// Update state tracking and last action time
	m.loadSheddingOn = true
	m.shedLow = low
	m.nonHVACLoadsShed = evConfigured
	m.thermostats.assign(claimLoadShedding)

	m.lastAction = time.Now()

	// Record action in shadow state
	reason := m.sheddingReason(energyLevel) + " - restricting HVAC"
	m.recordAction(true, "enable", reason, true, low, tempHighRestricted, trigger)
}

// disableLoadShedding deactivates load shedding (green, white, or the end of an outage at yellow)
func (m *Manager) disableLoadShedding(energyLevel string, trigger string) {
	m.logger.Info("=== LOAD SHEDDING DECISION: DISABLE ===",
		zap.String("energy_level", energyLevel),
		zap.String("trigger", trigger),
		zap.String("reason", m.restoreReason(energyLevel)))

	// Cancel any pending enable action since we're now disabling
	m.cancelDeferredAction()

	// Check if load shedding is already disabled
	if !m.loadSheddingOn {
		m.logger.Info("⏭  Action skipped: Load shedding already disabled",
			zap.String("reason", "Preventing unnecessary thermostat changes"))
		return
	}

	// Note: we used to bail here if HA showed holds already off, on the assumption
	// "holds off → load shedding fully disabled". That assumption no longer holds —
	// thermal-battery hysteresis and the Start() stale-hold cleanup can independently
	// turn holds off, leaving the EV charger still shed. executeDisableLoadShedding
	// is idempotent on holds (turn_off-when-off is a no-op in HA), so we always run
	// the full disable to guarantee the EV charger gets restored.

	// Check rate limiting - if rate limited, schedule deferred action
	passed, timeRemaining := m.checkRateLimit()
	if !passed {
		m.scheduleDeferredAction("disable", energyLevel, trigger, timeRemaining)
		return
	}

	m.executeDisableLoadShedding(energyLevel, trigger)
}

// executeDisableLoadShedding performs the actual disable action (called directly or deferred)
func (m *Manager) executeDisableLoadShedding(energyLevel string, trigger string) {
	// Re-check if load shedding is already disabled (state may have changed)
	if !m.loadSheddingOn {
		m.logger.Info("⏭  Deferred action skipped: Load shedding already disabled",
			zap.String("reason", "State changed while waiting"))
		return
	}

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would disable thermostat hold mode and turn on EV charger (restore schedule)",
			zap.Strings("thermostat_entities", []string{thermostatHoldHouse, thermostatHoldSuite}),
			zap.String("ev_charger_entity", m.evChargerSwitch))
		// Record shadow state even in read-only mode for consistency
		reason := m.restoreReason(energyLevel) + " - would return to normal HVAC and re-enable EV charger"
		m.recordAction(false, "disable", reason, false, 0, 0, trigger)
		return
	}

	// A cold zone keeps its hold and returns in steps. The release below skips it.
	m.startGradualHeatToComfort()

	// Turn off thermostat hold mode (return to schedule)
	m.logger.Info("Executing: Disable thermostat hold mode (restore schedule)",
		zap.Strings("entities", []string{thermostatHoldHouse, thermostatHoldSuite}))

	if err := m.thermostats.setHolds(false); err != nil {
		m.logger.Error("Failed to disable thermostat hold mode",
			zap.Error(err))
		return
	}

	m.logger.Info("✓ Successfully disabled thermostat hold mode")

	// Turn on EV charger (restore normal operation; skipped when no EV charger is configured)
	evConfigured := m.evChargerSwitch != ""
	if evConfigured {
		m.logger.Info("Executing: Turn on EV charger",
			zap.String("entity", m.evChargerSwitch))

		if err := m.haClient.CallService(m.ctx, "switch", "turn_on", map[string]interface{}{
			"entity_id": m.evChargerSwitch,
		}); err != nil {
			m.logger.Error("Failed to turn on EV charger", zap.Error(err))
			// Continue - thermostat control already succeeded
		} else {
			m.logger.Info("✓ Successfully turned on EV charger")
		}
	}

	m.logger.Info("=== LOAD SHEDDING DEACTIVATED ===",
		zap.String("action", "HVAC returned to normal schedule and EV charger re-enabled"),
		zap.Bool("ev_charger_configured", evConfigured))

	// Update state tracking and last action time
	m.loadSheddingOn = false
	m.nonHVACLoadsShed = false
	m.preShedComfort = nil
	m.thermostats.assign(claimSchedule)

	m.lastAction = time.Now()

	// Record action in shadow state
	reason := m.restoreReason(energyLevel) + " - returning to normal HVAC"
	m.recordAction(false, "disable", reason, false, 0, 0, trigger)
}

// checkRateLimit ensures we don't take actions too frequently
// Returns (passed, timeRemaining) where timeRemaining is how long until rate limit expires
func (m *Manager) checkRateLimit() (bool, time.Duration) {
	now := time.Now()
	timeSinceLastAction := now.Sub(m.lastAction)

	if !m.lastAction.IsZero() && timeSinceLastAction < m.rateLimitInterval {
		timeRemaining := m.rateLimitInterval - timeSinceLastAction
		m.logger.Info("⏱  RATE LIMIT: Action will be deferred",
			zap.Duration("time_since_last_action", timeSinceLastAction),
			zap.Duration("min_interval", m.rateLimitInterval),
			zap.Duration("time_remaining", timeRemaining),
			zap.String("reason", "Scheduling deferred action after rate limit expires"))
		return false, timeRemaining
	}

	m.logger.Info("✓ Rate limit check passed",
		zap.Duration("time_since_last_action", timeSinceLastAction))
	return true, 0
}

// scheduleDeferredAction schedules an action to execute after the rate limit expires
func (m *Manager) scheduleDeferredAction(actionType string, energyLevel string, trigger string, delay time.Duration) {
	// Cancel any existing deferred action
	if m.deferredTimer != nil {
		m.deferredTimer.Stop()
		m.deferredTimer = nil
	}

	action := &deferredAction{
		actionType:  actionType,
		energyLevel: energyLevel,
		trigger:     trigger,
	}
	m.deferredAction = action

	m.logger.Info("📅 Scheduling deferred action",
		zap.String("action_type", actionType),
		zap.String("energy_level", energyLevel),
		zap.Duration("delay", delay))

	run := func() {
		m.executeDeferredAction(action)
	}
	if callback := m.deferredActionTimerForTesting; callback != nil {
		m.deferredTimer = time.AfterFunc(0, func() { callback(run) })
		return
	}
	m.deferredTimer = time.AfterFunc(delay, run)
}

// cancelDeferredAction cancels any pending deferred action
func (m *Manager) cancelDeferredAction() {
	if m.deferredTimer != nil {
		m.deferredTimer.Stop()
		m.deferredTimer = nil
	}

	if m.deferredAction != nil {
		m.logger.Info("🚫 Cancelled deferred action",
			zap.String("action_type", m.deferredAction.actionType),
			zap.String("energy_level", m.deferredAction.energyLevel))
		m.deferredAction = nil
	}
}

// executeDeferredAction runs when the timer of a deferred action fires. It takes mu itself.
// A timer cannot be stopped once it has fired, so the action may have been cancelled or
// replaced while this call waited for the lock. In that case the pending action is no
// longer the one this timer was started for, and the call does nothing.
func (m *Manager) executeDeferredAction(action *deferredAction) {
	m.mu.Lock()
	if m.deferredAction != action {
		m.mu.Unlock()
		return
	}
	m.deferredAction = nil
	m.deferredTimer = nil

	m.logger.Info("⏰ Executing deferred action after rate limit expired",
		zap.String("action_type", action.actionType),
		zap.String("energy_level", action.energyLevel),
		zap.String("trigger", action.trigger))

	// Execute the deferred action
	switch action.actionType {
	case "enable":
		m.executeEnableLoadShedding(action.energyLevel, action.trigger+" (deferred)")
	case "disable":
		m.executeDisableLoadShedding(action.energyLevel, action.trigger+" (deferred)")
	}
	m.reconcileWindows()
	m.mu.Unlock()

	// Notify test callback if set
	if m.deferredActionDoneCallback != nil {
		m.deferredActionDoneCallback()
	}
}
