package roompresence

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)

func exampleConfig(t *testing.T) *Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "example_config.yaml"))
	require.NoError(t, err)
	cfg, err := ParseConfig(data)
	require.NoError(t, err)
	return cfg
}

// scene drives a tracker with a clock measured in seconds from t0.
type scene struct {
	t  *testing.T
	tr *Tracker
}

func newScene(t *testing.T) *scene {
	return &scene{t: t, tr: NewTracker(exampleConfig(t))}
}

func at(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }

func (s *scene) event(sec float64, typ, id, cam string, entered []string, current ...string) {
	s.tr.HandleEvent(at(sec), FrigateEvent{Type: typ, After: FrigateObject{
		ID: id, Camera: cam, Label: "person", EnteredZones: entered, CurrentZones: current,
	}})
}

// walk sends new, an update in each zone, and end, one second apart, starting at sec. The person is in
// the last zone at the end.
func (s *scene) walk(sec float64, id, cam string, zones ...string) float64 {
	s.event(sec, "new", id, cam, nil)
	for i := range zones {
		sec++
		s.event(sec, "update", id, cam, zones[:i+1], zones[i])
	}
	sec++
	s.event(sec, "end", id, cam, zones, zones[len(zones)-1])
	return sec
}

func (s *scene) tick(sec float64) { s.tr.Tick(at(sec)) }

func (s *scene) occupied(areas ...string) {
	s.t.Helper()
	for _, a := range areas {
		assert.True(s.t, s.tr.Occupied(a), "%s should be occupied", a)
	}
}

func (s *scene) empty(areas ...string) {
	s.t.Helper()
	for _, a := range areas {
		assert.False(s.t, s.tr.Occupied(a), "%s should be empty", a)
	}
}

func (s *scene) tokens(n int) {
	s.t.Helper()
	assert.Len(s.t, s.tr.tokens, n)
}

// seed puts one token in an area, as if a person had been seen there.
func (s *scene) seed(sec float64, area string) {
	s.tr.newToken(at(sec), area, "", "seeded by test", false)
}

func TestConfig_Example(t *testing.T) {
	cfg := exampleConfig(t)
	assert.Equal(t, ModeLogOnly, cfg.Mode)
	assert.Equal(t, 5*time.Second, cfg.HandoffWindow)
	require.NotNil(t, cfg.Areas["hall"].IdleLimit)
	assert.Equal(t, 5*time.Minute, *cfg.Areas["hall"].IdleLimit)
	assert.Nil(t, cfg.Areas["bedroom"].IdleLimit, "absent idle_limit never expires")

	assert.Equal(t, zoneInfo{Kind: zoneRoom, Area: "kitchen"}, cfg.resolveZone("kitchen"))
	assert.Equal(t, zoneInfo{Kind: zoneBoundary, Area: "lounge", Beyond: "study"}, cfg.resolveZone("lounge_to_study"))
	assert.Equal(t, zoneInfo{Kind: zoneRoom, Area: "hall"}, cfg.resolveZone("hall_doormat"))
	assert.Equal(t, zoneUnknown, cfg.resolveZone("garden").Kind)
	assert.Equal(t, zoneUnknown, cfg.resolveZone("lounge_to_garden").Kind)
	assert.True(t, cfg.neighbors("kitchen", "lounge"), "neighbors are symmetric")

	area, beyond, ok := cfg.BoundaryAreas("lounge_to_study")
	assert.True(t, ok)
	assert.Equal(t, []string{"lounge", "study"}, []string{area, beyond})
	_, _, ok = cfg.BoundaryAreas("kitchen")
	assert.False(t, ok, "a room zone is not a boundary")
}

func TestConfig_Defaults(t *testing.T) {
	cfg, err := ParseConfig([]byte("room_presence:\n  areas:\n    den: {seen: true}\n"))
	require.NoError(t, err)
	assert.Equal(t, ModeLogOnly, cfg.Mode)
	assert.Equal(t, defaultHandoffWindow, cfg.HandoffWindow)
	assert.Equal(t, defaultCameraHeartbeatTimeout, cfg.CameraHeartbeatTimeout)
	assert.Equal(t, defaultTrackSilenceTimeout, cfg.TrackSilenceTimeout)
	assert.Equal(t, defaultNobodyHomeDelay, cfg.NobodyHomeDelay)
	assert.Equal(t, defaultExitWindow, cfg.ExitWindow)
	assert.Equal(t, defaultArrivalWindow, cfg.ArrivalWindow)
	assert.Equal(t, defaultApproachLead, cfg.ApproachLead)
}

func TestConfig_Invalid(t *testing.T) {
	cases := map[string]string{
		"bad mode":               "room_presence:\n  mode: loud\n  areas: {den: {seen: true}}\n",
		"no areas":               "room_presence:\n  mode: log_only\n",
		"no section":             "other: {}\n",
		"_to_ in area":           "room_presence:\n  areas: {den_to_hall: {seen: true}}\n",
		"unknown neighbor":       "room_presence:\n  areas: {den: {neighbors: [attic]}}\n",
		"unknown output":         "room_presence:\n  areas: {den: {}}\n  outputs: {isDen: [attic]}\n",
		"empty output":           "room_presence:\n  areas: {den: {}}\n  outputs: {isDen: []}\n",
		"output is input":        "room_presence:\n  areas: {den: {}}\n  outputs: {isNickHome: [den]}\n",
		"bad override":           "room_presence:\n  areas: {den: {}}\n  zone_overrides: {z: attic}\n",
		"unknown camera":         "room_presence:\n  areas: {den: {}}\n  cameras: {c: [attic]}\n",
		"zero idle limit":        "room_presence:\n  areas: {den: {idle_limit: 0s}}\n",
		"not yaml":               "room_presence: [",
		"exit seen":              "room_presence:\n  areas: {den: {seen: true, leads_outside: true, exit_sensors: [b.x]}}\n",
		"exit not outside":       "room_presence:\n  areas: {den: {exit_sensors: [b.x]}}\n",
		"negative exit":          "room_presence:\n  exit_window: -1s\n  areas: {den: {}}\n",
		"approach without entry": "room_presence:\n  areas: {den: {leads_outside: true, exit_sensors: [b.x], approach_sensors: [b.y]}}\n",
		"entry without approach": "room_presence:\n  areas: {den: {leads_outside: true, exit_sensors: [b.x], entry_sensors: [b.z]}}\n",
		"approach without exit":  "room_presence:\n  areas: {den: {leads_outside: true, approach_sensors: [b.y], entry_sensors: [b.z]}}\n",
		"approach is exit":       "room_presence:\n  areas: {den: {leads_outside: true, exit_sensors: [b.x], approach_sensors: [b.x], entry_sensors: [b.z]}}\n",
		"lead past window":       "room_presence:\n  approach_lead: 2m\n  arrival_window: 1m\n  areas: {den: {}}\n",
		"silence within handoff": "room_presence:\n  handoff_window: 10s\n  track_silence_timeout: 10s\n  areas: {den: {}}\n",
		"vacuum score of 1":      "room_presence:\n  areas: {den: {}}\n  vacuum_min_score: 1\n",
		"negative vacuum score":  "room_presence:\n  areas: {den: {}}\n  vacuum_min_score: -0.1\n",
		"zero person area":       "room_presence:\n  areas: {den: {}}\n  min_person_size: {c: [{y: 200}]}\n",
		"negative person y":      "room_presence:\n  areas: {den: {}}\n  min_person_size: {c: [{y: -1, min_area: 9}]}\n",
		"no person points":       "room_presence:\n  areas: {den: {}}\n  min_person_size: {c: []}\n",
		"person y not rising":    "room_presence:\n  areas: {den: {}}\n  min_person_size: {c: [{y: 9, min_area: 9}, {y: 9, min_area: 10}]}\n",
		"handoff past default":   "room_presence:\n  handoff_window: 2m\n  areas: {den: {}}\n",
	}
	for name, yml := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConfig([]byte(yml))
			assert.Error(t, err)
		})
	}
}

func TestLoadConfig_MissingFileIsUnconfigured(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), ConfigFileName))
	assert.NoError(t, err)
	assert.Nil(t, cfg)
}

// Rule 1: a track that starts in a boundary zone came out of the area beyond it.
func TestRule1_BoundaryStartMovesTokenOut(t *testing.T) {
	s := newScene(t)
	s.seed(0, "study")

	s.event(10, "new", "a", "cam_lounge", nil)
	s.event(10.3, "update", "a", "cam_lounge", []string{"lounge_to_study"}, "lounge_to_study")

	s.empty("study")
	s.occupied("lounge")
	s.tokens(1)
	assert.Equal(t, []string{"lounge"}, s.tr.DrainEntries(), "coming out of the study is an entry")
}

func TestRule1_BoundaryStartWithoutTokenCreatesOne(t *testing.T) {
	s := newScene(t)
	s.event(10, "update", "a", "cam_lounge", []string{"lounge_to_study"}, "lounge_to_study")
	s.occupied("lounge")
	s.tokens(1)
}

// A track that ends in a boundary zone to an unseen area went through the doorway.
func TestEnd_BoundaryToUnseenMovesTokenIn(t *testing.T) {
	s := newScene(t)
	s.event(0, "update", "a", "cam_lounge", []string{"lounge_to_study"}, "lounge_to_study")
	s.event(2, "update", "a", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge")
	s.event(4, "end", "a", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge", "lounge_to_study")

	s.occupied("study")
	s.empty("lounge")
	s.tokens(1)
}

// "When I sit still behind the counter for 10 minutes, the kitchen stays occupied."
func TestEnd_RoomZoneTokenStaysUntilIdleLimit(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	end := s.walk(1, "a", "cam_lounge", "lounge", "kitchen")

	s.tick(end + 10*60)
	s.occupied("kitchen")
	s.tick(end + 19*60)
	s.occupied("kitchen")
	s.tick(end + 21*60)
	s.empty("kitchen")
	require.NotEmpty(t, s.tr.removed)
	assert.Contains(t, s.tr.removed[len(s.tr.removed)-1].Reason, "idle")
}

// "Another person sitting in the kitchen does not keep a phantom token alive." Each person's own track
// is the evidence for their token, not any person seen in the area.
func TestIdle_OtherPersonDoesNotKeepPhantomTokenAlive(t *testing.T) {
	s := newScene(t)
	limit := 10 * time.Minute
	s.tr.cfg.Areas["kitchen"].IdleLimit = &limit
	s.seed(0, "kitchen") // t1, the phantom: nobody holds it
	s.seed(0, "hall")    // t2, the person who walks in
	end := s.walk(1, "a", "cam_hall", "hall", "hall_to_kitchen")
	s.event(end+1, "update", "b", "cam_kitchen", []string{"kitchen"}, "kitchen")
	require.Equal(t, ruleHandoff, s.tr.active["b"].rule)
	require.Equal(t, "t2", s.tr.active["b"].tokenID)
	s.tokens(2)

	// The person stays in view of the kitchen camera for 15 minutes.
	for sec := end + 10; sec <= end+15*60; sec += 10 {
		s.event(sec, "update", "b", "cam_kitchen", []string{"kitchen"}, "kitchen")
		s.tick(sec)
	}

	s.tokens(1)
	assert.Contains(t, s.tr.tokens, "t2")
	require.NotEmpty(t, s.tr.removed)
	last := s.tr.removed[len(s.tr.removed)-1]
	assert.Equal(t, "t1", last.Token)
	assert.Equal(t, "idle for more than 10m0s", last.Reason)
}

// A person who sits still until Frigate loses them keeps their token while new tracks keep seeing them.
func TestIdle_NewTrackOfSamePersonKeepsToken(t *testing.T) {
	s := newScene(t)
	limit := 10 * time.Minute
	s.tr.cfg.Areas["kitchen"].IdleLimit = &limit
	s.seed(0, "kitchen")

	// Frigate loses the person and finds them again with a new track every 8 minutes, for 40 minutes.
	for i := 0; i < 5; i++ {
		start := float64(i*8*60) + 1
		end := s.walk(start, fmt.Sprintf("p%d", i), "cam_kitchen", "kitchen")
		last := s.tr.ended[len(s.tr.ended)-1]
		assert.Equal(t, ruleResume, last.rule)
		assert.Equal(t, "t1", last.tokenID)
		s.tick(end + 7*60)
	}
	s.tokens(1)
	s.occupied("kitchen")
	assert.Empty(t, s.tr.removed)
}

// Rule 2: a new track that starts where another just ended is the same person.
func TestRule2_HandoffKeepsOneToken(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	end := s.walk(1, "a", "cam_lounge", "lounge")
	s.walk(end+1, "b", "cam_kitchen", "kitchen")

	s.tokens(1)
	s.occupied("kitchen")
	s.empty("lounge")
}

func TestRule2_HandoffWindowExpires(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	end := s.walk(1, "a", "cam_lounge", "lounge")

	// Ten seconds later is outside the window. The lounge token is idle, so the person "resumes" there
	// only if they appear in the lounge. In the kitchen they are a new, unconfirmed track.
	s.event(end+10, "update", "b", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tokens(1)
	s.empty("kitchen")
	s.occupied("lounge")
}

// Two cameras that see the same person share one token.
func TestRule2_OverlappingCamerasShareToken(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")
	s.event(1.5, "update", "b", "cam_kitchen", []string{"lounge"}, "lounge")
	s.event(3, "update", "a", "cam_lounge", []string{"lounge", "kitchen"}, "kitchen")
	s.event(3.2, "update", "b", "cam_kitchen", []string{"lounge", "kitchen"}, "kitchen")

	s.tokens(1)
	s.occupied("kitchen")
	snap := s.tr.Snapshot()
	require.Len(t, snap.Tokens, 1)
	assert.ElementsMatch(t, []string{"a", "b"}, snap.Tokens[0].Tracks)
}

// A person who sat still until Frigate lost them is picked up again by the same token.
func TestResume_IdleTokenIsReused(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(300, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tokens(1)
	assert.Equal(t, ruleResume, s.tr.active["a"].rule)
	assert.Empty(t, s.tr.DrainEntries(), "standing up again is not an entry")
}

// Rule 3: a person who comes back from an unseen room is often tracked only after the doorway.
func TestRule3_NearDoorwayMovesTokenOut(t *testing.T) {
	s := newScene(t)
	s.seed(0, "study")
	s.event(120, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")

	s.empty("study")
	s.occupied("lounge")
	assert.Equal(t, ruleNearDoorway, s.tr.active["a"].rule)
}

// When an idle token and a doorway token could both explain a new track, the latest disappearance wins.
func TestResumeOrDoorway_MostRecentDisappearanceWins(t *testing.T) {
	s := newScene(t)
	s.seed(5, "lounge") // t1: sat still on the couch, last seen at 5 s
	s.seed(13, "study") // t2: went into the study at 13 s

	s.event(60, "update", "b", "cam_lounge", []string{"lounge"}, "lounge")
	assert.Equal(t, ruleNearDoorway, s.tr.active["b"].rule, "the study entry is newer than the couch")
	s.empty("study")
	s.tokens(2)

	s2 := newScene(t)
	s2.seed(13, "study")
	s2.seed(30, "lounge")
	s2.event(60, "update", "b", "cam_lounge", []string{"lounge"}, "lounge")
	assert.Equal(t, ruleResume, s2.tr.active["b"].rule, "the couch sitter was lost more recently")
	s2.occupied("study")
}

// "When I walk into the study, the lounge does not go dark while someone else is on the couch."
func TestStory_StudyEntryLeavesCouchSitter(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge") // on the couch, out of Frigate's view
	s.seed(0, "lounge") // walking
	s.event(1, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")
	s.event(3, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	s.event(5, "end", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")

	s.occupied("lounge", "study")
	s.tokens(2)
}

// Rule 4 and the false-person check: "A false person in the kitchen does not make it occupied."
func TestRule4_FalsePersonStaysUnconfirmed(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 1, false, true)
	s.seed(0, "hall")

	for i := 0.0; i < 30; i++ {
		s.event(10+i, "update", "ghost", "cam_kitchen", []string{"kitchen"}, "kitchen")
	}
	s.empty("kitchen")
	s.event(41, "end", "ghost", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.empty("kitchen")
	s.tokens(1)
	assert.Equal(t, "dropped: never confirmed", s.tr.ended[len(s.tr.ended)-1].outcome)
}

func TestRule4_ConfirmedWhenItWalks(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 1, false, true)
	s.seed(0, "hall")
	s.event(10, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.empty("kitchen")
	s.event(12, "update", "a", "cam_kitchen", []string{"kitchen", "lounge"}, "lounge")
	s.occupied("lounge")
	// The people count never removes a token: the hall token stays until its idle limit.
	s.tokens(2)
	s.occupied("hall")
}

func TestRule4_ConfirmedWhenFewerTokensThanPeople(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.event(10, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.occupied("kitchen")
}

func TestRule4_GuestsMakeTheCountUnknown(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, true, true)
	s.event(10, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.empty("kitchen")
}

// Frigate lost a person in the kitchen and finds them again in the lounge after the hand-off window. The
// new track is unconfirmed, because the lounge holds no token. When it confirms, it takes over the kitchen
// token, which no track follows, instead of making a second token for the same person.
func TestConfirm_TakesOverUnheldTokenNextDoor(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.seed(0, "bedroom")
	s.seed(0, "kitchen") // t2
	s.event(60, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")
	require.Equal(t, ruleUnconfirmed, s.tr.active["a"].rule)
	s.empty("lounge")

	s.event(62, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	s.tokens(2)
	s.occupied("lounge", "bedroom")
	s.empty("kitchen", "study")
	a := s.tr.active["a"]
	assert.True(t, a.confirmed)
	assert.Equal(t, ruleResume, a.rule)
	assert.Equal(t, "t2", a.tokenID)
	assert.Equal(t, "confirmed: reached a doorway; was in kitchen", s.tr.tokens["t2"].reason)
}

// When several tokens nearby could be the person, the one seen most recently is taken.
func TestConfirm_TakesTheTokenSeenMostRecently(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.seed(0, "lounge")   // t1: lost long ago
	s.seed(50, "kitchen") // t2: lost just now
	s.event(60, "update", "a", "cam_kitchen", []string{"hall_doormat"}, "hall_doormat")
	s.event(61, "update", "a", "cam_kitchen", []string{"hall_doormat", "kitchen"}, "kitchen")
	s.tokens(2)
	assert.Equal(t, "t2", s.tr.active["a"].tokenID)
}

// "Frigate keeps losing me in the open-plan kitchen and lounge. The house still counts one of me."
// Each time, the new track starts in the other area after the hand-off window, so no start rule matches.
// Before, each one made a new token when it walked, and the old token stayed until its idle limit.
func TestStory_RefoundPersonKeepsOneToken(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.seed(0, "bedroom") // the other person, asleep
	s.walk(1, "in", "cam_kitchen", "kitchen_to_hall", "kitchen")
	s.tokens(2)

	sec := 10.0
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("p%d", i)
		sec = s.walk(sec+10, id, "cam_lounge", "lounge", "kitchen")
		assert.Equal(t, ruleResume, s.tr.ended[len(s.tr.ended)-1].rule, "track %s", id)
		s.tokens(2)
	}
	s.occupied("kitchen", "bedroom")
	s.empty("lounge")
}

// "When a second person nobody saw arrive walks in next to me, they still count." The house has fewer
// tokens than people home, so the new track makes its own token.
func TestConfirm_SecondPersonGetsOwnTokenWhenCountIsShort(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.seed(0, "lounge") // sitting still, out of Frigate's view
	s.event(60, "update", "b", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(62, "update", "b", "cam_kitchen", []string{"kitchen", "lounge"}, "lounge")
	s.tokens(2)
	assert.Len(t, s.tr.tokensIn("lounge"), 2)
	// rule stays ruleUnconfirmed: a new token was minted (not a resume), so the original start rule is unchanged
	assert.Equal(t, ruleUnconfirmed, s.tr.active["b"].rule)
}

// A token a track still follows is a person in view. Another track on the same camera does not take it.
func TestConfirm_DoesNotTakeHeldToken(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 1, false, true)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen") // resumes t1
	s.event(10, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(10, "update", "b", "cam_kitchen", []string{"lounge"}, "lounge")
	s.event(11, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(12, "update", "b", "cam_kitchen", []string{"lounge", "kitchen"}, "kitchen")
	s.tokens(2)
	assert.NotEqual(t, s.tr.active["a"].tokenID, s.tr.active["b"].tokenID)
}

// A token in an unseen area is a person behind a door. A confirmed track next to it does not take it.
func TestConfirm_DoesNotTakeTokenInUnseenArea(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 1, false, true)
	s.seed(0, "study")
	s.event(60, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(62, "update", "a", "cam_kitchen", []string{"kitchen", "lounge"}, "lounge")
	s.tokens(2)
	s.occupied("study", "lounge")
}

// A track that ends at a boundary to a seen area moves its token there if no camera picks it up.
func TestEnd_BoundaryToSeenWithoutPickup(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(2, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.event(3, "end", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.tick(4)
	s.occupied("kitchen")
	s.tick(9)
	s.occupied("hall")
	s.empty("kitchen")
}

func TestEnd_BoundaryToSeenWithPickup(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.event(2, "end", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.event(2.4, "update", "b", "cam_hall", []string{"hall_to_kitchen"}, "hall_to_kitchen")
	s.event(3, "update", "b", "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	s.tick(10)

	s.tokens(1)
	s.occupied("hall")
	s.empty("kitchen")
	assert.Equal(t, ruleHandoff, s.tr.active["b"].rule)
}

// "When a camera goes offline, its rooms do not go dark."
func TestCameraFailure_FreezesAndResumesExpiry(t *testing.T) {
	s := newScene(t)
	s.tr.Heartbeat(at(0), "cam_hall")
	s.seed(0, "hall")
	s.walk(1, "a", "cam_hall", "hall") // hall idle limit 5m; last seen at 2s
	for sec := 10.0; sec <= 60; sec += 10 {
		s.tr.Heartbeat(at(sec), "cam_hall")
		s.tick(sec)
	}
	// 4 minutes in, the camera has stopped.
	s.tick(60 + 31)
	assert.True(t, s.tr.unknown("hall"))
	s.tick(60 + 30*60)
	s.occupied("hall")

	// It comes back 30 minutes later. About 3 of the 5 minutes remain.
	back := 60.0 + 30*60
	s.tr.Heartbeat(at(back), "cam_hall")
	s.tick(back)
	assert.False(t, s.tr.unknown("hall"))
	for sec := back + 10; sec <= back+5*60; sec += 10 {
		s.tr.Heartbeat(at(sec), "cam_hall")
		s.tick(sec)
		if sec == back+60 {
			s.occupied("hall")
		}
	}
	s.empty("hall")
}

// The idle clock counts from the token's last sighting, and that clock also pauses while the camera is down.
func TestCameraFailure_PausesLastSeenClock(t *testing.T) {
	s := newScene(t)
	s.tr.Heartbeat(at(0), "cam_hall")
	s.seed(0, "hall")
	end := s.walk(200, "a", "cam_hall", "hall") // resumes the token; last seen 3m22s after it arrived
	require.Equal(t, ruleResume, s.tr.ended[len(s.tr.ended)-1].rule)
	for sec := 10.0; sec <= end+10; sec += 10 {
		s.tr.Heartbeat(at(sec), "cam_hall")
		s.tick(sec)
	}
	s.tick(end + 10 + 31)
	require.True(t, s.tr.unknown("hall"))

	back := end + 10 + 30*60
	s.tr.Heartbeat(at(back), "cam_hall")
	s.tick(back)
	for sec := back + 10; sec <= back+5*60; sec += 10 {
		s.tr.Heartbeat(at(sec), "cam_hall")
		s.tick(sec)
		if sec == back+4*60 {
			s.occupied("hall") // about 40s of the 5m limit had passed when the camera stopped
		}
	}
	s.empty("hall")
}

func TestNobodyHome_ClearsTokensAfterDelay(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.seed(0, "study")
	s.tr.SetPeople(at(10), 0, false, false)
	s.tick(10 + 4*60)
	s.tokens(2)
	s.tick(10 + 5*60)
	s.tokens(0)
}

// awayScene starts a scene where nobody has been home since 10 s, and the first nobody-home sweep ran at 310 s.
func awayScene(t *testing.T) *scene {
	s := newScene(t)
	s.tr.SetPeople(at(10), 0, false, false)
	s.tick(10 + 5*60)
	require.True(t, s.tr.clearedAway)
	return s
}

// A false detection in the empty house after the first sweep makes a token. It goes once it is
// nobody_home_delay old, long before the kitchen's 20 min idle limit.
func TestNobodyHome_RemovesLaterTokenOnceOldEnough(t *testing.T) {
	s := awayScene(t)
	s.walk(400, "ghost", "cam_kitchen", "kitchen_to_hall", "kitchen") // token made at 401
	s.occupied("kitchen")
	s.tick(401 + 5*60 - 1)
	s.occupied("kitchen")
	s.tick(401 + 5*60)
	s.empty("kitchen")
	s.tokens(0)
	require.NotEmpty(t, s.tr.removed)
	assert.Equal(t, "nobody home", s.tr.removed[len(s.tr.removed)-1].Reason)
}

// The bedroom has no idle limit, so before this a false detection could leave a token there for ever. Age
// counts from when the token was made: the same false detection firing again moves the token out and back,
// and that does not make it younger.
func TestNobodyHome_RemovesTokenInAreaWithNoIdleLimit(t *testing.T) {
	s := awayScene(t)
	require.Nil(t, s.tr.cfg.Areas["bedroom"].IdleLimit)
	s.walk(400, "ghost1", "cam_hall", "hall_to_bedroom") // token made in the hall at 401, in the bedroom at 402
	s.occupied("bedroom")
	s.walk(600, "ghost2", "cam_hall", "hall_to_bedroom") // takes the same token out and back
	s.occupied("bedroom")
	s.tokens(1)
	s.tick(401 + 5*60 - 1)
	s.occupied("bedroom")
	s.tick(401 + 5*60)
	s.empty("bedroom")
}

// A bed sensor that turns on in the empty house makes a token. It goes too.
func TestNobodyHome_RemovesBedSensorToken(t *testing.T) {
	s := awayScene(t)
	s.tr.SensorChanged(at(400), "binary_sensor.example_bed_presence", "off", "on")
	s.occupied("bedroom")
	s.tick(400 + 5*60)
	s.empty("bedroom")
}

// With someone home, the age of a token does not matter.
func TestNobodyHome_KeepsTokensWhileSomeoneHome(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 1, false, true)
	s.walk(10, "a", "cam_hall", "hall_to_bedroom")
	for sec := 20.0; sec <= 3*3600; sec += 60 {
		s.tick(sec)
	}
	s.occupied("bedroom")

	// The same after an away period whose first sweep already ran.
	s = awayScene(t)
	s.tr.SetPeople(at(350), 1, false, true)
	s.walk(400, "a", "cam_hall", "hall_to_bedroom")
	for sec := 410.0; sec <= 3*3600; sec += 60 {
		s.tick(sec)
	}
	s.occupied("bedroom")
}

// Someone who comes home before their token is nobody_home_delay old keeps it.
func TestNobodyHome_ArrivalBeforeDelayKeepsToken(t *testing.T) {
	s := awayScene(t)
	s.walk(400, "a", "cam_hall", "hall_to_bedroom") // token made at 401
	s.tick(600)
	s.tr.SetPeople(at(650), 1, false, true)
	for sec := 660.0; sec <= 3*3600; sec += 60 {
		s.tick(sec)
	}
	s.occupied("bedroom")
}

// Guests are not counted in isAnyoneHome. While they are flagged, only the first sweep runs, so a guest
// walking about keeps their token.
func TestNobodyHome_GuestsKeepLaterTokens(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.tr.SetPeople(at(10), 0, true, false)
	s.tick(10 + 5*60)
	s.tokens(0) // the first sweep runs, as before
	s.walk(400, "g", "cam_hall", "hall_to_bedroom")
	s.tick(401 + 5*60)
	s.tick(3600)
	s.occupied("bedroom")

	// When the guest flag clears, a token already old enough goes at the next tick.
	s.tr.SetPeople(at(3601), 0, false, false)
	s.tick(3602)
	s.empty("bedroom")
}

// After a restart the age of a restored token does not clear it at once: nobody home starts counting
// from the first people update, and the first sweep comes nobody_home_delay later, as before.
func TestNobodyHome_RestoredTokenWaitsForFirstSweep(t *testing.T) {
	s := newScene(t)
	s.tr.Restore(at(0), []KeptToken{{Area: "bedroom", Since: at(-3600)}})
	s.tr.SetPeople(at(1), 0, false, false)
	s.tick(2)
	s.tick(1 + 5*60 - 1)
	s.occupied("bedroom")
	s.tick(1 + 5*60)
	s.empty("bedroom")
}

// The people count does not cap tokens. Guests are not counted, and a dropped token can be the wrong person.
func TestPeopleCount_DoesNotRemoveTokens(t *testing.T) {
	s := newScene(t)
	s.seed(0, "study")
	s.seed(100, "kitchen")
	s.tr.SetPeople(at(200), 1, false, true)
	s.tick(201)
	s.tokens(2)
	s.occupied("kitchen", "study")
}

// A track ends in a doorway to a seen area that an online camera covers, and no camera picks the person
// up. They stepped into the doorway and back, or Frigate lost someone standing near it: the token stays.
func TestEnd_BoundaryToCoveredAreaWithoutPickupStays(t *testing.T) {
	s := newScene(t)
	s.tr.addCameraArea("cam_hall", "hall") // as from a config cameras: entry or an earlier hall zone
	for sec := 0.0; sec <= 10; sec++ {
		s.tr.Heartbeat(at(sec), "cam_hall")
	}
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(2, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.event(3, "end", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s.tick(9)
	s.occupied("kitchen")
	s.empty("hall")
	assert.Contains(t, s.tr.ended[len(s.tr.ended)-1].outcome, "token stays in kitchen")
}

// The new camera's first message lists a room and the doorway the person came through. The old track has
// not ended yet. The token is handed over through the doorway instead of making a second one.
func TestHandoff_ThroughDoorwayInFirstMessage(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(2, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen", "kitchen_to_hall")
	s.event(4, "update", "b", "cam_hall", []string{"hall", "hall_to_kitchen"}, "hall_to_kitchen")
	s.event(5, "update", "b", "cam_hall", []string{"hall", "hall_to_kitchen"}, "hall")
	s.event(6, "end", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"})
	s.tick(20)
	s.tokens(1)
	s.occupied("hall")
	s.empty("kitchen")
	assert.Equal(t, ruleHandoff, s.tr.active["b"].rule)
}

// Frigate ends a track a few seconds after the person leaves view. A person who stepped into an unseen
// room and came straight back starts a new track in the same doorway before the old one ends. That is one
// person: the old track's end must not leave a token in the unseen room.
func TestTwin_CameStraightBackBeforeOldTrackEnded(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")
	s.event(2, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	s.event(2.5, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"})
	s.event(5, "update", "b", "cam_lounge", []string{"lounge_to_study"}, "lounge_to_study")
	s.event(5.5, "end", "a", "cam_lounge", []string{"lounge", "lounge_to_study"})
	s.event(6, "update", "b", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge")
	s.tokens(1)
	s.occupied("lounge")
	s.empty("study")
}

// A track still sending updates is a different person, even in the same doorway.
func TestTwin_NotWhileOldTrackIsStillInView(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")
	s.event(2, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	s.event(2.2, "update", "b", "cam_lounge", []string{"lounge_to_study"}, "lounge_to_study")
	s.tokens(2)
}

func TestBedSensor_EnsuresToken(t *testing.T) {
	s := newScene(t)
	s.tr.BedOccupied(at(0), "bedroom", bedA)
	s.occupied("bedroom")
	s.tr.BedOccupied(at(1), "bedroom", bedA)
	s.tokens(1)
	s.tick(48 * 3600)
	s.occupied("bedroom") // no idle limit
	assert.Empty(t, s.tr.DrainEntries(), "a bed sensor is not an entry")
}

// The two bed sensors of a shared bed in the example bedroom.
const (
	bedA = "binary_sensor.example_bed_presence"
	bedB = "binary_sensor.example_bed_presence_2"
)

// twoBedScene is the example house with a second bed sensor in the bedroom, and two people home.
func twoBedScene(t *testing.T) *scene {
	s := newScene(t)
	s.tr.cfg.Areas["bedroom"].BedSensors = append(s.tr.cfg.Areas["bedroom"].BedSensors, bedB)
	s.tr.SetPeople(at(0), 2, false, true)
	return s
}

// bed reports a bed sensor change.
func (s *scene) bed(sec float64, entity, from, to string) {
	s.tr.SensorChanged(at(sec), entity, from, to)
}

// weakTrack is a short track that stays in one kitchen zone. Only the people count can confirm it.
func (s *scene) weakTrack(sec float64, id string) {
	s.event(sec, "update", id, "cam_kitchen", []string{"kitchen"}, "kitchen")
}

// "We are both asleep in the bedroom. A false person in the kitchen does not count as a third token."
// The bedroom holds one token for both beds, by design. Each occupied bed counts as a person, so the house
// is not short of tokens and the false track stays unconfirmed.
func TestBedCount_TwoBedsOneTokenAccountForTwoPeople(t *testing.T) {
	s := twoBedScene(t)
	s.bed(0, bedA, "off", "on")
	s.bed(1, bedB, "off", "on")
	s.tokens(1)
	s.occupied("bedroom")

	s.weakTrack(60, "ghost")
	s.empty("kitchen")
	s.tokens(1)
	assert.False(t, s.tr.active["ghost"].confirmed)
}

// "When only one of us is in bed, the other still counts." One occupied bed and one token account for one
// person, so a track elsewhere is the second person and confirms.
func TestBedCount_OneBedStillLeavesSomeoneUnaccounted(t *testing.T) {
	s := twoBedScene(t)
	s.bed(0, bedA, "off", "on")
	s.tokens(1)

	s.weakTrack(60, "b")
	s.occupied("kitchen")
	s.tokens(2)
	assert.Equal(t, "confirmed: fewer tokens than people home", s.tr.tokens[s.tr.active["b"].tokenID].reason)
}

// Some bed sensors poll a cloud service and all drop to off, or unavailable, together for a polling period
// or two while the sleepers stay in bed. Such a blip must not let a false track confirm.
func TestBedCount_PollingBlipKeepsBedsCounted(t *testing.T) {
	s := twoBedScene(t)
	s.bed(0, bedA, "off", "on")
	s.bed(0, bedB, "off", "on")

	t.Log("both beds report off for a polling period, then on again")
	s.bed(100, bedA, "on", "off")
	s.bed(100, bedB, "on", "off")
	s.weakTrack(110, "g1")
	s.bed(131, bedA, "off", "on")
	s.bed(131, bedB, "off", "on")
	s.weakTrack(140, "g2")

	t.Log("both beds go unavailable for a long time")
	s.bed(200, bedA, "on", "unavailable")
	s.bed(200, bedB, "on", "unavailable")
	s.weakTrack(3600, "g3")

	t.Log("they come back off, then on, within the grace")
	s.bed(3610, bedA, "unavailable", "off")
	s.bed(3610, bedB, "unavailable", "off")
	s.weakTrack(3620, "g4")
	s.bed(3640, bedA, "off", "on")
	s.bed(3640, bedB, "off", "on")

	s.empty("kitchen")
	s.tokens(1)
	for _, id := range []string{"g1", "g2", "g3", "g4"} {
		assert.False(t, s.tr.active[id].confirmed, "track %s", id)
	}
}

// A bed that stays off past the grace no longer counts: the person got up.
func TestBedCount_BedOffPastGraceStopsCounting(t *testing.T) {
	s := twoBedScene(t)
	s.bed(0, bedA, "off", "on")
	s.bed(0, bedB, "off", "on")
	s.bed(100, bedB, "on", "off")

	s.weakTrack(100+bedOffGrace.Seconds()-1, "early")
	s.empty("kitchen")
	assert.False(t, s.tr.active["early"].confirmed)

	s.weakTrack(100+bedOffGrace.Seconds()+1, "late")
	s.occupied("kitchen")
	s.tokens(2)
}

// Frigate often ends a track with no current zones. The last zone the person stood in decides.
func TestEnd_EmptyCurrentZonesUsesLastNonEmpty(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge", "kitchen"}, "kitchen")
	s.event(2, "update", "a", "cam_lounge", []string{"lounge", "kitchen", "lounge_to_study"}, "lounge_to_study")
	s.event(3, "update", "a", "cam_lounge", []string{"lounge", "kitchen", "lounge_to_study"}, "lounge")
	s.event(4, "update", "a", "cam_lounge", []string{"lounge", "kitchen", "lounge_to_study"})
	s.event(5, "end", "a", "cam_lounge", []string{"lounge", "kitchen", "lounge_to_study"})
	s.occupied("lounge")
	s.empty("study")
}

func TestReconnected_EndsOpenTracks(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	s.tr.Reconnected(at(2))
	assert.Empty(t, s.tr.active)
	s.occupied("study")
}

// Frigate sometimes stops sending messages for a track and never sends end. After track_silence_timeout
// the plugin ends the track itself, and the end rules apply as if Frigate had ended it.
func TestSilentTrack_EndedAfterTimeout(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(2, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	require.Equal(t, ruleResume, s.tr.active["a"].rule)

	s.tick(2 + 60)
	assert.Contains(t, s.tr.active, "a", "the track may stay silent for the whole timeout")
	s.tick(2 + 61)
	assert.Empty(t, s.tr.active)
	last := s.tr.ended[len(s.tr.ended)-1]
	assert.Equal(t, "no update from Frigate for 1m0s; token stays in kitchen", last.outcome)
	assert.Equal(t, at(2), last.end, "the track counts as ended at its last message")
	assert.False(t, s.tr.held("t1"), "the token is free again")
	s.tokens(1)
	s.occupied("kitchen")
}

// The end rules use the silent track's last zone, as for an end from Frigate.
func TestSilentTrack_EndRulesUseLastZone(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	s.tick(62)
	s.occupied("study")
	s.empty("lounge")

	// Nobody picked the person up in the hand-off window, which ended long ago: the token moves at once.
	s2 := newScene(t)
	s2.seed(0, "kitchen")
	s2.event(1, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	s2.tick(62)
	s2.occupied("hall")
	s2.empty("kitchen")
}

// When an online camera sees the target area, the token stays. The outcome still says the track went silent.
func TestSilentTrack_EndAtDoorwayToCoveredAreaKeepsToken(t *testing.T) {
	s := newScene(t)
	s.tr.addCameraArea("cam_hall", "hall")
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	for sec := 0.0; sec <= 62; sec++ {
		s.tr.Heartbeat(at(sec), "cam_hall")
		s.tick(sec)
	}
	s.occupied("kitchen")
	s.empty("hall")
	assert.Equal(t, "no update from Frigate for 1m0s; no camera picked the person up; token stays in kitchen",
		s.tr.ended[len(s.tr.ended)-1].outcome)
}

// A track that entered a zone but was never confirmed is still reported as dropped.
func TestSilentTrack_UnconfirmedIsDropped(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 1, false, true)
	s.seed(0, "hall")
	s.event(1, "update", "ghost", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tick(62)
	assert.Empty(t, s.tr.active)
	assert.Equal(t, "no update from Frigate for 1m0s; dropped: never confirmed", s.tr.ended[len(s.tr.ended)-1].outcome)
	s.empty("kitchen")
}

// A track that never entered a known zone is dropped, as an end from Frigate would drop it.
func TestSilentTrack_NeverStartedIsDropped(t *testing.T) {
	s := newScene(t)
	s.event(1, "update", "a", "cam_lounge", []string{"garden"}, "garden")
	s.tick(62)
	assert.Empty(t, s.tr.active)
	assert.Equal(t, "dropped: no update from Frigate for 1m0s", s.tr.ended[len(s.tr.ended)-1].outcome)
	s.tokens(0)
}

// "A track that Frigate never ends does not keep the kitchen occupied forever." Once the silent track ends,
// its token expires after the area's idle limit, counted from the track's last message.
func TestSilentTrack_TokenIdlesOut(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	for sec := 2.0; sec <= 1+19*60; sec += 10 {
		s.tick(sec)
	}
	s.occupied("kitchen")
	for sec := 2.0 + 19*60; sec <= 1+21*60; sec += 10 {
		s.tick(sec)
	}
	s.empty("kitchen")
	require.NotEmpty(t, s.tr.removed)
	last := s.tr.removed[len(s.tr.removed)-1]
	assert.Equal(t, "t1", last.Token)
	assert.Equal(t, "idle for more than 20m0s", last.Reason)
}

// "When Frigate finds me again with a new track, I keep my token." Before silent tracks ended, the old track
// held the token, so the new track got a second token for the same person.
func TestSilentTrack_NewTrackResumesFreedToken(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tick(62)

	s.event(70, "update", "b", "cam_kitchen", []string{"kitchen"}, "kitchen")
	assert.Equal(t, ruleResume, s.tr.active["b"].rule)
	assert.Equal(t, "t1", s.tr.active["b"].tokenID)
	s.tokens(1)
}

// A message that arrives after the plugin ended a silent track starts a new track with the same ID. It
// takes the token back by the resume rule.
func TestSilentTrack_LateMessageResumesToken(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	s.event(1, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tick(62)
	require.Empty(t, s.tr.active)

	s.event(90, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
	require.Contains(t, s.tr.active, "a")
	assert.Equal(t, ruleResume, s.tr.active["a"].rule)
	assert.Equal(t, "t1", s.tr.active["a"].tokenID)
	s.tokens(1)
}

// A person who sits still keeps getting updates from Frigate every few seconds, so their track never ends.
func TestSilentTrack_StillPersonIsNeverEnded(t *testing.T) {
	s := newScene(t)
	s.seed(0, "kitchen")
	for sec := 1.0; sec <= 30*60; sec++ {
		if int(sec)%10 == 1 {
			s.event(sec, "update", "a", "cam_kitchen", []string{"kitchen"}, "kitchen")
		}
		s.tick(sec)
	}
	require.Contains(t, s.tr.active, "a")
	assert.Equal(t, at(1), s.tr.active["a"].start, "still the first track")
	assert.Empty(t, s.tr.ended)
	assert.Empty(t, s.tr.removed)
	s.occupied("kitchen")
}

// A camera that goes offline stops sending messages for its tracks too, so they end. Its areas are unknown,
// so the freed token does not expire while the camera is down.
func TestSilentTrack_OfflineCameraKeepsToken(t *testing.T) {
	s := newScene(t)
	s.tr.Heartbeat(at(0), "cam_hall")
	s.seed(0, "hall")
	s.event(1, "update", "a", "cam_hall", []string{"hall"}, "hall")

	s.tick(32)
	require.True(t, s.tr.unknown("hall"))
	s.tick(62)
	assert.Empty(t, s.tr.active)
	s.tick(60 * 60) // far past the hall's 5 min idle limit
	s.occupied("hall")
}

func TestUnknownZonesAndFalsePositives(t *testing.T) {
	s := newScene(t)
	s.event(1, "update", "a", "cam_lounge", []string{"garden"}, "garden")
	s.event(2, "end", "a", "cam_lounge", []string{"garden"}, "garden")
	assert.Equal(t, []string{"garden"}, s.tr.Snapshot().UnknownZones)
	s.tokens(0)

	s.tr.HandleEvent(at(3), FrigateEvent{Type: "update", After: FrigateObject{
		ID: "fp", Camera: "cam_lounge", Label: "person", FalsePositive: true,
		EnteredZones: []string{"lounge_to_study"}, CurrentZones: []string{"lounge_to_study"},
	}})
	s.tokens(0)

	s.tr.HandleEvent(at(4), FrigateEvent{Type: "update", After: FrigateObject{
		ID: "cat", Camera: "cam_lounge", Label: "cat", EnteredZones: []string{"lounge_to_study"},
	}})
	s.tokens(0)
}

func TestOutputs(t *testing.T) {
	s := newScene(t)
	assert.Equal(t, map[string]bool{"isKitchenOccupied": false}, s.tr.Outputs())
	s.seed(0, "kitchen")
	assert.Equal(t, map[string]bool{"isKitchenOccupied": true}, s.tr.Outputs())
}

func TestSnapshot(t *testing.T) {
	s := newScene(t)
	s.tr.Heartbeat(at(0), "cam_lounge")
	s.event(1, "update", "a", "cam_lounge", []string{"lounge_to_study"}, "lounge_to_study")
	snap := s.tr.Snapshot()
	assert.True(t, snap.Areas["lounge"].Occupied)
	assert.Equal(t, 1, snap.EventsHandled)
	require.Len(t, snap.ActiveTracks, 1)
	assert.Equal(t, ruleBoundaryExit, snap.ActiveTracks[0].Rule)
	assert.True(t, snap.Cameras["cam_lounge"].Online)
	assert.Contains(t, snap.Cameras["cam_lounge"].Areas, "lounge")
	require.NotNil(t, snap.LastEntry)
	assert.Equal(t, "lounge", snap.LastEntry.Area)
}

const yardPerson = "binary_sensor.example_yard_person"

// walkToPorch walks a person from the hall out through hall_to_porch, starting at sec. The track ends 4 s
// after the person leaves view, as Frigate's do. It returns when the porch token arrives.
func (s *scene) walkToPorch(sec float64, id string) float64 {
	s.event(sec, "update", id, "cam_hall", []string{"hall"}, "hall")
	s.event(sec+1, "update", id, "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.event(sec+5, "end", id, "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.occupied("porch")
	return sec + 5
}

// "When I walk out the front door, the porch does not stay occupied."
func TestExit_SensorAfterArrivalRemovesToken(t *testing.T) {
	s := newScene(t)
	arrived := s.walkToPorch(0, "a")
	s.tr.SensorChanged(at(arrived+3), yardPerson, "off", "on")
	s.empty("porch")
	s.tokens(0)
	assert.Contains(t, s.tr.removed[len(s.tr.removed)-1].Reason, "went outside")
}

// Frigate ends a track a few seconds late, so the yard can see the person before the token arrives.
func TestExit_SensorJustBeforeArrivalRemovesToken(t *testing.T) {
	s := newScene(t)
	s.event(0, "update", "a", "cam_hall", []string{"hall"}, "hall")
	s.event(1, "update", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.tr.SensorChanged(at(3), yardPerson, "unknown", "on")
	s.event(5, "end", "a", "cam_hall", []string{"hall", "hall_to_porch"}, "hall_to_porch")
	s.occupied("porch")
	s.tick(6)
	s.empty("porch")
}

// "When I go to the door to let a visitor in, my token stays." The visitor was outside first.
func TestExit_VisitorAlreadyOutsideKeepsToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), yardPerson, "off", "on")
	arrived := s.walkToPorch(20, "a")
	s.tick(arrived + 1)
	s.tick(arrived + 10)
	s.occupied("porch")
}

// A person outside long after someone went to the porch says nothing about that person.
func TestExit_SensorAfterWindowKeepsToken(t *testing.T) {
	s := newScene(t)
	arrived := s.walkToPorch(0, "a")
	s.tr.SensorChanged(at(arrived+31), yardPerson, "off", "on")
	s.occupied("porch")
}

// One person outside removes one token. A sensor that was already on is not a new person.
func TestExit_OneTurnOnRemovesOneToken(t *testing.T) {
	s := newScene(t)
	s.seed(0, "porch")
	s.seed(1, "porch")
	arrived := 1.0
	s.tokens(2)
	s.tr.SensorChanged(at(arrived+1), yardPerson, "off", "on")
	s.tokens(1)
	s.tr.SensorChanged(at(arrived+2), yardPerson, "on", "on")
	s.tokens(1)
	s.tr.SensorChanged(at(arrived+3), yardPerson, "on", "off")
	s.tr.SensorChanged(at(arrived+4), yardPerson, "off", "on")
	s.tokens(0)
}

// A person who comes back in through the doorway gets a token again.
func TestExit_ComingBackInCreatesToken(t *testing.T) {
	s := newScene(t)
	arrived := s.walkToPorch(0, "a")
	s.tr.SensorChanged(at(arrived+2), yardPerson, "off", "on")
	s.empty("porch")
	s.event(arrived+60, "update", "b", "cam_hall", []string{"hall_to_porch"}, "hall_to_porch")
	s.occupied("hall")
}

// A bed sensor goes through SensorChanged too.
func TestSensorChanged_BedSensor(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), "binary_sensor.example_bed_presence", "off", "on")
	s.occupied("bedroom")
	s.tr.SensorChanged(at(1), "binary_sensor.unrelated", "off", "on")
	s.tokens(1)
}

const (
	doNotDisturb = "input_boolean.example_do_not_disturb"
	bedroomDoor  = "binary_sensor.example_bedroom_door"
)

// "While do-not-disturb is on, the bedroom stays occupied, even if the camera thought we walked out."
func TestPresenceSensor_EnsuresToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), doNotDisturb, "off", "on")
	s.occupied("bedroom")
	s.tokens(1)
	for _, tok := range s.tr.tokens {
		assert.Contains(t, tok.reason, doNotDisturb)
	}
	s.tr.SensorChanged(at(1), doNotDisturb, "on", "on")
	s.tokens(1)
	s.tr.SensorChanged(at(2), doNotDisturb, "on", "off")
	s.occupied("bedroom") // turning off is not a person leaving
	s.tick(48 * 3600)
	s.occupied("bedroom")
	assert.Empty(t, s.tr.DrainEntries(), "a presence sensor is not an entry")
}

// "While do-not-disturb is on, a sighting at the bedroom door does not leave the bedroom empty."
func TestPresenceSensor_KeepsTokenWhileOn(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), doNotDisturb, "off", "on")
	s.walk(10, "a", "cam_hall", "hall_to_bedroom", "hall")
	s.empty("bedroom") // the camera moved the token out
	s.tick(20)
	s.occupied("bedroom")

	// Once it is off, a person who walks out leaves the bedroom empty.
	s.tr.SensorChanged(at(30), doNotDisturb, "on", "off")
	s.walk(40, "b", "cam_hall", "hall_to_bedroom", "hall")
	s.tick(50)
	s.empty("bedroom")
}

// A helper left on in an empty house does not keep a token.
func TestPresenceSensor_NobodyHome(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 0, false, false)
	s.tr.SensorChanged(at(1), doNotDisturb, "off", "on")
	s.tick(10 * 60)
	s.empty("bedroom")
}

// "When the bedroom door opens or closes, someone is in there."
func TestDoorSensor_ChangeEnsuresToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), bedroomDoor, "on", "off")
	s.occupied("bedroom")
	s.tokens(1)
	for _, tok := range s.tr.tokens {
		assert.Contains(t, tok.reason, bedroomDoor)
	}
	s.tr.SensorChanged(at(10), bedroomDoor, "off", "on")
	s.tokens(1)
}

// A door sensor that comes back from unavailable, or reports the same state again, did not move.
func TestDoorSensor_NoChangeNoToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), bedroomDoor, "unavailable", "off")
	s.tr.SensorChanged(at(1), bedroomDoor, "", "on")
	s.tr.SensorChanged(at(2), bedroomDoor, "on", "unavailable")
	s.tr.SensorChanged(at(3), bedroomDoor, "on", "on")
	s.empty("bedroom")
}

// "When I walk out of the bedroom and close the door behind me, the bedroom does not look occupied."
func TestDoorSensor_LeaverClosingDoorAddsNoToken(t *testing.T) {
	s := newScene(t)
	s.seed(0, "bedroom")
	s.tr.SensorChanged(at(1), bedroomDoor, "off", "on")
	s.tokens(1) // the person who is about to leave already holds the bedroom token
	left := s.walk(2, "a", "cam_hall", "hall_to_bedroom", "hall")
	s.empty("bedroom")
	s.occupied("hall")
	s.tr.SensorChanged(at(left+10), bedroomDoor, "on", "off")
	s.empty("bedroom")

	// Long after, the door moves again: someone is in there.
	s.tr.SensorChanged(at(left+600), bedroomDoor, "off", "on")
	s.occupied("bedroom")
}

const (
	streetPerson = "binary_sensor.example_street_person"
	porchUnlock  = "input_boolean.example_porch_door_unlocked"
)

// "If they appear farther away, then right at the door, they're arriving." The door then unlocks.
func TestArrival_FarThenNearThenUnlockCreatesToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), streetPerson, "off", "on")
	s.tr.SensorChanged(at(8), yardPerson, "off", "on")
	s.empty("porch")
	s.tr.SensorChanged(at(15), porchUnlock, "off", "on")
	s.occupied("porch")
	s.tokens(1)
	for _, tok := range s.tr.tokens {
		assert.Contains(t, tok.reason, "came in")
	}
	assert.Contains(t, s.tr.DrainEntries(), "porch")
}

// The arrival token is the person the hall camera then sees come in.
func TestArrival_TokenWalksIn(t *testing.T) {
	s := newScene(t)
	s.tr.Heartbeat(at(0), "cam_hall")
	s.tr.SensorChanged(at(0), streetPerson, "off", "on")
	s.tr.SensorChanged(at(8), yardPerson, "off", "on")
	s.tr.SensorChanged(at(15), porchUnlock, "off", "on")
	s.event(20, "update", "a", "cam_hall", []string{"hall_to_porch"}, "hall_to_porch")
	s.event(21, "update", "a", "cam_hall", []string{"hall_to_porch", "hall"}, "hall")
	s.occupied("hall")
	s.empty("porch")
	s.tokens(1)
}

// A visitor walks up to the door and the door is not opened: no token.
func TestArrival_VisitorWithoutUnlockGetsNoToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), streetPerson, "off", "on")
	s.tr.SensorChanged(at(8), yardPerson, "off", "on")
	s.tick(70)
	s.tr.SensorChanged(at(75), porchUnlock, "off", "on")
	s.tokens(0)
}

// "If they appear right at the door, then farther away, they're leaving." Both cameras see a person at
// the door, so the street camera turns on with the yard camera, not before it. The exit rule still applies.
func TestArrival_LeavingStillRemovesToken(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), porchUnlock, "off", "on") // unlocked from inside: no arrival
	arrived := s.walkToPorch(1, "a")
	s.tr.SensorChanged(at(arrived+0.5), streetPerson, "off", "on")
	s.tr.SensorChanged(at(arrived+1.3), yardPerson, "off", "on")
	s.empty("porch")
	s.tokens(0)
}

// An approach long before the door is somebody else, so the door sensor is an exit as usual.
func TestArrival_OldApproachIsNotAnArrival(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), streetPerson, "off", "on")
	arrived := s.walkToPorch(100, "a")
	s.tr.SensorChanged(at(arrived+2), yardPerson, "off", "on")
	s.tokens(0)
}

// An unlock with nobody walking up does nothing.
func TestArrival_UnlockAloneDoesNothing(t *testing.T) {
	s := newScene(t)
	s.tr.SensorChanged(at(0), porchUnlock, "off", "on")
	s.tokens(0)
}

func TestVacuum_AreaDoesNotSuppressPersonTrack(t *testing.T) {
	s := newScene(t)
	s.tr.SetVacuumArea(at(0), "study")
	s.walk(0, "p", "cam_lounge", "lounge", "lounge_to_study")
	s.occupied("study")
}

// A non-false-positive track that starts in a boundary zone is confirmed immediately (rule 1)
// and moves the token from the adjacent area. This is the documented behavior: a robot exiting
// an unseen area and a real person doing the same look identical, so robot location cannot guard
// that path. Upstream false-positive rejection or vacuum_min_score protects there.
func TestVacuum_BoundaryZoneNonFalsePositiveMovesToken(t *testing.T) {
	s := newScene(t)
	s.tr.SetVacuumArea(at(0), "hall")
	s.seed(0, "bedroom") // sleeper's token is in the bedroom
	// A non-false-positive track appears in the boundary zone between hall and bedroom.
	// Rule 1 confirms it immediately: "came out of bedroom". The bedroom token moves to the hall.
	s.event(120, "update", "r", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	s.occupied("hall")
	s.empty("bedroom")
	assert.True(t, s.tr.active["r"].confirmed)
}

// sighting returns how long the unbroken sighting in an area went on, and when it began, in seconds from t0.
func (s *scene) sighting(area string) (start, length float64) {
	a := s.tr.Snapshot().Areas[area]
	return a.PersonSince.Sub(t0).Seconds(), a.LastPersonAt.Sub(a.PersonSince).Seconds()
}

// "A detection that flickers is not a person who stays." Many short tracks with breaks between them do not
// add up to one long sighting.
func TestSighting_ShortTracksDoNotAddUp(t *testing.T) {
	s := newScene(t)
	sec := 0.0
	for i := 0; i < 30; i++ {
		begin := sec
		sec = s.walk(begin, fmt.Sprintf("blip%d", i), "cam_hall", "hall_to_kitchen", "hall")
		start, length := s.sighting("hall")
		assert.Equal(t, begin, start, "sighting %d begins with its own track", i)
		assert.Equal(t, 3.0, length, "sighting %d", i)
		sec += 8
	}
	s.occupied("hall")
}

// One track is one unbroken sighting, also when Frigate sends nothing for a while.
func TestSighting_OneTrackIsUnbrokenWhileItIsSilent(t *testing.T) {
	s := newScene(t)
	s.event(0, "new", "a", "cam_hall", nil)
	s.event(1, "update", "a", "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	s.event(90, "update", "a", "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	start, length := s.sighting("hall")
	assert.Equal(t, 0.0, start)
	assert.Equal(t, 90.0, length)
}

// Frigate sometimes ends a track and finds the same person again at once. A new track that begins within
// sightingGap of the last message goes on with the sighting. A later one begins a new sighting.
func TestSighting_GapBetweenTracks(t *testing.T) {
	s := newScene(t)
	end := s.walk(0, "a", "cam_hall", "hall_to_kitchen", "hall")
	s.event(end+2, "new", "b", "cam_hall", nil)
	s.event(end+6, "update", "b", "cam_hall", []string{"hall"}, "hall")
	start, length := s.sighting("hall")
	assert.Equal(t, 0.0, start, "the second track began 2 seconds after the first ended")
	assert.Equal(t, end+6, length)
	s.event(end+7, "end", "b", "cam_hall", []string{"hall"}, "hall")

	s.event(end+9.5, "new", "c", "cam_hall", nil)
	s.event(end+10, "update", "c", "cam_hall", []string{"hall"}, "hall")
	start, length = s.sighting("hall")
	assert.Equal(t, end+9.5, start, "the third track began 2.5 seconds after the second ended")
	assert.Equal(t, 0.5, length)
}

// A short track that comes while another track is still in the area does not break that track's sighting.
func TestSighting_SecondTrackDoesNotBreakTheFirst(t *testing.T) {
	s := newScene(t)
	s.tr.SetPeople(at(0), 2, false, true)
	s.event(0, "new", "a", "cam_hall", nil)
	s.event(1, "update", "a", "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	s.walk(60, "b", "cam_hall", "hall")
	start, _ := s.sighting("hall")
	assert.Equal(t, 0.0, start)
	s.event(100, "update", "a", "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	start, length := s.sighting("hall")
	assert.Equal(t, 0.0, start)
	assert.Equal(t, 100.0, length)
}

// A person who walks into another area brings their sighting along: the camera never lost them.
func TestSighting_WalksIntoAnotherArea(t *testing.T) {
	s := newScene(t)
	s.seed(0, "lounge")
	s.event(10, "new", "a", "cam_lounge", nil)
	s.event(11, "update", "a", "cam_lounge", []string{"lounge"}, "lounge")
	s.event(40, "update", "a", "cam_lounge", []string{"lounge", "kitchen"}, "kitchen")
	start, length := s.sighting("kitchen")
	assert.Equal(t, 10.0, start)
	assert.Equal(t, 30.0, length)
}

// sizeScene is the example house with a person size on the kitchen camera.
func sizeScene(t *testing.T) *scene {
	s := newScene(t)
	s.tr.cfg.MinPersonSize = map[string][]PersonSize{"cam_kitchen": {{Y: 100, MinArea: 1000}, {Y: 300, MinArea: 5000}}}
	return s
}

// box sends an update for a track in the kitchen that came from the hall doorway.
func (s *scene) box(sec float64, typ, id string, box ...float64) {
	s.tr.HandleEvent(at(sec), FrigateEvent{Type: typ, After: FrigateObject{
		ID: id, Camera: "cam_kitchen", Label: "person", Box: box,
		EnteredZones: []string{"kitchen_to_hall", "kitchen"}, CurrentZones: []string{"kitchen"},
	}})
}

func TestPersonSize_Curve(t *testing.T) {
	curve := []PersonSize{{Y: 100, MinArea: 1000}, {Y: 300, MinArea: 5000}}
	for y, want := range map[float64]float64{0: 1000, 100: 1000, 200: 3000, 300: 5000, 480: 5000} {
		got, proof := minPersonArea(curve, y)
		assert.InDelta(t, want, got, 0.01, "y %v", y)
		assert.InDelta(t, 5000, proof, 0.01)
	}
}

func TestPersonSize_SmallFarBoxIsIgnored(t *testing.T) {
	s := sizeScene(t)
	s.box(1, "update", "pet", 100, 120, 125, 150) // 750 px2, a pet at the far end
	s.tokens(0)
}

func TestPersonSize_SmallNearBoxIsIgnored(t *testing.T) {
	s := sizeScene(t)
	s.box(1, "new", "pet", 100, 230, 150, 300)
	s.box(2, "update", "pet", 100, 230, 150, 300)
	s.box(3, "end", "pet", 100, 230, 150, 300)
	s.tokens(0)
	assert.Contains(t, s.tr.Snapshot().RecentTracks[0].Outcome, "too small")
}

func TestPersonSize_SameSizeCounts(t *testing.T) {
	cases := map[string][]float64{
		"far from the camera": {100, 80, 150, 150},
		"without a box":       nil,
	}
	for name, box := range cases {
		t.Run(name, func(t *testing.T) {
			s := sizeScene(t)
			s.box(1, "update", "p", box...)
			s.occupied("kitchen")
		})
	}
}

func TestPersonSize_PartlyHiddenPersonStillCounts(t *testing.T) {
	s := sizeScene(t)
	s.box(1, "update", "p", 100, 100, 200, 300)
	s.box(60, "update", "p", 100, 230, 150, 300) // now mostly behind the counter
	require.Len(t, s.tr.Snapshot().Tokens, 1)
	assert.Equal(t, at(60), s.tr.Snapshot().Tokens[0].LastSeen, "the small box is still a sighting")
}

func TestPersonSize_FarTrackThatComesNearSmallStopsCounting(t *testing.T) {
	s := sizeScene(t)
	s.box(1, "update", "pet", 100, 80, 150, 150)
	s.box(10, "update", "pet", 100, 230, 150, 300)
	assert.Equal(t, at(1), s.tr.Snapshot().Tokens[0].LastSeen, "the near small box is not a sighting")
	s.box(11, "end", "pet", 100, 230, 150, 300)
	assert.Empty(t, s.tr.Snapshot().ActiveTracks)
}

func TestPersonSize_FromYAML(t *testing.T) {
	cfg, err := ParseConfig([]byte("room_presence:\n  areas: {den: {}}\n" +
		"  min_person_size: {c: [{y: 100, min_area: 1000}, {y: 300, min_area: 5000}]}\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string][]PersonSize{"c": {{Y: 100, MinArea: 1000}, {Y: 300, MinArea: 5000}}}, cfg.MinPersonSize)
}

func TestPersonSize_UsesTheBottomEdge(t *testing.T) {
	s := sizeScene(t)
	s.box(1, "update", "pet", 100, 100, 118, 300) // 3600 px2: enough at the top edge, too small at the feet
	s.tokens(0)
}

func TestPersonSize_ProofIsTheLargestMinimum(t *testing.T) {
	_, proof := minPersonArea([]PersonSize{{Y: 100, MinArea: 5000}, {Y: 300, MinArea: 1000}}, 300)
	assert.Equal(t, 5000.0, proof)
}

func TestPersonSize_FalsePositiveIsDroppedAsOne(t *testing.T) {
	s := sizeScene(t)
	s.tr.HandleEvent(at(1), FrigateEvent{Type: "update", After: FrigateObject{
		ID: "x", Camera: "cam_kitchen", Label: "person", FalsePositive: true, Box: []float64{100, 230, 150, 300},
	}})
	assert.Contains(t, s.tr.Snapshot().RecentTracks[0].Outcome, "false positive")
}

// A person far from the camera sits down, and only a small part of them shows for longer than the silence
// timeout. Frigate still follows them, so the track must not end and start again: that would make a second
// token, or take one from a person in the hall.
func TestPersonSize_SmallBoxesDoNotMakeATrackSilent(t *testing.T) {
	s := sizeScene(t)
	s.box(1, "update", "p", 100, 80, 150, 150) // 3500 px2: counts here, but does not prove a person
	require.Len(t, s.tr.Snapshot().Tokens, 1)
	token := s.tr.Snapshot().Tokens[0].ID
	for sec := 2.0; sec <= 80; sec++ {
		s.box(sec, "update", "p", 100, 120, 125, 150) // 750 px2
		s.tick(sec)
	}
	require.Len(t, s.tr.Snapshot().ActiveTracks, 1)
	assert.Equal(t, at(1), s.tr.Snapshot().Tokens[0].LastSeen, "a small box is not a sighting")

	s.box(81, "update", "p", 100, 80, 150, 150)
	require.Len(t, s.tr.Snapshot().Tokens, 1)
	assert.Equal(t, token, s.tr.Snapshot().Tokens[0].ID)
	assert.Equal(t, at(81), s.tr.Snapshot().Tokens[0].LastSeen)

	s.box(82, "end", "p", 100, 120, 125, 150)
	assert.Contains(t, s.tr.Snapshot().RecentTracks[0].Outcome, "too small")
}

// The plugin can end a track that Frigate still follows. The same track then goes on, and the person can be
// mostly hidden by now.
func TestPersonSize_ProofOutlivesAnEarlyEnd(t *testing.T) {
	cases := map[string]func(s *scene){
		"after a silence":   func(s *scene) { s.tick(70) },
		"after a reconnect": func(s *scene) { s.tr.Reconnected(at(70)) },
	}
	for name, end := range cases {
		t.Run(name, func(t *testing.T) {
			s := sizeScene(t)
			s.box(1, "update", "p", 100, 100, 200, 300)
			end(s)
			require.Empty(t, s.tr.Snapshot().ActiveTracks)
			s.box(71, "update", "p", 100, 230, 150, 300)
			require.Len(t, s.tr.Snapshot().ActiveTracks, 1)
			assert.True(t, s.tr.Snapshot().ActiveTracks[0].Confirmed, "the small box still counts")
		})
	}
}

// vacuumScene is the example house with a minimum score near the robot, which is in the hall.
func vacuumScene(t *testing.T) *scene {
	s := newScene(t)
	s.tr.cfg.VacuumMinScore = 0.9
	s.tr.SetVacuumArea(at(0), "hall")
	return s
}

// scored sends a message for a track with a top score. The zones are both the entered and the current zones.
func (s *scene) scored(sec float64, typ, id, cam string, score float64, zones ...string) {
	s.tr.HandleEvent(at(sec), FrigateEvent{Type: typ, After: FrigateObject{
		ID: id, Camera: cam, Label: "person", TopScore: score, EnteredZones: zones, CurrentZones: zones,
	}})
}

func TestVacuumScore_LowScoreDoesNotTakeTheSleepersToken(t *testing.T) {
	s := vacuumScene(t)
	s.seed(0, "bedroom")
	s.scored(10, "update", "robot", "cam_hall", 0.88, "hall_to_bedroom")
	s.scored(12, "end", "robot", "cam_hall", 0.88, "hall_to_bedroom")
	s.occupied("bedroom")
	s.empty("hall")
	assert.Contains(t, s.tr.Snapshot().RecentTracks[0].Outcome, "near the robot vacuum")
}

func TestVacuumScore_CountsWhenTheScoreReachesTheMinimum(t *testing.T) {
	s := vacuumScene(t)
	s.seed(0, "bedroom")
	s.scored(10, "update", "p", "cam_hall", 0.8, "hall_to_bedroom")
	s.occupied("bedroom")
	s.scored(11, "update", "p", "cam_hall", 0.9, "hall_to_bedroom")
	s.occupied("hall")
	s.empty("bedroom")
}

func TestVacuumScore_WhereTheRobotMatters(t *testing.T) {
	cases := map[string]struct {
		robot   string
		sec     float64
		score   float64
		ignored bool
	}{
		"same area":            {"hall", 10, 0.8, true},
		"next area":            {"bedroom", 10, 0.8, true},
		"far area":             {"study", 10, 0.8, false},
		"gone for a moment":    {"hall", 60, 0.8, true},
		"gone for long":        {"hall", 61, 0.8, false},
		"docked all along":     {"", 10, 0.8, false},
		"message has no score": {"hall", 10, 0, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newScene(t)
			s.tr.cfg.VacuumMinScore = 0.9
			s.tr.SetVacuumArea(at(0), c.robot)
			s.tr.SetVacuumArea(at(1), "")
			s.scored(c.sec, "update", "x", "cam_hall", c.score, "hall_to_porch", "hall")
			if c.ignored {
				s.tokens(0)
			} else {
				s.occupied("hall")
			}
		})
	}
}

func TestVacuumScore_OffByDefault(t *testing.T) {
	s := newScene(t)
	s.tr.SetVacuumArea(at(0), "hall")
	s.scored(10, "update", "x", "cam_hall", 0.5, "hall_to_porch", "hall")
	s.occupied("hall")
}

func TestVacuumScore_KnownPeopleStillCount(t *testing.T) {
	t.Run("a confirmed track goes on", func(t *testing.T) {
		s := newScene(t)
		s.tr.cfg.VacuumMinScore = 0.9
		s.scored(1, "update", "p", "cam_kitchen", 0.8, "kitchen_to_hall", "kitchen")
		s.tr.SetVacuumArea(at(2), "kitchen")
		s.scored(30, "update", "p", "cam_kitchen", 0.8, "kitchen_to_hall", "kitchen")
		assert.Equal(t, at(30), s.tr.Snapshot().Tokens[0].LastSeen)
	})
	t.Run("a seated person is found again", func(t *testing.T) {
		s := newScene(t)
		s.tr.cfg.VacuumMinScore = 0.9
		end := s.walk(0, "p", "cam_lounge", "lounge_to_study", "lounge")
		s.tr.SetVacuumArea(at(end+60), "lounge")
		s.scored(end+60, "update", "p2", "cam_lounge", 0.8, "lounge")
		s.tokens(1)
		assert.Equal(t, at(end+60), s.tr.Snapshot().Tokens[0].LastSeen)
	})
	t.Run("a person walks in from the next room", func(t *testing.T) {
		s := newScene(t)
		s.tr.cfg.VacuumMinScore = 0.9
		end := s.walk(0, "p", "cam_kitchen", "kitchen_to_hall", "kitchen")
		s.tr.SetVacuumArea(at(end), "lounge")
		s.scored(end+1, "update", "p2", "cam_lounge", 0.8, "lounge")
		s.occupied("lounge")
		s.tokens(1)
	})
}

// INVARIANT: the minute after the robot left an area also counts when the robot is in another area by then.
func TestVacuumScore_LateMessageAfterTheRobotMovedOn(t *testing.T) {
	s := vacuumScene(t)
	s.seed(0, "bedroom")
	s.tr.SetVacuumArea(at(9), "hall")
	s.scored(10, "update", "robot", "cam_hall", 0.8, "hall_to_bedroom")
	s.tr.SetVacuumArea(at(12), "study")
	s.scored(14, "end", "robot", "cam_hall", 0.8, "hall_to_bedroom")
	s.occupied("bedroom")
	s.empty("hall")
}

func TestVacuumScore_RobotInAnAreaThatIsNotConfigured(t *testing.T) {
	s := newScene(t)
	s.tr.cfg.VacuumMinScore = 0.9
	s.tr.SetVacuumArea(at(0), "attic")
	s.scored(10, "update", "x", "cam_hall", 0.8, "hall_to_porch", "hall")
	s.occupied("hall")
}
