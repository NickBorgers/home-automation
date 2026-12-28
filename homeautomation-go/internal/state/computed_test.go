package state

import (
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// computedEnv drives the production computed state from its raw inputs only.
type computedEnv struct {
	t       *testing.T
	client  *ha.MockClient
	manager *Manager
	clock   *clock.MockClock
}

// newComputedEnv starts computed state with the named input_booleans on and all others off.
func newComputedEnv(t *testing.T, readOnly bool, on ...string) *computedEnv {
	t.Helper()
	client := ha.NewMockClient()
	for _, v := range AllVariables {
		if v.Type == TypeBool && v.EntityID != "" {
			client.SetState(v.EntityID, "off", map[string]interface{}{})
		}
	}
	for _, name := range on {
		client.SetState("input_boolean."+name, "on", map[string]interface{}{})
	}
	require.NoError(t, client.Connect())

	manager := NewManager(client, testlogger.New(), readOnly)
	require.NoError(t, manager.SyncFromHA())
	mockClock := clock.NewMockClock(time.Date(2026, 4, 15, 4, 10, 3, 0, time.UTC))
	manager.GetComputedStateRegistry().SetClock(mockClock)
	require.NoError(t, manager.SetupComputedStateV2())
	t.Cleanup(manager.StopComputedState)
	return &computedEnv{t: t, client: client, manager: manager, clock: mockClock}
}

func (e *computedEnv) set(name, value string) {
	e.client.SimulateStateChange("input_boolean."+name, value)
}

// departNick makes Nick leave and lets the departure debounce expire.
func (e *computedEnv) departNick() {
	e.set("nick_home", "off")
	e.clock.AdvanceAndProcess(AnyoneHomeDepartureDebounceDelay)
}

func (e *computedEnv) assertAwake(want bool, msg string) {
	e.t.Helper()
	value, err := e.manager.GetBool("isAnyoneHomeAndAwake")
	require.NoError(e.t, err)
	assert.Equal(e.t, want, value, msg)
}

func TestComputedState_IsAnyoneHomeAndAwake_InitialComputation(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name     string
		on       []string
		expected bool
	}{
		{"guest asleep, master awake", []string{"nick_home", "have_guests", "guest_asleep"}, true},
		{"master asleep, guest awake", []string{"nick_home", "have_guests", "master_asleep"}, true},
		{"master and guest asleep", []string{"nick_home", "have_guests", "master_asleep", "guest_asleep"}, false},
		{"someone home and awake", []string{"nick_home"}, true},
		{"someone home and asleep", []string{"nick_home", "master_asleep"}, false},
		{"nobody home and awake", nil, false},
		{"nobody home and asleep", []string{"master_asleep"}, false},
		{"assistant alone", []string{"assistant_here"}, true},
		{"assistant here while owner asleep", []string{"nick_home", "master_asleep", "assistant_here"}, true},
		{"assistant here, no owner, someone asleep", []string{"master_asleep", "assistant_here"}, true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newComputedEnv(t, false, tc.on...).assertAwake(tc.expected, tc.name)
		})
	}
}

func TestComputedState_IsAnyoneHomeAndAwake_ReactsToPresenceChange(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false)
	env.assertAwake(false, "nobody home")

	env.set("nick_home", "on")
	env.assertAwake(true, "someone came home awake")

	env.departNick()
	env.assertAwake(false, "nobody home after the departure debounce")
}

func TestComputedState_IsAnyoneHomeAndAwake_StaysTrueDuringDepartureDebounce(t *testing.T) {
	// Regression for PR #1119 (2026-05-17 incident). The lighting plugin's "everyone left"
	// off-sweep keys off isAnyoneHomeAndAwake. It must wait out the departure debounce, or
	// sleep detection misreads the departure as "going to bed".
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home")
	env.assertAwake(true, "precondition")

	env.set("nick_home", "off")
	owner, err := env.manager.GetBool("isAnyOwnerHome")
	require.NoError(t, err)
	assert.False(t, owner, "isAnyOwnerHome is not debounced")

	env.clock.AdvanceAndProcess(AnyoneHomeDepartureDebounceDelay - time.Second)
	env.assertAwake(true, "must stay true inside the debounce window")

	env.clock.AdvanceAndProcess(time.Second)
	env.assertAwake(false, "must drop when the debounce expires")
}

func TestComputedState_IsAnyoneHomeAndAwake_ReactsToSleepChange(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home")
	env.assertAwake(true, "owner home and awake")

	env.set("master_asleep", "on")
	env.assertAwake(false, "owner asleep")

	env.set("master_asleep", "off")
	env.assertAwake(true, "owner awake again")
}

func TestComputedState_IsAnyoneHomeAndAwake_SyncsToHA(t *testing.T) {
	t.Parallel()
	for name, readOnly := range map[string]bool{"read-write": false, "read-only": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newComputedEnv(t, readOnly, "nick_home")
			env.assertAwake(true, "computed in both modes")

			var services []string
			for _, call := range env.client.GetServiceCalls() {
				if call.Data["entity_id"] == "input_boolean.anyone_home_and_awake" {
					services = append(services, call.Service)
				}
			}
			assert.Equal(t, []string{"turn_on"}, services, "a computed output is written to HA in both modes")
		})
	}
}

func TestComputedState_IsAnyoneHomeAndAwake_ComputedOutputFlag(t *testing.T) {
	t.Parallel()
	assert.True(t, VariablesByKey()["isAnyoneHomeAndAwake"].ComputedOutput)
}

func TestComputedState_IsAnyoneHomeAndAwake_SubscriberNotification(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false)
	var changes []interface{}
	sub, err := env.manager.Subscribe("isAnyoneHomeAndAwake", func(_ string, _, newValue interface{}) {
		changes = append(changes, newValue)
	})
	require.NoError(t, err)
	defer sub.Unsubscribe()

	env.set("nick_home", "on")
	assert.Equal(t, []interface{}{true}, changes, "one arrival notifies subscribers once")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchesOnWakeSequence(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep")
	env.assertAwake(false, "owner asleep")

	env.set("wake_sequence_active", "on")
	env.assertAwake(true, "the wake sequence latches")

	env.set("wake_sequence_active", "off")
	env.assertAwake(true, "the latch holds after the wake sequence ends")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchesOnEarlyWake(t *testing.T) {
	// Early wake holds the house awake like the wake sequence, without setting it.
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep")
	env.assertAwake(false, "owner asleep")

	env.set("early_wake_active", "on")
	env.assertAwake(true, "early wake latches")
	wakeSeq, err := env.manager.GetBool("isWakeSequenceActive")
	require.NoError(t, err)
	assert.False(t, wakeSeq, "early wake must not set isWakeSequenceActive")
}

// Early wake ends at a normal wake or at bedtime. Its end releases the latch,
// unless the alarm wake sequence is running and owns the latch.
func TestComputedState_IsAnyoneHomeAndAwake_EarlyWakeFallingEdge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		on        []string
		wantAwake bool
	}{
		{"clears the latch", []string{"nick_home", "master_asleep"}, false},
		{"kept while wake sequence runs", []string{"nick_home", "master_asleep", "wake_sequence_active"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newComputedEnv(t, false, tc.on...)
			env.set("early_wake_active", "on")
			env.assertAwake(true, "early wake latches")

			env.set("early_wake_active", "off")
			env.assertAwake(tc.wantAwake, tc.name)
		})
	}
}

func TestComputedState_IsAnyoneHomeAndAwake_EarlyWakeAlreadyOnAtStart(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep", "early_wake_active")
	env.assertAwake(true, "an early wake in progress at restart must keep the house awake")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchClearsOnWakeUp(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep")
	env.set("wake_sequence_active", "on")
	env.assertAwake(true, "the wake sequence latches")

	env.set("master_asleep", "off")
	env.assertAwake(true, "owner home and awake")

	env.departNick()
	env.assertAwake(false, "the latch was cleared, so an empty house is not awake")
}

func TestComputedState_IsAnyoneHomeAndAwake_LatchOnlyOnRisingEdge(t *testing.T) {
	// A restart during a wake sequence must not leave the house stuck in wake mode.
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep", "wake_sequence_active")
	env.assertAwake(false, "no rising edge at startup, so no latch")

	env.set("wake_sequence_active", "off")
	env.assertAwake(false, "a falling edge does not latch")

	env.set("wake_sequence_active", "on")
	env.assertAwake(true, "a rising edge latches")
}

// When the guest is the last to wake, the latch clears on the isAnyoneAsleep falling edge.
// isAnyoneHomeAndAwake must be recomputed then, so it does not stay true in an empty house.
// Until then the latch holds (issue #526).
func TestComputedState_IsAnyoneHomeAndAwake_LatchClearRecomputesWhenGuestWakesLast(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "have_guests", "master_asleep", "guest_asleep")
	env.set("wake_sequence_active", "on")
	env.set("master_asleep", "off")
	assert.True(t, env.manager.GetWakeSequenceLatch().IsActive(), "the latch holds while the guest sleeps")

	env.departNick()
	env.assertAwake(true, "the latch holds the house awake")

	env.set("guest_asleep", "off")
	env.assertAwake(false, "clearing the latch must recompute isAnyoneHomeAndAwake")
}

func TestScenario_NickWakesUpCarolineSleepsIn(t *testing.T) {
	// Nick's alarm wakes the house. Caroline cancels the wake sequence and sleeps in.
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "caroline_home", "master_asleep")
	env.assertAwake(false, "house dark at night")

	env.set("wake_sequence_active", "on")
	env.assertAwake(true, "house lights come on with the alarm")

	env.set("wake_sequence_active", "off")
	env.assertAwake(true, "house lights stay on after Caroline cancels the wake sequence")

	env.set("master_asleep", "off")
	env.assertAwake(true, "owner awake")
}

func TestScenario_AssistantArrivesDuringWakeSequence(t *testing.T) {
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep")
	env.set("wake_sequence_active", "on")
	env.assertAwake(true, "latch")

	env.set("assistant_here", "on")
	env.assertAwake(true, "latch and assistant")

	env.set("master_asleep", "off")
	env.assertAwake(true, "owner awake and assistant")

	env.set("assistant_here", "off")
	env.assertAwake(true, "owner awake")

	env.set("master_asleep", "on")
	env.assertAwake(false, "owner asleep, no assistant, no latch")
}

func TestScenario_NickLeavesWhileLatchActive(t *testing.T) {
	// Nick leaves during the wake sequence. Caroline still sleeps, and the latch holds.
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "caroline_home", "master_asleep")
	env.set("wake_sequence_active", "on")

	env.departNick()
	env.set("wake_sequence_active", "off")
	env.assertAwake(true, "the latch persists")

	env.set("master_asleep", "off")
	env.assertAwake(true, "Caroline awake")
}

func TestScenario_MultipleMornings(t *testing.T) {
	// The latch must reset between wake cycles.
	t.Parallel()
	env := newComputedEnv(t, false, "nick_home", "master_asleep")
	for day := 1; day <= 2; day++ {
		env.set("wake_sequence_active", "on")
		env.assertAwake(true, "the alarm latches")
		env.set("wake_sequence_active", "off")
		env.assertAwake(true, "the latch holds")
		env.set("master_asleep", "off")
		env.assertAwake(true, "owner awake")
		env.set("master_asleep", "on")
		env.assertAwake(false, "owner asleep at night")
	}
}

func TestScenario_Issue526_NoFlickerOnWakeUp(t *testing.T) {
	// INVARIANT: isAnyoneHomeAndAwake must never read false while the master wakes with the latch on.
	// A dip re-triggers every subscriber, such as the lights in the common areas.
	t.Parallel()
	for _, latchedBy := range []string{"wake_sequence_active", "early_wake_active"} {
		t.Run(latchedBy, func(t *testing.T) {
			t.Parallel()
			// GIVEN: the master sleeps and the latch holds the house awake
			env := newComputedEnv(t, false, "nick_home", "master_asleep")
			env.set(latchedBy, "on")
			env.assertAwake(true, "the latch holds")

			var changes []interface{}
			_, err := env.manager.Subscribe("isAnyoneHomeAndAwake", func(_ string, _, newValue interface{}) {
				changes = append(changes, newValue)
			})
			require.NoError(t, err)
			for _, key := range []string{"isAnyoneAsleep", "isEveryoneAsleep", "isMasterAsleep"} {
				_, err := env.manager.Subscribe(key, func(key string, _, _ interface{}) {
					env.assertAwake(true, "seen by a subscriber of "+key)
				})
				require.NoError(t, err)
			}
			// The early wake plugin ends early wake as soon as nobody is asleep.
			_, err = env.manager.Subscribe("isAnyoneAsleep", func(_ string, _, newValue interface{}) {
				if newValue == false {
					assert.NoError(t, env.manager.SetBool("isEarlyWakeActive", false))
				}
			})
			require.NoError(t, err)

			// WHEN: the master wakes
			env.set("master_asleep", "off")

			// THEN: the house stayed awake throughout, and the latch let go
			env.assertAwake(true, "owner home and awake")
			assert.Empty(t, changes, "isAnyoneHomeAndAwake must not change while the owner wakes up")
			assert.False(t, env.manager.GetWakeSequenceLatch().IsActive(), "the latch must clear")
		})
	}
}
