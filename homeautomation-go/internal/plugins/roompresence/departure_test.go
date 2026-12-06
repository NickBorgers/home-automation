package roompresence

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const homeFlag = "input_boolean.nick_home"

// departureScene is the example house with the departure rule on, a 10 minute window.
func departureScene(t *testing.T) *scene {
	s := newScene(t)
	s.tr.cfg.DepartureWindow = 10 * time.Minute
	return s
}

func (s *scene) flag(sec float64, from, to string) {
	s.tr.HomeFlagChanged(at(sec), homeFlag, from, to)
}

func TestConfig_DepartureWindow(t *testing.T) {
	cfg, err := ParseConfig([]byte("room_presence:\n  areas: {den: {}}\n"))
	require.NoError(t, err)
	assert.Zero(t, cfg.DepartureWindow, "off by default")

	cfg, err = ParseConfig([]byte("room_presence:\n  departure_window: 10m\n  areas: {den: {}}\n"))
	require.NoError(t, err)
	assert.Equal(t, 10*time.Minute, cfg.DepartureWindow)

	_, err = ParseConfig([]byte("room_presence:\n  departure_window: -1s\n  areas: {den: {}}\n"))
	assert.Error(t, err)
}

// "When I drive away from inside the garage, the room by the garage door does not stay occupied."
func TestDeparture_FlagOffRemovesToken(t *testing.T) {
	s := departureScene(t)
	arrived := s.walkToPorch(0, "a")
	s.flag(arrived+180, "on", "off")
	s.empty("porch")
	assert.Equal(t, "went outside: "+homeFlag+" turned off", s.lastRemoval())
}

// One flag is one person. Of two people who walked out, the one who reached the door first went first. The other
// is someone still at the door, or coming back in.
func TestDeparture_RemovesEarliestArrival(t *testing.T) {
	s := departureScene(t)
	s.seed(10, "porch")
	s.seed(0, "porch")
	s.seed(20, "porch")
	s.flag(200, "on", "off")
	s.tokens(2)
	_, ok := s.tr.tokens["t2"]
	assert.False(t, ok, "t2 arrived first")
	assert.Equal(t, "t2", s.tr.removed[len(s.tr.removed)-1].Token)
}

// The earliest arrival is picked across every area that leads outside.
func TestDeparture_EarliestAcrossAreas(t *testing.T) {
	s := departureScene(t)
	s.tr.cfg.Areas["study"].LeadsOutside = true
	s.seed(30, "porch")
	s.seed(10, "study")
	s.flag(200, "on", "off")
	s.occupied("porch")
	s.empty("study")
}

// The geofence reports minutes late, but a token that reached the door long before is not that person.
func TestDeparture_WindowExpired(t *testing.T) {
	s := departureScene(t)
	s.seed(0, "porch")
	s.flag(601, "on", "off")
	s.occupied("porch")

	s.seed(1000, "porch")
	s.flag(1600, "on", "off")
	s.tokens(1)
	_, ok := s.tr.tokens["t1"]
	assert.True(t, ok, "only the token inside the window goes")
}

// A token a track still holds is a person in view, not someone who left.
func TestDeparture_SkipsHeldToken(t *testing.T) {
	s := departureScene(t)
	s.tr.cfg.Areas["hall"].LeadsOutside = true
	s.tr.SetPeople(at(0), 1, false, true)
	s.event(0, "update", "a", "cam_hall", []string{"hall"}, "hall") // still in view: the track holds its token
	s.occupied("hall")
	s.flag(60, "on", "off")
	s.occupied("hall")

	s.event(70, "end", "a", "cam_hall", []string{"hall"}, "hall")
	s.flag(80, "on", "off")
	s.empty("hall")
}

// Only areas that lead outside are looked at, and nothing else is removed when none fits.
func TestDeparture_NoCandidateRemovesNothing(t *testing.T) {
	s := departureScene(t)
	s.seed(0, "kitchen")
	s.seed(0, "study")
	s.flag(60, "on", "off")
	s.tokens(2)
	assert.Empty(t, s.tr.removed)
}

// Two people who leave together turn off two flags. The second finds nobody left at the door.
func TestDeparture_SecondFlagFindsNoCandidate(t *testing.T) {
	s := departureScene(t)
	s.seed(0, "porch")
	s.seed(0, "kitchen")
	s.flag(120, "on", "off")
	s.tr.HomeFlagChanged(at(131), "input_boolean.caroline_home", "on", "off")
	s.empty("porch")
	s.occupied("kitchen")
	assert.Len(t, s.tr.removed, 1)
}

// A flag that drops out and comes back is the integration losing contact, not a person leaving.
func TestDeparture_FlagFlapIsNotOff(t *testing.T) {
	s := departureScene(t)
	s.seed(0, "porch")
	for _, c := range [][2]string{
		{"on", "unavailable"}, {"unavailable", "off"},
		{"on", "unknown"}, {"unknown", "off"},
		{"", "off"}, {"off", "off"}, {"off", "on"}, {"unavailable", "on"},
	} {
		s.flag(60, c[0], c[1])
		s.occupied("porch")
	}
	s.flag(60, "on", "off")
	s.empty("porch")
}

// With departure_window absent, a flag turning off removes nothing.
func TestDeparture_OffByDefault(t *testing.T) {
	s := newScene(t)
	s.seed(0, "porch")
	s.flag(60, "on", "off")
	s.occupied("porch")
}

// A household member who leaves is one person, guests or not. Guests have no flag.
func TestDeparture_FiresWhileGuestsFlagged(t *testing.T) {
	s := departureScene(t)
	s.tr.SetPeople(at(0), 2, true, true)
	s.seed(0, "porch")
	s.flag(60, "on", "off")
	s.empty("porch")
}

// With an outside door, the person who left went through it. A token at the door whose door has stayed shut since
// it arrived is someone still inside.
func TestDeparture_NeedsOutsideDoorMove(t *testing.T) {
	s := doorScene(t)
	s.tr.cfg.DepartureWindow = 10 * time.Minute
	s.door(0, "on") // someone comes in: the porch gets a token
	s.door(5, "off")
	s.occupied("porch")
	s.seed(60, "porch") // another person walks to the porch, and the door stays shut
	s.flag(120, "on", "off")
	s.tokens(1)
	_, ok := s.tr.tokens["t1"]
	assert.False(t, ok, "the token whose door moved after it arrived goes")

	s.flag(130, "on", "off")
	s.occupied("porch")
	s.tokens(1)

	s.door(150, "on")
	s.door(160, "off")
	s.flag(200, "on", "off")
	s.empty("porch")
}

// The door can move a few seconds before the token arrives, because Frigate ends a track late.
func TestDeparture_DoorJustBeforeArrivalCounts(t *testing.T) {
	s := doorScene(t)
	s.tr.cfg.DepartureWindow = 10 * time.Minute
	s.event(0, "update", "a", "cam_hall", []string{"hall"}, "hall")
	s.event(1, "update", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.door(2, "on")
	s.door(3, "off")
	s.event(5, "end", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.occupied("porch")
	s.flag(180, "on", "off")
	s.empty("porch")
}

func TestManager_HomeFlagOffRemovesDeparture(t *testing.T) {
	cfg := exampleConfig(t)
	cfg.DepartureWindow = 10 * time.Minute
	m, mockHA, _ := newTestManager(t, cfg, false) // nick_home is on
	require.NoError(t, m.Start())
	defer m.Stop()

	m.apply(func(t *Tracker, now time.Time) { t.newToken(now, "porch", "", "seeded by test", false) })
	require.True(t, m.Occupied("porch"))
	mockHA.SimulateStateChange(homeFlag, "unavailable")
	mockHA.SimulateStateChange(homeFlag, "off")
	mockHA.SimulateStateChange(homeFlag, "on")
	time.Sleep(50 * time.Millisecond) // no change is expected; give a wrong one time to happen
	assert.True(t, m.Occupied("porch"), "a flag that drops out and comes back is not a departure")
	mockHA.SimulateStateChange(homeFlag, "off")
	require.Eventually(t, func() bool { return !m.Occupied("porch") }, time.Second, 10*time.Millisecond)
}

// A replay log's home flag change reaches the departure rule. Another entity's change from on to off does not.
func TestReplay_HomeFlagDeparture(t *testing.T) {
	cfg := exampleConfig(t)
	cfg.DepartureWindow = 10 * time.Minute
	change := func(at float64, entity, from, to string) CapturedMessage {
		return CapturedMessage{T: at, Topic: StateTopic,
			Payload: `{"entity_id":"` + entity + `","from":"` + from + `","to":"` + to + `"}`}
	}
	msgs := []CapturedMessage{
		{T: 100, Topic: eventsTopic, Payload: `{"type":"update","after":{"id":"a","camera":"cam_hall",` +
			`"label":"person","entered_zones":["hall"],"current_zones":["hall"]}}`},
		{T: 101, Topic: eventsTopic, Payload: `{"type":"end","after":{"id":"a","camera":"cam_hall",` +
			`"label":"person","entered_zones":["hall","hall_to_porch"],"current_zones":["hall_to_porch"]}}`},
		change(200, "input_boolean.example_do_not_disturb", "on", "off"),
		change(300, homeFlag, "on", "off"),
	}
	failures, _ := Replay(cfg, msgs, &ReplayExpectations{
		People: &ReplayPeople{Home: 1},
		Checkpoints: []ReplayCheckpoint{
			{After: 50, Occupied: []string{"porch"}},
			{After: 150, Occupied: []string{"porch"}, Note: "not a home flag"},
			{After: 201, Empty: []string{"porch"}, Note: "the home flag turned off"},
		},
	})
	assert.Empty(t, failures)
}
