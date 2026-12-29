package loadshedding

// Thermal battery (preconditioning) controller. It decides when to shift the setpoints and
// by how much. The thermostat commands go through the arbiter. Every function here expects
// the caller to hold Manager.mu, except the timer goroutines and the exported getters,
// which take the lock themselves.

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// stopDeferredActivationTimer cancels the deferred activation goroutine if running.
// Must be called with mu held.
func (m *Manager) stopDeferredActivationTimer() {
	if m.thermalBatteryDeferCancel != nil {
		close(m.thermalBatteryDeferCancel)
		m.thermalBatteryDeferCancel = nil
	}
}

// runDeferredActivationTimer periodically re-evaluates whether it is time to activate
// the thermal battery. It exits when the cancel channel is closed or context is done.
// cancelCh is a local copy of the cancel channel, safe to read without holding the lock.
func (m *Manager) runDeferredActivationTimer(cancelCh <-chan struct{}) {
	ticker := time.NewTicker(m.thermalBatteryDeferredRecheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-cancelCh:
			m.logger.Info("Deferred thermal battery timer cancelled")
			return
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			// Check if still deferred before re-evaluating. deactivateThermalBattery()
			// may have cleared the deferred state and closed cancelCh between our last
			// select and now. The check and the activation run under one hold of mu,
			// so a deactivation cannot come between them.
			m.mu.Lock()
			if !m.thermalBatteryDeferred {
				m.mu.Unlock()
				return
			}

			// Invalidate the hourly cache so activation re-fetches fresh forecast data.
			m.forecastMu.Lock()
			m.hourlyForecastAt = time.Time{}
			m.forecastMu.Unlock()

			m.activateThermalBattery()
			m.mu.Unlock()
		}
	}
}

// activateThermalBattery shifts HVAC setpoints to pre-condition the house when energy is abundant (white level).
// It reads current thermostat state, saves the original setpoints, and applies the first 1°F step.
// If more steps are needed (thermalBatteryOffset > thermalBatteryStepSize), a background goroutine
// polls thermostat current_temperature and applies subsequent steps once the previous target is nearly reached.
// This gradual approach prevents the thermostat from engaging auxiliary heat strips.
func (m *Manager) activateThermalBattery() {
	if m.thermalBatteryActive {
		// If we're in hysteresis, energy returning to white means resume preheat:
		// cancel the hysteresis timer and re-apply the most recent step to the same
		// saved setpoints, restoring the shifted band.
		if m.thermalBatteryHysteresisActive {
			m.resumePreheatFromHysteresisLocked()
			return
		}
		m.logger.Info("Thermal battery already active, skipping activation")
		return
	}

	if !m.preconditioningAllowed() {
		return
	}

	// Restart safety: if holds are on from a previous session (thermal battery or load shedding),
	// turn them off so the thermostat reverts to its scheduled setpoints. This ensures we
	// capture schedule-based values as our baseline, not stale shifted values.
	// The load shedding guard above ensures we only reach here when load shedding is inactive,
	// so we won't interfere with active load shedding holds.
	if !m.clearStaleThermostatHolds() {
		return
	}

	if !m.someoneHomeAndAwake() {
		return
	}

	savedSetpoints, ok := m.readPreconditioningBaseline()
	if !ok {
		return
	}

	direction, basis, ok := m.choosePreconditioningDirection(savedSetpoints)
	if !ok {
		return
	}

	// The reconcile pass evaluates preconditioning again when the rooms are warm enough.
	if direction == "up" && m.walkColdRooms(savedSetpoints) {
		m.shadowTracker.RecordThermalBatterySkipped("a room is far below its target")
		return
	}

	m.startPreconditioning(savedSetpoints, direction, basis)
}

// preconditioningAllowed checks the energy level and the controllers that outrank
// preconditioning. It records the reason when the answer is no.
func (m *Manager) preconditioningAllowed() bool {
	// Guard: energy must still be white. This is the primary trigger condition. The
	// deferred-activation timer calls this function later, and the state variable can
	// change before its handler runs, so check the current value.
	energyLevel, err := m.stateManager.GetString("currentEnergyLevel")
	if err != nil || energyLevel != "white" {
		m.logger.Info("Skipping thermal battery: energy no longer white",
			zap.String("energy_level", energyLevel))
		m.shadowTracker.RecordThermalBatterySkipped("energy not white")
		return false
	}

	// Guard: don't pre-condition if load shedding is active (would conflict)
	if m.loadSheddingOn {
		m.logger.Info("Skipping thermal battery: load shedding is active")
		m.shadowTracker.RecordThermalBatterySkipped("load shedding active")
		return false
	}

	// Guard: windows-open mode outranks preconditioning. The reconcile pass evaluates
	// preconditioning again when the last zone has recovered.
	if reason := m.windowsBlockReason(); reason != "" {
		m.logger.Info("Skipping thermal battery: " + reason)
		m.shadowTracker.RecordThermalBatterySkipped(reason)
		return false
	}

	return true
}

// someoneHomeAndAwake checks that preconditioning has someone to serve. It records the
// reason when the answer is no. A state that cannot be read does not block.
func (m *Manager) someoneHomeAndAwake() bool {
	// Guard: no one is home
	isHome, err := m.stateManager.GetBool("isAnyoneHome")
	if err != nil {
		m.logger.Warn("Failed to check isAnyoneHome for thermal battery", zap.Error(err))
	} else if !isHome {
		m.logger.Info("Skipping thermal battery: no one is home")
		m.shadowTracker.RecordThermalBatterySkipped("no one is home")
		return false
	}

	// Guard: everyone is asleep
	everyoneAsleep, err := m.stateManager.GetBool("isEveryoneAsleep")
	if err != nil {
		m.logger.Warn("Failed to check isEveryoneAsleep for thermal battery", zap.Error(err))
	} else if everyoneAsleep {
		m.logger.Info("Skipping thermal battery: everyone is asleep")
		m.shadowTracker.RecordThermalBatterySkipped("everyone is asleep")
		return false
	}

	return true
}

// readPreconditioningBaseline reads the current setpoints of every zone. The steps shift
// them, and the end of the run restores them. ok is false when a zone cannot be
// preconditioned.
func (m *Manager) readPreconditioningBaseline() (baseline map[string]shadowstate.SavedSetpoint, ok bool) {
	savedSetpoints := make(map[string]shadowstate.SavedSetpoint)

	for _, entityID := range m.thermostats.climateEntities() {
		sp, _, err := m.thermostats.readSetpoint(entityID)
		if err != nil {
			m.logger.Error("Failed to read thermostat state for thermal battery",
				zap.String("entity", entityID), zap.Error(err))
			return nil, false
		}
		// The reconcile pass evaluates preconditioning again when the zone reports its schedule.
		if m.thermostats.stillShed(sp) {
			m.logger.Info("Skipping thermal battery: zone still has the load shedding targets",
				zap.String("entity", entityID))
			m.shadowTracker.RecordThermalBatterySkipped("waiting for the schedule targets of " + entityID)
			return nil, false
		}

		hvacMode := sp.HVACMode // "heat", "cool", "heat_cool", "off", "auto"
		if hvacMode == "off" {
			m.logger.Info("Skipping thermal battery: thermostat is off",
				zap.String("entity", entityID))
			m.shadowTracker.RecordThermalBatterySkipped("thermostat " + entityID + " is off")
			return nil, false
		}

		switch hvacMode {
		case "heat", "cool", "heat_cool", "auto":
		default:
			m.logger.Warn("Unknown HVAC mode, skipping thermal battery",
				zap.String("entity", entityID), zap.String("mode", hvacMode))
			m.shadowTracker.RecordThermalBatterySkipped("unknown HVAC mode: " + hvacMode)
			return nil, false
		}

		savedSetpoints[entityID] = sp
	}

	return savedSetpoints, true
}

// choosePreconditioningDirection decides whether to shift the setpoints "up" or "down".
// basis is the weather data behind the decision, as a suffix for the notification text. It
// is empty when no weather data was used. ok is false when preconditioning must not start now.
func (m *Manager) choosePreconditioningDirection(
	savedSetpoints map[string]shadowstate.SavedSetpoint) (direction, basis string, ok bool) {
	band, hasBand := bandSetpoint(savedSetpoints)
	if !hasBand {
		// For single-mode thermostats, determine direction from HVAC mode
		for _, sp := range savedSetpoints {
			switch sp.HVACMode {
			case "heat":
				direction = "up"
			case "cool":
				direction = "down"
			}
			break
		}
		return direction, "", true
	}

	// Try the hourly forecast first, for precise direction + stress detection (issue #1002).
	if entries, ok := m.getHourlyForecast(); ok {
		return m.directionFromHourlyForecast(band, entries)
	}
	// Hourly forecast unavailable — fall back to daily forecast / outdoor temp
	if high, low, ok := m.getForecastHighLow(); ok {
		return m.directionFromDailyForecast(band, high, low)
	}
	return m.directionFromOutdoorTemp(band)
}

// bandSetpoint returns the setpoint of a zone in heat_cool or auto mode. Such a zone has a
// low and a high target, so only the weather can tell the direction. With more than one
// such zone, any of them may be returned.
func bandSetpoint(savedSetpoints map[string]shadowstate.SavedSetpoint) (shadowstate.SavedSetpoint, bool) {
	for _, sp := range savedSetpoints {
		if sp.HVACMode == "heat_cool" || sp.HVACMode == "auto" {
			return sp, true
		}
	}
	return shadowstate.SavedSetpoint{}, false
}

// skipZone returns the outdoor temperature range in which preconditioning is not worth it.
func skipZone(band shadowstate.SavedSetpoint) (low, high float64) {
	return band.TargetLow - thermalBatterySkipMargin, band.TargetHigh + thermalBatterySkipMargin
}

// directionFromHourlyForecast uses the first thermal stress event in the hourly forecast.
// It also checks whether it is time to activate, based on the solar production tail. The
// goal of the thermal battery is to pre-condition the house using solar, not battery — so
// activation is deferred while remainingSolarGeneration still exceeds the configured tail
// threshold. This naturally targets the afternoon solar tail.
func (m *Manager) directionFromHourlyForecast(
	band shadowstate.SavedSetpoint, entries []hourlyForecastEntry) (direction, basis string, ok bool) {
	stressTime, stressTemp, stressDir, hasStress := findHourlyStressEvent(
		entries, band.TargetLow, band.TargetHigh, thermalBatteryHourlyComfortMargin)

	if !hasStress {
		// No stress in forecast window — thermal battery not needed
		m.logger.Info("Skipping thermal battery: no thermal stress in hourly forecast window",
			zap.Float64("comfort_margin_f", thermalBatteryHourlyComfortMargin))
		m.shadowTracker.RecordThermalBatterySkipped("no thermal stress in hourly forecast window")
		return "", "", false
	}

	forecastStress := formatForecastStress(stressDir, stressTemp, stressTime)

	// Solar-tail gate: defer activation until the remaining solar
	// production drops below the tail threshold.
	remainingKWh, err := m.stateManager.GetNumber("remainingSolarGeneration")
	if err != nil {
		m.logger.Info("remainingSolarGeneration unavailable, activating without solar-tail gate",
			zap.Error(err))
	}
	if err == nil && remainingKWh > m.thermalBatterySolarTailThresholdKWh {
		deferReason := fmt.Sprintf(
			"solar tail not yet reached (remaining: %.1f kWh, threshold: %.1f kWh)",
			remainingKWh, m.thermalBatterySolarTailThresholdKWh)

		m.thermalBatteryDeferred = true

		// Start re-evaluation timer if not already running
		if m.thermalBatteryDeferCancel == nil {
			cancelCh := make(chan struct{})
			m.thermalBatteryDeferCancel = cancelCh
			go m.runDeferredActivationTimer(cancelCh)
		}

		m.shadowTracker.RecordThermalBatteryDeferred(
			deferReason, stressDir, forecastStress,
			remainingKWh, m.thermalBatterySolarTailThresholdKWh)
		m.logger.Info("Thermal battery deferred: solar tail not yet reached",
			zap.Float64("remaining_solar_kwh", remainingKWh),
			zap.Float64("threshold_kwh", m.thermalBatterySolarTailThresholdKWh),
			zap.String("stress_direction", stressDir),
			zap.String("forecast_stress", forecastStress))
		return "", "", false
	}

	// Solar tail reached — proceed to activate.
	m.logger.Info("Thermal battery: solar tail reached, activating now",
		zap.String("stress_direction", stressDir),
		zap.String("forecast_stress", forecastStress))

	tempLabel := "low"
	if stressDir == "down" {
		tempLabel = "high"
	}
	return stressDir, fmt.Sprintf(", stress at %s, %s %.0f°F",
		stressTime.Local().Format("3:04 PM"), tempLabel, stressTemp), true
}

// directionFromDailyForecast compares today's forecast high and low with the skip zone.
// When the high is above the zone and the low is below it, the hot side wins.
func (m *Manager) directionFromDailyForecast(
	band shadowstate.SavedSetpoint, forecastHigh, forecastLow float64) (direction, basis string, ok bool) {
	skipLow, skipHigh := skipZone(band)

	if forecastHigh <= skipHigh && forecastLow >= skipLow {
		m.logger.Info("Skipping thermal battery: forecast within skip zone",
			zap.Float64("forecast_high", forecastHigh),
			zap.Float64("forecast_low", forecastLow),
			zap.Float64("skip_low", skipLow),
			zap.Float64("skip_high", skipHigh))
		m.shadowTracker.RecordThermalBatterySkipped(
			fmt.Sprintf("forecast high %.1f°F/low %.1f°F within skip zone (%.0f-%.0f°F)",
				forecastHigh, forecastLow, skipLow, skipHigh))
		return "", "", false
	}

	direction = "up" // cold night coming, pre-heat
	if forecastHigh > skipHigh {
		direction = "down" // hot day coming, pre-cool
	}
	return direction, fmt.Sprintf(", forecast high: %.0f°F, low: %.0f°F", forecastHigh, forecastLow), true
}

// directionFromOutdoorTemp compares the current outdoor temperature with the skip zone. It
// is the fallback when no forecast is available. It checks the cold side first, unlike the
// daily forecast. The order matters when a zone reports no high target.
func (m *Manager) directionFromOutdoorTemp(
	band shadowstate.SavedSetpoint) (direction, basis string, ok bool) {
	m.logger.Warn("Using current outdoor temp as fallback for thermal battery direction")

	outdoorState, err := m.haClient.GetState(outdoorTempSensor)
	if err != nil {
		m.logger.Warn("Skipping thermal battery: outdoor temp sensor unavailable",
			zap.String("sensor", outdoorTempSensor), zap.Error(err))
		m.shadowTracker.RecordThermalBatterySkipped("outdoor temp sensor unavailable")
		return "", "", false
	}
	outdoorTemp, err := strconv.ParseFloat(outdoorState.State, 64)
	if err != nil {
		m.logger.Warn("Skipping thermal battery: could not parse outdoor temp",
			zap.String("sensor", outdoorTempSensor), zap.String("value", outdoorState.State), zap.Error(err))
		m.shadowTracker.RecordThermalBatterySkipped("outdoor temp not parseable")
		return "", "", false
	}

	skipLow, skipHigh := skipZone(band)
	if outdoorTemp >= skipLow && outdoorTemp <= skipHigh {
		m.logger.Info("Skipping thermal battery: outdoor temp within skip zone (fallback)",
			zap.Float64("outdoor_temp", outdoorTemp),
			zap.Float64("skip_low", skipLow),
			zap.Float64("skip_high", skipHigh))
		m.shadowTracker.RecordThermalBatterySkipped(
			fmt.Sprintf("outdoor temp %.1f°F within skip zone (%.0f-%.0f°F) (fallback)",
				outdoorTemp, skipLow, skipHigh))
		return "", "", false
	}

	direction = "down"
	if outdoorTemp < skipLow {
		direction = "up"
	}
	return direction, fmt.Sprintf(", outdoor: %.1f°F", outdoorTemp), true
}

// startPreconditioning turns the holds on, applies the first step, records the run and
// starts the goroutine that applies the remaining steps.
func (m *Manager) startPreconditioning(
	savedSetpoints map[string]shadowstate.SavedSetpoint, direction, basis string) {
	// Enable thermostat hold mode BEFORE shifting setpoints.
	// Without hold, the thermostat's built-in schedule can immediately override the shifted setpoints.
	if m.readOnly {
		m.logger.Info("READ-ONLY: Would enable thermostat hold mode for thermal battery",
			zap.Strings("entities", []string{thermostatHoldHouse, thermostatHoldSuite}))
	} else {
		m.logger.Info("Thermal battery: enabling thermostat hold mode",
			zap.Strings("entities", []string{thermostatHoldHouse, thermostatHoldSuite}))
		if err := m.thermostats.setHolds(true); err != nil {
			m.logger.Error("Failed to enable thermostat hold mode for thermal battery", zap.Error(err))
			return
		}
	}

	// Calculate total steps needed
	totalSteps := int(math.Ceil(thermalBatteryOffset / thermalBatteryStepSize))
	if totalSteps < 1 {
		totalSteps = 1
	}

	// Save state before applying first step
	m.savedSetpoints = savedSetpoints
	m.thermalBatteryDirection = direction
	m.thermalBatteryTargetSteps = totalSteps
	m.thermalBatteryStepsDone = 0

	// Apply first step
	if err := m.applyThermalBatteryStep(1, direction); err != nil {
		m.logger.Error("Failed to apply first thermal battery step", zap.Error(err))
		return
	}
	m.thermalBatteryStepsDone = 1
	m.thermalBatteryStepStart = time.Now()

	m.thermalBatteryActive = true
	m.thermostats.assign(claimPreconditioning)

	// The run has started, so no activation is pending. Every path that starts a run comes
	// through here. A re-check that stayed scheduled would later end the coasting period.
	m.stopDeferredActivationTimer()
	m.thermalBatteryDeferred = false

	directionLabel := "DOWN (pre-cool)"
	if direction == "up" {
		directionLabel = "UP (pre-heat)"
	}

	m.logger.Info("=== THERMAL BATTERY ACTIVATED ===",
		zap.Float64("step_size_f", thermalBatteryStepSize),
		zap.Int("steps_completed", 1),
		zap.Int("total_steps", totalSteps),
		zap.Float64("full_offset_f", thermalBatteryOffset),
		zap.Int("thermostats_adjusted", len(savedSetpoints)),
		zap.String("direction", directionLabel))

	m.shadowTracker.RecordThermalBatteryActivation(thermalBatteryStepSize, savedSetpoints)
	m.shadowTracker.RecordThermalBatteryStepProgress(1, totalSteps, thermalBatteryStepSize)

	m.notifyPreconditioningStarted(directionLabel, basis, totalSteps)

	// If more steps needed, launch stepping goroutine
	if totalSteps > 1 {
		cancelCh := make(chan struct{})
		m.thermalBatteryStepCancel = cancelCh
		go m.runThermalBatteryStepping(cancelCh)
	}
}

// notifyPreconditioningStarted sends the push and TTS notification.
func (m *Manager) notifyPreconditioningStarted(directionLabel, basis string, totalSteps int) {
	if m.alerter == nil {
		return
	}
	if err := m.alerter.Send(m.ctx, alert.Alert{
		Title: "Thermal Battery Activated",
		Body: fmt.Sprintf("Shifting HVAC %s by %.0f°F (step 1/%d%s)",
			directionLabel, thermalBatteryOffset, totalSteps, basis),
		Urgency:  notify.UrgencyDeferable,
		Tags:     []string{"thermometer", "sunny"},
		Priority: ntfy.PriorityDefault,
	}); err != nil {
		m.logger.Error("Failed to send thermal battery notification", zap.Error(err))
	}
}

// applyThermalBatteryStep applies a single step offset to all thermostats.
// stepNumber is 1-based. The cumulative offset is stepNumber * thermalBatteryStepSize,
// capped at thermalBatteryOffset. Uses savedSetpoints as the base (original values).
// Must be called with mu held.
func (m *Manager) applyThermalBatteryStep(stepNumber int, direction string) error {
	offset := float64(stepNumber) * thermalBatteryStepSize
	if offset > thermalBatteryOffset {
		offset = thermalBatteryOffset
	}

	for entityID, sp := range m.savedSetpoints {
		if m.readOnly {
			m.logger.Info("READ-ONLY: Would shift thermostat setpoint for thermal battery step",
				zap.String("entity", entityID),
				zap.Int("step", stepNumber),
				zap.Float64("offset", offset))
			continue
		}

		shifted := sp
		switch sp.HVACMode {
		case "cool":
			shifted.TargetTemp = sp.TargetTemp - offset
			m.logger.Info("Thermal battery step: lowering cooling setpoint",
				zap.String("entity", entityID),
				zap.Int("step", stepNumber),
				zap.Float64("original", sp.TargetTemp),
				zap.Float64("shifted", shifted.TargetTemp))
		case "heat":
			shifted.TargetTemp = sp.TargetTemp + offset
			m.logger.Info("Thermal battery step: raising heating setpoint",
				zap.String("entity", entityID),
				zap.Int("step", stepNumber),
				zap.Float64("original", sp.TargetTemp),
				zap.Float64("shifted", shifted.TargetTemp))
		case "heat_cool", "auto":
			if direction == "up" {
				shifted.TargetLow = sp.TargetLow + offset
				shifted.TargetHigh = sp.TargetHigh + offset
				m.logger.Info("Thermal battery step: shifting heat_cool band UP",
					zap.String("entity", entityID),
					zap.Int("step", stepNumber),
					zap.Float64("shifted_low", shifted.TargetLow),
					zap.Float64("shifted_high", shifted.TargetHigh))
			} else {
				shifted.TargetLow = sp.TargetLow - offset
				shifted.TargetHigh = sp.TargetHigh - offset
				m.logger.Info("Thermal battery step: shifting heat_cool band DOWN",
					zap.String("entity", entityID),
					zap.Int("step", stepNumber),
					zap.Float64("shifted_low", shifted.TargetLow),
					zap.Float64("shifted_high", shifted.TargetHigh))
			}
		}

		if err := m.thermostats.setSetpoint(shifted); err != nil {
			return fmt.Errorf("failed to set thermal battery temperature for %s: %w", entityID, err)
		}
	}
	return nil
}

// runThermalBatteryStepping is a goroutine that polls thermostat current_temperature
// and applies subsequent steps once the HVAC has reached near the current stepped target.
// cancelCh is a local copy of the cancel channel, safe to read without holding the lock.
func (m *Manager) runThermalBatteryStepping(cancelCh <-chan struct{}) {
	pollTicker := time.NewTicker(m.thermalBatteryPollInt)
	defer pollTicker.Stop()

	for {
		select {
		case <-cancelCh:
			m.logger.Info("Thermal battery stepping cancelled")
			return
		case <-m.ctx.Done():
			m.logger.Info("Thermal battery stepping stopped: context cancelled")
			return
		case <-pollTicker.C:
			m.mu.Lock()

			// Safety: check if deactivated between select and lock acquire
			if !m.thermalBatteryActive {
				m.mu.Unlock()
				return
			}

			nextStep := m.thermalBatteryStepsDone + 1
			if nextStep > m.thermalBatteryTargetSteps {
				// All steps done
				m.mu.Unlock()
				return
			}

			// Check if thermostats have reached the current stepped target
			readyToAdvance := m.checkThermostatsReachedTarget()

			// Safety timeout: if we've been waiting too long for the thermostat to reach
			// the target (e.g., sensor offline or stale data), force-advance to avoid being
			// stuck at an intermediate step indefinitely.
			if !readyToAdvance {
				if time.Since(m.thermalBatteryStepStart) < m.thermalBatteryMaxStepWaitDur {
					m.mu.Unlock()
					continue
				}
				m.logger.Warn("Thermal battery safety timeout: forcing step advancement",
					zap.Int("current_step", m.thermalBatteryStepsDone),
					zap.Int("next_step", nextStep),
					zap.Duration("waited", time.Since(m.thermalBatteryStepStart)),
					zap.Duration("max_wait", m.thermalBatteryMaxStepWaitDur))
			}

			// Apply next step
			if err := m.applyThermalBatteryStep(nextStep, m.thermalBatteryDirection); err != nil {
				m.logger.Error("Failed to apply thermal battery step",
					zap.Int("step", nextStep), zap.Error(err))
				m.mu.Unlock()
				continue
			}
			m.thermalBatteryStepsDone = nextStep
			m.thermalBatteryStepStart = time.Now()

			m.logger.Info("Thermal battery step applied",
				zap.Int("step", nextStep),
				zap.Int("total_steps", m.thermalBatteryTargetSteps))

			m.shadowTracker.RecordThermalBatteryStepProgress(nextStep, m.thermalBatteryTargetSteps, thermalBatteryStepSize)

			allDone := nextStep >= m.thermalBatteryTargetSteps
			cb := m.thermalBatteryStepDoneCallback

			m.mu.Unlock()

			// Notify test callback outside lock
			if cb != nil {
				cb(nextStep)
			}

			if allDone {
				m.logger.Info("Thermal battery stepping complete - all steps applied",
					zap.Int("total_steps", nextStep))
				return
			}
		}
	}
}

// checkThermostatsReachedTarget checks if all thermostats' current_temperature
// is within 1°F of the current stepped setpoint target.
// Must be called with mu held.
func (m *Manager) checkThermostatsReachedTarget() bool {
	currentStepOffset := float64(m.thermalBatteryStepsDone) * thermalBatteryStepSize
	if currentStepOffset > thermalBatteryOffset {
		currentStepOffset = thermalBatteryOffset
	}

	for entityID, sp := range m.savedSetpoints {
		_, state, err := m.thermostats.readSetpoint(entityID)
		if err != nil {
			m.logger.Warn("Failed to read current_temperature for stepping check",
				zap.String("entity", entityID), zap.Error(err))
			return false
		}

		currentTemp, ok := state.Attributes["current_temperature"].(float64)
		if !ok {
			m.logger.Warn("current_temperature not available for stepping check",
				zap.String("entity", entityID))
			return false
		}

		switch sp.HVACMode {
		case "heat":
			target := sp.TargetTemp + currentStepOffset
			if currentTemp < target-1.0 {
				return false
			}
		case "cool":
			target := sp.TargetTemp - currentStepOffset
			if currentTemp > target+1.0 {
				return false
			}
		case "heat_cool", "auto":
			if m.thermalBatteryDirection == "up" {
				// Heating direction: check if current temp reached near the shifted heat setpoint
				target := sp.TargetLow + currentStepOffset
				if currentTemp < target-1.0 {
					return false
				}
			} else {
				// Cooling direction: check if current temp reached near the shifted cool setpoint
				target := sp.TargetHigh - currentStepOffset
				if currentTemp > target+1.0 {
					return false
				}
			}
		}
	}

	return true
}

// stopThermalBatteryStepping cancels the stepping goroutine if running.
// Must be called with mu held.
func (m *Manager) stopThermalBatteryStepping() {
	if m.thermalBatteryStepCancel != nil {
		close(m.thermalBatteryStepCancel)
		m.thermalBatteryStepCancel = nil
	}
}

// endPreconditioningRun clears the state of the current run and gives the zones back to the
// schedule. It sends no command and leaves the hysteresis state alone. There is no deferral to
// clear, because startPreconditioning cleared it.
// Must be called with mu held.
func (m *Manager) endPreconditioningRun() {
	m.thermalBatteryActive = false
	m.savedSetpoints = nil
	m.thermalBatteryStepsDone = 0
	m.thermalBatteryTargetSteps = 0
	m.thermalBatteryDirection = ""
	m.thermalBatteryStepStart = time.Time{}
	m.thermostats.assign(claimSchedule)
}

// deactivateThermalBattery reverts HVAC setpoints to their original values and clears
// any deferred or hysteresis state. Safe to call when not active (no-op) or when deferred.
// Used for hard-stop reasons (yellow/red/black drop, presence change) — the hysteresis-
// expiry path uses completeHysteresis instead, which does not revert setpoints.
func (m *Manager) deactivateThermalBattery(reason string) {
	// Clear deferred state if present (even when not yet active)
	if m.thermalBatteryDeferred {
		m.logger.Info("Clearing deferred thermal battery activation", zap.String("reason", reason))
		m.stopDeferredActivationTimer()
		m.thermalBatteryDeferred = false
		m.shadowTracker.RecordThermalBatteryDeferredCleared()
	}

	// Cancel any in-flight hysteresis. We're doing a hard deactivation, so the
	// setpoint revert below is correct even though hysteresis had widened the band.
	if m.thermalBatteryHysteresisActive {
		m.stopHysteresisTimer()
		m.thermalBatteryHysteresisActive = false
		m.thermalBatteryHysteresisExpiresAt = time.Time{}
	}

	if !m.thermalBatteryActive {
		return
	}

	m.logger.Info("Deactivating thermal battery",
		zap.String("reason", reason))

	// Stop stepping goroutine first
	m.stopThermalBatteryStepping()

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would revert thermostat setpoints for thermal battery deactivation")
		m.endPreconditioningRun()
		m.shadowTracker.RecordThermalBatteryDeactivation()
		return
	}

	// Revert each thermostat to its saved setpoint
	for entityID, sp := range m.savedSetpoints {
		switch sp.HVACMode {
		case "cool", "heat":
			m.logger.Info("Thermal battery: reverting setpoint",
				zap.String("entity", entityID),
				zap.Float64("restored_temp", sp.TargetTemp))
		case "heat_cool", "auto":
			m.logger.Info("Thermal battery: reverting heat_cool setpoints",
				zap.String("entity", entityID),
				zap.Float64("restored_low", sp.TargetLow),
				zap.Float64("restored_high", sp.TargetHigh))
		}

		if err := m.thermostats.setSetpoint(sp); err != nil {
			m.logger.Error("Failed to revert thermal battery temperature",
				zap.String("entity", entityID), zap.Error(err))
			// Continue trying other thermostats
		}
	}

	// Disable thermostat hold mode AFTER reverting setpoints,
	// so the schedule resumes with the original temperatures in place.
	m.logger.Info("Thermal battery: disabling thermostat hold mode",
		zap.Strings("entities", []string{thermostatHoldHouse, thermostatHoldSuite}))
	if err := m.thermostats.setHolds(false); err != nil {
		m.logger.Error("Failed to disable thermostat hold mode for thermal battery", zap.Error(err))
		// Continue with deactivation anyway - holds can be manually cleared
	}

	m.endPreconditioningRun()

	m.logger.Info("=== THERMAL BATTERY DEACTIVATED ===",
		zap.String("reason", reason))

	m.shadowTracker.RecordThermalBatteryDeactivation()
}

// enterThermalBatteryHysteresis is called when energy dips white→green while thermal
// battery is active. Instead of reverting setpoints (which can trigger HVAC counter-runs),
// it widens the band so neither heating nor cooling engages, and starts a timer that
// completes hysteresis after thermalBatteryHysteresisDuration. If thermal battery is
// not active or already in hysteresis, this is a no-op.
func (m *Manager) enterThermalBatteryHysteresis() {
	if !m.thermalBatteryActive {
		return
	}
	if m.thermalBatteryHysteresisActive {
		return
	}
	if m.savedSetpoints == nil {
		return
	}

	// Stop any in-flight stepping; we are entering coast mode.
	m.stopThermalBatteryStepping()

	currentOffset := float64(m.thermalBatteryStepsDone) * thermalBatteryStepSize
	if currentOffset > thermalBatteryOffset {
		currentOffset = thermalBatteryOffset
	}

	if !m.readOnly {
		for entityID, sp := range m.savedSetpoints {
			wide := sp
			switch sp.HVACMode {
			case "heat_cool", "auto":
				// Wide band: keep the side we'd been preheating toward at the shifted value,
				// and loosen the opposite side back to the saved (original) value.
				if m.thermalBatteryDirection == "up" {
					wide.TargetHigh = sp.TargetHigh + currentOffset // shifted (higher) high — keep room
				} else {
					wide.TargetLow = sp.TargetLow - currentOffset // shifted (lower) low — keep room
				}
				m.logger.Info("Thermal battery: widening band for hysteresis",
					zap.String("entity", entityID),
					zap.Float64("wide_low", wide.TargetLow),
					zap.Float64("wide_high", wide.TargetHigh))
			case "heat", "cool":
				// Single-stage thermostats have only one setpoint; revert to the saved
				// target so the equipment stops calling for heating/cooling.
				m.logger.Info("Thermal battery: reverting setpoint for hysteresis",
					zap.String("entity", entityID),
					zap.Float64("target", sp.TargetTemp))
			default:
				continue
			}

			if err := m.thermostats.setSetpoint(wide); err != nil {
				m.logger.Error("Failed to widen thermostat for hysteresis",
					zap.String("entity", entityID), zap.Error(err))
			}
		}
	}

	m.thermalBatteryHysteresisActive = true
	m.thermalBatteryHysteresisExpiresAt = time.Now().Add(m.thermalBatteryHysteresisDuration)
	m.thermostats.assign(claimCoasting)

	cancelCh := make(chan struct{})
	m.thermalBatteryHysteresisCancel = cancelCh
	go m.runHysteresisTimer(cancelCh)

	m.logger.Info("=== THERMAL BATTERY HYSTERESIS ENTERED ===",
		zap.Duration("duration", m.thermalBatteryHysteresisDuration),
		zap.Time("expires_at", m.thermalBatteryHysteresisExpiresAt))

	m.shadowTracker.RecordThermalBatteryHysteresisEntered(m.thermalBatteryHysteresisExpiresAt)
}

// runHysteresisTimer waits for the hysteresis duration, then completes hysteresis.
// Exits early on cancellation (energy returned to white, or hard deactivation).
func (m *Manager) runHysteresisTimer(cancelCh <-chan struct{}) {
	timer := time.NewTimer(m.thermalBatteryHysteresisDuration)
	defer timer.Stop()

	select {
	case <-cancelCh:
		return
	case <-m.ctx.Done():
		return
	case <-timer.C:
		m.completeHysteresis()
	}
}

// stopHysteresisTimer cancels the hysteresis goroutine if running.
// Must be called with mu held.
func (m *Manager) stopHysteresisTimer() {
	if m.thermalBatteryHysteresisCancel != nil {
		close(m.thermalBatteryHysteresisCancel)
		m.thermalBatteryHysteresisCancel = nil
	}
}

// completeHysteresis ends the hysteresis window successfully (timer expired):
// disables thermostat holds so the climate schedule resumes, and clears thermal
// battery active state. Does NOT explicitly revert setpoints — releasing the hold
// returns the thermostat to its schedule, which is more correct than restoring
// a possibly stale "saved" value from N hours ago.
func (m *Manager) completeHysteresis() {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.thermalBatteryHysteresisActive {
		return
	}

	m.logger.Info("Thermal battery hysteresis window expired, releasing holds")

	if !m.readOnly {
		if err := m.thermostats.setHolds(false); err != nil {
			m.logger.Error("Failed to disable thermostat hold mode after hysteresis", zap.Error(err))
		}
	}

	m.thermalBatteryHysteresisActive = false
	m.thermalBatteryHysteresisCancel = nil
	m.thermalBatteryHysteresisExpiresAt = time.Time{}

	m.endPreconditioningRun()

	m.logger.Info("=== THERMAL BATTERY DEACTIVATED ===",
		zap.String("reason", "hysteresis window expired"))

	m.shadowTracker.RecordThermalBatteryDeactivation()
}

// resumePreheatFromHysteresisLocked re-applies the previously-active preheat band
// after energy returns to white during hysteresis. The savedSetpoints, direction,
// and step counter are still valid from the original activation, so we just re-issue
// the most recent step. Must be called with mu held.
func (m *Manager) resumePreheatFromHysteresisLocked() {
	m.logger.Info("Thermal battery: resuming preheat from hysteresis")

	if m.thermalBatteryHysteresisCancel != nil {
		close(m.thermalBatteryHysteresisCancel)
		m.thermalBatteryHysteresisCancel = nil
	}
	m.thermalBatteryHysteresisActive = false
	m.thermalBatteryHysteresisExpiresAt = time.Time{}

	step := m.thermalBatteryStepsDone
	if step < 1 {
		step = 1
	}
	if err := m.applyThermalBatteryStep(step, m.thermalBatteryDirection); err != nil {
		m.logger.Error("Failed to resume preheat band from hysteresis", zap.Error(err))
		return
	}

	// If steps still remain, restart the stepping goroutine.
	if m.thermalBatteryStepsDone < m.thermalBatteryTargetSteps && m.thermalBatteryStepCancel == nil {
		cancelCh := make(chan struct{})
		m.thermalBatteryStepCancel = cancelCh
		m.thermalBatteryStepStart = time.Now()
		go m.runThermalBatteryStepping(cancelCh)
	}

	m.thermostats.assign(claimPreconditioning)
	m.shadowTracker.RecordThermalBatteryHysteresisResumed()
}

// clearStaleThermostatHolds detects thermostat holds left on from a previous process
// (e.g., service restart mid-thermal-battery) and turns them off so the thermostat
// reverts to its scheduled setpoints. Safe to call when no holds are on (no-op).
//
// Returns true if it is safe to proceed (no error or recovery succeeded), false if
// a service call to turn off holds failed and the caller should abort.
//
// IMPORTANT: this must NOT run while load shedding is active — load shedding
// legitimately uses the same hold switches. Callers must guard against that.
func (m *Manager) clearStaleThermostatHolds() bool {
	holdOn, err := m.thermostats.anyHoldOn()
	if err != nil {
		m.logger.Warn("Failed to check thermostat hold state", zap.Error(err))
		return true
	}
	if !holdOn {
		return true
	}

	m.logger.Info("Clearing stale thermostat holds (likely from previous session), reverting to schedule",
		zap.Strings("entities", []string{thermostatHoldHouse, thermostatHoldSuite}))

	if m.readOnly {
		return true
	}

	if err := m.thermostats.setHolds(false); err != nil {
		m.logger.Error("Failed to revert stale thermostat holds", zap.Error(err))
		return false
	}
	// Wait for the thermostat to revert to its scheduled setpoints
	time.Sleep(m.thermalBatteryHoldRevertDelay)
	return true
}

// handlePresenceChange handles changes to presence/sleep states.
// If thermal battery is active or deferred and conditions no longer apply, deactivate it.
func (m *Manager) handlePresenceChange(key string, oldValue, newValue interface{}) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.thermalBatteryActive && !m.thermalBatteryDeferred {
		return
	}

	// Check if conditions still hold
	switch key {
	case "isAnyoneHome":
		if newVal, ok := newValue.(bool); ok && !newVal {
			m.deactivateThermalBattery("no one is home")
		}
	case "isEveryoneAsleep":
		if newVal, ok := newValue.(bool); ok && newVal {
			m.deactivateThermalBattery("everyone is asleep")
		}
	}
}

// IsThermalBatteryActive returns whether thermal battery is currently active (thread-safe)
func (m *Manager) IsThermalBatteryActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.thermalBatteryActive
}
