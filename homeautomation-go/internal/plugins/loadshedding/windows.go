package loadshedding

// Windows-open mode. While the windows-open helper is on, every zone that was running is
// off. After the helper turns off, each zone returns to its target in small steps, so the
// room never sees a large gap that could start auxiliary heat.
//
// The mode is a reconcile pass, not a sequence of steps. Each pass reads the current
// inputs (helper, energy policy, reported thermostat state, room temperature) and sends
// what is missing. A late report, a missed event or a restart is corrected by the next
// pass. The only saved data is the comfort target of each paused zone.
//
// The paced recovery also serves gradual_heat.go, for zones that no window paused.
//
// Every function here expects the caller to hold Manager.mu, except handleWindowsInput,
// which takes no lock, and runWindowsReconciler, which takes mu for each pass.

import (
	"encoding/json"
	"math"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

const (
	// windowsOpenHelper is the Home Assistant helper that someone turns on while the windows are open.
	windowsOpenHelper = "input_boolean.hvac_windows_open"
	// windowsComfortHelper stores the comfort target of each paused zone, so a restart can finish the recovery.
	windowsComfortHelper = "input_text.hvac_windows_comfort"

	// windowsRecoveryMaxGap is how far a target may be beyond the room temperature, in
	// degrees F. A larger gap can start auxiliary heat.
	windowsRecoveryMaxGap = 2.0

	inputTextDefaultMaxLength = 100
)

// windowsZone is a zone that windows-open mode owns: paused, or on its way back.
type windowsZone struct {
	// comfort is the mode and the targets to return to. It is saved.
	comfort shadowstate.SavedSetpoint
	// gradualHeat is true when the zone was running and only its target is raised in steps
	// (gradual_heat.go). Then the recovery never turns the zone on. It is saved.
	gradualHeat bool
	// pausePendingAfter is the last mode change before an accepted, unconfirmed pause.
	pausePendingAfter *time.Time
	// pauseSentAt is when that pause was sent.
	pauseSentAt time.Time
	// combinedResumeOff tracks a combined command sent while off, in case the
	// integration accepted the temperature but ignored the mode.
	combinedResumeOff bool

	// The fields below describe the current recovery. They live in memory only.
	// After a restart the recovery starts again from the room temperature.

	// written is the last target that this recovery commanded. Reports can be
	// late, so a new target is compared with this one and not with the reported one.
	written *shadowstate.SavedSetpoint
	// resumedAt is when the mode was last commanded on. Zero means not yet.
	resumedAt time.Time
	// steppedAt is when written last changed.
	steppedAt time.Time
	// repeatedAt is when the goal was last sent again because the thermostat did not report it.
	repeatedAt time.Time
}

// comfortRecord is the saved form of one comfort target. The names are short because an
// input_text value holds 255 characters.
type comfortRecord struct {
	Mode string  `json:"m"`
	Temp float64 `json:"t,omitempty"`
	Low  float64 `json:"l,omitempty"`
	High float64 `json:"h,omitempty"`
	// Gradual marks a zone that gradual_heat.go claimed.
	Gradual bool `json:"g,omitempty"`
}

// handleWindowsInput asks for a reconcile pass when the helper or a thermostat changes.
// It records off feedback and wakes the reconciler without taking the policy lock: a
// state change can be delivered while a decision that holds mu waits for its service call.
func (m *Manager) handleWindowsInput(entity string, _, reported *ha.State) {
	if entity != windowsOpenHelper && reported != nil && reported.State == "off" {
		m.windowsOffReports.Store(entity, reported.LastChanged)
	}
	select {
	case m.windowsWake <- struct{}{}:
	default: // a pass is already requested
	}
}

// runWindowsReconciler runs a reconcile pass after each wake-up and on every poll interval.
// The timer covers what no event announces: the settle time after a resume, a step that
// waited too long, and a command that failed. That includes a load shedding command.
func (m *Manager) runWindowsReconciler(stop <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-m.ctx.Done():
			return
		case <-m.windowsWake:
		case <-ticker.C:
		}
		m.mu.Lock()
		select {
		case <-stop: // Stop ran while this pass waited for the lock
			m.mu.Unlock()
			return
		default:
		}
		m.retryShedding()
		m.reconcileWindows()
		m.mu.Unlock()
	}
}

// windowsHelperState reads the helper. known is false when the helper does not exist or
// has no usable state. Then the pass does nothing: no pause starts, and no recovery starts.
func (m *Manager) windowsHelperState() (open, known bool) {
	helper, err := m.haClient.GetState(windowsOpenHelper)
	if err != nil || (helper.State != "on" && helper.State != "off") {
		return false, false
	}
	return helper.State == "on", true
}

// windowsBlockReason says why preconditioning must not start now, or "" when it may.
// Without the storage helper windows-open mode is off, and it blocks nothing.
func (m *Manager) windowsBlockReason() string {
	if m.windows == nil {
		return ""
	}
	if open, _ := m.windowsHelperState(); open {
		return "windows are open"
	}
	if len(m.windows) > 0 {
		return "a zone is on its way back to its target"
	}
	return ""
}

// loadWindowsRecord reads the saved comfort targets once. It returns false while the
// storage helper cannot be read. Then windows-open mode does nothing.
func (m *Manager) loadWindowsRecord() bool {
	if m.windows != nil {
		return true
	}
	stored, err := m.haClient.GetState(windowsComfortHelper)
	if err != nil || stored.State == "unavailable" {
		return false
	}

	windows := make(map[string]*windowsZone)
	if stored.State != "" && stored.State != "unknown" {
		var records map[string]comfortRecord
		if err := json.Unmarshal([]byte(stored.State), &records); err != nil {
			m.logger.Warn("Cannot read the saved comfort targets, starting with none", zap.Error(err))
		}
		for _, zone := range thermostatZones {
			record, ok := records[zone.climate]
			if !ok {
				continue
			}
			windows[zone.climate] = &windowsZone{comfort: shadowstate.SavedSetpoint{
				EntityID: zone.climate, HVACMode: record.Mode,
				TargetTemp: record.Temp, TargetLow: record.Low, TargetHigh: record.High,
			}, gradualHeat: record.Gradual}
			if record.Gradual {
				windows[zone.climate].resumedAt = time.Now() // the zone is already running
			}
			m.thermostats.assignZone(zone.climate, windows[zone.climate].recoveryClaim())
		}
	}
	m.windows = windows
	return true
}

// saveWindowsRecord writes the comfort targets of the owned zones to the storage helper.
func (m *Manager) saveWindowsRecord() bool {
	helper, err := m.haClient.GetState(windowsComfortHelper)
	if err != nil || helper.State == "unavailable" {
		m.logger.Warn("Cannot read the comfort storage helper", zap.Error(err))
		return false
	}
	maxLength, ok := helper.Attributes["max"].(float64)
	if !ok {
		maxLength = inputTextDefaultMaxLength
	}
	value := ""
	if len(m.windows) > 0 {
		records := make(map[string]comfortRecord, len(m.windows))
		for entity, wz := range m.windows {
			records[entity] = comfortRecord{
				Mode: wz.comfort.HVACMode,
				Temp: wz.comfort.TargetTemp, Low: wz.comfort.TargetLow, High: wz.comfort.TargetHigh,
				Gradual: wz.gradualHeat,
			}
		}
		encoded, err := json.Marshal(records)
		if err != nil {
			m.logger.Warn("Cannot encode the comfort targets", zap.Error(err))
			return false
		}
		value = string(encoded)
	}
	length := len([]rune(value))
	if float64(length) > maxLength {
		m.logger.Warn("Comfort targets exceed storage helper capacity; configure max: 255",
			zap.Float64("max", maxLength), zap.Int("length", length))
		return false
	}
	if err := m.haClient.CallService(m.ctx, "input_text", "set_value", map[string]interface{}{
		"entity_id": windowsComfortHelper,
		"value":     value,
	}); err != nil {
		m.logger.Warn("Cannot save the comfort targets", zap.Error(err))
		return false
	}
	return true
}

// reconcileWindows is one pass of windows-open mode.
func (m *Manager) reconcileWindows() {
	if m.readOnly {
		return
	}
	open, known := m.windowsHelperState()
	if !known {
		if len(m.windows) > 0 && !m.windowsHelperWarned {
			m.windowsHelperWarned = true
			m.logger.Warn("Windows-open helper has no usable state; paused and recovering zones wait for it",
				zap.String("helper", windowsOpenHelper))
		}
	} else {
		m.windowsHelperWarned = false
	}
	windowsReady := known && m.loadWindowsRecord()
	if !windowsReady && open && !m.windowsStorageWarned {
		m.windowsStorageWarned = true
		m.logger.Warn("Windows-open mode is off: the helper that stores the comfort targets is missing",
			zap.String("helper", windowsComfortHelper))
	}
	if windowsReady && open {
		// The pause outranks preconditioning. Keep the comfort targets that the other
		// controllers know, then end preconditioning.
		comfort := make(map[string]shadowstate.SavedSetpoint, len(thermostatZones))
		for entity, sp := range m.preShedComfort {
			comfort[entity] = sp
		}
		for entity, sp := range m.savedSetpoints {
			comfort[entity] = sp
		}
		m.deactivateThermalBattery("windows are open")
		for _, zone := range thermostatZones {
			m.pauseZone(zone, comfort)
		}
		return
	}

	reportedSchedule, waitingForSchedule := m.startGradualHeatAfterRelease()
	recovering := windowsReady && len(m.windows) > 0
	if recovering {
		for _, zone := range thermostatZones {
			m.recoverZone(zone)
		}
	}
	if !waitingForSchedule && (reportedSchedule || recovering) && len(m.windows) == 0 {
		if level, err := m.stateManager.GetString("currentEnergyLevel"); err == nil && level == energyStateWhite {
			m.activateThermalBattery()
		}
	}
}

// pauseZone turns one zone off while the windows are open. On the first pass it saves the
// comfort target before it sends anything.
func (m *Manager) pauseZone(zone thermostatZone, known map[string]shadowstate.SavedSetpoint) {
	reported, state, err := m.thermostats.readSetpoint(zone.climate)
	if err != nil || state.State == "unavailable" || state.State == "unknown" {
		return
	}

	if gradual := m.windows[zone.climate]; gradual != nil && gradual.gradualHeat {
		if reported.HVACMode == "off" {
			m.abandonGradualHeat(zone) // someone turned this zone off, so do not turn it on later
			return
		}
		// From here on this is a paused zone, which the recovery turns on again.
		gradual.gradualHeat = false
		if !m.saveWindowsRecord() {
			gradual.gradualHeat = true
			return
		}
	}

	wz := m.windows[zone.climate]
	if wz == nil {
		if reported.HVACMode == "off" {
			// Someone turned this zone off. It is not ours to turn on later.
			return
		}
		mode := resumeMode(reported.HVACMode, state)
		if mode == "" || (mode == "auto" && (reported.TargetLow == 0 || reported.TargetHigh <= reported.TargetLow)) {
			m.logger.Warn("Skipping windows pause: zone has no supported paced resume mode",
				zap.String("entity", zone.climate), zap.String("mode", reported.HVACMode))
			return
		}
		comfort := reported
		if sp, ok := known[zone.climate]; ok {
			if sameSetpointMode(sp.HVACMode, reported.HVACMode) {
				comfort.TargetTemp, comfort.TargetLow, comfort.TargetHigh = sp.TargetTemp, sp.TargetLow, sp.TargetHigh
			}
		} else if m.thermostats.owner[zone.climate] != claimSchedule {
			// Another controller set the reported targets, and the comfort target is not
			// known (after a restart). Keep the mode only.
			comfort.TargetTemp, comfort.TargetLow, comfort.TargetHigh = 0, 0, 0
		}
		wz = &windowsZone{comfort: comfort}
		m.windows[zone.climate] = wz
		if !m.saveWindowsRecord() {
			delete(m.windows, zone.climate)
			return
		}
		m.thermostats.assignZone(zone.climate, claimWindowsOpen)
		m.logger.Info("Windows open: pausing zone", zap.String("entity", zone.climate),
			zap.String("mode", comfort.HVACMode))
		// The hold keeps the thermostat's schedule from changing the targets during recovery.
		if err := m.thermostats.setZoneHold(zone, true); err != nil {
			m.logger.Warn("Failed to hold a paused zone", zap.String("entity", zone.climate), zap.Error(err))
		}
	}

	m.thermostats.assignZone(zone.climate, claimWindowsOpen)
	wz.written = nil
	wz.resumedAt = time.Time{}
	wz.combinedResumeOff = false
	m.confirmWindowsPause(wz, state)
	// Send no second pause while an accepted one is outstanding. It could arrive after the
	// recovery released the zone, and then nothing would turn the zone on again.
	if reported.HVACMode != "off" && wz.pausePendingAfter == nil {
		if err := m.thermostats.setMode(zone.climate, "off"); err != nil {
			m.logger.Warn("Failed to pause a zone", zap.String("entity", zone.climate), zap.Error(err))
			return
		}
		wz.pausePendingAfter = &state.LastChanged
		wz.pauseSentAt = time.Now()
	}
}

// confirmWindowsPause stops waiting for an accepted pause when the thermostat has reported
// off, or when the longest wait has passed. A pause that was lost must not block a new
// pause or the release of the zone forever.
func (m *Manager) confirmWindowsPause(wz *windowsZone, reported *ha.State) {
	if wz.pausePendingAfter == nil {
		return
	}
	off, _ := m.windowsOffReports.Load(reported.EntityID)
	offAt, _ := off.(time.Time)
	if reported.State == "off" || offAt.After(*wz.pausePendingAfter) ||
		time.Since(wz.pauseSentAt) >= m.thermalBatteryMaxStepWaitDur {
		wz.pausePendingAfter = nil
	}
}

// recoverZone moves one zone toward its goal after the windows closed, and releases the
// zone when it is there.
func (m *Manager) recoverZone(zone thermostatZone) {
	wz := m.windows[zone.climate]
	if wz == nil {
		return
	}
	reported, state, err := m.thermostats.readSetpoint(zone.climate)
	if err != nil || state.State == "unavailable" || state.State == "unknown" {
		return
	}
	if wz.gradualHeat && !sameSetpointMode(reported.HVACMode, wz.comfort.HVACMode) {
		m.abandonGradualHeat(zone)
		return
	}
	m.thermostats.assignZone(zone.climate, wz.recoveryClaim())
	m.confirmWindowsPause(wz, state)

	now := time.Now()
	goal, hasGoal := m.recoveryGoal(wz.comfort)
	room, hasRoom := state.Attributes["current_temperature"].(float64)

	// The settle time lets the reports of the last commands arrive before a pass trusts them.
	settled := now.Sub(wz.resumedAt) >= m.thermalBatteryPollInt
	mode := resumeMode(wz.comfort.HVACMode, state)
	if wz.resumedAt.IsZero() || (reported.HVACMode == "off" && settled) {
		if mode == "" {
			return
		}
		target := pacedSetpoint(goal, room, hasRoom)
		combined := hasGoal && !wz.combinedResumeOff && m.thermostats.setSetpointWithMode(target, mode) == nil
		if !combined {
			if hasGoal {
				if err := m.thermostats.setSetpoint(target); err != nil {
					m.logger.Debug("Cannot preload the resume target", zap.Error(err))
				}
			}
			if err := m.thermostats.setMode(zone.climate, mode); err != nil {
				m.logger.Warn("Failed to resume a zone", zap.String("entity", zone.climate), zap.Error(err))
				return
			}
		}
		if wz.resumedAt.IsZero() {
			m.logger.Info("Windows closed: resuming zone", zap.String("entity", zone.climate))
		}
		wz.combinedResumeOff = combined && reported.HVACMode == "off"
		wz.resumedAt = now
		if hasGoal {
			if !combined {
				if err := m.thermostats.setSetpoint(target); err != nil {
					m.logger.Warn("Failed to set the resume target", zap.Error(err))
					return
				}
			}
			wz.written = &target
			wz.steppedAt = now
		}
		return
	}
	if reported.HVACMode == "off" {
		return
	}
	wz.combinedResumeOff = false
	// If someone picked another kind of mode, the saved targets no longer apply. Send none,
	// and release the zone below as it is.
	hasGoal = hasGoal && sameSetpointMode(reported.HVACMode, goal.HVACMode)
	if settled {
		// Without the hold, the thermostat's schedule can replace the recovery targets.
		if on, err := m.thermostats.holdOn(zone); err == nil && !on {
			if err := m.thermostats.setZoneHold(zone, true); err != nil {
				m.logger.Warn("Failed to hold a recovering zone", zap.String("entity", zone.climate), zap.Error(err))
			}
		}
	}

	if hasGoal {
		next := pacedSetpoint(goal, room, hasRoom)
		if wz.written == nil || next != *wz.written {
			if err := m.thermostats.setSetpoint(next); err != nil {
				m.logger.Warn("Failed to set a recovery target", zap.Error(err))
				return
			}
			wz.written = &next
			wz.steppedAt = now
			return
		}
		// Check that the thermostat shows the commanded targets. A thermostat that never
		// reports the final target must not keep the zone held forever, so stop waiting for
		// that report after the longest wait of one step.
		gaveUp := now.Sub(wz.steppedAt) >= m.thermalBatteryMaxStepWaitDur
		if (!gaveUp || next != goal) && (reported.TargetTemp != next.TargetTemp ||
			reported.TargetLow != next.TargetLow || reported.TargetHigh != next.TargetHigh) {
			// Send the targets again after the settle time.
			if now.Sub(wz.steppedAt) >= m.thermalBatteryPollInt && now.Sub(wz.repeatedAt) >= m.thermalBatteryPollInt {
				if err := m.thermostats.setSetpoint(next); err == nil {
					wz.repeatedAt = now
				}
			}
			return
		}
		if next != goal {
			return // wait for the room
		}
	}

	// The zone is at its goal. While load shedding is engaged the goal is the restricted
	// band, and the zone stays here until shedding ends and the comfort target is the goal.
	if !settled || wz.pausePendingAfter != nil || m.loadSheddingOn {
		return
	}
	if !hasGoal && wz.written != nil {
		// Without a comfort target, the last target written was one of load shedding.
		m.thermostats.shedTargets[zone.climate] = *wz.written
	}
	if err := m.thermostats.setZoneHold(zone, false); err != nil {
		m.logger.Warn("Failed to release a recovered zone", zap.String("entity", zone.climate), zap.Error(err))
		return
	}
	if wz.comfort.HVACMode == "auto" && reported.HVACMode == "heat_cool" {
		// Recovery ran in "heat_cool". Put back the mode that the zone had before the pause.
		if err := m.thermostats.setMode(zone.climate, "auto"); err != nil {
			m.logger.Warn("Failed to restore the mode of a recovered zone", zap.String("entity", zone.climate), zap.Error(err))
			return
		}
	}
	delete(m.windows, zone.climate)
	if !m.saveWindowsRecord() {
		m.windows[zone.climate] = wz
		return
	}
	m.thermostats.assignZone(zone.climate, claimSchedule)
	m.logger.Info("Paced recovery complete: zone released", zap.String("entity", zone.climate))
}

// recoveryClaim is the claim that the zone has while its targets are paced.
func (wz *windowsZone) recoveryClaim() thermostatClaim {
	if wz.gradualHeat {
		return claimGradualHeat
	}
	return claimWindowsRecovery
}

// recoveryGoal returns the targets that recovery moves to: the restricted band while load
// shedding is engaged, else the comfort targets. The second result is false when there is
// no target to move to. Then recovery only turns the zone on and releases it.
func (m *Manager) recoveryGoal(comfort shadowstate.SavedSetpoint) (shadowstate.SavedSetpoint, bool) {
	goal := comfort
	switch comfort.HVACMode {
	case "heat":
		if m.loadSheddingOn {
			goal.TargetTemp = m.shedLow
		}
		return goal, goal.TargetTemp != 0
	case "cool":
		if m.loadSheddingOn {
			goal.TargetTemp = tempHighRestricted
		}
		return goal, goal.TargetTemp != 0
	case "heat_cool", "auto":
		if m.loadSheddingOn {
			goal.TargetLow, goal.TargetHigh = m.shedLow, tempHighRestricted
		}
		return goal, goal.TargetLow != 0 && goal.TargetHigh > goal.TargetLow
	}
	return goal, false
}

// resumeMode selects an advertised mode that accepts the saved target shape. Prefer
// heat_cool for auto when available, so the schedule does not override recovery.
func resumeMode(mode string, reported *ha.State) string {
	modes, _ := reported.Attributes["hvac_modes"].([]interface{})
	hasOff, hasMode, hasHeatCool := false, false, false
	for _, value := range modes {
		advertised, _ := value.(string)
		hasOff = hasOff || advertised == "off"
		hasMode = hasMode || advertised == mode
		hasHeatCool = hasHeatCool || advertised == "heat_cool"
	}
	if hasOff && mode == "auto" && hasHeatCool {
		return "heat_cool"
	}
	if hasOff && hasMode {
		switch mode {
		case "heat", "cool", "heat_cool", "auto":
			return mode
		}
	}
	return ""
}

func sameSetpointMode(left, right string) bool {
	return left == right || (left == "auto" && right == "heat_cool") || (left == "heat_cool" && right == "auto")
}

// pacedSetpoint returns the targets for the current room temperature, on the way to goal.
// They follow the room within windowsRecoveryMaxGap, subject to the heating minimum. Without a room
// temperature there is nothing to pace against, so the result is the goal.
func pacedSetpoint(goal shadowstate.SavedSetpoint, room float64, hasRoom bool) shadowstate.SavedSetpoint {
	next := goal
	if !hasRoom {
		return next
	}
	switch goal.HVACMode {
	case "heat":
		next.TargetTemp = pacedHeatTarget(goal.TargetTemp, room)
	case "cool":
		next.TargetTemp = pacedCoolTarget(goal.TargetTemp, room)
	case "heat_cool", "auto":
		next.TargetLow = pacedHeatTarget(goal.TargetLow, room)
		next.TargetHigh = pacedCoolTarget(goal.TargetHigh, room)
	}
	return next
}

// pacedHeatTarget limits a target that starts heating. Intermediate targets are whole
// degrees, rounded toward the room.
func pacedHeatTarget(goal, room float64) float64 {
	return math.Min(goal, math.Max(tempLowOutage, math.Floor(room+windowsRecoveryMaxGap)))
}

// pacedCoolTarget limits a target that starts cooling.
func pacedCoolTarget(goal, room float64) float64 {
	return math.Max(goal, math.Ceil(room-windowsRecoveryMaxGap))
}
