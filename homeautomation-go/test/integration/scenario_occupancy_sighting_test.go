package integration

import (
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Occupancy Hub Sighting Scenario Tests
//
// User story:
//   "A plugin that reads room presence should be able to tell a person a
//    camera keeps seeing from a token that was put in a room once and never
//    seen again."
//
// The house is the made-up example from docs/architecture/ROOM_PRESENCE.md.
// The kitchen is a seen area; the study is behind a door and is not seen.
//
// INVARIANTS:
//   - The hub says whether an area is seen by a camera.
//   - The hub carries the last time a camera saw a person in a seen area.
//   - A newer sighting alone does not run the hub's subscribers: they run
//     when an area becomes occupied, empty or unknown, not on every frame.
// ============================================================================

// GIVEN nobody is home
// WHEN a person walks into the kitchen and the camera keeps seeing them
// THEN the hub carries when the kitchen was last seen with a person, and later frames move that time
// forward without waking the hub's subscribers
func TestScenario_RoomPresence_HubCarriesSightingTime(t *testing.T) {
	server, _, hub, cleanup := setupRoomPresenceWithHub(t)
	defer cleanup()
	require.Eventually(t, func() bool { return len(hub.Areas()) == 6 }, 5*time.Second, 10*time.Millisecond)

	t.Log("GIVEN: nobody is in the kitchen, and the hub knows which areas a camera sees")
	kitchen, ok := hub.Status("kitchen")
	require.True(t, ok)
	assert.True(t, kitchen.Seen, "the kitchen is a seen area")
	assert.False(t, kitchen.Occupied)
	assert.True(t, kitchen.LastSeen.IsZero(), "no camera has seen a person in the kitchen yet")
	study, ok := hub.Status("study")
	require.True(t, ok)
	assert.False(t, study.Seen, "the study is behind a door; no camera sees it")

	t.Log("WHEN: a person walks from the hall into the kitchen")
	before := time.Now()
	publishFrigate(t, server, "new", "p", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: the hub says the kitchen is occupied and when the camera last saw the person")
	var first occupancy.Status
	require.Eventually(t, func() bool {
		first, _ = hub.Status("kitchen")
		return first.Occupied && !first.LastSeen.IsZero()
	}, 5*time.Second, 10*time.Millisecond, "the hub carries the sighting time")
	assert.False(t, first.LastSeen.Before(before), "the sighting is from this walk")
	assert.False(t, first.LastSeen.After(time.Now()))

	t.Log("WHEN: the camera keeps seeing the person for a few more frames")
	var woken atomic.Int32
	unsubscribe := hub.Subscribe(func() { woken.Add(1) })
	defer unsubscribe()
	// time.Sleep needed: publishFrigate calls refresh(time.Now(), …); frames processed on the same
	// millisecond produce equal LastSeen and the require.Eventually on the next line would time out.
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 3; i++ {
		publishFrigate(t, server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	}

	t.Log("THEN: the sighting time moves forward, and no subscriber runs")
	require.Eventually(t, func() bool {
		s, _ := hub.Status("kitchen")
		return s.LastSeen.After(first.LastSeen)
	}, 5*time.Second, 10*time.Millisecond, "a later frame is a later sighting")
	assert.Zero(t, woken.Load(), "a newer sighting alone must not wake subscribers")

	t.Log("AND: the person walks on into the lounge; that is a change, so subscribers run")
	publishFrigate(t, server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen", "lounge"},
		"lounge")
	require.Eventually(t, func() bool {
		occ, known := hub.Occupied("kitchen")
		return known && !occ
	}, 5*time.Second, 10*time.Millisecond, "the kitchen empties")
	assert.Positive(t, woken.Load(), "an area that empties wakes subscribers")
	after, _ := hub.Status("kitchen")
	assert.False(t, after.LastSeen.IsZero(), "the last sighting stays known after the area empties")
}
