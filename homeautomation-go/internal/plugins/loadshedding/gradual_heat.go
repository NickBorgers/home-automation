package loadshedding

// Gradual heat. A heating target far above the room can start auxiliary heat. So before the
// app raises a target that far, or releases a hold to a schedule that would, it hands the
// zone to the paced recovery in windows.go. The recovery raises the target in small steps
// and releases the zone at its goal. Changes that a person or the thermostat's own schedule
// makes at any other time are left alone.
//
// Every function here expects the caller to hold Manager.mu.

import (
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// releaseWatch is how long after a hold release a high heating target counts as a result
// of that release. The thermostat reports its schedule targets seconds after the release.
const releaseWatch = 5 * time.Minute

// heatGap returns how far the target that starts heating is above the room. It is 0 when
// the mode does not heat, or when a target or the room temperature is not known.
func heatGap(target shadowstate.SavedSetpoint, reported *ha.State) float64 {
	room, ok := reported.Attributes["current_temperature"].(float64)
	low := 0.0
	switch target.HVACMode {
	case "heat":
		low = target.TargetTemp
	case "heat_cool", "auto":
		low = target.TargetLow
	}
	if !ok || low == 0 {
		return 0
	}
	return low - room
}

// startGradualHeat hands a zone to the paced recovery if next would start heating with a
// large gap. comfort is the final goal; without targets, the recovery releases the zone to
// its schedule. It returns false when the caller must apply next itself. That includes a
// deployment without the windows helpers: the recovery stores its goal in one of them.
func (m *Manager) startGradualHeat(zone thermostatZone, comfort, next shadowstate.SavedSetpoint) bool {
	if m.readOnly || m.thermostats.windowsOwned(zone.climate) {
		return false
	}
	reported, state, err := m.thermostats.readSetpoint(zone.climate)
	if err != nil || !sameSetpointMode(reported.HVACMode, next.HVACMode) ||
		heatGap(next, state) <= windowsRecoveryMaxGap {
		return false
	}
	if open, known := m.windowsHelperState(); open || !known || !m.loadWindowsRecord() {
		m.logger.Info("Heating target is far above the room, but the windows helpers are not usable: no gradual heat",
			zap.String("entity", zone.climate))
		return false
	}

	m.windows[zone.climate] = &windowsZone{comfort: comfort, gradualHeat: true, resumedAt: time.Now()}
	if !m.saveWindowsRecord() {
		delete(m.windows, zone.climate)
		return false
	}
	m.thermostats.assignZone(zone.climate, claimGradualHeat)
	m.logger.Info("Heating target is far above the room: raising it in steps", zap.String("entity", zone.climate))
	if err := m.thermostats.setZoneHold(zone, true); err != nil {
		m.logger.Warn("Failed to hold a zone for gradual heat", zap.String("entity", zone.climate), zap.Error(err))
	}
	m.handleWindowsInput(zone.climate, nil, nil) // ask for a pass, in case the caller runs none
	return true
}

// startGradualHeatToComfort is for the end of load shedding. It takes the cold zones whose
// targets from before the shedding are known, so their holds are never released early.
func (m *Manager) startGradualHeatToComfort() {
	for _, zone := range thermostatZones {
		if comfort, ok := m.preShedComfort[zone.climate]; ok {
			m.startGradualHeat(zone, comfort, comfort)
		}
	}
}

// startGradualHeatToBand is for load shedding that sets a low target above a cold room.
func (m *Manager) startGradualHeatToBand(low float64) {
	for _, zone := range thermostatZones {
		reported, _, err := m.thermostats.readSetpoint(zone.climate)
		if err != nil {
			continue
		}
		comfort, ok := m.preShedComfort[zone.climate]
		if !ok || !sameSetpointMode(comfort.HVACMode, reported.HVACMode) {
			comfort = shadowstate.SavedSetpoint{EntityID: zone.climate, HVACMode: reported.HVACMode}
		}
		band := reported
		band.TargetTemp, band.TargetLow = low, low
		m.startGradualHeat(zone, comfort, band)
	}
}

// walkColdRooms is for preconditioning. It walks each room that is far below its normal
// target there first, and reports whether there is such a room.
func (m *Manager) walkColdRooms(targets map[string]shadowstate.SavedSetpoint) bool {
	cold := false
	for _, zone := range thermostatZones {
		if target, ok := targets[zone.climate]; ok && m.startGradualHeat(zone, target, target) {
			cold = true
		}
	}
	return cold
}

// startGradualHeatAfterRelease takes the zones whose hold this app just released to a
// schedule target far above the room. The target from before shedding can be unknown after a
// restart, and the schedule can have moved on. The thermostat reports the right target here.
// A zone that never reports a new target has a schedule equal to its old one, or cannot be
// reached. The wait for it ends after releaseWatch, on the next pass.
func (m *Manager) startGradualHeatAfterRelease() (reportedSchedule, waitingForSchedule bool) {
	for _, zone := range thermostatZones {
		releasedAt, ok := m.thermostats.releasedAt[zone.climate]
		if !ok || m.thermostats.owner[zone.climate] != claimSchedule {
			continue
		}
		reported, state, err := m.thermostats.readSetpoint(zone.climate)
		expired := time.Since(releasedAt) > releaseWatch
		if err != nil || state.State == "unavailable" || state.State == "unknown" ||
			(!expired && (!state.LastUpdated.After(releasedAt) || m.thermostats.stillShed(reported))) {
			waitingForSchedule = true
			continue // the zone still has the targets from before the release
		}
		delete(m.thermostats.releasedAt, zone.climate)
		reportedSchedule = true
		if !expired {
			m.startGradualHeat(zone, reported, reported)
		}
	}
	return reportedSchedule, waitingForSchedule
}

// abandonGradualHeat gives a zone back after someone turned it off or picked another mode.
func (m *Manager) abandonGradualHeat(zone thermostatZone) {
	wz := m.windows[zone.climate]
	delete(m.windows, zone.climate)
	if !m.saveWindowsRecord() {
		m.windows[zone.climate] = wz
		return
	}
	m.logger.Info("The thermostat mode changed: gradual heat ends", zap.String("entity", zone.climate))
	if m.loadSheddingOn {
		m.thermostats.assignZone(zone.climate, claimLoadShedding)
		return
	}
	m.thermostats.assignZone(zone.climate, claimSchedule)
	if err := m.thermostats.setZoneHold(zone, false); err != nil {
		m.logger.Warn("Failed to release a zone", zap.String("entity", zone.climate), zap.Error(err))
	}
}
