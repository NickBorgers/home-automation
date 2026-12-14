package vacuum

import (
	"slices"
	"sort"
)

// Household is the household state now and the policy that goes with it.
type Household struct {
	// State is away, asleep or awake.
	State string
	// CameraTrust is how much room presence counts in this state: none, strict or normal.
	CameraTrust string
	// OffLimits are the state's rooms the robot must not clean or drive through, sorted.
	OffLimits []string
}

// Resolve picks the household state. The states are checked in order: away, then asleep, then awake. Someone
// who is asleep while others are up is not the asleep state: that is awake, with a sleeper as a listener.
func (c HouseholdConfig) Resolve(away, asleep bool) Household {
	state, cfg := HouseholdAwake, c.Awake
	switch {
	case away:
		state, cfg = HouseholdAway, c.Away
	case asleep:
		state, cfg = HouseholdAsleep, c.Asleep
	}
	off := append([]string{}, cfg.OffLimits...)
	sort.Strings(off)
	return Household{State: state, CameraTrust: cfg.CameraTrust, OffLimits: off}
}

// RoomVerdict is the proximity start rule's answer for one room.
type RoomVerdict struct {
	Room string
	// Eligible is true when the room may be cleaned now, as far as people go. Battery, water, holds and
	// retry waits are not part of it.
	Eligible bool
	// Reason says why not. "" when eligible.
	Reason string
	// HeardBy lists the sources of the listeners who count and hear the room, sorted.
	HeardBy []string
}

// EligibilityInput is everything the proximity start rule looks at.
type EligibilityInput struct {
	Graph    RoomGraph
	Earshot  *Earshot
	DockRoom string
	// Rooms are the rooms to judge.
	Rooms []string
	// Listeners are graded: only those with Counts set matter.
	Listeners []Listener
	// OffLimits maps a room the robot must not clean or drive through to the reason.
	OffLimits map[string]string
	// TransitThroughOccupied lets the way to a room cross rooms a listener is in.
	TransitThroughOccupied bool
}

// EvaluateRooms applies the proximity start rule to each room. It is a pure function of its input. A room is
// eligible when:
//
//  1. it is not off limits;
//  2. no listener who counts hears it. ignore_for takes nothing away from a listener with NoIgnore set;
//  3. no listener who counts is in the dock room, where every run starts and ends with the dock's own noise;
//  4. the shortest way from the dock enters no off-limits room and, unless transit through occupied rooms is
//     allowed, no room a listener is in. The way back is the same way.
func EvaluateRooms(in EligibilityInput) []RoomVerdict {
	var counting []Listener
	occupied := map[string]string{}
	dockListener := ""
	for _, l := range in.Listeners {
		if !l.Counts {
			continue
		}
		counting = append(counting, l)
		if l.In(in.DockRoom) && dockListener == "" {
			dockListener = l.Source
		}
		for _, r := range l.Rooms {
			if _, ok := occupied[r]; !ok {
				occupied[r] = l.Source + " is there"
			}
		}
	}
	noEnter := map[string]string{}
	if !in.TransitThroughOccupied {
		for r, why := range occupied {
			noEnter[r] = why
		}
	}
	for r, why := range in.OffLimits {
		noEnter[r] = why
	}

	out := make([]RoomVerdict, 0, len(in.Rooms))
	for _, room := range in.Rooms {
		v := RoomVerdict{Room: room}
		// delayed holds the listeners who hear the room only while ignore_for waits for near_sleeper_delay.
		delayed := map[string]bool{}
		for _, l := range counting {
			if in.Earshot.heardBy(l, room) {
				v.HeardBy = append(v.HeardBy, l.Source)
				delayed[l.Source] = l.NoIgnore && !in.Earshot.hears(l.Rooms, room) && !slices.Contains(l.Near, room)
			}
		}
		sort.Strings(v.HeardBy)
		switch {
		case !in.Graph.Has(room):
			v.Reason = "room is not in the house map"
		case in.OffLimits[room] != "":
			v.Reason = "off limits: " + in.OffLimits[room]
		case len(v.HeardBy) > 0:
			// Name a listener who hears the room anyway before one who hears it only while ignore_for waits:
			// the room stays blocked by the first after the delay is over.
			by := v.HeardBy[0]
			for _, source := range v.HeardBy {
				if !delayed[source] {
					by = source
					break
				}
			}
			v.Reason = "within earshot of " + by
			if delayed[by] {
				v.Reason += ": ignore_for waits for near_sleeper_delay"
			}
		case !in.Graph.Has(in.DockRoom):
			v.Reason = "dock room " + in.DockRoom + " is not in the house map"
		case in.OffLimits[in.DockRoom] != "":
			v.Reason = "dock room " + in.DockRoom + " is off limits: " + in.OffLimits[in.DockRoom]
		case dockListener != "":
			v.Reason = dockListener + " is in the dock room " + in.DockRoom
		default:
			crossed, ok := LegCrosses(in.Graph, in.DockRoom, room, noEnter)
			switch {
			case !ok:
				v.Reason = "no way from the dock"
			case crossed != "":
				v.Reason = "way from the dock enters " + crossed + " (" + noEnter[crossed] + ")"
			}
		}
		v.Eligible = v.Reason == ""
		out = append(out, v)
	}
	return out
}
