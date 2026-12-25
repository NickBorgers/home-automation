package integration

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/statetracking"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/require"
)

// ============================================================================
// Guest Asleep, Inferred From Empty Rooms
//
// User story:
//   "Our guests stayed up after we went to bed, and nobody marked them asleep.
//    The house stayed awake all night. When we are asleep and the rooms a guest
//    would sit in have been empty for a while, the house should work out that
//    the guest went to bed too."
//
// The area names here ("den", "galley") are made-up examples.
//
// INVARIANTS:
//   - The guest is never inferred asleep while a watched area holds a person.
//   - The guest is never inferred asleep while a watched area is not known
//     (its cameras are offline, or room presence never published it).
//   - The guest is never inferred asleep while the primary bedroom is awake.
//   - The areas must stay empty for the whole empty_for time. A visit starts
//     the count again.
// ============================================================================

const guestInferEmptyFor = 20 * time.Minute

// guestInferScenario runs statetracking with the empty-rooms rule on a mock clock.
type guestInferScenario struct {
	t        *testing.T
	server   *MockHAServer
	manager  *state.Manager
	tracking *statetracking.Manager
	hub      *occupancy.Hub
	clock    *clock.MockClock
}

func setupGuestInferScenario(t *testing.T) (*guestInferScenario, func()) {
	t.Helper()
	server, client, manager, baseCleanup := setupTest(t)
	require.NoError(t, manager.SetupComputedStateV2())

	server.SetState("input_boolean.nick_home", "on", nil)
	waitForBoolState(t, manager, "isNickHome", true)

	s := &guestInferScenario{
		t:       t,
		server:  server,
		manager: manager,
		hub:     occupancy.NewHub(),
		clock:   clock.NewMockClock(time.Now()),
	}
	s.tracking = statetracking.NewManager(context.Background(), client, manager, testlogger.New(),
		false, nil, "", &alert.MockAlerter{})
	s.tracking.SetClock(s.clock)
	s.tracking.SetGuestAsleepWhenEmpty(s.hub, []string{"den", "galley"}, guestInferEmptyFor)
	require.NoError(t, s.tracking.Start())
	waitForProcessing(t, manager)

	return s, func() {
		s.tracking.Stop()
		baseCleanup()
	}
}

// publish sets the two watched areas. Every other state of the area is zero.
func (s *guestInferScenario) publish(den, galley occupancy.Status) {
	s.hub.Publish(map[string]occupancy.Status{"den": den, "galley": galley})
}

// waitCounting waits until the empty-rooms count is running or stopped.
func (s *guestInferScenario) waitCounting(want bool, msg string) {
	s.t.Helper()
	require.Eventually(s.t, func() bool {
		return s.tracking.GetShadowState().Outputs.TimerStates.GuestAsleepInferenceActive == want
	}, 2*time.Second, 5*time.Millisecond, msg)
}

// guestsHereHostsAsleep sets guests present and the primary bedroom asleep.
func (s *guestInferScenario) guestsHereHostsAsleep() {
	s.t.Helper()
	s.server.SetState("input_boolean.have_guests", "on", nil)
	waitForBoolState(s.t, s.manager, "isHaveGuests", true)
	s.server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(s.t, s.manager, "isMasterAsleep", true)
	waitForProcessing(s.t, s.manager)
}

var (
	areaEmpty    = occupancy.Status{Seen: true}
	areaOccupied = occupancy.Status{Seen: true, Occupied: true}
	areaUnknown  = occupancy.Status{Unknown: true}
)

func TestScenario_GuestAsleepInferred_GuestStaysUpThenGoesToBed(t *testing.T) {
	t.Parallel()
	s, cleanup := setupGuestInferScenario(t)
	defer cleanup()

	t.Log("GIVEN: guests are here, and a guest sits in the den")
	s.publish(areaOccupied, areaEmpty)

	t.Log("WHEN: the primary bedroom goes to sleep")
	s.guestsHereHostsAsleep()

	t.Log("THEN: the guest does not count as asleep, however long they stay up")
	s.clock.Advance(3 * guestInferEmptyFor)
	requireStaysFalse(t, s.manager, "isGuestAsleep", "a guest is still in the den")
	requireStaysFalse(t, s.manager, "isEveryoneAsleep", "a guest is still in the den")

	t.Log("WHEN: the guest leaves the den, and the rooms stay empty for most of the wait")
	s.publish(areaEmpty, areaEmpty)
	s.waitCounting(true, "empty rooms must start the count")
	s.clock.Advance(guestInferEmptyFor - time.Minute)

	t.Log("THEN: the guest does not count as asleep yet")
	requireStaysFalse(t, s.manager, "isGuestAsleep", "the rooms were not empty long enough")

	t.Log("WHEN: the guest comes back to the galley for a glass of water, then leaves")
	s.publish(areaEmpty, areaOccupied)
	s.waitCounting(false, "a person in a watched area must stop the count")
	s.publish(areaEmpty, areaEmpty)
	s.waitCounting(true, "empty rooms must start the count again")

	t.Log("THEN: the count starts again from zero")
	s.clock.Advance(guestInferEmptyFor - time.Minute)
	requireStaysFalse(t, s.manager, "isGuestAsleep", "the visit must restart the wait")

	t.Log("WHEN: the rooms stay empty for the rest of the wait")
	s.clock.Advance(time.Minute)

	t.Log("THEN: the guest counts as asleep, and the house sleeps")
	waitForBoolState(t, s.manager, "isGuestAsleep", true)
	waitForBoolState(t, s.manager, "isEveryoneAsleep", true)
	waitForServerState(t, s.server, "input_boolean.guest_asleep", "on")
}

func TestScenario_GuestAsleepInferred_UnknownAreaNeverCountsAsEmpty(t *testing.T) {
	t.Parallel()
	s, cleanup := setupGuestInferScenario(t)
	defer cleanup()

	t.Log("GIVEN: guests are here, the primary bedroom sleeps, and room presence has published nothing")
	s.guestsHereHostsAsleep()

	t.Log("THEN: the guest is not inferred asleep, because no area is known")
	s.clock.Advance(3 * guestInferEmptyFor)
	requireStaysFalse(t, s.manager, "isGuestAsleep", "an area that was never published is not empty")

	t.Log("WHEN: the den is empty, but the galley's cameras are offline")
	s.publish(areaEmpty, areaUnknown)

	t.Log("THEN: the guest is still not inferred asleep")
	s.clock.Advance(3 * guestInferEmptyFor)
	requireStaysFalse(t, s.manager, "isGuestAsleep", "an area with offline cameras is not empty")
}

func TestScenario_GuestAsleepInferred_NotWhileThePrimaryBedroomIsAwake(t *testing.T) {
	t.Parallel()
	s, cleanup := setupGuestInferScenario(t)
	defer cleanup()

	t.Log("GIVEN: guests are here, everyone is awake, and the watched rooms are empty")
	s.server.SetState("input_boolean.have_guests", "on", nil)
	waitForBoolState(t, s.manager, "isHaveGuests", true)
	s.publish(areaEmpty, areaEmpty)

	t.Log("THEN: the guest is not inferred asleep; empty rooms in the daytime mean nothing")
	s.clock.Advance(3 * guestInferEmptyFor)
	requireStaysFalse(t, s.manager, "isGuestAsleep", "the primary bedroom is awake")

	t.Log("WHEN: the primary bedroom goes to sleep, then wakes before the wait is over")
	s.server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(t, s.manager, "isMasterAsleep", true)
	s.waitCounting(true, "the primary bedroom asleep with empty rooms must start the count")
	s.server.SetState("input_boolean.master_asleep", "off", nil)
	waitForBoolState(t, s.manager, "isMasterAsleep", false)
	s.waitCounting(false, "the primary bedroom waking must stop the count")

	t.Log("THEN: the guest is not inferred asleep")
	s.clock.Advance(3 * guestInferEmptyFor)
	requireStaysFalse(t, s.manager, "isGuestAsleep", "the count stopped when the primary bedroom woke")
}

func TestScenario_GuestAsleepInferred_RetriesFailedWrite(t *testing.T) {
	t.Parallel()
	s, cleanup := setupGuestInferScenario(t)
	defer cleanup()

	t.Log("GIVEN: guests are here, the primary bedroom sleeps, and the watched rooms are empty")
	s.guestsHereHostsAsleep()
	s.publish(areaEmpty, areaEmpty)
	s.waitCounting(true, "empty rooms must start the count")

	var failed atomic.Bool
	s.server.SetServiceResponder("input_boolean", "turn_on", func(call ServiceCall) (interface{}, error) {
		if call.ServiceData["entity_id"] == "input_boolean.guest_asleep" && failed.CompareAndSwap(false, true) {
			return nil, errors.New("guest sleep helper temporarily unavailable")
		}
		return nil, nil
	})

	t.Log("WHEN: Home Assistant rejects the helper write at expiry")
	s.clock.Advance(guestInferEmptyFor)
	require.True(t, failed.Load(), "the first guest sleep write must fail")
	waitForBoolState(t, s.manager, "isGuestAsleep", false)

	t.Log("THEN: the guest is marked asleep on a later attempt with unchanged inputs")
	s.clock.Advance(guestInferEmptyFor)
	waitForServerState(t, s.server, "input_boolean.guest_asleep", "on")
	waitForBoolState(t, s.manager, "isEveryoneAsleep", true)
}
