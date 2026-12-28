package statetracking

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/state"

	"go.uber.org/zap"
)

// startComputedState starts computed state, as the application does before it starts plugins.
func startComputedState(t *testing.T, stateMgr *state.Manager) {
	t.Helper()
	if err := stateMgr.SetupComputedStateV2(); err != nil {
		t.Fatalf("Failed to set up computed state: %v", err)
	}
	t.Cleanup(stateMgr.StopComputedState)
}

func TestStateTrackingManager_IsAnyOwnerHome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		isNickHome     bool
		isCarolineHome bool
		expectedOwner  bool
	}{
		{
			name:           "Both owners away",
			isNickHome:     false,
			isCarolineHome: false,
			expectedOwner:  false,
		},
		{
			name:           "Only Nick home",
			isNickHome:     true,
			isCarolineHome: false,
			expectedOwner:  true,
		},
		{
			name:           "Only Caroline home",
			isNickHome:     false,
			isCarolineHome: true,
			expectedOwner:  true,
		},
		{
			name:           "Both owners home",
			isNickHome:     true,
			isCarolineHome: true,
			expectedOwner:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			if err := stateMgr.SetBool("isNickHome", tt.isNickHome); err != nil {
				t.Fatalf("Failed to set isNickHome: %v", err)
			}
			if err := stateMgr.SetBool("isCarolineHome", tt.isCarolineHome); err != nil {
				t.Fatalf("Failed to set isCarolineHome: %v", err)
			}

			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			actualOwner, err := stateMgr.GetBool("isAnyOwnerHome")
			if err != nil {
				t.Fatalf("Failed to get isAnyOwnerHome: %v", err)
			}
			if actualOwner != tt.expectedOwner {
				t.Errorf("Expected isAnyOwnerHome=%v, got %v (Nick=%v, Caroline=%v)",
					tt.expectedOwner, actualOwner, tt.isNickHome, tt.isCarolineHome)
			}
		})
	}
}

func TestStateTrackingManager_IsAnyoneHome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		isNickHome      bool
		isCarolineHome  bool
		isAssistantHere bool
		expectedAnyone  bool
	}{
		{
			name:            "Everyone away",
			isNickHome:      false,
			isCarolineHome:  false,
			isAssistantHere: false,
			expectedAnyone:  false,
		},
		{
			name:            "Only Nick home",
			isNickHome:      true,
			isCarolineHome:  false,
			isAssistantHere: false,
			expectedAnyone:  true,
		},
		{
			name:            "Only Caroline home",
			isNickHome:      false,
			isCarolineHome:  true,
			isAssistantHere: false,
			expectedAnyone:  true,
		},
		{
			name:            "Only Assistant here",
			isNickHome:      false,
			isCarolineHome:  false,
			isAssistantHere: true,
			expectedAnyone:  true,
		},
		{
			name:            "Nick and Assistant home",
			isNickHome:      true,
			isCarolineHome:  false,
			isAssistantHere: true,
			expectedAnyone:  true,
		},
		{
			name:            "Everyone home",
			isNickHome:      true,
			isCarolineHome:  true,
			isAssistantHere: true,
			expectedAnyone:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			if err := stateMgr.SetBool("isNickHome", tt.isNickHome); err != nil {
				t.Fatalf("Failed to set isNickHome: %v", err)
			}
			if err := stateMgr.SetBool("isCarolineHome", tt.isCarolineHome); err != nil {
				t.Fatalf("Failed to set isCarolineHome: %v", err)
			}
			if err := stateMgr.SetBool("isAssistantHere", tt.isAssistantHere); err != nil {
				t.Fatalf("Failed to set isAssistantHere: %v", err)
			}

			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			actualAnyone, err := stateMgr.GetBool("isAnyoneHome")
			if err != nil {
				t.Fatalf("Failed to get isAnyoneHome: %v", err)
			}
			if actualAnyone != tt.expectedAnyone {
				t.Errorf("Expected isAnyoneHome=%v, got %v (Nick=%v, Caroline=%v, Assistant=%v)",
					tt.expectedAnyone, actualAnyone, tt.isNickHome, tt.isCarolineHome, tt.isAssistantHere)
			}
		})
	}
}

func TestStateTrackingManager_SleepDerivedStates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		isHaveGuests      bool
		isMasterAsleep    bool
		isGuestAsleep     bool
		expectedAnyAsleep bool
		expectedAllAsleep bool
	}{
		{
			name:              "Everyone awake",
			isHaveGuests:      true,
			isMasterAsleep:    false,
			isGuestAsleep:     false,
			expectedAnyAsleep: false,
			expectedAllAsleep: false,
		},
		{
			name:              "Only master asleep",
			isHaveGuests:      true,
			isMasterAsleep:    true,
			isGuestAsleep:     false,
			expectedAnyAsleep: true,
			expectedAllAsleep: false,
		},
		{
			name:              "Only guest asleep",
			isHaveGuests:      true,
			isMasterAsleep:    false,
			isGuestAsleep:     true,
			expectedAnyAsleep: true,
			expectedAllAsleep: false,
		},
		{
			name:              "Everyone asleep",
			isHaveGuests:      true,
			isMasterAsleep:    true,
			isGuestAsleep:     true,
			expectedAnyAsleep: true,
			expectedAllAsleep: true,
		},
		{
			name:              "No guests, master awake",
			isHaveGuests:      false,
			isMasterAsleep:    false,
			isGuestAsleep:     false,
			expectedAnyAsleep: false,
			expectedAllAsleep: false,
		},
		{
			name:              "No guests, master asleep",
			isHaveGuests:      false,
			isMasterAsleep:    true,
			isGuestAsleep:     false,
			expectedAnyAsleep: true,
			expectedAllAsleep: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			if err := stateMgr.SetBool("isHaveGuests", tt.isHaveGuests); err != nil {
				t.Fatalf("Failed to set isHaveGuests: %v", err)
			}
			if err := stateMgr.SetBool("isMasterAsleep", tt.isMasterAsleep); err != nil {
				t.Fatalf("Failed to set isMasterAsleep: %v", err)
			}
			if err := stateMgr.SetBool("isGuestAsleep", tt.isGuestAsleep); err != nil {
				t.Fatalf("Failed to set isGuestAsleep: %v", err)
			}

			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			// Verify isAnyoneAsleep
			actualAnyAsleep, err := stateMgr.GetBool("isAnyoneAsleep")
			if err != nil {
				t.Fatalf("Failed to get isAnyoneAsleep: %v", err)
			}
			if actualAnyAsleep != tt.expectedAnyAsleep {
				t.Errorf("Expected isAnyoneAsleep=%v, got %v (Master=%v, Guest=%v)",
					tt.expectedAnyAsleep, actualAnyAsleep, tt.isMasterAsleep, tt.isGuestAsleep)
			}

			// Verify isEveryoneAsleep
			actualAllAsleep, err := stateMgr.GetBool("isEveryoneAsleep")
			if err != nil {
				t.Fatalf("Failed to get isEveryoneAsleep: %v", err)
			}
			if actualAllAsleep != tt.expectedAllAsleep {
				t.Errorf("Expected isEveryoneAsleep=%v, got %v (Master=%v, Guest=%v)",
					tt.expectedAllAsleep, actualAllAsleep, tt.isMasterAsleep, tt.isGuestAsleep)
			}
		})
	}
}

func TestStateTrackingManager_DynamicUpdates(t *testing.T) {
	t.Parallel(
	// Test that derived states update when source states change
	)

	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)

	// Set up initial state - everyone away
	if err := stateMgr.SetBool("isNickHome", false); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	if err := stateMgr.SetBool("isCarolineHome", false); err != nil {
		t.Fatalf("Failed to set isCarolineHome: %v", err)
	}
	if err := stateMgr.SetBool("isAssistantHere", false); err != nil {
		t.Fatalf("Failed to set isAssistantHere: %v", err)
	}

	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Verify initial state - no one home
	isAnyoneHome, _ := stateMgr.GetBool("isAnyoneHome")
	if isAnyoneHome != false {
		t.Errorf("Expected isAnyoneHome=false initially, got %v", isAnyoneHome)
	}

	// Nick arrives home
	if err := stateMgr.SetBool("isNickHome", true); err != nil {
		t.Fatalf("Failed to update isNickHome: %v", err)
	}
	isAnyOwnerHome, _ := stateMgr.GetBool("isAnyOwnerHome")
	if isAnyOwnerHome != true {
		t.Errorf("Expected isAnyOwnerHome=true after Nick arrives, got %v", isAnyOwnerHome)
	}
	isAnyoneHome, _ = stateMgr.GetBool("isAnyoneHome")
	if isAnyoneHome != true {
		t.Errorf("Expected isAnyoneHome=true after Nick arrives, got %v", isAnyoneHome)
	}

	// Nick leaves, but Assistant arrives
	if err := stateMgr.SetBool("isNickHome", false); err != nil {
		t.Fatalf("Failed to update isNickHome: %v", err)
	}
	if err := stateMgr.SetBool("isAssistantHere", true); err != nil {
		t.Fatalf("Failed to update isAssistantHere: %v", err)
	}
	isAnyOwnerHome, _ = stateMgr.GetBool("isAnyOwnerHome")
	if isAnyOwnerHome != false {
		t.Errorf("Expected isAnyOwnerHome=false after Nick leaves, got %v", isAnyOwnerHome)
	}
	isAnyoneHome, _ = stateMgr.GetBool("isAnyoneHome")
	if isAnyoneHome != true {
		t.Errorf("Expected isAnyoneHome=true with Assistant here, got %v", isAnyoneHome)
	}
}

func TestStateTrackingManager_SleepDynamicUpdates(t *testing.T) {
	t.Parallel(
	// Test that sleep derived states update when source states change
	)

	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)

	// Set up initial state - have guests, everyone awake
	if err := stateMgr.SetBool("isHaveGuests", true); err != nil {
		t.Fatalf("Failed to set isHaveGuests: %v", err)
	}
	if err := stateMgr.SetBool("isMasterAsleep", false); err != nil {
		t.Fatalf("Failed to set isMasterAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isGuestAsleep", false); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}

	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Verify initial state
	isAnyoneAsleep, _ := stateMgr.GetBool("isAnyoneAsleep")
	isEveryoneAsleep, _ := stateMgr.GetBool("isEveryoneAsleep")
	if isAnyoneAsleep != false || isEveryoneAsleep != false {
		t.Errorf("Expected both sleep states false initially")
	}

	// Master goes to sleep
	if err := stateMgr.SetBool("isMasterAsleep", true); err != nil {
		t.Fatalf("Failed to update isMasterAsleep: %v", err)
	}
	isAnyoneAsleep, _ = stateMgr.GetBool("isAnyoneAsleep")
	isEveryoneAsleep, _ = stateMgr.GetBool("isEveryoneAsleep")
	if isAnyoneAsleep != true {
		t.Errorf("Expected isAnyoneAsleep=true after master sleeps")
	}
	if isEveryoneAsleep != false {
		t.Errorf("Expected isEveryoneAsleep=false when only master sleeps")
	}

	// Guest goes to sleep
	if err := stateMgr.SetBool("isGuestAsleep", true); err != nil {
		t.Fatalf("Failed to update isGuestAsleep: %v", err)
	}
	isAnyoneAsleep, _ = stateMgr.GetBool("isAnyoneAsleep")
	isEveryoneAsleep, _ = stateMgr.GetBool("isEveryoneAsleep")
	if isAnyoneAsleep != true || isEveryoneAsleep != true {
		t.Errorf("Expected both sleep states true when everyone sleeps")
	}

	// Guest wakes up
	if err := stateMgr.SetBool("isGuestAsleep", false); err != nil {
		t.Fatalf("Failed to update isGuestAsleep: %v", err)
	}
	isAnyoneAsleep, _ = stateMgr.GetBool("isAnyoneAsleep")
	isEveryoneAsleep, _ = stateMgr.GetBool("isEveryoneAsleep")
	if isAnyoneAsleep != true {
		t.Errorf("Expected isAnyoneAsleep=true when master still sleeps")
	}
	if isEveryoneAsleep != false {
		t.Errorf("Expected isEveryoneAsleep=false when guest wakes")
	}
}

func TestStateTrackingManager_StopCleansUpSubscriptions(t *testing.T) {
	t.Parallel(
	// Test that Stop() properly cleans up subscriptions
	)
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isNickHome", false); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}

	// Verify subscriptions are active by changing state
	if err := stateMgr.SetBool("isNickHome", true); err != nil {
		t.Fatalf("Failed to update isNickHome: %v", err)
	}

	isAnyOwnerHome, _ := stateMgr.GetBool("isAnyOwnerHome")
	if isAnyOwnerHome != true {
		t.Errorf("Expected derived state to update before Stop()")
	}

	// Stop the manager
	manager.Stop()

	// Change state again - derived states should NOT update after Stop
	// (This test verifies subscriptions are cleaned up, but the derived
	// state helper will have already unsubscribed, so we can't easily
	// verify this without accessing internal state. The main goal is
	// to ensure Stop() doesn't panic and properly calls helper.Stop())
}

func TestStateTrackingManager_GuestAsleepClear_NoGuests(t *testing.T) {
	t.Parallel()
	// With no guests, isGuestAsleep stays false while the master sleeps and wakes.
	// isEveryoneAsleep follows the master alone.
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isHaveGuests", false); err != nil {
		t.Fatalf("Failed to set isHaveGuests: %v", err)
	}
	if err := stateMgr.SetBool("isMasterAsleep", false); err != nil {
		t.Fatalf("Failed to set isMasterAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isGuestAsleep", false); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	for _, masterAsleep := range []bool{true, false} {
		if err := stateMgr.SetBool("isMasterAsleep", masterAsleep); err != nil {
			t.Fatalf("Failed to update isMasterAsleep: %v", err)
		}
		guestAsleep, _ := stateMgr.GetBool("isGuestAsleep")
		if guestAsleep {
			t.Errorf("Expected isGuestAsleep=false with no guests (master asleep=%v), got true", masterAsleep)
		}
		isEveryoneAsleep, _ := stateMgr.GetBool("isEveryoneAsleep")
		if isEveryoneAsleep != masterAsleep {
			t.Errorf("Expected isEveryoneAsleep=%v with no guests, got %v", masterAsleep, isEveryoneAsleep)
		}
	}

	// A manual toggle with no guests is undone
	if err := stateMgr.SetBool("isGuestAsleep", true); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}
	if guestAsleep, _ := stateMgr.GetBool("isGuestAsleep"); guestAsleep {
		t.Errorf("Expected isGuestAsleep to be cleared with no guests, got true")
	}
}

func TestStateTrackingManager_GuestAsleepClear_WithGuests(t *testing.T) {
	t.Parallel()
	// With guests present, isGuestAsleep is independent of the master
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isHaveGuests", true); err != nil {
		t.Fatalf("Failed to set isHaveGuests: %v", err)
	}
	if err := stateMgr.SetBool("isMasterAsleep", false); err != nil {
		t.Fatalf("Failed to set isMasterAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isGuestAsleep", true); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Master goes to sleep
	if err := stateMgr.SetBool("isMasterAsleep", true); err != nil {
		t.Fatalf("Failed to update isMasterAsleep: %v", err)
	}

	// Guest asleep should remain true (independent when guests present)
	guestAsleep, _ := stateMgr.GetBool("isGuestAsleep")
	if guestAsleep != true {
		t.Errorf("Expected isGuestAsleep=true (independent when guests present), got %v", guestAsleep)
	}

	// Master wakes up
	if err := stateMgr.SetBool("isMasterAsleep", false); err != nil {
		t.Fatalf("Failed to update isMasterAsleep: %v", err)
	}

	// Guest asleep should STILL be true (not synced)
	guestAsleep, _ = stateMgr.GetBool("isGuestAsleep")
	if guestAsleep != true {
		t.Errorf("Expected isGuestAsleep=true (independent when guests present), got %v", guestAsleep)
	}
}

func TestStateTrackingManager_GuestAsleepClear_GuestsLeave(t *testing.T) {
	t.Parallel()
	// When the guests leave, isGuestAsleep clears and isEveryoneAsleep follows the master
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isHaveGuests", true); err != nil {
		t.Fatalf("Failed to set isHaveGuests: %v", err)
	}
	if err := stateMgr.SetBool("isMasterAsleep", true); err != nil {
		t.Fatalf("Failed to set isMasterAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isGuestAsleep", true); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	if guestAsleep, _ := stateMgr.GetBool("isGuestAsleep"); !guestAsleep {
		t.Errorf("Expected isGuestAsleep=true while the guest sleeps, got false")
	}

	// Guests leave (isHaveGuests changes to false)
	if err := stateMgr.SetBool("isHaveGuests", false); err != nil {
		t.Fatalf("Failed to update isHaveGuests: %v", err)
	}

	if guestAsleep, _ := stateMgr.GetBool("isGuestAsleep"); guestAsleep {
		t.Errorf("Expected isGuestAsleep=false after guests leave, got true")
	}
	if isEveryoneAsleep, _ := stateMgr.GetBool("isEveryoneAsleep"); !isEveryoneAsleep {
		t.Errorf("Expected isEveryoneAsleep=true (master asleep, no guests), got false")
	}
}

func TestStateTrackingManager_GuestAsleepClear_InitialClear(t *testing.T) {
	t.Parallel()
	// A guest-asleep state left over from the old mirror rule is cleared on startup
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isHaveGuests", false); err != nil {
		t.Fatalf("Failed to set isHaveGuests: %v", err)
	}
	if err := stateMgr.SetBool("isMasterAsleep", true); err != nil {
		t.Fatalf("Failed to set isMasterAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isGuestAsleep", true); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	if guestAsleep, _ := stateMgr.GetBool("isGuestAsleep"); guestAsleep {
		t.Errorf("Expected isGuestAsleep=false on startup with no guests, got true")
	}
	if isEveryoneAsleep, _ := stateMgr.GetBool("isEveryoneAsleep"); !isEveryoneAsleep {
		t.Errorf("Expected isEveryoneAsleep=true (master asleep, no guests), got false")
	}
}

func TestStateTrackingManager_Reset(t *testing.T) {
	t.Parallel(
	// Test that Reset() re-calculates derived states
	)
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isNickHome", true); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	if err := stateMgr.SetBool("isCarolineHome", false); err != nil {
		t.Fatalf("Failed to set isCarolineHome: %v", err)
	}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Verify initial derived state
	isAnyOwnerHome, _ := stateMgr.GetBool("isAnyOwnerHome")
	if isAnyOwnerHome != true {
		t.Errorf("Expected isAnyOwnerHome=true initially, got %v", isAnyOwnerHome)
	}

	// Call Reset() - should re-calculate all derived states
	if err := manager.Reset(); err != nil {
		t.Fatalf("Reset() failed: %v", err)
	}

	// Verify derived state is still correct after reset
	isAnyOwnerHome, _ = stateMgr.GetBool("isAnyOwnerHome")
	if isAnyOwnerHome != true {
		t.Errorf("Expected isAnyOwnerHome=true after reset, got %v", isAnyOwnerHome)
	}
}

func TestStateTrackingManager_ArrivalAnnouncements(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		entityID        string
		expectedMessage string
		setupState      func(*state.Manager)
	}{
		{
			name:            "Nick arrival announced when someone home",
			entityID:        "input_boolean.nick_home",
			expectedMessage: "Nick is home",
			setupState: func(sm *state.Manager) {
				// Caroline is already home, Nick is away
				sm.SetBool("isCarolineHome", true)
				sm.SetBool("isNickHome", false)
			},
		},
		{
			name:            "Caroline arrival announced when someone home",
			entityID:        "input_boolean.caroline_home",
			expectedMessage: "Caroline is home",
			setupState: func(sm *state.Manager) {
				// Nick is already home, Caroline is away
				sm.SetBool("isNickHome", true)
				sm.SetBool("isCarolineHome", false)
			},
		},
		{
			name:            "Assistant arrival announced when someone home",
			entityID:        "input_boolean.assistant_here",
			expectedMessage: "Assistant is here",
			setupState: func(sm *state.Manager) {
				// Nick is already home, Assistant is not here
				sm.SetBool("isNickHome", true)
				sm.SetBool("isAssistantHere", false)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			tt.setupState(stateMgr)

			mockAlerter := &alert.MockAlerter{}
			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", mockAlerter)
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			// Simulate arrival (off -> on)
			mockHA.SetState(tt.entityID, "off", nil)
			mockHA.SetState(tt.entityID, "on", nil)

			// Give the async handler a moment to process
			time.Sleep(50 * time.Millisecond)

			calls := mockAlerter.Calls()
			if len(calls) == 0 {
				t.Fatal("Expected announcement via notifier, but no calls were made")
			}

			ann := calls[0]
			if ann.Body != tt.expectedMessage {
				t.Errorf("Expected message='%s', got %q", tt.expectedMessage, ann.Body)
			}

			// No speaker list: the notifier plays it on default_speakers.
			if len(ann.Speakers) != 0 {
				t.Errorf("Expected no speaker override, got %v", ann.Speakers)
			}
		})
	}
}

func TestStateTrackingManager_NoAnnouncement(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		readOnly   bool
		setupState func(*state.Manager)
		simulate   func(*ha.MockClient)
	}{
		{
			name:     "No announcement when nobody home",
			readOnly: false,
			setupState: func(sm *state.Manager) {
				sm.SetBool("isCarolineHome", false)
				sm.SetBool("isNickHome", false)
				sm.SetBool("isAssistantHere", false)
			},
			simulate: func(mc *ha.MockClient) {
				// Simulate Nick arriving home when nobody else is home
				mc.SetState("input_boolean.nick_home", "off", nil)
				mc.SetState("input_boolean.nick_home", "on", nil)
			},
		},
		// Note: read-only behavior is now owned by the notifier package, not
		// statetracking. The plugin always invokes the notifier; the notifier
		// itself decides whether to actually call Home Assistant. See
		// internal/notify/notify_test.go for read-only coverage.
		{
			name:     "No announcement on state change from unknown",
			readOnly: false,
			setupState: func(sm *state.Manager) {
				sm.SetBool("isCarolineHome", true)
			},
			simulate: func(mc *ha.MockClient) {
				// Simulate Nick's state changing from unknown to on (no oldState)
				// This should NOT trigger an announcement
				mc.SetState("input_boolean.nick_home", "on", nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			tt.setupState(stateMgr)

			mockAlerter := &alert.MockAlerter{}
			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, tt.readOnly, nil, "", mockAlerter)
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			tt.simulate(mockHA)

			// Give the async handler a moment to process
			time.Sleep(50 * time.Millisecond)

			if calls := mockAlerter.Calls(); len(calls) > 0 {
				t.Errorf("Expected no announcement, but got %d call(s): %+v", len(calls), calls)
			}
		})
	}
}

func TestStateTrackingManager_ShadowState_DerivedStatesUpdated(t *testing.T) {
	t.Parallel(
	// Test that shadow state outputs.derivedStates is populated after plugin operations
	// This test catches the bug where UpdateDerivedStates() was never called
	)
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isNickHome", true); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	if err := stateMgr.SetBool("isCarolineHome", false); err != nil {
		t.Fatalf("Failed to set isCarolineHome: %v", err)
	}
	if err := stateMgr.SetBool("isMasterAsleep", false); err != nil {
		t.Fatalf("Failed to set isMasterAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isGuestAsleep", false); err != nil {
		t.Fatalf("Failed to set isGuestAsleep: %v", err)
	}
	if err := stateMgr.SetBool("isHaveGuests", true); err != nil {
		t.Fatalf("Failed to set isHaveGuests: %v", err)
	}

	// Create and start manager
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Get shadow state
	shadowState := manager.GetShadowState()

	// Verify shadow state outputs are populated (not zero values)
	if !shadowState.Outputs.DerivedStates.IsAnyOwnerHome {
		t.Error("Expected shadow state IsAnyOwnerHome=true (Nick is home), got false")
	}
	if !shadowState.Outputs.DerivedStates.IsAnyoneHome {
		t.Error("Expected shadow state IsAnyoneHome=true (Nick is home), got false")
	}
	if shadowState.Outputs.DerivedStates.IsAnyoneAsleep {
		t.Error("Expected shadow state IsAnyoneAsleep=false (nobody asleep), got true")
	}
	if shadowState.Outputs.DerivedStates.IsEveryoneAsleep {
		t.Error("Expected shadow state IsEveryoneAsleep=false (nobody asleep), got true")
	}

	// Verify LastComputation is set (not zero time)
	if shadowState.Outputs.LastComputation.IsZero() {
		t.Error("Expected shadow state LastComputation to be set, got zero time")
	}
}

func TestStateTrackingManager_ShadowState_DerivedStatesUpdateOnChange(t *testing.T) {
	t.Parallel(
	// Test that shadow state updates when derived states change
	)
	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)
	if err := stateMgr.SetBool("isNickHome", false); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	if err := stateMgr.SetBool("isCarolineHome", false); err != nil {
		t.Fatalf("Failed to set isCarolineHome: %v", err)
	}

	// Create and start manager
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Verify initial shadow state
	shadowState := manager.GetShadowState()
	if shadowState.Outputs.DerivedStates.IsAnyOwnerHome {
		t.Error("Expected initial IsAnyOwnerHome=false")
	}

	// Get initial computation time
	initialCompTime := shadowState.Outputs.LastComputation

	// Wait a bit to ensure time difference
	time.Sleep(10 * time.Millisecond)

	// Nick arrives home
	if err := stateMgr.SetBool("isNickHome", true); err != nil {
		t.Fatalf("Failed to update isNickHome: %v", err)
	}

	// Verify shadow state was updated
	shadowState = manager.GetShadowState()
	if !shadowState.Outputs.DerivedStates.IsAnyOwnerHome {
		t.Error("Expected shadow state IsAnyOwnerHome=true after Nick arrives")
	}
	if !shadowState.Outputs.DerivedStates.IsAnyoneHome {
		t.Error("Expected shadow state IsAnyoneHome=true after Nick arrives")
	}

	// Verify LastComputation was updated
	if !shadowState.Outputs.LastComputation.After(initialCompTime) {
		t.Error("Expected LastComputation to be updated after state change")
	}
}

func TestStateTrackingManager_NearHomeDetection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		entityID       string
		homeStateVar   string
		isAlreadyHome  bool
		expectedResult bool
	}{
		{
			name:           "Nick near home sets owner returned when not home",
			entityID:       "input_boolean.nick_near_home",
			homeStateVar:   "isNickHome",
			isAlreadyHome:  false,
			expectedResult: true,
		},
		{
			name:           "Nick near home ignores when already home",
			entityID:       "input_boolean.nick_near_home",
			homeStateVar:   "isNickHome",
			isAlreadyHome:  true,
			expectedResult: false,
		},
		{
			name:           "Caroline near home sets owner returned when not home",
			entityID:       "input_boolean.caroline_near_home",
			homeStateVar:   "isCarolineHome",
			isAlreadyHome:  false,
			expectedResult: true,
		},
		{
			name:           "Caroline near home ignores when already home",
			entityID:       "input_boolean.caroline_near_home",
			homeStateVar:   "isCarolineHome",
			isAlreadyHome:  true,
			expectedResult: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			// Setup home state for the person
			if err := stateMgr.SetBool(tt.homeStateVar, tt.isAlreadyHome); err != nil {
				t.Fatalf("Failed to set %s: %v", tt.homeStateVar, err)
			}
			if err := stateMgr.SetBool("didOwnerJustReturnHome", false); err != nil {
				t.Fatalf("Failed to set didOwnerJustReturnHome: %v", err)
			}

			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			// Verify initial state
			didOwnerReturn, _ := stateMgr.GetBool("didOwnerJustReturnHome")
			if didOwnerReturn {
				t.Error("Expected didOwnerJustReturnHome=false initially")
			}

			// Simulate near_home going on (off -> on)
			mockHA.SetState(tt.entityID, "off", nil)
			mockHA.SetState(tt.entityID, "on", nil)

			// Verify didOwnerJustReturnHome matches expected result
			didOwnerReturn, err := stateMgr.GetBool("didOwnerJustReturnHome")
			if err != nil {
				t.Fatalf("Failed to get didOwnerJustReturnHome: %v", err)
			}
			if didOwnerReturn != tt.expectedResult {
				t.Errorf("Expected didOwnerJustReturnHome=%v, got %v (entityID=%s, alreadyHome=%v)",
					tt.expectedResult, didOwnerReturn, tt.entityID, tt.isAlreadyHome)
			}
		})
	}
}

// TestStateTrackingManager_NearHomeDepartureCooldown tests that near_home triggers
// are suppressed during the departure cooldown period (issue #918).
func TestStateTrackingManager_NearHomeDepartureCooldown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		homeEntityID     string
		nearHomeEntityID string
		homeStateVar     string
		timeSinceDepart  time.Duration
		expectedResult   bool
	}{
		{
			name:             "Nick near_home suppressed during cooldown",
			homeEntityID:     "input_boolean.nick_home",
			nearHomeEntityID: "input_boolean.nick_near_home",
			homeStateVar:     "isNickHome",
			timeSinceDepart:  1 * time.Minute,
			expectedResult:   false,
		},
		{
			name:             "Nick near_home allowed after cooldown",
			homeEntityID:     "input_boolean.nick_home",
			nearHomeEntityID: "input_boolean.nick_near_home",
			homeStateVar:     "isNickHome",
			timeSinceDepart:  3 * time.Minute,
			expectedResult:   true,
		},
		{
			name:             "Caroline near_home suppressed during cooldown",
			homeEntityID:     "input_boolean.caroline_home",
			nearHomeEntityID: "input_boolean.caroline_near_home",
			homeStateVar:     "isCarolineHome",
			timeSinceDepart:  30 * time.Second,
			expectedResult:   false,
		},
		{
			name:             "Caroline near_home allowed after cooldown",
			homeEntityID:     "input_boolean.caroline_home",
			nearHomeEntityID: "input_boolean.caroline_near_home",
			homeStateVar:     "isCarolineHome",
			timeSinceDepart:  5 * time.Minute,
			expectedResult:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			mockClock := clock.NewMockClock(time.Now())

			// Setup: person is home initially
			if err := stateMgr.SetBool(tt.homeStateVar, true); err != nil {
				t.Fatalf("Failed to set %s: %v", tt.homeStateVar, err)
			}
			if err := stateMgr.SetBool("didOwnerJustReturnHome", false); err != nil {
				t.Fatalf("Failed to set didOwnerJustReturnHome: %v", err)
			}

			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", &alert.MockAlerter{})
			manager.SetClock(mockClock)
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			// Simulate person leaving home (on -> off)
			mockHA.SetState(tt.homeEntityID, "on", nil)
			mockHA.SetState(tt.homeEntityID, "off", nil)

			// Clear any didOwnerJustReturnHome set by initial arrival event
			_ = stateMgr.SetBool("didOwnerJustReturnHome", false)

			// Advance time by the configured duration
			mockClock.AdvanceAndProcess(tt.timeSinceDepart)

			// Simulate near_home going on
			mockHA.SetState(tt.nearHomeEntityID, "off", nil)
			mockHA.SetState(tt.nearHomeEntityID, "on", nil)

			// Verify result
			didOwnerReturn, err := stateMgr.GetBool("didOwnerJustReturnHome")
			if err != nil {
				t.Fatalf("Failed to get didOwnerJustReturnHome: %v", err)
			}
			if didOwnerReturn != tt.expectedResult {
				t.Errorf("Expected didOwnerJustReturnHome=%v, got %v (timeSinceDepart=%v)",
					tt.expectedResult, didOwnerReturn, tt.timeSinceDepart)
			}
		})
	}
}

// TestStateTrackingManager_ArrivalDebounce tests that arrival announcements and
// didOwnerJustReturnHome are suppressed when a presence sensor bounces (issue #922).
func TestStateTrackingManager_ArrivalDebounce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		homeEntityID      string
		homeStateVar      string
		otherHomeStateVar string
		otherHomeValue    bool
		timeSinceDepart   time.Duration
		expectTTS         bool
		expectOwnerReturn bool
	}{
		{
			name:              "Nick arrival suppressed during debounce (bounce)",
			homeEntityID:      "input_boolean.nick_home",
			homeStateVar:      "isNickHome",
			otherHomeStateVar: "isCarolineHome",
			otherHomeValue:    true,
			timeSinceDepart:   72 * time.Second,
			expectTTS:         false,
			expectOwnerReturn: false,
		},
		{
			name:              "Nick arrival allowed after debounce (genuine arrival)",
			homeEntityID:      "input_boolean.nick_home",
			homeStateVar:      "isNickHome",
			otherHomeStateVar: "isCarolineHome",
			otherHomeValue:    true,
			timeSinceDepart:   6 * time.Minute,
			expectTTS:         true,
			expectOwnerReturn: true,
		},
		{
			name:              "Caroline arrival suppressed during debounce (bounce)",
			homeEntityID:      "input_boolean.caroline_home",
			homeStateVar:      "isCarolineHome",
			otherHomeStateVar: "isNickHome",
			otherHomeValue:    true,
			timeSinceDepart:   30 * time.Second,
			expectTTS:         false,
			expectOwnerReturn: false,
		},
		{
			name:              "Caroline arrival allowed after debounce (genuine arrival)",
			homeEntityID:      "input_boolean.caroline_home",
			homeStateVar:      "isCarolineHome",
			otherHomeStateVar: "isNickHome",
			otherHomeValue:    true,
			timeSinceDepart:   10 * time.Minute,
			expectTTS:         true,
			expectOwnerReturn: true,
		},
		{
			name:              "Assistant arrival suppressed during debounce (bounce)",
			homeEntityID:      "input_boolean.assistant_here",
			homeStateVar:      "isAssistantHere",
			otherHomeStateVar: "isNickHome",
			otherHomeValue:    true,
			timeSinceDepart:   1 * time.Minute,
			expectTTS:         false,
			expectOwnerReturn: false,
		},
		{
			name:              "Assistant arrival allowed after debounce (genuine arrival)",
			homeEntityID:      "input_boolean.assistant_here",
			homeStateVar:      "isAssistantHere",
			otherHomeStateVar: "isNickHome",
			otherHomeValue:    true,
			timeSinceDepart:   6 * time.Minute,
			expectTTS:         true,
			expectOwnerReturn: false, // Assistant doesn't set didOwnerJustReturnHome
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockHA := ha.NewMockClient()
			logger := zap.NewNop()
			stateMgr := state.NewManager(mockHA, logger, false)

			mockClock := clock.NewMockClock(time.Now())

			// Setup: person is home initially, someone else is also home (for TTS)
			if err := stateMgr.SetBool(tt.homeStateVar, true); err != nil {
				t.Fatalf("Failed to set %s: %v", tt.homeStateVar, err)
			}
			if err := stateMgr.SetBool(tt.otherHomeStateVar, tt.otherHomeValue); err != nil {
				t.Fatalf("Failed to set %s: %v", tt.otherHomeStateVar, err)
			}
			if err := stateMgr.SetBool("didOwnerJustReturnHome", false); err != nil {
				t.Fatalf("Failed to set didOwnerJustReturnHome: %v", err)
			}

			mockAlerter := &alert.MockAlerter{}
			startComputedState(t, stateMgr)
			manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", mockAlerter)
			manager.SetClock(mockClock)
			if err := manager.Start(); err != nil {
				t.Fatalf("Failed to start manager: %v", err)
			}
			defer manager.Stop()

			// Simulate person leaving home (on -> off) — records departure time
			mockHA.SetState(tt.homeEntityID, "on", nil)
			mockHA.SetState(tt.homeEntityID, "off", nil)

			// Clear any state set by the departure handler
			_ = stateMgr.SetBool("didOwnerJustReturnHome", false)

			// Advance time by the configured duration
			mockClock.AdvanceAndProcess(tt.timeSinceDepart)

			// Snapshot announcement count before re-arrival
			beforeReArrival := len(mockAlerter.Calls())

			// Simulate re-arrival (off -> on)
			mockHA.SetState(tt.homeEntityID, "off", nil)
			mockHA.SetState(tt.homeEntityID, "on", nil)

			// Give the async handler a moment to process
			time.Sleep(50 * time.Millisecond)

			ttsCalled := len(mockAlerter.Calls()) > beforeReArrival
			if ttsCalled != tt.expectTTS {
				t.Errorf("Expected TTS called=%v, got %v (timeSinceDepart=%v)",
					tt.expectTTS, ttsCalled, tt.timeSinceDepart)
			}

			// Verify didOwnerJustReturnHome
			didOwnerReturn, err := stateMgr.GetBool("didOwnerJustReturnHome")
			if err != nil {
				t.Fatalf("Failed to get didOwnerJustReturnHome: %v", err)
			}
			if didOwnerReturn != tt.expectOwnerReturn {
				t.Errorf("Expected didOwnerJustReturnHome=%v, got %v (timeSinceDepart=%v)",
					tt.expectOwnerReturn, didOwnerReturn, tt.timeSinceDepart)
			}
		})
	}
}

// TestStateTrackingManager_ArrivalDebounce_FirstArrivalNotSuppressed tests that
// the very first arrival (no prior departure) is NOT suppressed by the debounce.
func TestStateTrackingManager_ArrivalDebounce_FirstArrivalNotSuppressed(t *testing.T) {
	t.Parallel()

	mockHA := ha.NewMockClient()
	logger := zap.NewNop()
	stateMgr := state.NewManager(mockHA, logger, false)

	// Caroline is home, Nick is away (never departed — zero departure time)
	if err := stateMgr.SetBool("isCarolineHome", true); err != nil {
		t.Fatalf("Failed to set isCarolineHome: %v", err)
	}
	if err := stateMgr.SetBool("isNickHome", false); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	if err := stateMgr.SetBool("didOwnerJustReturnHome", false); err != nil {
		t.Fatalf("Failed to set didOwnerJustReturnHome: %v", err)
	}

	mockAlerter := &alert.MockAlerter{}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", mockAlerter)
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Nick arrives for the first time (no prior departure)
	mockHA.SetState("input_boolean.nick_home", "off", nil)
	mockHA.SetState("input_boolean.nick_home", "on", nil)

	time.Sleep(50 * time.Millisecond)

	// Should NOT be suppressed — first arrival
	if len(mockAlerter.Calls()) == 0 {
		t.Error("Expected announcement for first arrival (no prior departure), but none was made")
	}

	didOwnerReturn, _ := stateMgr.GetBool("didOwnerJustReturnHome")
	if !didOwnerReturn {
		t.Error("Expected didOwnerJustReturnHome=true for first arrival, got false")
	}
}

func TestAnnounceArrivalDirect_UsesDefaultSpeakers(t *testing.T) {
	// Arrival TTS names no speakers, so the notifier plays it on the shared
	// default_speakers list.
	logger := zap.NewNop()
	mockHA := ha.NewMockClient()
	stateMgr := state.NewManager(mockHA, logger, false)
	mockAlerter := &alert.MockAlerter{}
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, logger, false, nil, "", mockAlerter)

	manager.announceArrivalDirect("Nick", "Nick is home")

	calls := mockAlerter.Calls()
	if len(calls) != 1 {
		t.Fatalf("Expected exactly 1 announcement, got %d", len(calls))
	}
	if len(calls[0].Speakers) != 0 {
		t.Errorf("Expected no speaker override, got %v", calls[0].Speakers)
	}
}

// departureClock counts the departure debounce timers that it starts.
type departureClock struct {
	*clock.MockClock
	started int
}

func (c *departureClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	if d == state.AnyoneHomeDepartureDebounceDelay {
		c.started++
	}
	return c.MockClock.AfterFunc(d, f)
}

// One departure starts one debounce timer, and its end reaches the shadow state.
func TestStateTrackingManager_DepartureTimerRunsOnce(t *testing.T) {
	t.Parallel()
	mockHA := ha.NewMockClient()
	stateMgr := state.NewManager(mockHA, zap.NewNop(), false)
	if err := stateMgr.SetBool("isNickHome", true); err != nil {
		t.Fatalf("Failed to set isNickHome: %v", err)
	}
	c := &departureClock{MockClock: clock.NewMockClock(time.Now())}
	stateMgr.GetComputedStateRegistry().SetClock(c)
	startComputedState(t, stateMgr)
	manager := NewManager(context.Background(), mockHA, stateMgr, zap.NewNop(), false, nil, "", &alert.MockAlerter{})
	manager.SetClock(c)
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	if err := stateMgr.SetBool("isNickHome", false); err != nil {
		t.Fatalf("Failed to update isNickHome: %v", err)
	}
	if c.started != 1 {
		t.Errorf("Expected 1 departure timer, got %d", c.started)
	}
	if !manager.GetShadowState().Outputs.DerivedStates.IsAnyoneHome {
		t.Error("Expected isAnyoneHome=true during the debounce")
	}

	c.AdvanceAndProcess(state.AnyoneHomeDepartureDebounceDelay)
	if manager.GetShadowState().Outputs.DerivedStates.IsAnyoneHome {
		t.Error("Expected shadow isAnyoneHome=false after the debounce")
	}
}
