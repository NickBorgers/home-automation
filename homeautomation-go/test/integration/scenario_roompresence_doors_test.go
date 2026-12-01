package integration

import (
	"testing"
	"time"

	"homeautomation/internal/plugins/roompresence"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const examplePorchDoor = "binary_sensor.example_porch_door"

// outsideDoorConfig puts a contact sensor on the porch door, the example house's only door to the outside.
// The windows are shortened so the test runs in seconds.
func outsideDoorConfig(cfg *roompresence.Config) {
	cfg.Areas["porch"].OutsideDoors = []string{examplePorchDoor}
	cfg.OutsideDoorsComplete = true
	cfg.NobodyHomeDelay = 2 * time.Second
	cfg.ArrivalWindow = 1500 * time.Millisecond
	cfg.ApproachLead = 500 * time.Millisecond
}

// GIVEN nobody is home, no guests are flagged, and the porch door, the only door to the outside, is shut
// WHEN a false person walks into the kitchen
// THEN the kitchen stays empty and isKitchenOccupied stays off
//
// AND WHEN a visitor opens the porch door and walks through the hall into the kitchen
// THEN isKitchenOccupied turns on, and stays on past nobody_home_delay
//
// AND WHEN the visitor walks back out through the porch door and the yard camera sees them
// THEN the house is empty again, and a later false person in the kitchen makes no token
//
// INVARIANT: while nobody is home, a person in the house came in through a door. Before, a false person
// in the empty house made a token, and a real visitor lost theirs after nobody_home_delay.
func TestScenario_RoomPresence_OutsideDoorsCountVisitorWhileAway(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, outsideDoorConfig)
	defer cleanup()
	settle := func() { time.Sleep(300 * time.Millisecond) } // no event is expected; give a wrong one time to happen

	t.Log("GIVEN: nobody is home, no guests, the porch door is shut, and the first nobody-home sweep has run")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	server.SetState("input_boolean.anyone_home", "off", nil)
	server.SetState(examplePorchDoor, "off", nil)
	require.Eventually(t, func() bool {
		in := mgr.GetShadowState().Inputs.Current
		return in["isAnyoneHome"] == false && in["isHaveGuests"] == false
	}, 5*time.Second, 10*time.Millisecond)
	time.Sleep(2*time.Second + 1200*time.Millisecond)

	t.Log("WHEN: a false person appears in the kitchen doorway and walks into the kitchen")
	publishFrigate(t, server, "new", "ghost", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "ghost", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "ghost", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigate(t, server, "end", "ghost", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: the kitchen stays empty")
	settle()
	assert.False(t, mgr.Occupied("kitchen"))
	assert.Equal(t, "off", server.GetState("input_boolean.kitchen_occupied").State)

	t.Log("WHEN: a visitor opens the porch door, closes it, and walks through the hall into the kitchen")
	server.SetState(examplePorchDoor, "on", nil)
	require.Eventually(t, func() bool { return mgr.Occupied("porch") }, 5*time.Second, 10*time.Millisecond)
	server.SetState(examplePorchDoor, "off", nil)
	publishFrigate(t, server, "new", "v1", "cam_hall", []string{})
	publishFrigate(t, server, "update", "v1", "cam_hall", []string{"hall_to_porch"}, "hall_to_porch")
	publishFrigate(t, server, "update", "v1", "cam_hall", []string{"hall_to_porch", "hall"}, "hall")
	publishFrigate(t, server, "update", "v1", "cam_hall", []string{"hall_to_porch", "hall", "hall_to_kitchen"}, "hall_to_kitchen")
	publishFrigate(t, server, "end", "v1", "cam_hall", []string{"hall_to_porch", "hall", "hall_to_kitchen"}, "hall_to_kitchen")
	publishFrigate(t, server, "new", "v2", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "v2", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "v2", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: isKitchenOccupied turns on, with one token in the house")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
	assert.Len(t, mgr.GetShadowState().Outputs.Tokens, 1)

	t.Log("AND: the visitor keeps their token past nobody_home_delay")
	time.Sleep(2*time.Second + 1200*time.Millisecond)
	assert.True(t, mgr.Occupied("kitchen"))
	assert.Equal(t, "on", server.GetState("input_boolean.kitchen_occupied").State)

	t.Log("WHEN: the visitor walks back through the hall, out the porch door, and the yard camera sees them")
	publishFrigate(t, server, "update", "v2", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen_to_hall")
	publishFrigate(t, server, "end", "v2", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen_to_hall")
	publishFrigate(t, server, "new", "v3", "cam_hall", []string{})
	publishFrigate(t, server, "update", "v3", "cam_hall", []string{"hall"}, "hall")
	publishFrigate(t, server, "update", "v3", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	publishFrigate(t, server, "end", "v3", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	require.Eventually(t, func() bool { return mgr.Occupied("porch") }, 5*time.Second, 10*time.Millisecond)
	server.SetState(examplePorchDoor, "on", nil)
	server.SetState(examplePorchDoor, "off", nil)
	server.SetState("binary_sensor.example_yard_person", "on", nil)

	t.Log("THEN: the house is empty and isKitchenOccupied is off")
	require.Eventually(t, func() bool { return len(mgr.GetShadowState().Outputs.Tokens) == 0 }, 5*time.Second,
		10*time.Millisecond)
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")

	t.Log("AND WHEN: the doors stay shut past arrival_window, and a false person walks into the kitchen")
	time.Sleep(1500*time.Millisecond + 200*time.Millisecond)
	publishFrigate(t, server, "new", "ghost2", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "ghost2", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "ghost2", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: the kitchen stays empty")
	settle()
	assert.False(t, mgr.Occupied("kitchen"))
	assert.Equal(t, "off", server.GetState("input_boolean.kitchen_occupied").State)
}
