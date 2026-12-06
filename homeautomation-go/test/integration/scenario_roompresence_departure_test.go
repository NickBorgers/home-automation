package integration

import (
	"testing"
	"time"

	"homeautomation/internal/plugins/roompresence"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GIVEN two household members and a guest are home, and the porch leads outside
// WHEN two people walk from the hall into the porch and drive away, and no exit sensor sees them
// THEN each porch token stays until a home flag turns off
//
// AND WHEN one household member's home flag turns off a few minutes later, while guests are flagged
// THEN one porch token goes, and the other stays
//
// AND WHEN the second home flag goes unavailable and comes back off
// THEN nothing changes: only a real on to off is a person leaving
//
// AND WHEN it turns on and off again
// THEN the last porch token goes
//
// AND WHEN someone stands in the kitchen and the first home flag turns on and off again, with nobody in the porch
// THEN no token goes: the kitchen does not lead outside
//
// INVARIANT: a home flag turning off is exactly one person leaving. Before, a person who drove away from
// inside a garage left a token in the outside-door area until its idle limit.
func TestScenario_RoomPresence_HomeFlagOffRemovesOneDeparture(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.DepartureWindow = 10 * time.Minute
		// The second person walks out after the hand-off window, so they are not taken for the first.
		cfg.HandoffWindow = 300 * time.Millisecond
	})
	defer cleanup()
	porchTokens := func() int {
		n := 0
		for _, tok := range mgr.GetShadowState().Outputs.Tokens {
			if tok.Area == "porch" {
				n++
			}
		}
		return n
	}
	settle := func() { time.Sleep(300 * time.Millisecond) } // no change is expected; give a wrong one time to happen

	t.Log("GIVEN: two household members and a guest are home")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	server.SetState("input_boolean.nick_home", "on", nil)
	server.SetState("input_boolean.caroline_home", "on", nil)
	server.SetState("input_boolean.have_guests", "on", nil)
	server.SetState("input_boolean.anyone_home", "on", nil)
	require.Eventually(t, func() bool {
		in := mgr.GetShadowState().Inputs.Current
		return in["isNickHome"] == true && in["isCarolineHome"] == true && in["isHaveGuests"] == true
	}, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: one person walks from the hall into the porch, then a second walks from the kitchen through")
	t.Log("      the hall into the porch, and no exit sensor sees either leave")
	publishFrigate(t, server, "new", "a", "cam_hall", []string{})
	publishFrigate(t, server, "update", "a", "cam_hall", []string{"hall"}, "hall")
	publishFrigate(t, server, "update", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	publishFrigate(t, server, "end", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	require.Eventually(t, func() bool { return porchTokens() == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(500 * time.Millisecond) // past the hand-off window, so the second person is not taken for the first
	publishFrigate(t, server, "new", "b1", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "b1", "cam_kitchen", []string{"kitchen"}, "kitchen")
	publishFrigate(t, server, "update", "b1", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "end", "b1", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "new", "b2", "cam_hall", []string{})
	publishFrigate(t, server, "update", "b2", "cam_hall", []string{"hall"}, "hall")
	publishFrigate(t, server, "update", "b2", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	publishFrigate(t, server, "end", "b2", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	require.Eventually(t, func() bool { return porchTokens() == 2 }, 5*time.Second, 10*time.Millisecond)

	t.Log("THEN: both porch tokens stay")
	settle()
	assert.Equal(t, 2, porchTokens())

	t.Log("WHEN: one household member's home flag turns off, while guests are flagged")
	server.SetState("input_boolean.nick_home", "off", nil)

	t.Log("THEN: one porch token goes, and the other stays")
	require.Eventually(t, func() bool { return porchTokens() == 1 }, 5*time.Second, 10*time.Millisecond)
	settle()
	assert.Equal(t, 1, porchTokens())

	t.Log("WHEN: the second home flag goes unavailable and comes back off")
	server.SetState("input_boolean.caroline_home", "unavailable", nil)
	server.SetState("input_boolean.caroline_home", "off", nil)

	t.Log("THEN: the last porch token stays")
	settle()
	assert.Equal(t, 1, porchTokens())

	t.Log("WHEN: the second home flag turns on and off again")
	server.SetState("input_boolean.caroline_home", "on", nil)
	settle()
	server.SetState("input_boolean.caroline_home", "off", nil)

	t.Log("THEN: the last porch token goes")
	require.Eventually(t, func() bool { return porchTokens() == 0 }, 5*time.Second, 10*time.Millisecond)

	t.Log("AND WHEN: someone stands in the kitchen, and the first home flag turns on and off with nobody in the porch")
	publishFrigate(t, server, "new", "c", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "c", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "c", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigate(t, server, "end", "c", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
	removed := len(mgr.GetShadowState().Outputs.Removed)
	server.SetState("input_boolean.nick_home", "on", nil)
	settle()
	server.SetState("input_boolean.nick_home", "off", nil)

	t.Log("THEN: no token goes, and the kitchen stays occupied")
	settle()
	assert.Len(t, mgr.GetShadowState().Outputs.Removed, removed)
	assert.True(t, mgr.Occupied("kitchen"))
	assert.Equal(t, "on", server.GetState("input_boolean.kitchen_occupied").State)
}
