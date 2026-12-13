package vacuum

import "sort"

// Earshot answers one question: does a person in these rooms hear the robot clean that room?
//
// A person hears a room when:
//
//   - they are in it;
//   - it is one open space with a room they are in (see housemap.Graph.OpenRegion): rooms joined by openings
//     are one room to a person, and a person in any of them may be in every one of them;
//   - it is one door away from that space;
//   - quiet_for of the room names an area of that space.
//
// ignore_for of the room takes away what the first three rules found through rooms of the named areas. It
// does not undo quiet_for or a sleeper's near list.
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
	if !e.g.Has(room) {
		return false
	}
	near := map[string]bool{room: true}
	for _, n := range e.g.Neighbors(room) {
		near[n] = true
	}
	ignore, quiet := e.ignoreFor[room], e.quietFor[room]
	for _, at := range space {
		a := e.g.Area(at)
		if quiet[a] || (near[at] && !ignore[a]) {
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
