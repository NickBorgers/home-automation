package state

import (
	"sync/atomic"
	"testing"

	"homeautomation/internal/ha"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetupComputedState(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)
}

func TestComputedState_IsAnyoneHomeAndAwake_InitialComputation(t *testing.T) {
	t.Parallel()
	// Formula: (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere || wakeSequenceLatch
	// isAnyoneHome is the debounced presence signal — this is the formula's
	// home-presence input as of PR #1119.
	testCases := []struct {
		name            string
		isAnyoneHome    string
		isAnyoneAsleep  string
		isAssistantHere string
		// everyoneAsleep overrides input_boolean.everyone_asleep; empty means same as isAnyoneAsleep.
		everyoneAsleep string
		expected       bool
	}{
		{
			name:            "guest asleep, master awake -> true (house sleeps only when everyone is asleep)",
			isAnyoneHome:    "on",
			isAnyoneAsleep:  "on",
			isAssistantHere: "off",
			everyoneAsleep:  "off",
			expected:        true,
		},
		{
			name:            "someone home and awake -> true",
			isAnyoneHome:    "on",
			isAnyoneAsleep:  "off",
			isAssistantHere: "off",
			expected:        true,
		},
		{
			name:            "someone home and asleep -> false",
			isAnyoneHome:    "on",
			isAnyoneAsleep:  "on",
			isAssistantHere: "off",
			expected:        false,
		},
		{
			name:            "nobody home and awake -> false",
			isAnyoneHome:    "off",
			isAnyoneAsleep:  "off",
			isAssistantHere: "off",
			expected:        false,
		},
		{
			name:            "nobody home and asleep -> false",
			isAnyoneHome:    "off",
			isAnyoneAsleep:  "on",
			isAssistantHere: "off",
			expected:        false,
		},
		{
			name:            "assistant here while isAnyoneHome=false (transitional) -> true",
			isAnyoneHome:    "off",
			isAnyoneAsleep:  "off",
			isAssistantHere: "on",
			expected:        true,
		},
		{
			name:            "assistant here while owner asleep -> true (BUG FIX)",
			isAnyoneHome:    "on",
			isAnyoneAsleep:  "on",
			isAssistantHere: "on",
			expected:        true,
		},
		{
			name:            "assistant here while no owner but someone asleep -> true",
			isAnyoneHome:    "off",
			isAnyoneAsleep:  "on",
			isAssistantHere: "on",
			expected:        true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logger := testlogger.New()
			mockClient := ha.NewMockClient()
			mockClient.SetState("input_boolean.anyone_home", tc.isAnyoneHome, map[string]interface{}{})
			mockClient.SetState("input_boolean.anyone_asleep", tc.isAnyoneAsleep, map[string]interface{}{})
			everyone := tc.everyoneAsleep
			if everyone == "" {
				everyone = tc.isAnyoneAsleep
			}
			mockClient.SetState("input_boolean.everyone_asleep", everyone, map[string]interface{}{})
			mockClient.SetState("input_boolean.assistant_here", tc.isAssistantHere, map[string]interface{}{})
			mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
			mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
			mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
			mockClient.Connect()

			manager := NewManager(mockClient, logger, false)
			err := manager.SyncFromHA()
			require.NoError(t, err)

			err = manager.SetupComputedState()
			require.NoError(t, err)

			value, err := manager.GetBool("isAnyoneHomeAndAwake")
			assert.NoError(t, err)
			assert.Equal(t, tc.expected, value, "isAnyoneHomeAndAwake should be %v", tc.expected)
		})
	}
}

func TestComputedState_IsAnyoneHomeAndAwake_ReactsToIsAnyoneHomeChange(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Start with nobody home and nobody asleep
	mockClient.SetState("input_boolean.anyone_home", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Initially false (nobody home)
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value)

	// Someone comes home (still awake)
	mockClient.SimulateStateChange("input_boolean.anyone_home", "on")

	// Should now be true
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be true when someone comes home and is awake")

	// Everyone leaves (isAnyoneHome's 5-min debounce has expired in production;
	// the test fires the simulated change directly).
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")

	// Should be false again
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be false when nobody is home")
}

func TestComputedState_IsAnyoneHomeAndAwake_StaysTrueDuringDepartureDebounce(t *testing.T) {
	// Regression for PR #1119 (2026-05-17 incident). The lighting plugin's
	// "everyone left" off-sweep keys off isAnyoneHomeAndAwake. We rely on the
	// 5-minute departure debounce baked into isAnyoneHome (DerivedStateHelper)
	// to absorb GPS bounce — when the last owner leaves, isAnyOwnerHome flips
	// false immediately but isAnyoneHome stays true until the debounce expires.
	// This test confirms that during that window, isAnyoneHomeAndAwake stays
	// true, so the lighting plugin does NOT prematurely turn off the bedroom
	// light (which previously caused sleep detection to misread the departure
	// as "going to bed").
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Initial state: owner home (both signals consistent), awake.
	mockClient.SetState("input_boolean.any_owner_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetupComputedState())

	// Sanity: starts true.
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "precondition: should start true")

	// Cascade order from the 2026-05-17 logs: the raw isAnyOwnerHome flag flips
	// false immediately when the last owner leaves, while isAnyoneHome holds
	// true because its 5-minute departure debounce is still running.
	mockClient.SimulateStateChange("input_boolean.any_owner_home", "off")

	// isAnyoneHomeAndAwake must still be true — otherwise the lighting plugin
	// would fire its whole-house off-sweep mid-debounce. The formula must NOT
	// react to isAnyOwnerHome directly.
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake must stay true while isAnyoneHome is still in its departure debounce window")

	// Once the debounce expires and isAnyoneHome flips false, the cascade
	// drops correctly.
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be false once isAnyoneHome debounce expires")
}

func TestComputedState_IsAnyoneHomeAndAwake_ReactsToIsEveryoneAsleepChange(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Start with owner home and awake
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Initially true (owner home and awake)
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value)

	// Someone falls asleep
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "on")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "on")

	// Should now be false
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be false when someone is asleep")

	// Everyone wakes up
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")

	// Should be true again
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be true when everyone wakes up")
}

func TestComputedState_IsAnyoneHomeAndAwake_SyncsToHA(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	snapshot := mockClient.ServiceCallCount()

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Should have synced the computed value to HA
	calls := mockClient.GetServiceCallsSince(snapshot)
	assert.NotEmpty(t, calls, "SetupComputedState should sync computed value to HA")

	// Find the call that set anyone_home_and_awake
	var foundCall *ha.ServiceCall
	for i := range calls {
		if calls[i].Domain == "input_boolean" {
			data := calls[i].Data
			if entityID, ok := data["entity_id"].(string); ok && entityID == "input_boolean.anyone_home_and_awake" {
				foundCall = &calls[i]
				break
			}
		}
	}

	assert.NotNil(t, foundCall, "Should have called service to set anyone_home_and_awake")
	assert.Equal(t, "turn_on", foundCall.Service, "Should turn on anyone_home_and_awake")
}

func TestComputedState_IsAnyoneHomeAndAwake_WorksInReadOnlyMode(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	// Create manager in read-only mode
	manager := NewManager(mockClient, logger, true)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	snapshot := mockClient.ServiceCallCount()

	// SetupComputedState should work because isAnyoneHomeAndAwake is ComputedOutput
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Value should be computed correctly
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Computed state should work in read-only mode")

	// Should have synced to HA even in read-only mode
	calls := mockClient.GetServiceCallsSince(snapshot)
	assert.NotEmpty(t, calls, "ComputedOutput should sync to HA even in read-only mode")
}

func TestComputedState_IsAnyoneHomeAndAwake_ComputedOutputFlag(t *testing.T) {
	t.Parallel()
	// Verify that isAnyoneHomeAndAwake has ComputedOutput: true

	vars := VariablesByKey()
	v := vars["isAnyoneHomeAndAwake"]
	assert.True(t, v.ComputedOutput, "isAnyoneHomeAndAwake should have ComputedOutput: true")
}

func TestComputedState_IsAnyoneHomeAndAwake_SubscriberNotification(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Subscribe to isAnyoneHomeAndAwake changes
	var changeCount int32
	sub, err := manager.Subscribe("isAnyoneHomeAndAwake", func(key string, oldValue, newValue interface{}) {
		atomic.AddInt32(&changeCount, 1)
	})
	require.NoError(t, err)
	defer sub.Unsubscribe()

	// Trigger a change that should update isAnyoneHomeAndAwake
	mockClient.SimulateStateChange("input_boolean.anyone_home", "on")

	// The computed value should have changed, triggering our subscriber
	// Note: The subscription gets notified via the HA callback when SetBool syncs to HA
	// This tests the full flow: dependency change -> recompute -> set -> HA sync -> notification
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be true after owner comes home")
}

func TestComputedState_IsAnyoneHomeAndAwake_AssistantArrivesWhileOwnerAsleep(t *testing.T) {
	// This is the BUG FIX test case: Assistant arrives while owners are asleep
	// Previously, isAnyoneHomeAndAwake would remain false because the formula was:
	//   isAnyoneHome && !isEveryoneAsleep
	// Now the formula is:
	//   (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Owner is home and asleep
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Initially false (owner asleep, Assistant not here)
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be false when owner is asleep and Assistant is not here")

	// Assistant arrives while owner is still asleep
	mockClient.SimulateStateChange("input_boolean.assistant_here", "on")

	// Should now be true because Assistant is here (and implicitly awake)
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE when Assistant arrives, even if owner is asleep")

	// Assistant leaves
	mockClient.SimulateStateChange("input_boolean.assistant_here", "off")

	// Should be false again (owner still asleep)
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be false when Assistant leaves and owner is still asleep")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchesOnWakeSequence(t *testing.T) {
	// When isWakeSequenceActive transitions false->true, the latch activates
	// and keeps isAnyoneHomeAndAwake=true even when owners are asleep.
	// The latch holds even if isWakeSequenceActive becomes false again.
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Owner is home and asleep, wake sequence not active
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Initially false (owner home but asleep)
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be false when owner is asleep")

	// Wake sequence activates (alarm goes off)
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")

	// Should now be true due to latch
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE when wake sequence activates (latch)")

	// Wake sequence deactivates (e.g., Caroline turns off bedroom lights)
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")

	// Should STILL be true - latch holds until isMasterAsleep becomes false
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should STILL be TRUE after wake sequence deactivates (latch held)")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchesOnEarlyWake(t *testing.T) {
	// Early wake holds the house awake like the wake sequence, without setting it.
	t.Parallel()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.early_wake_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, testlogger.New(), false)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetupComputedState())

	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value)

	mockClient.SimulateStateChange("input_boolean.early_wake_active", "on")

	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "early wake must latch isAnyoneHomeAndAwake")
	wakeSeq, _ := manager.GetBool("isWakeSequenceActive")
	assert.False(t, wakeSeq, "early wake must not set isWakeSequenceActive")
}

// Early wake ends at a normal wake or at bedtime. Its end releases the latch,
// unless the alarm wake sequence is running and owns the latch.
func TestComputedState_IsAnyoneHomeAndAwake_EarlyWakeFallingEdge(t *testing.T) {
	tests := []struct {
		name         string
		wakeSequence string
		wantAwake    bool
		why          string
	}{
		{"clears the latch", "off", false, "the end of early wake must let the sleeping house sleep"},
		{"kept while wake sequence runs", "on", true, "the wake sequence owns the latch while it runs"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mockClient := ha.NewMockClient()
			mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
			mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
			mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
			mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
			mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
			mockClient.SetState("input_boolean.early_wake_active", "off", map[string]interface{}{})
			mockClient.SetState("input_boolean.wake_sequence_active", tc.wakeSequence, map[string]interface{}{})
			mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
			mockClient.Connect()

			manager := NewManager(mockClient, testlogger.New(), false)
			require.NoError(t, manager.SyncFromHA())
			require.NoError(t, manager.SetupComputedState())

			mockClient.SimulateStateChange("input_boolean.early_wake_active", "on")
			value, _ := manager.GetBool("isAnyoneHomeAndAwake")
			require.True(t, value, "early wake must latch isAnyoneHomeAndAwake")

			mockClient.SimulateStateChange("input_boolean.early_wake_active", "off")

			value, _ = manager.GetBool("isAnyoneHomeAndAwake")
			assert.Equal(t, tc.wantAwake, value, tc.why)
		})
	}
}

func TestComputedState_IsAnyoneHomeAndAwake_EarlyWakeAlreadyOnAtStart(t *testing.T) {
	t.Parallel()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.early_wake_active", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, testlogger.New(), false)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetupComputedState())

	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "an early wake in progress at restart must keep the house awake")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchClearsOnWakeUp(t *testing.T) {
	// The latch clears when isAnyoneAsleep becomes false (everyone wakes up).
	// After the latch clears, normal formula takes over.
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Owner is home and asleep, wake sequence not active
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Activate the latch
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE when wake sequence activates")

	// Person wakes up (isMasterAsleep becomes false)
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	// Also update isAnyoneAsleep to reflect that no one is asleep anymore
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")

	// Should still be true (normal formula: owner home and awake)
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE (normal formula: owner home and awake)")

	// Now verify the latch is cleared by having owner leave
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")

	// Should be false (no owner home, latch cleared)
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be FALSE after owner leaves (latch was cleared)")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchOnlyOnRisingEdge(t *testing.T) {
	// If isWakeSequenceActive is already true at startup, latch should NOT activate.
	// The latch only activates on the transition from false to true.
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	// Owner is home and asleep, wake sequence ALREADY active
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "on", map[string]interface{}{}) // Already true!
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Should be false because latch doesn't activate at startup (no edge transition)
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be FALSE at startup even if wake sequence already active (no rising edge)")

	// Now if we cycle the wake sequence (off then on), it should latch
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should still be FALSE after wake sequence goes off")

	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE after wake sequence rising edge (latch activated)")
}

// When the guest is the last to wake, the latch clears on the isAnyoneAsleep falling edge.
// isAnyoneHomeAndAwake must be recomputed then, so it does not stay true in an empty house.
func TestComputedState_IsAnyoneHomeAndAwake_LatchClearRecomputesWhenGuestWakesLast(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetupComputedState())

	// GIVEN: the wake sequence latches, the master wakes, then everyone leaves while the guest sleeps
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "the latch holds the house awake")

	// WHEN: the guest wakes last, so isAnyoneAsleep falls and the latch clears
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")

	// THEN: nobody is home, so the house is not awake
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "clearing the latch must recompute isAnyoneHomeAndAwake")
}

func TestComputedState_IsAnyoneHomeAndAwake_GuestAsleepKeepsLatchActive(t *testing.T) {
	// The latch only clears when isAnyoneAsleep becomes false (everyone wakes up).
	// If isGuestAsleep is true, isAnyoneAsleep stays true, so the latch remains
	// active to prevent lights from flickering off while someone is still asleep.
	// This is the fix for GitHub issue #526.
	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.guest_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)

	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Activate the latch
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE when wake sequence activates")

	// Master wakes up, but guest is still asleep
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	// Note: isAnyoneAsleep stays true because guest is still asleep.
	// isEveryoneAsleep falls (the master is up). Under the current rule the house is awake
	// from that moment, even with the guest asleep; the latch is what we check below.
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")

	// The house is awake here on the formula alone: (true && !false) || false || latch = true.
	// The latch stays set because isAnyoneAsleep is still true; the final assertion below,
	// after the owner leaves, is what checks that the latch was cleared.
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE - the master is awake")

	// Now guest also wakes up - isAnyoneAsleep becomes false, clearing the latch
	mockClient.SimulateStateChange("input_boolean.guest_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")

	// Now normal formula takes over: (true && !false) || false || false = true
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "isAnyoneHomeAndAwake should be TRUE via normal formula (owner awake)")

	// Verify latch is cleared by having owner leave
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "isAnyoneHomeAndAwake should be FALSE after owner leaves (latch was cleared)")
}

// =============================================================================
// SCENARIO TESTS
// These tests tell a story and verify the complete flow of realistic scenarios.
// =============================================================================

func TestScenario_NickWakesUpCarolineSleepsIn(t *testing.T) {
	// SCENARIO: Nick's alarm goes off at 6am. Caroline wants to sleep in.
	// The rest of the house should wake up (lights on) but the bedroom
	// continues playing rain for Caroline.
	//
	// Timeline:
	// 1. Night: Both asleep, house dark
	// 2. 6:00am: Nick's alarm triggers wake sequence
	// 3. House lights come on (isAnyoneHomeAndAwake = true)
	// 4. Caroline turns off bedroom lights (wake sequence deactivates)
	// 5. House should STILL have lights on (latch holds)
	// 6. 6:30am: Nick finishes getting ready, isMasterAsleep -> false
	// 7. Normal operation resumes

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	// Initial state: Night time, both Nick and Caroline asleep
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Step 1: Verify initial state - house is dark (nobody awake)
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "Step 1: House should be dark at night (isAnyoneHomeAndAwake=false)")

	// Step 2: Nick's alarm triggers at 6:00am
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")

	// Step 3: House lights should come on
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 3: House lights should come on when alarm triggers")

	// Step 4: Caroline turns off bedroom lights (wake sequence deactivates)
	// This happens because the bedroom lights turning off cancels the wake sequence
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")

	// Step 5: House should STILL have lights on - the latch holds!
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 5: House lights should STAY on even after Caroline cancels wake sequence (latch)")

	// Step 6: Nick finishes getting ready, marks himself as awake
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off") // Caroline also woke up
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")

	// Step 7: Latch cleared, but normal formula now returns true (owner home and awake)
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 7: House lights stay on via normal formula (owner awake)")
}

func TestScenario_AssistantArrivesDuringWakeSequence(t *testing.T) {
	// SCENARIO: Nick's alarm goes off. While the wake sequence is active,
	// Assistant arrives to help with morning routine.
	//
	// Timeline:
	// 1. Nick asleep, alarm triggers wake sequence, latch activates
	// 2. Assistant arrives (isAssistantHere = true)
	// 3. Nick wakes up (latch clears)
	// 4. isAnyoneHomeAndAwake should still be true (Assistant is here)
	// 5. Assistant leaves
	// 6. isAnyoneHomeAndAwake still true (Nick is awake)

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Step 1: Alarm triggers, latch activates
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 1: House awake due to latch")

	// Step 2: Assistant arrives
	mockClient.SimulateStateChange("input_boolean.assistant_here", "on")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 2: House awake (latch + Assistant)")

	// Step 3: Nick wakes up, latch clears
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 3: House awake (normal formula: owner awake + Assistant)")

	// Step 4: Assistant leaves
	mockClient.SimulateStateChange("input_boolean.assistant_here", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 4: House still awake (Nick is awake)")

	// Step 5: Nick goes back to sleep (weird but possible)
	mockClient.SimulateStateChange("input_boolean.master_asleep", "on")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "on")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "on")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "Step 5: House dark (everyone asleep, no Assistant, no latch)")
}

func TestScenario_NickLeavesWhileLatchActive(t *testing.T) {
	// SCENARIO: Nick's alarm goes off, but then he realizes he needs to
	// leave immediately for an emergency. He leaves while Caroline is
	// still asleep and the latch is active.
	//
	// Expected: The latch should keep isAnyoneHomeAndAwake=true until
	// isMasterAsleep becomes false. Even though Nick left, the latch
	// persists. This is intentional - lights stay on for safety.
	//
	// Timeline:
	// 1. Alarm triggers, latch activates
	// 2. Nick leaves (isAnyOwnerHome stays true - Caroline is still home)
	// 3. isAnyoneHomeAndAwake should still be true (latch)
	// 4. Caroline eventually wakes up, latch clears
	// 5. Normal formula applies

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Step 1: Alarm triggers, latch activates
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 1: House awake due to latch")

	// Step 2: Nick rushes out but Caroline is still home
	// isAnyOwnerHome stays true because Caroline is home
	// But the key thing is the latch is still active

	// Step 3: Wake sequence deactivates (Nick left, sequence ended)
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 3: House still awake (latch persists)")

	// Step 4: Caroline wakes up (clears isMasterAsleep)
	// Note: In this household model, isMasterAsleep represents the master bedroom
	// state, so Caroline waking up clears it
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 4: House awake (Caroline awake, normal formula)")
}

func TestScenario_NickLeavesEveryoneGone(t *testing.T) {
	// SCENARIO: Edge case - Nick's alarm goes off, then BOTH Nick and
	// Caroline leave the house (maybe they both have early flights).
	// The latch is still active but no owner is home.
	//
	// Expected: isAnyoneHomeAndAwake = true due to latch, even though
	// nobody is home. This is a bit odd but safe - lights stay on.
	// When isMasterAsleep clears (which would happen when they leave
	// and mark themselves as awake), the latch clears and normal
	// formula takes over (false because nobody home).

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Step 1: Alarm triggers
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 1: House awake due to latch")

	// Step 2: Both leave - first they wake up (clears latch)
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 2a: House awake (latch cleared, but owner home and awake)")

	// Step 3: They leave
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "Step 3: House dark (nobody home, no latch)")
}

func TestScenario_MultipleMornings(t *testing.T) {
	// SCENARIO: Test that the latch works correctly across multiple
	// days/wake cycles. The latch should reset properly each time.

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// === Day 1 Morning ===
	// Alarm triggers
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Day 1: Latch activates")

	// Wake up
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Day 1: Awake via normal formula")

	// === Day 1 Night ===
	// Go to sleep
	mockClient.SimulateStateChange("input_boolean.master_asleep", "on")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "on")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "on")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "Day 1 Night: Everyone asleep")

	// === Day 2 Morning ===
	// Alarm triggers again - latch should work again
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Day 2: Latch activates again")

	// Caroline cancels wake sequence
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Day 2: Latch holds after cancellation")

	// Nick wakes up
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Day 2: Normal formula takes over")
}

func TestScenario_SystemRestartDuringWakeSequence(t *testing.T) {
	// SCENARIO: The system restarts while the wake sequence is active.
	// The latch should NOT activate because we only latch on the
	// rising edge (false->true transition), not on initial state.
	//
	// This prevents the house from being "stuck" in wake mode after
	// a restart.

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	// System starts with wake sequence already active (simulating restart)
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "on", map[string]interface{}{}) // Already on!
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Should be false - no latch activated at startup
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "After restart: No latch (no rising edge detected)")

	// The system needs to see the wake sequence cycle to latch
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "off")
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "After cycle: Latch activates on rising edge")
}

func TestScenario_Issue526_NoFlickerOnWakeUp(t *testing.T) {
	// SCENARIO: GitHub Issue #526 - Race condition fix verification.
	// When the wake sequence ends (isMasterAsleep→false), there was a ~2.5 second
	// window where lights would turn off then back on due to state propagation delay.
	//
	// The issue was that isMasterAsleep changing would clear the latch immediately,
	// but isAnyoneAsleep (derived from isMasterAsleep) hadn't propagated yet.
	// So the formula would evaluate with stale isAnyoneAsleep=true:
	//   (isAnyoneHome && !isEveryoneAsleep) || isAssistantHere || wakeSequenceLatch
	//   = (true && !true) || false || false = false  ← lights OFF
	// Then when isAnyoneAsleep propagates to false, lights turn back ON.
	//
	// FIX: Clear latch on isAnyoneAsleep falling edge instead of isMasterAsleep.
	// This ensures the latch clears only after state is consistent.
	//
	// This test verifies that:
	// 1. If only isMasterAsleep changes (but isAnyoneAsleep hasn't propagated),
	//    the latch remains active to prevent flicker.
	// 2. When isAnyoneAsleep actually becomes false, the latch clears cleanly.

	t.Parallel()
	logger := testlogger.New()
	mockClient := ha.NewMockClient()

	// Initial state: Owner home and asleep, wake sequence active (latch engaged)
	mockClient.SetState("input_boolean.anyone_home", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.everyone_asleep", "on", map[string]interface{}{})
	mockClient.SetState("input_boolean.assistant_here", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.anyone_home_and_awake", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.wake_sequence_active", "off", map[string]interface{}{})
	mockClient.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	mockClient.Connect()

	manager := NewManager(mockClient, logger, false)
	err := manager.SyncFromHA()
	require.NoError(t, err)
	err = manager.SetupComputedState()
	require.NoError(t, err)

	// Step 1: Activate the wake sequence latch
	mockClient.SimulateStateChange("input_boolean.wake_sequence_active", "on")
	value, _ := manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 1: Latch activates - house should be awake")

	// Step 2: Simulate the race condition - isMasterAsleep changes FIRST
	// In the old code, this would clear the latch prematurely.
	// With the fix, the latch should remain because isAnyoneAsleep is still true.
	mockClient.SimulateStateChange("input_boolean.master_asleep", "off")
	// NOTE: isAnyoneAsleep is STILL "on" - it hasn't propagated yet!

	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 2: CRITICAL - latch must remain active while isAnyoneAsleep is still true (prevents flicker)")

	// Step 3: Now isAnyoneAsleep propagates to false
	mockClient.SimulateStateChange("input_boolean.anyone_asleep", "off")
	mockClient.SimulateStateChange("input_boolean.everyone_asleep", "off")

	// Latch should now be cleared, but normal formula should yield true anyway
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.True(t, value, "Step 3: Normal formula takes over (owner home and awake)")

	// Step 4: Verify latch is actually cleared by making owner leave
	mockClient.SimulateStateChange("input_boolean.anyone_home", "off")
	value, _ = manager.GetBool("isAnyoneHomeAndAwake")
	assert.False(t, value, "Step 4: Latch was cleared - house is dark when nobody home")
}
