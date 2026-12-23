package vacuum

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The office is one door from the bed room. Its ignore_for names the bed room's area.
func TestEvaluateRoomsNearSleeperDelay(t *testing.T) {
	g := loadTestMap(t).Graph()
	e := NewEarshot(g, nil, map[string][]string{"office": {"suite"}})
	sleeper := Listener{Source: "sleeper:isMasterAsleep", Rooms: []string{"bed"}, NoEntry: true,
		Confidence: ConfTrusted, Counts: true}
	verdict := func(l Listener, room string) RoomVerdict {
		return EvaluateRooms(EligibilityInput{Graph: g, Earshot: e, DockRoom: "mud", Rooms: []string{room},
			Listeners: []Listener{l}, TransitThroughOccupied: true})[0]
	}

	assert.True(t, verdict(sleeper, "office").Eligible, "ignore_for takes the office away")

	sleeper.NoIgnore = true
	office := verdict(sleeper, "office")
	assert.Equal(t, "within earshot of sleeper:isMasterAsleep: ignore_for waits for near_sleeper_delay",
		office.Reason)
	assert.Equal(t, []string{"sleeper:isMasterAsleep"}, office.HeardBy)
	assert.Equal(t, "within earshot of sleeper:isMasterAsleep", verdict(sleeper, "pantry").Reason,
		"a room the sleeper hears anyway keeps the plain reason")
	assert.True(t, verdict(sleeper, "kitchen").Eligible, "a room out of earshot is not held back")

	// A TV in the mud room is heard in the office too. It sorts after the sleeper, and is still the reason.
	tv := Listener{Source: "variable:isTVPlaying", Rooms: []string{"mud"}, Confidence: ConfTrusted, Counts: true}
	both := EvaluateRooms(EligibilityInput{Graph: g, Earshot: e, DockRoom: "lounge", Rooms: []string{"office"},
		Listeners: []Listener{sleeper, tv}, TransitThroughOccupied: true})[0]
	assert.Equal(t, []string{"sleeper:isMasterAsleep", "variable:isTVPlaying"}, both.HeardBy)
	assert.Equal(t, "within earshot of variable:isTVPlaying", both.Reason,
		"a listener who hears the room anyway is named before one who only waits for the delay")
}

func TestNearSleeperUntil(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 22, 0, 0, 0, time.UTC)
	p := &proximityState{}
	assert.Zero(t, p.nearSleeperUntil(t0, false, 30*time.Minute), "not asleep")
	assert.Equal(t, t0.Add(30*time.Minute), p.nearSleeperUntil(t0, true, 30*time.Minute))
	assert.Equal(t, t0.Add(30*time.Minute), p.nearSleeperUntil(t0.Add(29*time.Minute), true, 30*time.Minute))
	assert.Zero(t, p.nearSleeperUntil(t0.Add(30*time.Minute), true, 30*time.Minute), "the delay is over")
	assert.Zero(t, p.nearSleeperUntil(t0.Add(time.Hour), false, 30*time.Minute), "awake again")
	assert.Equal(t, t0.Add(2*time.Hour+30*time.Minute), p.nearSleeperUntil(t0.Add(2*time.Hour), true, 30*time.Minute),
		"asleep again: the delay starts again")
	assert.Zero(t, (&proximityState{}).nearSleeperUntil(t0, true, 0), "0 turns the delay off")
}

func TestHouseholdResolve(t *testing.T) {
	cfg := HouseholdConfig{
		Away:   HouseholdStateConfig{CameraTrust: TrustNone},
		Asleep: HouseholdStateConfig{CameraTrust: TrustStrict, OffLimits: []string{"bed", "bath"}},
		Awake:  HouseholdStateConfig{CameraTrust: TrustNormal},
	}
	tests := []struct {
		name         string
		away, asleep bool
		want         Household
	}{
		{"awake", false, false, Household{State: HouseholdAwake, CameraTrust: TrustNormal, OffLimits: []string{}}},
		{"asleep", false, true,
			Household{State: HouseholdAsleep, CameraTrust: TrustStrict, OffLimits: []string{"bath", "bed"}}},
		{"away", true, false, Household{State: HouseholdAway, CameraTrust: TrustNone, OffLimits: []string{}}},
		{"away comes before asleep", true, true,
			Household{State: HouseholdAway, CameraTrust: TrustNone, OffLimits: []string{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, cfg.Resolve(tt.away, tt.asleep))
		})
	}
}

// The dock is in the mud room. family, strip and den are one open space behind the kitchen.
func TestEvaluateRooms(t *testing.T) {
	g := loadTestMap(t).Graph()
	e := NewEarshot(g, nil, nil)
	counting := func(source string, rooms ...string) Listener {
		return Listener{Source: source, Rooms: e.Space(rooms), Confidence: ConfTrusted, Counts: true}
	}
	rooms := []string{"mud", "pantry", "kitchen", "office", "bed", "bath", "lounge", "family", "den", "study"}

	tests := []struct {
		name      string
		listeners []Listener
		offLimits map[string]string
		noTransit bool
		dock      string
		eligible  []string
		reasons   map[string]string
		heardBy   map[string][]string
	}{
		{name: "nobody", eligible: rooms},
		{
			name:      "a person in the kitchen blocks what they hear, not the rooms beyond",
			listeners: []Listener{counting("presence:kitchen", "kitchen")},
			eligible:  []string{"mud", "office", "bed", "bath", "lounge", "study"},
			reasons: map[string]string{"kitchen": "within earshot of presence:kitchen",
				"pantry": "within earshot of presence:kitchen", "family": "within earshot of presence:kitchen",
				// The den is one open space with the family room, which is one door from the kitchen.
				"den": "within earshot of presence:kitchen"},
			heardBy: map[string][]string{"pantry": {"presence:kitchen"}},
		},
		{
			name:      "without transit, the rooms behind an occupied room are out of reach",
			listeners: []Listener{counting("presence:kitchen", "kitchen")},
			noTransit: true,
			eligible:  []string{"mud", "office", "bed", "bath", "lounge"},
			reasons: map[string]string{
				"den":   "within earshot of presence:kitchen",
				"study": "way from the dock enters kitchen (presence:kitchen is there)"},
		},
		{
			name:      "a listener who does not count is ignored",
			listeners: []Listener{{Source: "presence:kitchen", Rooms: []string{"kitchen"}, Confidence: ConfSighted}},
			eligible:  rooms,
		},
		{
			name:      "an off-limits room is not cleaned and not driven through",
			offLimits: map[string]string{"kitchen": "the household is asleep"},
			eligible:  []string{"mud", "pantry", "office", "bed", "bath", "lounge"},
			reasons: map[string]string{
				"kitchen": "off limits: the household is asleep",
				"family":  "way from the dock enters kitchen (the household is asleep)"},
		},
		{
			name:      "a person in the dock room blocks every start",
			listeners: []Listener{counting("presence:mud", "mud")},
			eligible:  []string{},
			reasons: map[string]string{"mud": "within earshot of presence:mud",
				"study": "presence:mud is in the dock room mud"},
		},
		{
			name:      "an off-limits dock room blocks every start",
			offLimits: map[string]string{"mud": "the household is asleep"},
			eligible:  []string{},
			reasons:   map[string]string{"study": "dock room mud is off limits: the household is asleep"},
		},
		{
			name: "a sleeper's near rooms are heard too",
			listeners: []Listener{{Source: "sleeper:isMasterAsleep", Rooms: []string{"bed"}, Near: []string{"lounge"},
				Confidence: ConfTrusted, Counts: true}},
			eligible: []string{"mud", "kitchen", "family", "den", "study"},
			heardBy:  map[string][]string{"lounge": {"sleeper:isMasterAsleep"}},
		},
		{
			name: "every listener who hears a room is named",
			listeners: []Listener{counting("variable:isTVPlaying", "lounge"),
				counting("presence:kitchen", "kitchen")},
			eligible: []string{"mud", "office", "bed", "bath", "study"},
			heardBy:  map[string][]string{"pantry": {"presence:kitchen", "variable:isTVPlaying"}},
		},
		{name: "a dock room that is not in the map", dock: "attic", eligible: []string{},
			reasons: map[string]string{"mud": "dock room attic is not in the house map"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dock := tt.dock
			if dock == "" {
				dock = "mud"
			}
			verdicts := EvaluateRooms(EligibilityInput{Graph: g, Earshot: e, DockRoom: dock,
				Rooms: append(append([]string{}, rooms...), "attic"), Listeners: tt.listeners, OffLimits: tt.offLimits,
				TransitThroughOccupied: !tt.noTransit})
			eligible := []string{}
			by := map[string]RoomVerdict{}
			for _, v := range verdicts {
				by[v.Room] = v
				if v.Eligible {
					eligible = append(eligible, v.Room)
				}
				assert.Equal(t, v.Eligible, v.Reason == "", v.Room)
			}
			assert.Equal(t, tt.eligible, eligible)
			for room, want := range tt.reasons {
				assert.Equal(t, want, by[room].Reason, room)
			}
			for room, want := range tt.heardBy {
				assert.Equal(t, want, by[room].HeardBy, room)
			}
			assert.Equal(t, "room is not in the house map", by["attic"].Reason)
		})
	}
}
