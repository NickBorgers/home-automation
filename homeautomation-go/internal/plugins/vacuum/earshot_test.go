package vacuum

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The test house (testdata/house_map.yaml): family, strip and den are one open space. Every other room is
// behind doors. bed and bath are one area, suite. The kitchen is one door from the family room, and the study
// is one door from the den.
func TestEarshotHears(t *testing.T) {
	g := loadTestMap(t).Graph()

	tests := []struct {
		name      string
		quietFor  map[string][]string
		ignoreFor map[string][]string
		listener  []string
		hears     []string
	}{
		{name: "own room and the rooms one door away", listener: []string{"mud"},
			hears: []string{"mud", "office", "pantry"}},
		{name: "not two doors away", listener: []string{"lounge"}, hears: []string{"lounge", "pantry"}},
		{name: "an open space is one room, with the rooms one door from any part of it",
			listener: []string{"strip"}, hears: []string{"den", "family", "kitchen", "strip", "study"}},
		{name: "a room is heard one door from any room of its open space",
			listener: []string{"kitchen"}, hears: []string{"den", "family", "kitchen", "pantry", "strip"}},
		{name: "from either end of the open space",
			listener: []string{"study"}, hears: []string{"den", "family", "strip", "study"}},
		{name: "several rooms", listener: []string{"bed", "bath"},
			hears: []string{"bath", "bed", "office", "pantry"}},
		{name: "quiet_for adds a room for an area", quietFor: map[string][]string{"mud": {"kitchen"}},
			listener: []string{"kitchen"}, hears: []string{"den", "family", "kitchen", "mud", "pantry", "strip"}},
		{name: "quiet_for matches any area of the listener's open space",
			quietFor: map[string][]string{"mud": {"family"}}, listener: []string{"den"},
			hears: []string{"den", "family", "kitchen", "mud", "strip", "study"}},
		{name: "ignore_for removes a room for an area", ignoreFor: map[string][]string{"office": {"suite"}},
			listener: []string{"bed"}, hears: []string{"bath", "bed", "pantry"}},
		{name: "ignore_for leaves other areas alone", ignoreFor: map[string][]string{"office": {"suite"}},
			listener: []string{"mud"}, hears: []string{"mud", "office", "pantry"}},
		{name: "ignore_for is the room's own: the rooms it is one open space with keep their earshot",
			ignoreFor: map[string][]string{"den": {"kitchen"}}, listener: []string{"kitchen"},
			hears: []string{"family", "kitchen", "pantry", "strip"}},
		{name: "ignore_for takes away what the open space added, for every room that lists the area",
			ignoreFor: map[string][]string{"den": {"kitchen"}, "strip": {"kitchen"}},
			listener:  []string{"kitchen"}, hears: []string{"family", "kitchen", "pantry"}},
		{name: "quiet_for is the room's own: it does not spread through an opening",
			quietFor: map[string][]string{"family": {"mud"}}, listener: []string{"mud"},
			hears: []string{"family", "mud", "office", "pantry"}},
		{name: "a room that is not in the map hears nothing", listener: []string{"attic"}, hears: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := NewEarshot(g, tt.quietFor, tt.ignoreFor)
			assert.Equal(t, tt.hears, e.HeardRooms(tt.listener))
			for _, r := range g.Rooms() {
				assert.Equal(t, slices.Contains(tt.hears, r), e.Hears(tt.listener, r), r)
			}
		})
	}
}

func TestEarshotSpaceAndTable(t *testing.T) {
	g := loadTestMap(t).Graph()
	e := NewEarshot(g, map[string][]string{"mud": {"lounge"}}, map[string][]string{"office": {"suite"}})

	assert.Equal(t, []string{"den", "family", "strip"}, e.Space([]string{"den"}))
	assert.Equal(t, []string{"bed", "mud"}, e.Space([]string{"mud", "bed", "attic"}))
	assert.False(t, e.Hears([]string{"mud"}, "attic"), "a room that is not in the map is heard by nobody")

	table := e.Table()
	assert.Equal(t, []string{"bath", "bed", "pantry"}, table["suite"], "an area's rooms count together")
	assert.Equal(t, []string{"lounge", "mud", "pantry"}, table["lounge"])
	assert.Equal(t, []string{"den", "family", "kitchen", "strip", "study"}, table["den"])
	assert.Len(t, table, 10)
}

// oneDoorRule is earshot as it was before a cleaned room counted as its whole open space: the listener's
// space holds the room or a room one door or opening from it. No quiet_for and no ignore_for.
func oneDoorRule(g RoomGraph, listener, room string) bool {
	near := append([]string{room}, g.Neighbors(room)...)
	for _, at := range g.OpenRegion(listener) {
		if slices.Contains(near, at) {
			return true
		}
	}
	return false
}

// A person inside an open space already heard all of it, because their own place counts as the whole space.
// So the rule changes nothing for them. It adds rooms only for a person one door from the open space: they
// now hear the rooms of the space that are not next to their door.
func TestEarshotOpenRegionOfCleanedRoom(t *testing.T) {
	g := loadTestMap(t).Graph()
	e := NewEarshot(g, nil, nil)

	added := map[string][]string{}
	for _, listener := range g.Rooms() {
		for _, room := range g.Rooms() {
			before, now := oneDoorRule(g, listener, room), e.Hears([]string{listener}, room)
			if before {
				assert.True(t, now, "%s still hears %s", listener, room)
			} else if now {
				added[listener] = append(added[listener], room)
			}
		}
	}
	assert.Equal(t, map[string][]string{"kitchen": {"den", "strip"}, "study": {"family", "strip"}}, added)
	for _, inside := range []string{"family", "strip", "den"} {
		assert.NotContains(t, added, inside, "a person in the open space hears what they heard before")
	}
}
