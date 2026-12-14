package vacuum

import (
	"testing"

	"homeautomation/internal/housemap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadTestMap(t *testing.T) *housemap.Map {
	t.Helper()
	m, err := housemap.Load("testdata/house_map.yaml")
	require.NoError(t, err)
	require.NotNil(t, m)
	return m
}

var testSegments = map[string]string{
	"mud": "1", "pantry": "2", "kitchen": "3", "office": "4", "bed": "5", "bath": "6", "lounge": "7",
}

func full(room string, score, cost float64) PlanItem {
	return PlanItem{Room: room, Treatment: TreatmentFull, Score: score, Cost: cost}
}

func vac(room string, score, cost float64) PlanItem {
	return PlanItem{Room: room, Treatment: TreatmentVacuum, Score: score, Cost: cost}
}

func baseInput(g RoomGraph, items ...PlanItem) PlanInput {
	return PlanInput{
		Graph: g, DockRoom: "mud", Items: items, Segments: testSegments,
		BlockedAreas: map[string]bool{}, Battery: 100, HasBattery: true, Docked: true,
		TripCost: 5, StartMin: 70, Floor: 30,
	}
}

func skipReason(p Plan, room string, tr Treatment) string {
	for _, s := range p.Skipped {
		if s.Room == room && s.Treatment == tr {
			return s.Reason
		}
	}
	return ""
}

func TestBuildPlan(t *testing.T) {
	g := loadTestMap(t).Graph()

	tests := []struct {
		name   string
		mutate func(in *PlanInput)
		items  []PlanItem
		rooms  []string
		treat  Treatment
		reason string            // plan reason when no run
		skips  map[string]string // "room/treatment" -> substring of reason
	}{
		{
			name:   "nothing dirty",
			reason: "nothing is dirty",
		},
		{
			name:   "rule 3: below start minimum",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.Battery = 69 },
			reason: "battery 69% is below start minimum 70%",
			skips:  map[string]string{"kitchen/full": "below start minimum"},
		},
		{
			name:   "rule 3: exactly the start minimum may start",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.Battery = 70 },
			rooms:  []string{"kitchen"},
			treat:  TreatmentFull,
		},
		{
			name:   "battery unknown",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.HasBattery = false },
			reason: "battery level unknown",
		},
		{
			name:   "not docked",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.Docked = false },
			reason: "robot is not docked",
		},
		{
			name:   "rule 1: dock room occupied",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.BlockedAreas["mud"] = true },
			reason: "dock room mud: area mud is occupied or unknown",
		},
		{
			name:   "dock room not in map",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.DockRoom = "garage" },
			reason: "not in the house map",
		},
		{
			// The kitchen is the seed. The pantry is one door from it. The office is one door from neither.
			name:  "everything clear: the seed and the room next to it, in nearest-neighbour order",
			items: []PlanItem{full("kitchen", 3, 5), full("office", 2, 5), full("pantry", 1, 5)},
			rooms: []string{"pantry", "kitchen"},
			treat: TreatmentFull,
			skips: map[string]string{"office/full": "not next to this run's rooms (seed kitchen)"},
		},
		{
			// The batch grows through its own rooms: the pantry joins the kitchen, then the mud room joins
			// the pantry, although the bath scores higher than both.
			name: "batch: a room joins through a room already in the batch",
			items: []PlanItem{full("kitchen", 4, 5), full("bath", 3, 5), full("pantry", 2, 5),
				full("mud", 1, 5)},
			rooms: []string{"mud", "pantry", "kitchen"},
			treat: TreatmentFull,
			skips: map[string]string{"bath/full": "not next to this run's rooms"},
		},
		{
			name:  "batch: rooms in the seed's area join without a door between them and the batch",
			items: []PlanItem{full("bath", 3, 5), full("bed", 1, 5)},
			rooms: []string{"bed", "bath"},
			treat: TreatmentFull,
		},
		{
			name: "batch: max_rooms ends the batch",
			items: []PlanItem{full("kitchen", 4, 5), full("pantry", 3, 5), full("lounge", 2, 5),
				full("mud", 1, 5)},
			mutate: func(in *PlanInput) { in.MaxRooms = 3 },
			rooms:  []string{"pantry", "kitchen", "lounge"},
			treat:  TreatmentFull,
			skips:  map[string]string{"mud/full": "this run is full: 3 rooms (batch.max_rooms)"},
		},
		{
			// Kitchen 4 + pantry 4 = 8. The lounge would make 13; the mud room still fits at 10. The reason
			// gives the cost with the finished batch: 10 + 5.
			name: "batch: max_cost leaves out a room and goes on to a cheaper one",
			items: []PlanItem{full("kitchen", 4, 4), full("pantry", 3, 4), full("lounge", 2, 5),
				full("mud", 1, 2)},
			mutate: func(in *PlanInput) { in.MaxCost = 10 },
			rooms:  []string{"mud", "pantry", "kitchen"},
			treat:  TreatmentFull,
			skips:  map[string]string{"lounge/full": "would cost 15.0%, over 10% (batch.max_cost)"},
		},
		{
			name:   "batch: a seed over max_cost runs alone",
			items:  []PlanItem{full("kitchen", 4, 14), full("pantry", 3, 1)},
			mutate: func(in *PlanInput) { in.MaxCost = 10 },
			rooms:  []string{"kitchen"},
			treat:  TreatmentFull,
			skips:  map[string]string{"pantry/full": "batch.max_cost"},
		},
		{
			// Equal scores: the bath is the longest drive from the dock.
			name:  "seed: a tie goes to the room farther from the dock",
			items: []PlanItem{full("mud", 2, 5), full("office", 2, 5), full("bath", 2, 5), full("lounge", 2, 5)},
			rooms: []string{"bath"},
			treat: TreatmentFull,
		},
		{
			name:   "backoff: a waiting room is left out and the next best room is the seed",
			items:  []PlanItem{full("kitchen", 4, 5), full("office", 1, 5)},
			mutate: func(in *PlanInput) { in.Backoff = map[string]string{"kitchen": "backoff until later"} },
			rooms:  []string{"office"},
			treat:  TreatmentFull,
			skips:  map[string]string{"kitchen/full": "backoff until later"},
		},
		{
			// Budget 70. Margin 2: the seed needs 2 * (5 + 20) = 50. The pantry would make 2 * 45 = 90.
			name:   "rule 3: the margin applies to the trip and every room",
			items:  []PlanItem{full("kitchen", 4, 20), full("pantry", 3, 20)},
			mutate: func(in *PlanInput) { in.Margin = 2 },
			rooms:  []string{"kitchen"},
			treat:  TreatmentFull,
			skips:  map[string]string{"pantry/full": "does not fit battery: needs 90.0% (margin 2 on trip 5.0% plus rooms 40.0%), budget 70.0%"},
		},
		{
			// Budget 50. The kitchen needs 2 * (5 + 25) = 60, so the next best room is the seed.
			name:   "rule 3: a seed that does not fit the battery gives way to the next best room",
			items:  []PlanItem{full("kitchen", 4, 25), full("office", 1, 5)},
			mutate: func(in *PlanInput) { in.Margin = 2; in.Battery = 80 },
			rooms:  []string{"office"},
			treat:  TreatmentFull,
			skips:  map[string]string{"kitchen/full": "does not fit battery: needs 60.0%"},
		},
		{
			name:   "rule 1: occupied room is not cleaned",
			items:  []PlanItem{full("kitchen", 3, 5), full("office", 2, 5)},
			mutate: func(in *PlanInput) { in.BlockedAreas["kitchen"] = true },
			rooms:  []string{"office"},
			treat:  TreatmentFull,
			skips:  map[string]string{"kitchen/full": "area kitchen is occupied or unknown"},
		},
		{
			name:   "rule 1: person in the pantry blocks every room behind it",
			items:  []PlanItem{full("kitchen", 3, 5), full("lounge", 2, 5), full("bath", 2, 5), full("office", 1, 5)},
			mutate: func(in *PlanInput) { in.BlockedAreas["pantry"] = true },
			rooms:  []string{"office"},
			treat:  TreatmentFull,
			skips: map[string]string{
				"kitchen/full": "way from the dock enters pantry",
				"lounge/full":  "way from the dock enters pantry",
				"bath/full":    "way from the dock enters pantry",
			},
		},
		{
			// The bed can be reached through the office, but the robot's shortest way is through the pantry.
			name:   "rule 1: the shortest way counts, not any alternate way",
			items:  []PlanItem{full("bed", 3, 5)},
			mutate: func(in *PlanInput) { in.BlockedAreas["pantry"] = true },
			reason: "no dirty room may be cleaned now",
			skips:  map[string]string{"bed/full": "way from the dock enters pantry"},
		},
		{
			name: "rule 2: sleeper room and its neighbours are not cleaned, but the pantry is driven through",
			items: []PlanItem{full("bed", 5, 5), full("pantry", 4, 5), full("bath", 4, 5), full("office", 4, 5),
				full("kitchen", 1, 5)},
			mutate: func(in *PlanInput) { in.SleeperRooms = []string{"bed"} },
			rooms:  []string{"kitchen"},
			treat:  TreatmentFull,
			skips: map[string]string{
				"bed/full":    "sleeper room",
				"pantry/full": "next to sleeper room bed",
				"bath/full":   "next to sleeper room bed",
				"office/full": "next to sleeper room bed",
			},
		},
		{
			// The pantry's area is clear, but someone sleeps there. The bath is two doors from the pantry, so
			// it may be cleaned, but its shortest way crosses the pantry.
			name:   "rule 1: the shortest way may not cross a sleeper's room, even when its area is clear",
			items:  []PlanItem{full("bath", 3, 5), full("office", 1, 5)},
			mutate: func(in *PlanInput) { in.SleeperRooms = []string{"pantry"} },
			rooms:  []string{"office"},
			treat:  TreatmentFull,
			skips:  map[string]string{"bath/full": "way from the dock enters pantry (sleeper room)"},
		},
		{
			name:   "rule 1: no run when someone sleeps in the dock room",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.SleeperRooms = []string{"mud"} },
			reason: "dock room mud: sleeper room",
		},
		{
			name:   "occupied wins over sleeper neighbour as reason",
			items:  []PlanItem{full("pantry", 2, 5)},
			mutate: func(in *PlanInput) { in.SleeperRooms = []string{"bed"}; in.BlockedAreas["pantry"] = true },
			reason: "no dirty room may be cleaned now",
			skips:  map[string]string{"pantry/full": "area pantry is occupied or unknown"},
		},
		{
			// Budget 80-30 = 50. Trip 5. kitchen 20 -> 25, pantry 20 -> 45, lounge 10 does not fit, mud 5 fits.
			// The reason gives the need with the finished batch: 50 + 10.
			name: "rule 3: the batch skips what does not fit the battery and goes on",
			items: []PlanItem{full("kitchen", 4, 20), full("pantry", 3, 20), full("lounge", 2, 10),
				full("mud", 1, 5)},
			mutate: func(in *PlanInput) { in.Battery = 80 },
			rooms:  []string{"mud", "pantry", "kitchen"},
			treat:  TreatmentFull,
			skips:  map[string]string{"lounge/full": "does not fit battery: needs 60.0%"},
		},
		{
			name:   "rule 3: trip alone does not fit",
			items:  []PlanItem{full("kitchen", 2, 1)},
			mutate: func(in *PlanInput) { in.Battery = 72; in.TripCost = 43 },
			reason: "no dirty room fits battery budget 42.0% (margin 1, trip 43.0%)",
			skips:  map[string]string{"kitchen/full": "does not fit battery: needs 44.0%"},
		},
		{
			name:   "rule 3: exact fit is allowed",
			items:  []PlanItem{full("kitchen", 2, 45)},
			mutate: func(in *PlanInput) { in.Battery = 80 },
			rooms:  []string{"kitchen"},
			treat:  TreatmentFull,
		},
		{
			name:  "best item sets the treatment: vacuum run skips full items",
			items: []PlanItem{vac("kitchen", 5, 3), full("office", 2, 5), vac("pantry", 1, 3)},
			rooms: []string{"pantry", "kitchen"},
			treat: TreatmentVacuum,
			skips: map[string]string{"office/full": "this run is vacuum"},
		},
		{
			name:  "full run clears the vacuum taint of its rooms for free",
			items: []PlanItem{full("kitchen", 5, 10), vac("kitchen", 4, 3), vac("lounge", 3, 3)},
			rooms: []string{"kitchen"},
			treat: TreatmentFull,
			skips: map[string]string{"lounge/vacuum": "this run is full"},
		},
		{
			name:   "room without segment id",
			items:  []PlanItem{full("kitchen", 2, 5)},
			mutate: func(in *PlanInput) { in.Segments = map[string]string{} },
			reason: "no dirty room may be cleaned now",
			skips:  map[string]string{"kitchen/full": "no segment id"},
		},
		{
			name:   "room not in map",
			items:  []PlanItem{full("attic", 2, 5)},
			mutate: func(in *PlanInput) { in.Segments = map[string]string{"attic": "9"} },
			reason: "no dirty room may be cleaned now",
			skips:  map[string]string{"attic/full": "not in the house map"},
		},
		{
			name:   "unknown area counts as blocked (caller passes it in BlockedAreas)",
			items:  []PlanItem{full("office", 2, 5)},
			mutate: func(in *PlanInput) { in.BlockedAreas["office"] = true },
			reason: "no dirty room may be cleaned now",
			skips:  map[string]string{"office/full": "occupied or unknown"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := baseInput(g, tt.items...)
			if tt.mutate != nil {
				tt.mutate(&in)
			}
			p := BuildPlan(in)
			assert.Equal(t, tt.rooms, p.Rooms)
			assert.Equal(t, tt.treat, p.Treatment)
			if tt.reason != "" {
				assert.Contains(t, p.Reason, tt.reason)
				assert.True(t, p.Empty())
				assert.Equal(t, "", p.Key())
			} else {
				assert.Empty(t, p.Reason)
			}
			for key, want := range tt.skips {
				var room string
				var tr Treatment
				for i := range key {
					if key[i] == '/' {
						room, tr = key[:i], Treatment(key[i+1:])
					}
				}
				assert.Contains(t, skipReason(p, room, tr), want, key)
			}
			// Every dirty item is either in the run or has a reason.
			covered := map[string]bool{}
			for _, it := range p.Items {
				covered[it.Room+"/"+string(it.Treatment)] = true
			}
			for _, s := range p.Skipped {
				k := s.Room + "/" + string(s.Treatment)
				assert.False(t, covered[k], "%s is both run and skipped", k)
				assert.NotEmpty(t, s.Reason)
				covered[k] = true
			}
			for _, it := range tt.items {
				assert.True(t, covered[it.Room+"/"+string(it.Treatment)], "%s/%s has no outcome", it.Room, it.Treatment)
			}
		})
	}
}

func TestBuildPlanResultDetails(t *testing.T) {
	g := loadTestMap(t).Graph()
	in := baseInput(g, full("kitchen", 5, 10), vac("kitchen", 4, 3), full("pantry", 2, 8))
	in.SleeperRooms = []string{"bath"}
	in.Margin = 2
	p := BuildPlan(in)

	assert.Equal(t, []string{"pantry", "kitchen"}, p.Rooms)
	assert.Equal(t, []string{"2", "3"}, p.Segments)
	assert.Equal(t, "full:pantry,kitchen", p.Key())
	assert.Equal(t, "kitchen", p.Seed)
	assert.InDelta(t, 23.0, p.Cost, 1e-9, "trip 5 + kitchen 10 + pantry 8; the free vacuum item adds nothing")
	assert.InDelta(t, 18.0, p.RoomsCost, 1e-9)
	assert.InDelta(t, 2.0, p.Margin, 1e-9)
	assert.InDelta(t, 70.0, p.Budget, 1e-9)
	assert.Equal(t, []string{"bath", "bed"}, p.NoClean)
	assert.Equal(t, []string{"bath"}, p.NoEnter, "a sleeper's room is not entered")
	require.Len(t, p.Items, 3)
	assert.Equal(t, PlanItem{Room: "kitchen", Treatment: TreatmentVacuum, Score: 4, Cost: 0}, p.Items[2])
}

func TestBuildPlanIsPure(t *testing.T) {
	g := loadTestMap(t).Graph()
	items := []PlanItem{full("office", 1, 5), full("kitchen", 3, 5)}
	in := baseInput(g, items...)
	first := BuildPlan(in)
	second := BuildPlan(in)
	assert.Equal(t, first, second)
	assert.Equal(t, "office", items[0].Room, "input items are not reordered")
}

// fakeGraph lets a test control shortest paths directly.
type fakeGraph struct {
	rooms     []string
	areas     map[string]string
	neighbors map[string][]string
	regions   map[string][]string
	paths     map[[2]string][]string
}

func (f *fakeGraph) Rooms() []string { return f.rooms }
func (f *fakeGraph) Has(room string) bool {
	for _, r := range f.rooms {
		if r == room {
			return true
		}
	}
	return false
}
func (f *fakeGraph) Neighbors(room string) []string { return f.neighbors[room] }
func (f *fakeGraph) Area(room string) string        { return f.areas[room] }
func (f *fakeGraph) OpenRegion(room string) []string {
	if r, ok := f.regions[room]; ok {
		return r
	}
	if f.Has(room) {
		return []string{room}
	}
	return nil
}
func (f *fakeGraph) ShortestPath(from, to string, _ map[string]bool) ([]string, float64, bool) {
	if from == to {
		return []string{from}, 0, true
	}
	if p, ok := f.paths[[2]string{from, to}]; ok {
		return p, float64(len(p)), true
	}
	if p, ok := f.paths[[2]string{to, from}]; ok {
		rev := make([]string, len(p))
		for i := range p {
			rev[i] = p[len(p)-1-i]
		}
		return rev, float64(len(p)), true
	}
	return nil, 0, false
}

// TestOrderTourDropsRoomWhoseLegIsBlocked covers a room available from the dock but whose way from the
// previous room in the tour crosses a blocked room.
func TestOrderTourDropsRoomWhoseLegIsBlocked(t *testing.T) {
	g := &fakeGraph{
		rooms: []string{"dock", "a", "b", "x"},
		areas: map[string]string{"dock": "d", "a": "a", "b": "b", "x": "x"},
		// a and b are one door apart, so they are one batch; the fake shortest way between them is not that door.
		neighbors: map[string][]string{"a": {"b"}, "b": {"a"}},
		paths: map[[2]string][]string{
			{"dock", "a"}: {"dock", "a"},
			{"dock", "b"}: {"dock", "b", "b", "b"}, // farther than a, so a comes first
			{"a", "b"}:    {"a", "x", "b"},
			{"dock", "x"}: {"dock", "x"},
		},
	}
	in := PlanInput{
		Graph: g, DockRoom: "dock", Segments: map[string]string{"a": "1", "b": "2"},
		Items:        []PlanItem{full("a", 2, 1), full("b", 1, 1)},
		BlockedAreas: map[string]bool{"x": true}, Battery: 100, HasBattery: true, Docked: true,
		StartMin: 70, Floor: 30,
	}
	p := BuildPlan(in)
	assert.Equal(t, []string{"a"}, p.Rooms)
	assert.Contains(t, skipReason(p, "b", TreatmentFull), "way from a to b enters x")
}

func TestOrderTourDropsRoomWithBlockedWayHome(t *testing.T) {
	g := &fakeGraph{
		rooms: []string{"dock", "a", "x"},
		areas: map[string]string{"dock": "d", "a": "a", "x": "x"},
		paths: map[[2]string][]string{{"dock", "a"}: {"dock", "a"}},
	}
	// The way out is clear, but the way home is not: a one-way quirk only a fake graph can have.
	g.paths[[2]string{"a", "dock"}] = []string{"a", "x", "dock"}
	in := PlanInput{
		Graph: g, DockRoom: "dock", Segments: map[string]string{"a": "1"},
		Items:        []PlanItem{full("a", 2, 1)},
		BlockedAreas: map[string]bool{"x": true}, Battery: 100, HasBattery: true, Docked: true,
		StartMin: 70, Floor: 30,
	}
	p := BuildPlan(in)
	assert.True(t, p.Empty())
	assert.Equal(t, "no dirty room fits an available tour", p.Reason)
	assert.Contains(t, skipReason(p, "a", TreatmentFull), "way from a to dock enters x")
}

func TestComputeRestrictions(t *testing.T) {
	g := loadTestMap(t).Graph()
	r := ComputeRestrictions(g, map[string]bool{"suite": true}, []string{"office"}, nil, nil)
	assert.Equal(t, map[string]string{
		"bed":    "area suite is occupied or unknown",
		"bath":   "area suite is occupied or unknown",
		"office": "sleeper room",
	}, r.NoEnter, "a sleeper's room is not entered, even when its area is clear")
	assert.Equal(t, "sleeper room", r.NoClean["office"])
	_, neighbourBlocked := r.NoEnter["mud"]
	assert.False(t, neighbourBlocked, "a sleeper's neighbour may be driven through")
	assert.Equal(t, "next to sleeper room office", r.NoClean["mud"])
	assert.Equal(t, "area suite is occupied or unknown", r.NoClean["bed"], "occupied is the stronger reason")
	_, ok := r.NoClean["kitchen"]
	assert.False(t, ok)
}

// Rooms joined by openings are one room to a person. In the test house family, strip and den are joined by
// openings; the kitchen and the study are behind doors.
func TestComputeRestrictionsOpenRegion(t *testing.T) {
	g := loadTestMap(t).Graph()

	t.Run("a person in the strip blocks both rooms it opens onto", func(t *testing.T) {
		r := ComputeRestrictions(g, map[string]bool{"strip": true}, nil, nil, nil)
		want := map[string]string{
			"strip":  "area strip is occupied or unknown",
			"family": "open to strip: area strip is occupied or unknown",
			"den":    "open to strip: area strip is occupied or unknown",
		}
		assert.Equal(t, want, r.NoEnter)
		assert.Equal(t, want, r.NoClean)
	})

	t.Run("the block spreads along a chain of openings", func(t *testing.T) {
		r := ComputeRestrictions(g, map[string]bool{"family": true}, nil, nil, nil)
		assert.Equal(t, "open to family: area family is occupied or unknown", r.NoEnter["den"],
			"den is two openings from the family")
		assert.Equal(t, "open to family: area family is occupied or unknown", r.NoClean["den"])
		assert.Contains(t, r.NoEnter, "strip")
	})

	t.Run("doors do not spread the block", func(t *testing.T) {
		r := ComputeRestrictions(g, map[string]bool{"family": true}, nil, nil, nil)
		for _, room := range []string{"kitchen", "study", "pantry", "mud"} {
			assert.NotContains(t, r.NoEnter, room, room)
			assert.NotContains(t, r.NoClean, room, room)
		}
		r = ComputeRestrictions(g, map[string]bool{"kitchen": true, "study": true}, nil, nil, nil)
		for _, room := range []string{"family", "strip", "den"} {
			assert.NotContains(t, r.NoEnter, room, "a person behind a door does not block %s", room)
			assert.NotContains(t, r.NoClean, room, room)
		}
	})

	t.Run("a room's own blocked area wins as the reason", func(t *testing.T) {
		r := ComputeRestrictions(g, map[string]bool{"family": true, "den": true}, nil, nil, nil)
		assert.Equal(t, "area family is occupied or unknown", r.NoEnter["family"])
		assert.Equal(t, "area den is occupied or unknown", r.NoEnter["den"])
		assert.Equal(t, "open to den: area den is occupied or unknown", r.NoEnter["strip"],
			"two blocked rooms in a region: the first by name is named")
	})

	t.Run("the sleeper rule does not spread over openings", func(t *testing.T) {
		r := ComputeRestrictions(g, nil, []string{"study"}, nil, nil)
		assert.Equal(t, map[string]string{"study": "sleeper room"}, r.NoEnter)
		assert.Equal(t, "next to sleeper room study", r.NoClean["den"])
		assert.NotContains(t, r.NoClean, "strip")
		assert.NotContains(t, r.NoClean, "family")
	})
}

func TestBuildPlanOpenRegion(t *testing.T) {
	g := loadTestMap(t).Graph()
	segments := map[string]string{"kitchen": "3", "family": "8", "strip": "9", "den": "10", "study": "11"}
	input := func(blocked ...string) PlanInput {
		in := baseInput(g, full("family", 4, 5), full("den", 3, 5), full("study", 2, 5), full("kitchen", 1, 5))
		in.Segments = segments
		for _, a := range blocked {
			in.BlockedAreas[a] = true
		}
		return in
	}

	t.Run("a person in the strip: rooms open to it are skipped, and so is the room behind them", func(t *testing.T) {
		p := BuildPlan(input("strip"))
		assert.Equal(t, []string{"kitchen"}, p.Rooms)
		assert.Equal(t, "open to strip: area strip is occupied or unknown", skipReason(p, "family", TreatmentFull))
		assert.Equal(t, "open to strip: area strip is occupied or unknown", skipReason(p, "den", TreatmentFull))
		assert.Equal(t, "way from the dock enters family (open to strip: area strip is occupied or unknown)",
			skipReason(p, "study", TreatmentFull), "the only way to the study crosses the open region")
		assert.Equal(t, []string{"den", "family", "strip"}, p.NoEnter)
		assert.Equal(t, []string{"den", "family", "strip"}, p.NoClean)
	})

	t.Run("a person at one end of a chain blocks the other end", func(t *testing.T) {
		p := BuildPlan(input("den"))
		assert.Equal(t, []string{"kitchen"}, p.Rooms)
		assert.Equal(t, "open to den: area den is occupied or unknown", skipReason(p, "family", TreatmentFull))
		assert.Equal(t, "area den is occupied or unknown", skipReason(p, "den", TreatmentFull))
	})

	t.Run("a person behind a door blocks only their own room", func(t *testing.T) {
		p := BuildPlan(input("study"))
		assert.Equal(t, []string{"kitchen", "family", "den"}, p.Rooms)
		assert.Equal(t, "area study is occupied or unknown", skipReason(p, "study", TreatmentFull))
		assert.Equal(t, []string{"study"}, p.NoEnter)
	})
}

func TestLegCrosses(t *testing.T) {
	g := loadTestMap(t).Graph()
	noEnter := map[string]string{"pantry": "pantry"}
	crossed, ok := LegCrosses(g, "mud", "kitchen", noEnter)
	assert.True(t, ok)
	assert.Equal(t, "pantry", crossed)
	crossed, ok = LegCrosses(g, "pantry", "mud", noEnter)
	assert.True(t, ok)
	assert.Equal(t, "", crossed, "the start room is exempt")
	_, ok = LegCrosses(g, "mud", "attic", noEnter)
	assert.False(t, ok)
}

// Restrictions given to the planner take the place of the legacy room rules: the blocked areas and the
// sleepers are not looked at.
func TestBuildPlanWithGivenRestrictions(t *testing.T) {
	g := loadTestMap(t).Graph()
	in := baseInput(g, full("kitchen", 3, 5), full("office", 2, 5), full("bed", 1, 5), full("lounge", 1, 5))
	in.BlockedAreas = map[string]bool{"office": true}
	in.SleeperRooms = []string{"lounge"}
	in.Restrictions = &Restrictions{
		NoEnter: map[string]string{"bed": "off limits"},
		NoClean: map[string]string{"bed": "off limits", "kitchen": "within earshot of a listener"},
	}

	p := BuildPlan(in)
	assert.Equal(t, "office", p.Seed, "the legacy rules would keep the robot out of the occupied office")
	assert.Equal(t, []string{"bed"}, p.NoEnter)
	assert.Equal(t, []string{"bed", "kitchen"}, p.NoClean)
	assert.Equal(t, "within earshot of a listener", skipReason(p, "kitchen", TreatmentFull))
	assert.Equal(t, "off limits", skipReason(p, "bed", TreatmentFull))
	assert.NotContains(t, skipReason(p, "lounge", TreatmentFull), "sleeper")

	in.Restrictions.NoEnter["mud"] = "off limits"
	p = BuildPlan(in)
	assert.True(t, p.Empty())
	assert.Equal(t, "dock room mud: off limits", p.Reason)
}
