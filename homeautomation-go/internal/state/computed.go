package state

import (
	"fmt"

	"go.uber.org/zap"
)

// SetupComputedState initializes computed state variables and sets up
// subscriptions to automatically recompute them when dependencies change.
//
// Computed state variables are derived from other state variables:
// - isAnyoneHomeAndAwake = (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere || wakeSequenceLatch
//
// The house sleeps only when everyone is asleep: the master, and the guest if there is one.
//
// Note: We derive from the *debounced* isAnyoneHome (= isAnyOwnerHome || isAssistantHere
// with a 5-minute departure debounce) rather than the raw isAnyOwnerHome. The debounce
// absorbs GPS/WiFi presence bounce, and propagating it here keeps downstream consumers
// (lighting whole-house off-sweep, sleep detection, etc.) on a single coherent signal.
// Without this, the lighting plugin reacted to un-debounced owner departures and turned
// the bedroom light off seconds after the last owner left, which the sleep-detection
// timer then misread as "going to bed" — its isAnyoneHome guard was still in the
// debounce window. (2026-05-17 incident; PR #1119.)
//
// Note: Assistant doesn't have a sleep state tracked, so their presence means someone
// is home AND awake by definition. The formula accounts for this by including
// isAssistantHere as an independent condition (and not relying solely on the
// (isAnyoneHome && !isEveryoneAsleep) term, which would be false if the owner is asleep
// even when an assistant is present).
//
// Wake Sequence Latch:
// When Nick's alarm triggers (isWakeSequenceActive becomes true), the rest of the
// house should wake up (lights on) even though Caroline may still be asleep in
// the bedroom. The latch ensures isAnyoneHomeAndAwake stays true during the wake
// sequence, regardless of the normal formula result.
//
// The latch activates on the rising edge of isWakeSequenceActive (false->true)
// and clears when isAnyoneAsleep becomes false (everyone wakes up). This prevents
// the latch from activating if isWakeSequenceActive is already true at startup.
//
// Early wake (isEarlyWakeActive) also activates the latch: on its rising edge, and
// at startup if it is already true. It never sets isWakeSequenceActive, so the
// bedroom keeps sleeping while the common areas wake up.
// The latch also clears when isEarlyWakeActive falls (true->false), which happens
// at a normal wake or at bedtime, unless isWakeSequenceActive is true: the alarm
// wake sequence owns the latch while it runs.
//
// Note: We clear on isAnyoneAsleep (not isMasterAsleep) to avoid a race condition.
// When isMasterAsleep changes, isAnyoneAsleep (derived from it) needs time to propagate.
// Clearing on isAnyoneAsleep ensures state is consistent before the latch clears.
func (m *Manager) SetupComputedState() error {
	// The latch starts off, except that an early wake already in progress
	// (isEarlyWakeActive true, e.g. after a restart) holds it on.
	if earlyWake, err := m.GetBool("isEarlyWakeActive"); err == nil && earlyWake {
		m.cacheMu.Lock()
		m.wakeSequenceLatch = true
		m.cacheMu.Unlock()
		m.logger.Info("Wake sequence latch activated (isEarlyWakeActive already true at start)")
	}
	if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
		return err
	}

	// Subscribe to dependency changes. We listen on isAnyoneHome (debounced)
	// rather than isAnyOwnerHome so the cascade inherits the 5-minute
	// departure debounce. See doc comment above.
	_, err := m.Subscribe("isAnyoneHome", func(key string, oldValue, newValue interface{}) {
		if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
			m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
				zap.String("trigger", key),
				zap.Error(err))
		}
	})
	if err != nil {
		return err
	}

	_, err = m.Subscribe("isEveryoneAsleep", func(key string, oldValue, newValue interface{}) {
		if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
			m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
				zap.String("trigger", key),
				zap.Error(err))
		}
	})
	if err != nil {
		return err
	}

	_, err = m.Subscribe("isAssistantHere", func(key string, oldValue, newValue interface{}) {
		if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
			m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
				zap.String("trigger", key),
				zap.Error(err))
		}
	})
	if err != nil {
		return err
	}

	// Subscribe to isWakeSequenceActive for latch activation (rising edge only)
	_, err = m.Subscribe("isWakeSequenceActive", func(key string, oldValue, newValue interface{}) {
		oldBool, _ := oldValue.(bool)
		newBool, _ := newValue.(bool)
		// Latch activates on rising edge only (false -> true)
		if !oldBool && newBool {
			m.cacheMu.Lock()
			m.wakeSequenceLatch = true
			m.cacheMu.Unlock()
			m.logger.Info("Wake sequence latch activated",
				zap.Bool("isWakeSequenceActive", newBool))
			if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
				m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
					zap.String("trigger", key),
					zap.Error(err))
			}
		}
		// Note: latch does NOT clear when isWakeSequenceActive becomes false.
		// It clears when isAnyoneAsleep becomes false (everyone wakes up), or when
		// isEarlyWakeActive falls while the wake sequence is not active.
	})
	if err != nil {
		return err
	}

	// Subscribe to isEarlyWakeActive: the rising edge activates the latch, the falling
	// edge clears it. Early wake holds the house awake like the wake sequence, without starting it.
	_, err = m.Subscribe("isEarlyWakeActive", func(key string, oldValue, newValue interface{}) {
		oldBool, _ := oldValue.(bool)
		newBool, _ := newValue.(bool)
		if !oldBool && newBool {
			m.cacheMu.Lock()
			m.wakeSequenceLatch = true
			m.cacheMu.Unlock()
			m.logger.Info("Wake sequence latch activated by early wake",
				zap.Bool("isEarlyWakeActive", newBool))
			if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
				m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
					zap.String("trigger", key),
					zap.Error(err))
			}
			return
		}
		// Early wake ended (normal wake or bedtime): release the latch, unless the
		// alarm wake sequence is running and owns it.
		if oldBool && !newBool {
			if wakeSeq, err := m.GetBool("isWakeSequenceActive"); err == nil && wakeSeq {
				m.logger.Info("Early wake ended; wake sequence latch kept (isWakeSequenceActive is true)")
				return
			}
			m.cacheMu.Lock()
			wasLatched := m.wakeSequenceLatch
			m.wakeSequenceLatch = false
			m.cacheMu.Unlock()
			if !wasLatched {
				return
			}
			m.logger.Info("Wake sequence latch cleared by end of early wake",
				zap.Bool("isEarlyWakeActive", newBool))
			if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
				m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
					zap.String("trigger", key),
					zap.Error(err))
			}
		}
	})
	if err != nil {
		return err
	}

	// Subscribe to isAnyoneAsleep for latch clearing (falling edge only)
	// NOTE: We subscribe to isAnyoneAsleep instead of isMasterAsleep to avoid a race condition.
	// When isMasterAsleep changes, isAnyoneAsleep (a derived state) needs time to propagate.
	// If we cleared the latch on isMasterAsleep, the recompute would read stale isAnyoneAsleep=true,
	// causing isAnyoneHomeAndAwake to briefly become false (lights flicker off then on).
	// By triggering on isAnyoneAsleep falling edge, we ensure state is consistent before clearing.
	// See GitHub issue #526 for details on this race condition.
	_, err = m.Subscribe("isAnyoneAsleep", func(key string, oldValue, newValue interface{}) {
		oldBool, _ := oldValue.(bool)
		newBool, _ := newValue.(bool)
		// Clear latch when everyone wakes up (true -> false)
		if oldBool && !newBool {
			m.cacheMu.Lock()
			wasLatched := m.wakeSequenceLatch
			m.wakeSequenceLatch = false
			m.cacheMu.Unlock()
			if wasLatched {
				m.logger.Info("Wake sequence latch cleared",
					zap.Bool("isAnyoneAsleep", newBool))
				// The formula reads isEveryoneAsleep, not isAnyoneAsleep, so no other
				// subscription recomputes on this edge. Recompute here so the cleared
				// latch takes effect.
				if err := m.recomputeAnyoneHomeAndAwake(); err != nil {
					m.logger.Error("Failed to recompute isAnyoneHomeAndAwake",
						zap.String("trigger", key),
						zap.Error(err))
				}
			}
		}
	})
	if err != nil {
		return err
	}

	m.logger.Info("Computed state initialized",
		zap.Strings("variables", []string{"isAnyoneHomeAndAwake"}))

	return nil
}

// recomputeAnyoneHomeAndAwake computes isAnyoneHomeAndAwake from its dependencies.
// Formula: isAnyoneHomeAndAwake = (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere || wakeSequenceLatch
//
// The house sleeps only when everyone is asleep. With guests, a guest asleep while the
// master is up (or the reverse) leaves the house awake. With no guests, isEveryoneAsleep
// equals isMasterAsleep.
//
// Deriving from isAnyoneHome (debounced) means a transient GPS/WiFi presence dip
// or a real owner departure won't immediately drop this flag — downstream
// consumers (lighting off-sweep, sleep detection, etc.) wait out the 5-minute
// debounce together rather than racing each other. The explicit isAssistantHere
// term keeps the "assistant present while owner asleep" case correct, since
// (isAnyoneHome && !isEveryoneAsleep) is false in that case.
//
// The wakeSequenceLatch ensures that when Nick's alarm triggers, the rest of the
// house wakes up (lights on) even though Caroline may still be asleep in the bedroom.
// See SetupComputedState for details on latch activation and clearing.
func (m *Manager) recomputeAnyoneHomeAndAwake() error {
	isAnyoneHome, err := m.GetBool("isAnyoneHome")
	if err != nil {
		return err
	}

	isEveryoneAsleep, err := m.GetBool("isEveryoneAsleep")
	if err != nil {
		return err
	}

	isAssistantHere, err := m.GetBool("isAssistantHere")
	if err != nil {
		return err
	}

	// Read latch under lock
	m.cacheMu.RLock()
	wakeSequenceLatch := m.wakeSequenceLatch
	m.cacheMu.RUnlock()

	newValue := (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere || wakeSequenceLatch

	// Get current value to check if it changed
	currentValue, _ := m.GetBool("isAnyoneHomeAndAwake")
	if currentValue != newValue {
		m.logger.Debug("Recomputing isAnyoneHomeAndAwake",
			zap.Bool("isAnyoneHome", isAnyoneHome),
			zap.Bool("isEveryoneAsleep", isEveryoneAsleep),
			zap.Bool("isAssistantHere", isAssistantHere),
			zap.Bool("wakeSequenceLatch", wakeSequenceLatch),
			zap.Bool("result", newValue))
	}

	return m.SetBool("isAnyoneHomeAndAwake", newValue)
}

// SetupComputedStateV2 initializes computed state variables using the new
// ComputedStateRegistry. This is the recommended approach for new code.
//
// The registry provides:
// - Centralized dependency tracking
// - Automatic subscription management
// - Topological sorting for proper initialization order
// - Support for both dependency-triggered and periodic updates
//
// This method registers all basic computed states:
// - isAnyOwnerHome = isNickHome OR isCarolineHome
// - isAnyoneHome = isAnyOwnerHome OR isAssistantHere
// - isAnyoneAsleep = isMasterAsleep OR isGuestAsleep
// - isEveryoneAsleep = isMasterAsleep AND (isGuestAsleep OR NOT isHaveGuests)
// - isAnyoneHomeAndAwake = (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere || wakeSequenceLatch
//
// Note: This is distinct from SetupComputedState() which uses the legacy
// approach. Both methods are supported during the migration period.
func (m *Manager) SetupComputedStateV2() error {
	return m.SetupComputedStateV2WithEnergy(nil, nil)
}

// SetupComputedStateV2WithEnergy initializes computed state variables using the new
// ComputedStateRegistry, including energy-related computed states.
//
// The energyStates parameter provides the energy level configuration from the
// energy plugin config. If nil, energy computed states are not registered.
//
// The energyCallbacks parameter provides optional callbacks for shadow state
// updates when energy levels change.
//
// This method registers:
// - Basic presence/sleep computed states (isAnyOwnerHome, isAnyoneHome, etc.)
// - isAnyoneHomeAndAwake with wake sequence latch (triggered by isWakeSequenceActive or isEarlyWakeActive)
// - Energy computed states (if energyStates is provided):
//   - solarProductionEnergyLevel = f(thisHourSolarGeneration, remainingSolarGeneration)
//   - currentEnergyLevel = f(batteryEnergyLevel, solarProductionEnergyLevel)
//
// Note: batteryEnergyLevel is NOT registered as a computed state provider.
// It depends on raw sensor data that comes through HA subscriptions, not state
// variables. The energy plugin handles this directly.
func (m *Manager) SetupComputedStateV2WithEnergy(
	energyStates []EnergyStateConfig,
	energyCallbacks *EnergyComputedStateCallback,
) error {
	registry := m.GetComputedStateRegistry()
	latch := m.GetWakeSequenceLatch()

	// Register basic presence and sleep computed states
	if err := RegisterAllBasicProviders(registry, nil); err != nil {
		return fmt.Errorf("failed to register basic providers: %w", err)
	}

	// Register isAnyoneHomeAndAwake with wake sequence latch support
	if err := RegisterAnyoneHomeAndAwakeProvider(registry, latch, nil); err != nil {
		return fmt.Errorf("failed to register isAnyoneHomeAndAwake provider: %w", err)
	}

	// Register energy computed states if config provided
	if len(energyStates) > 0 {
		if err := RegisterEnergyProviders(registry, energyStates, energyCallbacks); err != nil {
			return fmt.Errorf("failed to register energy providers: %w", err)
		}
	}

	// Start the registry
	if err := registry.Start(); err != nil {
		return fmt.Errorf("failed to start computed state registry: %w", err)
	}

	// Start the wake sequence latch monitoring
	if err := latch.Start(); err != nil {
		registry.Stop()
		return fmt.Errorf("failed to start wake sequence latch: %w", err)
	}

	m.logger.Info("Computed state V2 initialized",
		zap.Strings("providers", registry.GetProviderNames()),
		zap.Any("dependency_graph", registry.GetDependencyGraph()))

	return nil
}
