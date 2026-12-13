package vacuum

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The test house (testdata/house_map.yaml): family, strip and den are one open space. Every other room is
// behind doors. bed and bath are one area, suite.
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
		{name: "several rooms", listener: []string{"bed", "bath"},
			hears: []string{"bath", "bed", "office", "pantry"}},
		{name: "quiet_for adds a room for an area", quietFor: map[string][]string{"mud": {"kitchen"}},
			listener: []string{"kitchen"}, hears: []string{"family", "kitchen", "mud", "pantry"}},
		{name: "quiet_for matches any area of the listener's open space",
			quietFor: map[string][]string{"mud": {"family"}}, listener: []string{"den"},
			hears: []string{"den", "family", "kitchen", "mud", "strip", "study"}},
		{name: "ignore_for removes a room for an area", ignoreFor: map[string][]string{"office": {"suite"}},
			listener: []string{"bed"}, hears: []string{"bath", "bed", "pantry"}},
		{name: "ignore_for leaves other areas alone", ignoreFor: map[string][]string{"office": {"suite"}},
			listener: []string{"mud"}, hears: []string{"mud", "office", "pantry"}},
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
