// Package occupancy shares room presence between plugins. Room presence publishes the state of each area.
// Other plugins, such as the vacuum scheduler, read it and subscribe to changes.
//
// The hub knows nothing until a publisher fills it. An area it has not heard of, or an area whose cameras
// are offline, is not known. A reader that must keep people safe treats "not known" as occupied.
//
// The vacuum scheduler also shares the area its robot is cleaning, so room presence can tell the robot
// from a person.
package occupancy

import (
	"sort"
	"sync"
	"time"
)

// Status is one area's state.
type Status struct {
	// Occupied is true while the area holds a person.
	Occupied bool
	// Unknown is true while every camera that sees the area is offline.
	Unknown bool
	// Seen is true when a camera looks at the area's floor. A person in an area that is not seen is only
	// presumed: they went in through a doorway and were not seen to come out.
	Seen bool
	// LastSeen is the last time a camera saw a person in the area. It is zero when no camera has, and it is
	// not reset when the area empties. A change of LastSeen alone does not run subscribers; read it when
	// you need it.
	//
	// For an area that is not seen, it is when a camera last saw, at the doorway, the person who then went
	// in, and SeenSince is when that sighting began. No camera can see that person again, so this sighting is
	// all a camera ever said about them. Both are zero when the area is empty, and when something other than
	// that sighting says a person is there, such as a door or presence sensor.
	LastSeen time.Time
	// SeenSince is when the unbroken sighting began that LastSeen ends. LastSeen minus SeenSince is how long
	// a camera saw a person there without a break: short sightings with breaks between them do not add up.
	// It is zero when the publisher does not tell; a reader then cannot know how long the sighting went on.
	// Like LastSeen, a change of SeenSince alone does not run subscribers.
	SeenSince time.Time
}

// Hub holds the latest area states. The zero value is not usable; use NewHub.
type Hub struct {
	mu     sync.Mutex
	areas  map[string]Status
	vacuum string
	subs   map[int]func()
	nextID int
}

// SetVacuum records the area the robot vacuum is in, or "" when it is docked or its position is not known.
// It does not run subscribers: no area's state changes.
func (h *Hub) SetVacuum(area string) {
	h.mu.Lock()
	h.vacuum = area
	h.mu.Unlock()
}

// Vacuum is the area the robot vacuum is in, or "".
func (h *Hub) Vacuum() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.vacuum
}

// NewHub returns an empty hub.
func NewHub() *Hub {
	return &Hub{areas: map[string]Status{}, subs: map[int]func(){}}
}

// Publish replaces every area's state. Subscribers run, without the hub's lock held, only when something
// changed. A newer LastSeen alone is not a change: a camera that sees a person reports many times a second,
// and subscribers must not run on every frame.
func (h *Hub) Publish(areas map[string]Status) {
	next := make(map[string]Status, len(areas))
	for k, v := range areas {
		next[k] = v
	}
	h.mu.Lock()
	changed := len(next) != len(h.areas)
	if !changed {
		for k, v := range next {
			old, ok := h.areas[k]
			// Compare everything but LastSeen and SeenSince.
			old.LastSeen, old.SeenSince = v.LastSeen, v.SeenSince
			if !ok || old != v {
				changed = true
				break
			}
		}
	}
	h.areas = next
	subs := h.subscribers()
	h.mu.Unlock()
	if changed {
		for _, fn := range subs {
			fn()
		}
	}
}

// Clear forgets every area, for example when the publisher stops working. Every area becomes not known.
func (h *Hub) Clear() {
	h.Publish(nil)
}

// Occupied reports an area's state. known is false when the area was never published or its cameras are
// offline; occupied is then false and means nothing.
func (h *Hub) Occupied(area string) (occupied, known bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.areas[area]
	if !ok || s.Unknown {
		return false, false
	}
	return s.Occupied, true
}

// Status returns an area's full state. ok is false when the area was never published.
func (h *Hub) Status(area string) (s Status, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok = h.areas[area]
	return s, ok
}

// Areas lists the published areas, sorted.
func (h *Hub) Areas() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.areas))
	for k := range h.areas {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Subscribe calls fn after each change. fn must not block for long. The returned function unsubscribes.
func (h *Hub) Subscribe(fn func()) (unsubscribe func()) {
	h.mu.Lock()
	id := h.nextID
	h.nextID++
	h.subs[id] = fn
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subs, id)
		h.mu.Unlock()
	}
}

// subscribers copies the callbacks in subscription order. The caller holds mu.
func (h *Hub) subscribers() []func() {
	ids := make([]int, 0, len(h.subs))
	for id := range h.subs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	out := make([]func(), 0, len(ids))
	for _, id := range ids {
		out = append(out, h.subs[id])
	}
	return out
}
