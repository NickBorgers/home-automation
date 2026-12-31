package integration

import (
	"encoding/json"
	"testing"
	"time"

	"homeautomation/internal/plugins/roompresence"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publishFrigateBox sends a person event with a bounding box, [x1, y1, x2, y2] in detect pixels.
func publishFrigateBox(t *testing.T, server *MockHAServer, typ, id string, box [4]int, entered []string,
	current ...string,
) {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"type": typ,
		"after": map[string]interface{}{
			"id": id, "camera": "cam_kitchen", "label": "person", "box": box,
			"entered_zones": entered, "current_zones": current, "false_positive": false,
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, server.PublishMQTT("frigate/events", string(payload)))
}

func kitchenPersonSize(cfg *roompresence.Config) {
	cfg.MinPersonSize = map[string][]roompresence.PersonSize{
		"cam_kitchen": {{Y: 150, MinArea: 800}, {Y: 350, MinArea: 5000}},
	}
}

// GIVEN a person sits in the lounge and the kitchen is empty
// WHEN a pet walks through the kitchen close to the camera, and Frigate calls it a person
// THEN isKitchenOccupied stays off and the lounge keeps its person
// AND a real person who then walks in the same place turns it on
//
// INVARIANT: something too small to be a person at that distance never moves or makes a token.
func TestScenario_RoomPresence_PetCloseToCameraIsNotAPerson(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, kitchenPersonSize)
	defer cleanup()

	t.Log("GIVEN: a person walked from the study into the lounge")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	publishFrigate(t, server, "update", "me", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge")
	require.Eventually(t, func() bool { return mgr.Occupied("lounge") }, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: a pet comes out of the hall doorway into the kitchen")
	pet := [4]int{300, 330, 350, 402} // 3600 px2, standing close to the camera
	publishFrigateBox(t, server, "new", "pet", pet, []string{})
	publishFrigateBox(t, server, "update", "pet", pet, []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigateBox(t, server, "update", "pet", pet, []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigateBox(t, server, "end", "pet", pet, []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: the kitchen stays empty and the lounge keeps its person")
	require.Eventually(t, func() bool {
		for _, r := range mgr.GetShadowState().Outputs.RecentTracks {
			if r.ID == "pet" {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the pet's track has ended")
	assert.False(t, mgr.Occupied("kitchen"))
	assert.True(t, mgr.Occupied("lounge"))
	assert.Equal(t, "off", server.GetState("input_boolean.kitchen_occupied").State)

	t.Log("AND: a real person in the same place turns the kitchen on")
	person := [4]int{250, 220, 360, 402} // 20020 px2
	publishFrigateBox(t, server, "update", "p", person, []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
}
