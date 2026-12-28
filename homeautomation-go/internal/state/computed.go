package state

import (
	"fmt"

	"go.uber.org/zap"
)

// SetupComputedStateV2 initializes computed state variables using the
// ComputedStateRegistry.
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
func (m *Manager) SetupComputedStateV2() error {
	return m.SetupComputedStateV2WithEnergy(nil, nil)
}

// SetupComputedStateV2WithEnergy initializes computed state variables using the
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
