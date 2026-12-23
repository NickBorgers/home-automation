package vacuum

import (
	"slices"
	"sort"
)

// Earshot answers one question: does a person in these rooms hear the robot clean that room?
//
// Sound travels through an opening. So the room that is cleaned counts as its whole open space (see
// housemap.Graph.OpenRegion), and so does the place a person is in. A person hears a room when:
//
//   - they are in it, or in a room that is one open space with it: rooms joined by openings are one room to
//     a person, and a person in any of them may be in every one of them;
//   - their space is one door away from the room, or from any room that is one open space with the room;
//   - quiet_for of the room names an area of their space.
//
// ignore_for of the room takes away what the first two rules found through rooms of the named areas. It
// does not undo quiet_for or a sleeper's near list. It takes nothing away from a sleeper while the household
// has been asleep for less than near_sleeper_delay (Listener.NoIgnore).
//
// quiet_for, ignore_for and a sleeper's near list name one room. They do not spread through an opening: a
// room does not take them from the rooms it is one open space with.
type Earshot struct {
	g         RoomGraph
	quietFor  map[string]map[string]bool
	ignoreFor map[string]map[string]bool
}

// NewEarshot builds the rules for a house. quietFor and ignoreFor map a room to house-map areas
// (RoomConfig.QuietFor and RoomConfig.IgnoreFor).
func NewEarshot(g RoomGraph, quietFor, ignoreFor map[string][]string) *Earshot {
	set := func(in map[string][]string) map[string]map[string]bool {
		out := make(map[string]map[string]bool, len(in))
		for room, areas := range in {
			out[room] = map[string]bool{}
			for _, a := range areas {
				out[room][a] = true
			}
		}
		return out
	}
	return &Earshot{g: g, quietFor: set(quietFor), ignoreFor: set(ignoreFor)}
}

// Space lists the rooms a person in rooms may be in: the rooms, and every room that is one open space with
// one of them. Sorted. Rooms that are not in the house map are left out.
func (e *Earshot) Space(rooms []string) []string {
	in := map[string]bool{}
	for _, r := range rooms {
		for _, o := range e.g.OpenRegion(r) {
			in[o] = true
		}
	}
	return sortedKeys(in)
}

// Hears reports whether a person in listenerRooms hears the robot clean room.
func (e *Earshot) Hears(listenerRooms []string, room string) bool {
	return e.hears(e.Space(listenerRooms), room)
}

// hears is Hears for a space that is already complete.
func (e *Earshot) hears(space []string, room string) bool {
	return e.hearsWith(space, room, true)
}

// heardBy reports whether the listener hears room: by the rules, or because the room is in its near list.
// ignore_for takes nothing away from a listener with NoIgnore set.
func (e *Earshot) heardBy(l Listener, room string) bool {
	return e.hearsWith(l.Rooms, room, !l.NoIgnore) || slices.Contains(l.Near, room)
}

// hearsWith is hears. With useIgnore false, ignore_for takes nothing away.
func (e *Earshot) hearsWith(space []string, room string, useIgnore bool) bool {
	if !e.g.Has(room) {
		return false
	}
	// The rooms of the room's open space, and every room one door or opening from one of them.
	near := map[string]bool{}
	for _, r := range e.g.OpenRegion(room) {
		near[r] = true
		for _, n := range e.g.Neighbors(r) {
			near[n] = true
		}
	}
	ignore, quiet := e.ignoreFor[room], e.quietFor[room]
	for _, at := range space {
		a := e.g.Area(at)
		if quiet[a] || (near[at] && !(useIgnore && ignore[a])) {
			return true
		}
	}
	return false
}

// HeardRooms lists every room a person in listenerRooms hears, sorted.
func (e *Earshot) HeardRooms(listenerRooms []string) []string {
	space := e.Space(listenerRooms)
	var out []string
	for _, r := range e.g.Rooms() {
		if e.hears(space, r) {
			out = append(out, r)
		}
	}
	return out
}

// Table maps every area of the house map to the rooms a person in that area hears. It is what the rules and
// the overrides come to for this house, for shadow state.
func (e *Earshot) Table() map[string][]string {
	byArea := map[string][]string{}
	for _, r := range e.g.Rooms() {
		a := e.g.Area(r)
		byArea[a] = append(byArea[a], r)
	}
	out := make(map[string][]string, len(byArea))
	for a, rooms := range byArea {
		if a == "" {
			continue
		}
		sort.Strings(rooms)
		out[a] = e.HeardRooms(rooms)
	}
	return out
}
