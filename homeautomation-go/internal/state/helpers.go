package state

import (
	"go.uber.org/zap"
)

// DerivedStatesCallback reports the current derived presence and sleep states.
// Parameters: isAnyOwnerHome, isAnyoneHome, isAnyoneAsleep, isEveryoneAsleep
type DerivedStatesCallback func(anyOwnerHome, anyoneHome, anyoneAsleep, everyoneAsleep bool)

var (
	presenceStates = []string{"isAnyOwnerHome", "isAnyoneHome"}
	sleepStates    = []string{"isAnyoneAsleep", "isEveryoneAsleep"}
)

// DerivedStateHelper keeps isGuestAsleep up to date and reports the derived presence and
// sleep states to a callback. It does not compute those states or own a departure timer:
// ComputedStateRegistry does both. Call Manager.SetupComputedStateV2 before Start.
type DerivedStateHelper struct {
	manager  *Manager
	logger   *zap.Logger
	subs     []Subscription
	onUpdate DerivedStatesCallback
}

// NewDerivedStateHelper creates a new helper for managing derived states
func NewDerivedStateHelper(manager *Manager, logger *zap.Logger) *DerivedStateHelper {
	return &DerivedStateHelper{
		manager: manager,
		logger:  logger,
		subs:    make([]Subscription, 0),
	}
}

// SetUpdateCallback sets a callback that receives the four derived states after each input change.
func (h *DerivedStateHelper) SetUpdateCallback(cb DerivedStatesCallback) {
	h.onUpdate = cb
}

// Start begins monitoring the inputs of the derived states
func (h *DerivedStateHelper) Start() error {
	h.logger.Info("Starting derived state helper")

	if err := h.setupDerivedStateRefresh(); err != nil {
		return err
	}

	// Subscribe for auto-sleep detection
	if err := h.setupAutoSleepDetection(); err != nil {
		return err
	}

	// Subscribe for guest asleep clear (when no guests, no guest is asleep)
	if err := h.setupGuestAsleepAutoSync(); err != nil {
		return err
	}

	// Also fills the shadow state when no value changed during init
	h.refresh(presenceStates...)
	h.refresh(sleepStates...)
	h.clearGuestAsleepIfNoGuests() // No guests means no guest is asleep

	h.logger.Info("Derived state helper started")
	return nil
}

// Stop unsubscribes from all state changes
func (h *DerivedStateHelper) Stop() {
	h.logger.Info("Stopping derived state helper")
	for _, sub := range h.subs {
		sub.Unsubscribe()
	}
	h.subs = nil
}

// setupDerivedStateRefresh refreshes the derived states when one of their inputs changes.
func (h *DerivedStateHelper) setupDerivedStateRefresh() error {
	for _, input := range []struct {
		key     string
		derived []string
	}{
		{"isNickHome", presenceStates},
		{"isCarolineHome", presenceStates},
		{"isAssistantHere", []string{"isAnyoneHome"}},
		{"isMasterAsleep", sleepStates},
		{"isGuestAsleep", sleepStates},
		{"isHaveGuests", []string{"isEveryoneAsleep"}},
		// The registry clears isAnyoneHome from its departure timer, with no input change.
		{"isAnyoneHome", nil},
	} {
		sub, err := h.manager.Subscribe(input.key, func(_ string, _, _ interface{}) {
			h.refresh(input.derived...)
		})
		if err != nil {
			return err
		}
		h.subs = append(h.subs, sub)
	}
	return nil
}

// refresh asks the registry to recompute the named states, then reports all four.
//
// The registry has already recomputed on the same input change. This second pass repeats a
// write that failed, and corrects a derived value that something else changed.
func (h *DerivedStateHelper) refresh(derived ...string) {
	registry := h.manager.GetComputedStateRegistry()
	for _, name := range derived {
		if err := registry.Recalculate(name); err != nil {
			h.logger.Error("Failed to recalculate derived state", zap.String("key", name), zap.Error(err))
		}
	}

	if h.onUpdate == nil {
		return
	}
	isAnyOwnerHome, _ := h.manager.GetBool("isAnyOwnerHome")
	isAnyoneHome, _ := h.manager.GetBool("isAnyoneHome")
	isAnyoneAsleep, _ := h.manager.GetBool("isAnyoneAsleep")
	isEveryoneAsleep, _ := h.manager.GetBool("isEveryoneAsleep")
	h.onUpdate(isAnyOwnerHome, isAnyoneHome, isAnyoneAsleep, isEveryoneAsleep)
}

// setupAutoSleepDetection implements automatic guest sleep detection
// Logic: Guest falls asleep when door closes if:
// - Someone is home
// - Guest not already marked asleep
// - Have guests
// - Guest bedroom door is closed
func (h *DerivedStateHelper) setupAutoSleepDetection() error {
	// Subscribe to guest bedroom door state
	sub, err := h.manager.Subscribe("isGuestBedroomDoorOpen", func(key string, oldValue, newValue interface{}) {
		h.logger.Debug("Guest bedroom door state changed", zap.Any("old", oldValue), zap.Any("new", newValue))

		// Door just closed (was open, now closed)
		wasOpen, wasOpenOk := oldValue.(bool)
		isClosed, isClosedOk := newValue.(bool)

		if wasOpenOk && isClosedOk && wasOpen && !isClosed {
			h.checkAutoGuestSleep()
		}
	})
	if err != nil {
		return err
	}
	h.subs = append(h.subs, sub)

	return nil
}

// checkAutoGuestSleep checks if guest should be automatically marked as asleep
func (h *DerivedStateHelper) checkAutoGuestSleep() {
	// Applicability checks
	isAnyoneHome, _ := h.manager.GetBool("isAnyoneHome")
	if !isAnyoneHome {
		h.logger.Debug("Auto-sleep: No one home")
		return
	}

	isGuestAsleep, _ := h.manager.GetBool("isGuestAsleep")
	if isGuestAsleep {
		h.logger.Debug("Auto-sleep: Guest already marked asleep")
		return
	}

	isHaveGuests, _ := h.manager.GetBool("isHaveGuests")
	if !isHaveGuests {
		h.logger.Debug("Auto-sleep: No guests present")
		return
	}

	isGuestBedroomDoorOpen, _ := h.manager.GetBool("isGuestBedroomDoorOpen")
	if isGuestBedroomDoorOpen {
		h.logger.Debug("Auto-sleep: Guest bedroom door is open")
		return
	}

	// All conditions met - mark guest as asleep
	h.logger.Info("Auto-detecting guest sleep (door closed)")
	if err := h.manager.SetBool("isGuestAsleep", true); err != nil {
		h.logger.Error("Failed to auto-set guest asleep", zap.Error(err))
	}
}

// setupGuestAsleepAutoSync subscribes to changes that should clear isGuestAsleep.
// Logic: isGuestAsleep means a guest is here and asleep, so it is false when isHaveGuests is false.
// Node-RED copied isMasterAsleep into isGuestAsleep instead. That muted guest-only speakers
// (the Soundbar) whenever the master slept, even with no guest in the house.
func (h *DerivedStateHelper) setupGuestAsleepAutoSync() error {
	// Subscribe to isHaveGuests changes: clear isGuestAsleep when the guests leave
	sub1, err := h.manager.Subscribe("isHaveGuests", func(key string, oldValue, newValue interface{}) {
		h.logger.Debug("Have guests state changed (for guest asleep clear)", zap.Any("old", oldValue), zap.Any("new", newValue))
		h.clearGuestAsleepIfNoGuests()
	})
	if err != nil {
		return err
	}
	h.subs = append(h.subs, sub1)

	// Subscribe to guest asleep changes: undo a manual toggle while there are no guests
	sub2, err := h.manager.Subscribe("isGuestAsleep", func(key string, oldValue, newValue interface{}) {
		h.logger.Debug("Guest sleep state changed (for guest asleep clear)", zap.Any("old", oldValue), zap.Any("new", newValue))
		h.clearGuestAsleepIfNoGuests()
	})
	if err != nil {
		return err
	}
	h.subs = append(h.subs, sub2)

	return nil
}

// clearGuestAsleepIfNoGuests sets isGuestAsleep to false when no guests are present.
func (h *DerivedStateHelper) clearGuestAsleepIfNoGuests() {
	isHaveGuests, err := h.manager.GetBool("isHaveGuests")
	if err != nil {
		h.logger.Error("Failed to get isHaveGuests for guest asleep clear", zap.Error(err))
		return
	}
	if isHaveGuests {
		return
	}

	isGuestAsleep, err := h.manager.GetBool("isGuestAsleep")
	if err != nil {
		h.logger.Error("Failed to get isGuestAsleep for guest asleep clear", zap.Error(err))
		return
	}
	if !isGuestAsleep {
		return
	}

	if err := h.manager.SetBool("isGuestAsleep", false); err != nil {
		h.logger.Error("Failed to clear isGuestAsleep", zap.Error(err))
		return
	}

	h.logger.Info("Cleared guest asleep state (no guests present)")
}

// Recalculate forces re-computation of all derived states
// Used during system reset to ensure all derived states are correct
func (h *DerivedStateHelper) Recalculate() error {
	h.logger.Info("Recalculating all derived states")

	h.refresh(presenceStates...)
	h.refresh(sleepStates...)
	h.clearGuestAsleepIfNoGuests()

	h.logger.Info("Recalculation complete")
	return nil
}
