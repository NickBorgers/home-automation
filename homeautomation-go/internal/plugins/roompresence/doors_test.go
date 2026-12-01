package roompresence

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const porchDoor = "binary_sensor.example_porch_door"

// doorScene is the example house with a contact sensor on the porch's outside door, the only door to the
// outside, shut.
func doorScene(t *testing.T) *scene {
	cfg := exampleConfig(t)
	cfg.Areas["porch"].OutsideDoors = []string{porchDoor}
	cfg.OutsideDoorsComplete = true
	require.NoError(t, cfg.validate())
	s := &scene{t: t, tr: NewTracker(cfg)}
	s.tr.OutsideDoorState(porchDoor, "off")
	return s
}

func (s *scene) door(sec float64, to string) {
	from := "off"
	if to == "off" {
		from = "on"
	}
	s.tr.SensorChanged(at(sec), porchDoor, from, to)
}

func (s *scene) lastRemoval() string {
	s.t.Helper()
	require.NotEmpty(s.t, s.tr.removed)
	return s.tr.removed[len(s.tr.removed)-1].Reason
}

func TestConfig_OutsideDoors(t *testing.T) {
	ok := "room_presence:\n  outside_doors_complete: true\n" +
		"  areas: {porch: {leads_outside: true, outside_doors: [b.door]}}\n"
	cfg, err := ParseConfig([]byte(ok))
	require.NoError(t, err)
	assert.Contains(t, cfg.sensorEntities(), "b.door")
	assert.Equal(t, []string{"porch"}, cfg.sensorAreas("b.door").outsideDoors)

	cases := map[string]string{
		"not outside":     "room_presence:\n  areas: {den: {outside_doors: [b.door]}}\n",
		"door is exit":    "room_presence:\n  areas: {den: {leads_outside: true, exit_sensors: [b.x], outside_doors: [b.x]}}\n",
		"door is inside":  "room_presence:\n  areas: {den: {leads_outside: true, door_sensors: [b.x], outside_doors: [b.x]}}\n",
		"door is entry":   "room_presence:\n  areas: {den: {leads_outside: true, entry_sensors: [b.x], outside_doors: [b.x]}}\n",
		"complete, empty": "room_presence:\n  outside_doors_complete: true\n  areas: {den: {}}\n",
	}
	for name, yml := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConfig([]byte(yml))
			assert.Error(t, err)
		})
	}
}

// "When someone opens the porch door from outside, the porch is occupied."
func TestOutsideDoor_OpeningIntoEmptyAreaLetsSomeoneIn(t *testing.T) {
	s := doorScene(t)
	s.door(0, "on")
	s.occupied("porch")
	s.tokens(1)
	for _, tok := range s.tr.tokens {
		assert.Contains(t, tok.reason, "came in: "+porchDoor+" turned on")
	}
	assert.Equal(t, []string{"porch"}, s.tr.DrainEntries())

	// Closing the door behind them is the same person.
	s.door(4, "off")
	s.tokens(1)
}

// The person who came in is the person the hall camera then sees coming out of the porch.
func TestOutsideDoor_TokenWalksIn(t *testing.T) {
	s := doorScene(t)
	s.door(0, "on")
	s.door(3, "off")
	s.walk(6, "a", "cam_hall", "hall_to_porch", "hall")
	s.occupied("hall")
	s.empty("porch")
	s.tokens(1)
}

// A door that only reports its state, or comes back from unavailable, has not moved.
func TestOutsideDoor_StateWithoutMoveLetsNobodyIn(t *testing.T) {
	s := doorScene(t)
	s.tr.SensorChanged(at(0), porchDoor, "off", "unavailable")
	s.tr.SensorChanged(at(5), porchDoor, "unavailable", "on")
	s.tr.SensorChanged(at(9), porchDoor, "", "off")
	s.tokens(0)
}

// "When I walk out the porch door, I am not counted coming in." Frigate ends the track a few seconds after
// the person leaves view, so the door opens before the token reaches the porch.
func TestOutsideDoor_LeaverWhoseTokenArrivesLateIsNotAnArrival(t *testing.T) {
	s := doorScene(t)
	s.event(0, "update", "a", "cam_hall", []string{"hall"}, "hall")
	s.event(1, "update", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.door(3, "on")
	s.tokens(2) // for now the door looks like someone coming in
	s.event(5, "end", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.tokens(1)
	assert.Contains(t, s.lastRemoval(), "the outside door moved for")

	s.door(7, "off")
	s.tr.SensorChanged(at(12), yardPerson, "off", "on")
	s.tokens(0)
	assert.Contains(t, s.lastRemoval(), "went outside")
}

// The person who just went out closes the door behind them. That is not someone coming in.
func TestOutsideDoor_ClosingAfterExitIsTheLeaver(t *testing.T) {
	s := doorScene(t)
	arrived := s.walkToPorch(0, "a")
	s.door(arrived+1, "on")
	s.tr.SensorChanged(at(arrived+4), yardPerson, "off", "on")
	s.tokens(0)
	s.door(arrived+10, "off")
	s.tokens(0)
}

// "When I step out to the car and come straight back, I am counted coming back in."
func TestOutsideDoor_OpeningSoonAfterExitIsSomeoneComingBack(t *testing.T) {
	s := doorScene(t)
	arrived := s.walkToPorch(0, "a")
	s.door(arrived+1, "on")
	s.door(arrived+3, "off")
	s.tr.SensorChanged(at(arrived+4), yardPerson, "off", "on")
	s.tokens(0)
	s.door(arrived+20, "on")
	s.occupied("porch")
	s.tokens(1)
}

// An outdoor camera that sees someone while the porch door stays shut is not the person on the porch
// going out.
func TestOutsideDoor_ExitSensorWithoutDoorKeepsToken(t *testing.T) {
	s := doorScene(t)
	arrived := s.walkToPorch(0, "a")
	s.tr.SensorChanged(at(arrived+3), yardPerson, "off", "on")
	s.tick(arrived + 3 + 7)
	s.occupied("porch")
}

// A person who waits on the porch and then opens the door is still matched by the yard sensor.
func TestOutsideDoor_WaitedThenWentOut(t *testing.T) {
	s := doorScene(t)
	arrived := s.walkToPorch(0, "a")
	s.door(arrived+120, "on")
	s.tr.SensorChanged(at(arrived+126), yardPerson, "off", "on")
	s.empty("porch")
}

// "When I answer the door to a courier, I am not counted as leaving." The courier was outside first.
func TestOutsideDoor_VisitorOutsideBeforeDoorOpensDoesNotRemoveAnswerer(t *testing.T) {
	s := doorScene(t)
	arrived := s.walkToPorch(0, "a")
	s.tr.SensorChanged(at(arrived+100), yardPerson, "off", "on")
	s.door(arrived+102, "on")
	s.door(arrived+130, "off")
	s.tick(arrived + 140)
	s.occupied("porch")
	s.tokens(1)
}

// A door sensor that is unavailable does not block an exit. The yard sensor then counts alone, as without
// outside doors.
func TestOutsideDoor_UnavailableDoorDoesNotBlockExits(t *testing.T) {
	s := doorScene(t)
	s.tr.SensorChanged(at(0), porchDoor, "off", "unavailable")
	arrived := s.walkToPorch(1, "a")
	s.tr.SensorChanged(at(arrived+3), yardPerson, "off", "on")
	s.empty("porch")
}

// Street, then yard, then the door opening, then the unlock helper: one person, one token.
func TestOutsideDoor_ArrivalSequenceAndDoorMakeOneToken(t *testing.T) {
	s := doorScene(t)
	s.tr.SensorChanged(at(0), streetPerson, "off", "on")
	s.tr.SensorChanged(at(8), yardPerson, "off", "on")
	s.door(12, "on")
	s.tr.SensorChanged(at(15), porchUnlock, "off", "on")
	s.tokens(1)
}

// sealedScene is doorScene with nobody home since 10 s and the first nobody-home sweep done.
func sealedScene(t *testing.T) *scene {
	s := doorScene(t)
	s.tr.SetPeople(at(10), 0, false, false)
	s.tick(10 + 5*60)
	require.True(t, s.tr.clearedAway)
	return s
}

// "While nobody is home and every door stays shut, a false person does not make a token."
func TestSealedHouse_FalsePersonGetsNoToken(t *testing.T) {
	s := sealedScene(t)
	s.walk(400, "ghost", "cam_kitchen", "kitchen_to_hall", "kitchen")
	s.walk(410, "ghost2", "cam_lounge", "lounge_to_study")
	s.tokens(0)
	require.NotEmpty(t, s.tr.ended)
	assert.Equal(t, sealedOutcome, s.tr.ended[len(s.tr.ended)-1].outcome)
}

// A visitor comes in while nobody is home. Their token stays past nobody_home_delay, and the cameras follow
// them. When they go out again and the doors stay shut, the house is sealed again.
func TestSealedHouse_VisitorIsCountedAndKept(t *testing.T) {
	s := sealedScene(t)
	s.door(400, "on")
	s.door(403, "off")
	end := s.walk(405, "v", "cam_hall", "hall_to_porch", "hall", "hall_to_kitchen")
	s.tick(end + 6) // no camera picks the visitor up, so the token moves on to the kitchen
	s.occupied("kitchen")
	s.tick(405 + 6*60) // past nobody_home_delay
	s.occupied("kitchen")
	s.tokens(1)

	// A second track of the same visitor while their token is held, or while the house holds a token at
	// all, is up to the usual rules.
	assert.False(t, s.tr.sealedHouse(at(405+6*60)))

	// Back through the hall and out through the porch.
	s.walk(1000, "k", "cam_kitchen", "kitchen", "kitchen_to_hall")
	out := s.walkToPorch(1004, "v2")
	s.tokens(1)
	s.door(out+1, "on")
	s.door(out+3, "off")
	s.tr.SensorChanged(at(out+5), yardPerson, "off", "on")
	s.tokens(0)
	s.tick(out + 3 + 61)
	assert.True(t, s.tr.sealedHouse(at(out+3+61)))
	s.walk(out+70, "ghost", "cam_kitchen", "kitchen_to_hall", "kitchen")
	s.tokens(0)
}

// A track that starts in a sealed house is confirmed by the usual rules once a door moves.
func TestSealedHouse_TrackRunningWhenDoorMovesCanConfirm(t *testing.T) {
	s := sealedScene(t)
	s.event(400, "new", "a", "cam_kitchen", nil)
	s.event(401, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tokens(0)
	s.door(402, "on")
	s.tokens(1) // the porch
	s.event(403, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.tokens(2)
	s.occupied("kitchen")
}

// The house is not sealed when the door coverage is not complete, someone is home, guests are flagged, a
// door is open or not reported, or a door moved within arrival_window.
func TestSealedHouse_OnlyWhenNobodyCanBeInside(t *testing.T) {
	s := sealedScene(t)
	now := at(400)
	require.True(t, s.tr.sealedHouse(now))

	s.tr.cfg.OutsideDoorsComplete = false
	assert.False(t, s.tr.sealedHouse(now), "coverage not complete")
	s.tr.cfg.OutsideDoorsComplete = true

	s.tr.guests = true
	assert.False(t, s.tr.sealedHouse(now), "guests")
	s.tr.guests = false

	s.tr.OutsideDoorState(porchDoor, "unavailable")
	assert.False(t, s.tr.sealedHouse(now), "door unavailable")
	s.tr.OutsideDoorState(porchDoor, "on")
	assert.False(t, s.tr.sealedHouse(now), "door open")
	s.tr.OutsideDoorState(porchDoor, "off")

	s.tr.lastDoorMove = at(370)
	assert.False(t, s.tr.sealedHouse(now), "door moved 30 s ago")
	s.tr.lastDoorMove = at(330)
	assert.True(t, s.tr.sealedHouse(now))

	s.tr.SetPeople(now, 1, false, true)
	assert.False(t, s.tr.sealedHouse(now), "someone home")
}

// Without outside doors configured, nothing changes: the yard sensor alone removes the porch token, and a
// false person in an empty house still gets a token until the nobody-home sweep.
func TestOutsideDoor_NoDoorsKeepsOldRules(t *testing.T) {
	s := awayScene(t)
	s.walk(400, "ghost", "cam_kitchen", "kitchen_to_hall", "kitchen")
	s.occupied("kitchen")
}
