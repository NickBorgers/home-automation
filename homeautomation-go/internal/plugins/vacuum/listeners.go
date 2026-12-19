package vacuum

import (
	"math"
	"sort"
	"strings"
	"time"

	"homeautomation/pkg/occupancy"
)

// Confidence says how sure the scheduler is that a listener is a real person who is there now.
type Confidence string

// Confidence grades.
const (
	// ConfTrusted is a sleeper or a configured state variable. It always counts.
	ConfTrusted Confidence = "trusted"
	// ConfSighted is a token in an area a camera sees, whose sightings have not yet gone on for confirm_span.
	// It may be a person who walks through, or a false detection.
	ConfSighted Confidence = "sighted"
	// ConfConfirmed is a token in an area a camera sees, whose sightings went on for confirm_span or more.
	ConfConfirmed Confidence = "confirmed"
	// ConfPresumed is a token in an area no camera sees: a person went in and was not seen to come out.
	ConfPresumed Confidence = "presumed"
	// ConfUnknown is an area room presence does not know, for example while its cameras are offline.
	ConfUnknown Confidence = "unknown"
)

// spanUnknown is the span of a listener who was already there when the scheduler first looked. Nothing says
// how long sightings have gone on, so they count as long.
const spanUnknown = time.Duration(math.MaxInt64)

// Listener is a person, or a possible person, who would hear the robot.
type Listener struct {
	// Source names where the listener comes from: "sleeper:<variable>", "variable:<variable>" or
	// "presence:<area>", with "+" between areas that are one open space.
	Source string
	// Areas are the house-map areas of a presence listener, sorted.
	Areas []string
	// Rooms are the rooms the listener may be in, sorted: their rooms, and every room that is one open space
	// with one of them.
	Rooms []string
	// Near lists more rooms the listener hears, beyond what Earshot finds (SleeperConfig.Near).
	Near []string
	// NoEntry is true when the robot must not drive into Rooms either: a sleeper.
	NoEntry bool
	// NoIgnore is true while a room's ignore_for takes nothing away from this listener: a sleeper, while the
	// household has been asleep for less than household.asleep.near_sleeper_delay.
	NoIgnore bool

	Confidence Confidence
	// Since is when the listener appeared. Zero when not known: they were there when the scheduler started.
	Since time.Time
	// LastSeen is the last time a camera saw a person there. For a presumed listener it is when a camera last
	// saw, at the doorway, the person who then went in; zero when no such sighting stands behind the token.
	// Zero for the other listeners no camera sees.
	LastSeen time.Time
	// Span is how long sightings went on: LastSeen minus Since, or spanUnknown. Sighted and confirmed only.
	Span time.Duration
	// SeenFor is how long the sighting that LastSeen ends went on without a break, or spanUnknown when room
	// presence does not say. Unlike Span, short sightings with breaks between them do not add up. Sighted,
	// confirmed and presumed only. A presumed listener's SeenFor never grows: no camera sees it again.
	SeenFor time.Duration

	// Counts says whether the listener blocks a start now. Note says why not. Grade sets both.
	Counts bool
	Note   string
	// Fresh is true for a confirmed listener a camera saw within fresh_for. Only a fresh listener is sure
	// enough to interrupt a run that is going.
	Fresh bool
	// Held is true while interrupt.robot_view_confirm holds the listener back. Counts is then false and Note
	// says why. See robotViewHold.
	Held bool
	// Until is the first moment the listener stops counting if nothing new is seen: a single sighting that
	// expires, or a variable listener in its off delay. Zero when time alone does not end it.
	Until time.Time
}

// In reports whether the listener may be in room.
func (l Listener) In(room string) bool {
	i := sort.SearchStrings(l.Rooms, room)
	return i < len(l.Rooms) && l.Rooms[i] == room
}

// Grade sets Counts, Note and Fresh for the household's camera trust.
//
//   - trusted: always counts.
//   - none: nothing from room presence counts.
//   - normal: a confirmed or presumed listener and an unknown area count. A sighted listener counts for
//     single_sighting_ttl after the last sighting, then it is ignored until a camera sees a person again.
//   - strict: a listener a camera sees counts only when sightings went on for strict_span and the last one
//     is no older than strict_fresh_for. A presumed listener counts. An unknown area counts as empty.
func (l *Listener) Grade(now time.Time, trust string, p PresenceConfig) {
	l.Counts, l.Note = true, ""
	l.Fresh = l.Confidence == ConfConfirmed && now.Sub(l.LastSeen) <= p.FreshFor
	if l.Confidence == ConfTrusted {
		// Trusted listeners' Until is set by the caller, not here — their source (VariableUntil) owns the end time.
		return
	}
	l.Until = time.Time{}
	if trust == TrustNone {
		l.Counts, l.Note, l.Fresh = false, "room presence is not used in this household state", false
		return
	}
	switch l.Confidence {
	case ConfUnknown:
		if trust == TrustStrict {
			l.Counts, l.Note = false, "an unknown area counts as empty in this household state"
		}
	case ConfSighted, ConfConfirmed:
		if trust == TrustStrict {
			switch {
			case l.Span < p.StrictSpan:
				l.Counts, l.Note = false, "seen for less than "+p.StrictSpan.String()
			case now.Sub(l.LastSeen) > p.StrictFreshFor:
				l.Counts, l.Note = false, "not seen for more than "+p.StrictFreshFor.String()
			}
			if !l.Counts {
				l.Fresh = false
				return
			}
			l.Until = l.LastSeen.Add(p.StrictFreshFor + time.Nanosecond)
			return
		}
		if l.Confidence != ConfSighted {
			return
		}
		if now.Sub(l.lastEvidence()) > p.SingleSightingTTL {
			l.Counts, l.Note = false, "seen only briefly, more than "+p.SingleSightingTTL.String()+" ago"
			return
		}
		l.Until = l.lastEvidence().Add(p.SingleSightingTTL + time.Nanosecond)
	}
}

// lastEvidence is the last time anything said the listener is there: the last sighting, or when the token
// appeared if that is later. A token can appear without a sighting in its own area.
func (l Listener) lastEvidence() time.Time {
	if l.Since.After(l.LastSeen) {
		return l.Since
	}
	return l.LastSeen
}

// presenceGroup is a set of areas that are one open space: a person a camera sees in one of them may be in
// any of them.
type presenceGroup struct {
	key   string
	areas []string
}

// presenceMemory is what the tracker remembers about one group, or about one area no camera sees.
type presenceMemory struct {
	observed  bool
	occupied  bool
	since     time.Time // zero while occupied means "before the first look"
	emptyAt   time.Time
	confirmed bool
}

// PresenceTracker turns the occupancy hub's areas into listeners. The hub says whether an area is occupied
// and when a camera last saw a person there. It does not say since when, so the tracker remembers when each
// open space became occupied. The caller looks often enough, and at every hub change, for that to be close.
//
// It also remembers when each configured variable listener last held, for its off delay. It is not safe for
// concurrent use.
type PresenceTracker struct {
	g         RoomGraph
	groups    []presenceGroup
	areaRooms map[string][]string
	mem       map[string]*presenceMemory
	vars      map[int]*variableMemory
}

// variableMemory is when a variable listener began to hold, and when it was first seen not to.
type variableMemory struct {
	since time.Time
	offAt time.Time
}

// NewPresenceTracker groups the areas of a house into open spaces.
func NewPresenceTracker(g RoomGraph) *PresenceTracker {
	t := &PresenceTracker{g: g, areaRooms: map[string][]string{}, mem: map[string]*presenceMemory{},
		vars: map[int]*variableMemory{}}
	// Union-find over areas: two areas are one group when a room of one is open to a room of the other.
	parent := map[string]string{}
	var find func(a string) string
	find = func(a string) string {
		if parent[a] != a {
			parent[a] = find(parent[a])
		}
		return parent[a]
	}
	for _, r := range g.Rooms() {
		a := g.Area(r)
		t.areaRooms[a] = append(t.areaRooms[a], r)
		if _, ok := parent[a]; !ok {
			parent[a] = a
		}
	}
	for _, r := range g.Rooms() {
		for _, o := range g.OpenRegion(r) {
			if ra, rb := find(g.Area(r)), find(g.Area(o)); ra != rb {
				parent[rb] = ra
			}
		}
	}
	members := map[string][]string{}
	for _, a := range sortedKeys(parent) {
		root := find(a)
		members[root] = append(members[root], a)
	}
	for _, areas := range members {
		t.groups = append(t.groups, presenceGroup{key: strings.Join(areas, "+"), areas: areas})
	}
	sort.Slice(t.groups, func(i, j int) bool { return t.groups[i].key < t.groups[j].key })
	return t
}

// RoomsOf lists the rooms of the given areas with every room open to them, sorted.
func (t *PresenceTracker) RoomsOf(areas []string) []string {
	in := map[string]bool{}
	for _, a := range areas {
		for _, r := range t.areaRooms[a] {
			for _, o := range t.g.OpenRegion(r) {
				in[o] = true
			}
		}
	}
	return sortedKeys(in)
}

// Observe reads the hub's areas at now and returns the listeners room presence knows of, not graded yet. An
// area missing from areas was never published and is unknown.
//
//   - An unknown area is an unknown listener in that area.
//   - An occupied area no camera sees is a presumed listener in that area. When a camera sighting at the
//     doorway is all that stands behind it, the listener has that sighting's LastSeen and SeenFor.
//   - The occupied areas a camera sees are one listener per open space. It is confirmed once the last
//     sighting is confirm_span or more after the space became occupied, and stays confirmed until the space
//     is empty. A space that is occupied at the first look counts as confirmed: nothing says it is not.
func (t *PresenceTracker) Observe(now time.Time, areas map[string]occupancy.Status, p PresenceConfig) []Listener {
	var out []Listener
	for _, g := range t.groups {
		var occupied []string
		var lastSeen, seenSince time.Time
		known := false
		for _, a := range g.areas {
			st, ok := areas[a]
			switch {
			case !ok || st.Unknown:
				out = append(out, Listener{Source: "presence:" + a, Areas: []string{a},
					Rooms: t.RoomsOf([]string{a}), Confidence: ConfUnknown})
			case !st.Seen:
				m := t.remember("area:"+a, now, st.Occupied, time.Time{})
				if st.Occupied {
					l := Listener{Source: "presence:" + a, Areas: []string{a}, Rooms: t.RoomsOf([]string{a}),
						Confidence: ConfPresumed, Since: m.since, LastSeen: st.LastSeen, SeenFor: spanUnknown}
					if !st.LastSeen.IsZero() && !st.SeenSince.IsZero() {
						l.SeenFor = st.LastSeen.Sub(st.SeenSince)
					}
					out = append(out, l)
				}
			default:
				known = true
				if st.Occupied {
					occupied = append(occupied, a)
				}
				if st.LastSeen.After(lastSeen) {
					lastSeen, seenSince = st.LastSeen, st.SeenSince
				}
			}
		}
		if !known {
			continue // nothing a camera sees is known in this space: keep what is remembered
		}
		m := t.remember("seen:"+g.key, now, len(occupied) > 0, lastSeen)
		if len(occupied) == 0 {
			continue
		}
		l := Listener{Source: "presence:" + strings.Join(occupied, "+"), Areas: occupied,
			Rooms: t.RoomsOf(occupied), Confidence: ConfSighted, Since: m.since, LastSeen: lastSeen,
			Span: spanUnknown, SeenFor: spanUnknown}
		if !m.since.IsZero() {
			l.Span = lastSeen.Sub(m.since)
		}
		if !seenSince.IsZero() {
			l.SeenFor = lastSeen.Sub(seenSince)
		}
		if l.Span >= p.ConfirmSpan {
			m.confirmed = true
		}
		if m.confirmed {
			l.Confidence = ConfConfirmed
		}
		out = append(out, l)
	}
	return out
}

// remember updates one memory with what is true at now. lastSeen is the latest sighting, or zero.
func (t *PresenceTracker) remember(key string, now time.Time, occupied bool, lastSeen time.Time) *presenceMemory {
	m := t.mem[key]
	if m == nil {
		m = &presenceMemory{}
		t.mem[key] = m
	}
	switch {
	case !occupied:
		m.emptyAt = now
		m.occupied, m.confirmed, m.since = false, false, time.Time{}
	case !m.observed:
		// Occupied at the first look: since when is not known.
		m.occupied = true
	case !m.occupied:
		m.occupied, m.since = true, now
		// The sighting that made the space occupied can be a little older than this look.
		if lastSeen.After(m.emptyAt) && lastSeen.Before(now) {
			m.since = lastSeen
		}
	}
	m.observed = true
	return m
}

// Variable reports whether the configured listener with index i counts at now, and since when. matched is
// whether its variable has the configured value now. After the variable is first seen changed away, the
// listener still counts for offDelay.
func (t *PresenceTracker) Variable(i int, now time.Time, matched bool, offDelay time.Duration) (bool, time.Time) {
	v := t.vars[i]
	switch {
	case matched:
		if v == nil {
			v = &variableMemory{since: now}
			t.vars[i] = v
		}
		v.offAt = time.Time{}
		return true, v.since
	case v == nil:
		return false, time.Time{}
	case v.offAt.IsZero():
		v.offAt = now
	}
	if now.Sub(v.offAt) < offDelay {
		return true, v.since
	}
	delete(t.vars, i)
	return false, time.Time{}
}

// VariableUntil is when the configured listener with index i stops counting: offDelay after its variable was
// first seen changed away. Zero while the variable still has its value, and when the listener does not count.
func (t *PresenceTracker) VariableUntil(i int, offDelay time.Duration) time.Time {
	if v := t.vars[i]; v != nil && !v.offAt.IsZero() {
		return v.offAt.Add(offDelay)
	}
	return time.Time{}
}
