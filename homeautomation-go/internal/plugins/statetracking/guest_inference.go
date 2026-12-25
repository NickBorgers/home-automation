package statetracking

import (
	"errors"
	"time"

	"homeautomation/internal/state"
	"homeautomation/pkg/occupancy"

	"go.uber.org/zap"
)

// guestInferenceVars are the state variables the empty-rooms rule reads.
var guestInferenceVars = []string{"isHaveGuests", "isMasterAsleep", "isGuestAsleep", "isAnyoneHome"}

// SetGuestAsleepWhenEmpty turns on the empty-rooms rule. While guests are here and the primary bedroom is
// asleep, the guest is marked asleep once every area in areas has been empty for emptyFor. An area that is
// occupied or not known stops the count. Call it before Start. A nil hub, no areas or a zero emptyFor
// leaves the rule off.
func (m *Manager) SetGuestAsleepWhenEmpty(hub *occupancy.Hub, areas []string, emptyFor time.Duration) {
	m.guestHub = hub
	m.guestAreas = areas
	m.guestEmptyFor = emptyFor
}

// startGuestInference subscribes the empty-rooms rule to its inputs. It does nothing when the rule is off.
func (m *Manager) startGuestInference() error {
	if m.guestHub == nil || len(m.guestAreas) == 0 || m.guestEmptyFor <= 0 {
		return nil
	}
	for _, key := range guestInferenceVars {
		err := m.subHelper.SubscribeToState(key, func(string, interface{}, interface{}) { m.evaluateGuestInference() })
		if err != nil {
			return err
		}
	}
	m.timerMutex.Lock()
	m.guestInferenceStopped = false
	m.timerMutex.Unlock()
	m.guestUnsub = m.guestHub.Subscribe(m.evaluateGuestInference)
	m.logger.Info("Guest asleep is inferred from empty areas",
		zap.Strings("areas", m.guestAreas), zap.Duration("empty_for", m.guestEmptyFor))
	m.evaluateGuestInference()
	return nil
}

// stopGuestInference stops the count and leaves the hub.
func (m *Manager) stopGuestInference() {
	if m.guestUnsub != nil {
		m.guestUnsub()
		m.guestUnsub = nil
	}
	m.timerMutex.Lock()
	defer m.timerMutex.Unlock()
	m.guestInferenceStopped = true
	if m.guestSleepTimer != nil {
		m.guestSleepTimer.Stop()
		m.guestSleepTimer = nil
		m.shadowTracker.UpdateGuestAsleepInferenceTimer(false)
	}
}

// evaluateGuestInference starts the count when the rule's conditions hold, and stops it when they do not.
// A count that is already running keeps its start time.
func (m *Manager) evaluateGuestInference() {
	m.timerMutex.Lock()
	defer m.timerMutex.Unlock()

	if m.guestInferenceStopped {
		return
	}
	if reason := m.guestInferenceBlocked(); reason != "" {
		if m.guestSleepTimer != nil {
			m.guestSleepTimer.Stop()
			m.guestSleepTimer = nil
			m.shadowTracker.UpdateGuestAsleepInferenceTimer(false)
			m.logger.Info("Guest asleep inference stopped", zap.String("reason", reason))
		}
		return
	}
	if m.guestSleepTimer != nil {
		return
	}
	m.logger.Info("Watched areas are empty while the primary bedroom sleeps, starting the guest asleep count",
		zap.Duration("empty_for", m.guestEmptyFor))
	m.guestSleepTimer = m.clock.AfterFunc(m.guestEmptyFor, m.inferGuestAsleep)
	m.shadowTracker.UpdateGuestAsleepInferenceTimer(true)
}

// guestInferenceBlocked says why the guest cannot be inferred asleep now, or "" when the count may run.
// An error reading a state variable blocks the rule.
func (m *Manager) guestInferenceBlocked() string {
	want := map[string]bool{"isHaveGuests": true, "isMasterAsleep": true, "isGuestAsleep": false, "isAnyoneHome": true}
	for _, key := range guestInferenceVars {
		got, err := m.stateManager.GetBool(key)
		if err != nil {
			return key + " could not be read"
		}
		if got != want[key] {
			if got {
				return key + " is true"
			}
			return key + " is false"
		}
	}
	for _, area := range m.guestAreas {
		occupied, known := m.guestHub.Occupied(area)
		if !known {
			return "area " + area + " is not known"
		}
		if occupied {
			return "area " + area + " is occupied"
		}
	}
	return ""
}

// inferGuestAsleep runs when the watched areas stayed empty for the whole count.
func (m *Manager) inferGuestAsleep() {
	m.timerMutex.Lock()
	m.guestSleepTimer = nil
	m.shadowTracker.UpdateGuestAsleepInferenceTimer(false)
	reason := m.guestInferenceBlocked()
	m.timerMutex.Unlock()

	if reason != "" {
		m.logger.Info("Guest asleep count ended, but the guest is not marked asleep", zap.String("reason", reason))
		return
	}

	m.logger.Info("Marking guest as asleep (watched areas empty while the primary bedroom sleeps)",
		zap.Strings("areas", m.guestAreas), zap.Duration("empty_for", m.guestEmptyFor))
	if err := m.stateManager.SetBool("isGuestAsleep", true); err != nil {
		if errors.Is(err, state.ErrReadOnlyMode) {
			m.logger.Debug("Skipping isGuestAsleep update in read-only mode")
		} else {
			m.logger.Error("Failed to set isGuestAsleep", zap.Error(err))
			m.evaluateGuestInference()
		}
	}
}
