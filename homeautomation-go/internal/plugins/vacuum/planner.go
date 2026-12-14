package vacuum

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// RoomGraph is the part of housemap.Graph the planner uses.
type RoomGraph interface {
	Rooms() []string
	Has(room string) bool
	Neighbors(room string) []string
	OpenRegion(room string) []string
	Area(room string) string
	ShortestPath(from, to string, avoid map[string]bool) (rooms []string, metres float64, ok bool)
}

// PlanItem is one dirty room and treatment.
type PlanItem struct {
	Room      string
	Treatment Treatment
	// Score ranks items: time since clean divided by interval. Manual taints score high.
	Score  float64
	Manual bool
	// Cost is the battery percent to clean the room with this treatment.
	Cost float64
}

// PlanInput is everything the planner looks at. The planner does not read anything else.
type PlanInput struct {
	Graph RoomGraph
	// DockRoom is where the robot starts and ends.
	DockRoom string
	// Items are the dirty items.
	Items []PlanItem
	// Segments maps a cleanable room to its Valetudo segment id.
	Segments map[string]string
	// BlockedAreas are areas that are occupied or whose occupancy is not known.
	BlockedAreas map[string]bool
	// SleeperRooms are the rooms of people who are asleep now.
	SleeperRooms []string
	// SleeperNear maps a room near a sleeper (SleeperConfig.Near) to the sleeper's rooms, for the skip reason.
	SleeperNear map[string]string
	// QuietFor maps a room to the areas within earshot of it (RoomConfig.QuietFor).
	QuietFor map[string][]string
	// Restrictions, when set, are the rooms the robot must not enter and must not clean. They take the place
	// of what BlockedAreas, SleeperRooms, SleeperNear and QuietFor give by the legacy rules: with control:
	// proximity the proximity model decides them.
	Restrictions *Restrictions
	// Hold says why no new run may start now, such as "held: isTVPlaying is true". "" when nothing holds.
	Hold string

	Battery    int
	HasBattery bool
	Docked     bool

	TripCost float64
	StartMin float64
	Floor    float64

	// Backoff maps a room to why it waits after an interrupted run. Such a room is not in the run.
	Backoff map[string]string
	// MaxRooms is the most rooms in the run, the seed included. 0 means no cap.
	MaxRooms int
	// MaxCost is the most battery percent the rooms may cost together, without the trip. The seed is exempt.
	// 0 means no cap.
	MaxCost float64
	// Margin is the battery safety factor: Margin times trip plus rooms must fit in battery minus floor.
	// Below 1 means 1.
	Margin float64
}

// Skip says why an item is not in the run.
type Skip struct {
	Room      string
	Treatment Treatment
	Reason    string
}

// Plan is the planner's answer. A plan with no rooms is "no run"; Reason says why.
type Plan struct {
	Treatment Treatment
	// Rooms are in the order the robot should clean them.
	Rooms    []string
	Segments []string
	// Items are the items the run clears: the batch items, plus vacuum items of rooms a full run cleans.
	Items []PlanItem
	// Cost is trip plus room costs. RoomsCost is the room costs alone. Budget is battery minus floor.
	Cost      float64
	RoomsCost float64
	Budget    float64
	// Seed is the room the batch was built around. Margin is the battery safety factor that was applied:
	// Margin times Cost fits in Budget.
	Seed   string
	Margin float64
	Reason string
	// Skipped has a reason for every dirty item left out.
	Skipped []Skip
	// NoEnter and NoClean are sorted, for shadow state.
	NoEnter []string
	NoClean []string
}

// Empty reports whether the plan starts no run.
func (p Plan) Empty() bool { return len(p.Rooms) == 0 }

// Key identifies a run: same treatment and rooms in the same order.
func (p Plan) Key() string {
	if p.Empty() {
		return ""
	}
	return string(p.Treatment) + ":" + strings.Join(p.Rooms, ",")
}

// Restrictions are the rooms the robot must not enter and must not clean.
type Restrictions struct {
	// NoEnter maps a room the robot must not enter to the reason: its area is blocked, or someone sleeps
	// there.
	NoEnter map[string]string
	// NoClean maps a room to the reason it must not be cleaned. It holds NoEnter too.
	NoClean map[string]string
}

// ComputeRestrictions applies rules 1 and 2. A room in a blocked area must not be entered (rule 1). Rooms
// joined by open passages are one room to a person, so a blocked room blocks every room of its open region
// too (see housemap.Graph.OpenRegion); doors do not spread the block. A sleeper's room holds a person, so it
// must not be entered either, whatever room presence says. Every room one door away from a sleeper must not
// be cleaned, but may be driven through (rule 2). sleeperNear maps more rooms near a sleeper to the sleeper's
// rooms: they are treated like the rooms one door away. quietFor maps a room to the areas within earshot of
// it: while any of them is blocked, the room must not be cleaned, but may be driven through.
func ComputeRestrictions(g RoomGraph, blockedAreas map[string]bool, sleeperRooms []string,
	sleeperNear map[string]string, quietFor map[string][]string) Restrictions {
	r := Restrictions{NoEnter: map[string]string{}, NoClean: map[string]string{}}
	var blocked []string
	for _, room := range g.Rooms() {
		if a := g.Area(room); blockedAreas[a] {
			r.NoEnter[room] = "area " + a + " is occupied or unknown"
			blocked = append(blocked, room)
		}
	}
	sort.Strings(blocked)
	for _, b := range blocked {
		for _, room := range g.OpenRegion(b) {
			if _, ok := r.NoEnter[room]; !ok {
				r.NoEnter[room] = "open to " + b + ": area " + g.Area(b) + " is occupied or unknown"
			}
		}
	}
	for _, room := range sortedKeys(quietFor) {
		for _, a := range quietFor[room] {
			if blockedAreas[a] {
				r.NoClean[room] = "within earshot of area " + a + ", which is occupied or unknown"
				break
			}
		}
	}
	sleepers := append([]string(nil), sleeperRooms...)
	sort.Strings(sleepers)
	for _, s := range sleepers {
		for _, n := range g.Neighbors(s) {
			if _, ok := r.NoClean[n]; !ok {
				r.NoClean[n] = "next to sleeper room " + s
			}
		}
	}
	for _, room := range sortedKeys(sleeperNear) {
		if _, ok := r.NoClean[room]; !ok {
			r.NoClean[room] = "near sleeper room " + sleeperNear[room]
		}
	}
	for _, s := range sleepers {
		if _, blocked := r.NoEnter[s]; !blocked {
			r.NoEnter[s] = "sleeper room"
		}
	}
	for room, why := range r.NoEnter {
		r.NoClean[room] = why
	}
	return r
}

// LegCrosses returns the first room in noEnter on the shortest way from one room to another, or "" when the
// way is clear. The robot plans its own route, so the planner checks the shortest one, not any alternate one.
// The start room is exempt: the robot is already there. ok is false when there is no way at all.
func LegCrosses(g RoomGraph, from, to string, noEnter map[string]string) (crossed string, ok bool) {
	rooms, _, ok := g.ShortestPath(from, to, nil)
	if !ok {
		return "", false
	}
	for _, r := range rooms[1:] {
		if _, blocked := noEnter[r]; blocked {
			return r, true
		}
	}
	return "", true
}

// BuildPlan picks the rooms for one run: a seed room and the dirty rooms next to it. It is a pure function of
// its input.
//
//  1. No run while a hold_while condition holds, below the start minimum, or when the robot is not docked.
//  2. Rooms in blocked areas, and rooms open to them, are not entered; sleeper rooms, their neighbours and
//     the rooms near them are not cleaned, nor are rooms within earshot (quiet_for) of a blocked area. When
//     in.Restrictions is set, it says which rooms are not entered and not cleaned instead.
//  3. Candidates are items that may be cleaned, whose shortest way from the dock enters no blocked room, and
//     whose room does not wait in a backoff.
//  4. The seed is the best-scoring candidate that fits the battery on its own. Ties go to the room farther
//     from the dock. The seed sets the run's treatment. A full run also clears the room's vacuum taint.
//  5. The batch grows from the seed: candidates of the same treatment, in score order, that are in the seed's
//     open region or area, or one door or opening from a room already in the batch. It stops at MaxRooms. A
//     room that would take the rooms past MaxCost, or the run past the battery budget, is left out.
//  6. Rooms are ordered as a nearest-neighbour tour from the dock. A room whose leg enters a blocked room
//     is dropped.
//
// The battery rule is Margin times trip plus rooms at most battery minus floor.
func BuildPlan(in PlanInput) Plan {
	plan := Plan{Budget: float64(in.Battery) - in.Floor, Margin: math.Max(in.Margin, 1)}

	var restr Restrictions
	if in.Restrictions != nil {
		// Shallow copy: NoEnter and NoClean are shared with the caller. BuildPlan only reads them.
		restr = *in.Restrictions
	} else {
		restr = ComputeRestrictions(in.Graph, in.BlockedAreas, in.SleeperRooms, in.SleeperNear, in.QuietFor)
	}
	plan.NoEnter = sortedKeys(restr.NoEnter)
	plan.NoClean = sortedKeys(restr.NoClean)

	// Farther from the dock wins a tie: a far room is the harder one to reach, so it goes first when it can.
	dockDist := map[string]float64{}
	for _, it := range in.Items {
		if _, seen := dockDist[it.Room]; !seen && in.Graph.Has(it.Room) && in.Graph.Has(in.DockRoom) {
			if _, d, ok := in.Graph.ShortestPath(in.DockRoom, it.Room, nil); ok {
				dockDist[it.Room] = d
			}
		}
	}
	items := append([]PlanItem(nil), in.Items...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		if di, dj := dockDist[items[i].Room], dockDist[items[j].Room]; di != dj {
			return di > dj
		}
		if items[i].Room != items[j].Room {
			return items[i].Room < items[j].Room
		}
		return items[i].Treatment < items[j].Treatment // full before vacuum
	})

	skip := func(it PlanItem, reason string) {
		plan.Skipped = append(plan.Skipped, Skip{Room: it.Room, Treatment: it.Treatment, Reason: reason})
	}
	skipAll := func(reason string) Plan {
		plan.Reason = reason
		for _, it := range items {
			skip(it, reason)
		}
		return plan
	}

	// Step 1.
	switch {
	case len(items) == 0:
		plan.Reason = "nothing is dirty"
		return plan
	case in.Hold != "":
		return skipAll(in.Hold)
	case !in.HasBattery:
		return skipAll("battery level unknown")
	case float64(in.Battery) < in.StartMin:
		return skipAll(fmt.Sprintf("battery %d%% is below start minimum %g%%", in.Battery, in.StartMin))
	case !in.Docked:
		return skipAll("robot is not docked")
	case !in.Graph.Has(in.DockRoom):
		return skipAll(fmt.Sprintf("dock room %q is not in the house map", in.DockRoom))
	}
	if why, blocked := restr.NoEnter[in.DockRoom]; blocked {
		return skipAll(fmt.Sprintf("dock room %s: %s", in.DockRoom, why))
	}

	// Steps 2 and 3.
	var candidates []PlanItem
	for _, it := range items {
		if reason := ineligibleReason(in, restr, it.Room); reason != "" {
			skip(it, reason)
			continue
		}
		candidates = append(candidates, it)
	}
	if len(candidates) == 0 {
		plan.Reason = "no dirty room may be cleaned now"
		return plan
	}

	// Step 4.
	const eps = 1e-9
	fits := func(roomsCost float64) bool { return plan.Margin*(in.TripCost+roomsCost) <= plan.Budget+eps }
	batteryReason := func(roomsCost float64) string {
		return fmt.Sprintf("does not fit battery: needs %.1f%% (margin %g on trip %.1f%% plus rooms %.1f%%), budget %.1f%%",
			plan.Margin*(in.TripCost+roomsCost), plan.Margin, in.TripCost, roomsCost, plan.Budget)
	}
	seedAt := -1
	for i, it := range candidates {
		if fits(it.Cost) {
			seedAt = i
			break
		}
	}
	if seedAt < 0 {
		plan.Reason = fmt.Sprintf("no dirty room fits battery budget %.1f%% (margin %g, trip %.1f%%)", plan.Budget,
			plan.Margin, in.TripCost)
		for _, it := range candidates {
			skip(it, batteryReason(it.Cost))
		}
		return plan
	}
	seed := candidates[seedAt]
	plan.Treatment, plan.Seed = seed.Treatment, seed.Room
	var rest []PlanItem
	vacuumOf := map[string]PlanItem{}
	for i, it := range candidates {
		switch {
		case i == seedAt:
		case i < seedAt:
			skip(it, batteryReason(it.Cost)) // a better seed that does not fit the battery now
		case it.Treatment == plan.Treatment:
			rest = append(rest, it)
		case plan.Treatment == TreatmentFull && it.Treatment == TreatmentVacuum:
			vacuumOf[it.Room] = it // cleared for free if its room is cleaned in full
		default:
			skip(it, "this run is "+string(plan.Treatment))
		}
	}

	// Step 5.
	batch := []PlanItem{seed}
	inBatch := map[string]bool{seed.Room: true}
	roomsCost := seed.Cost
	nearSeed := map[string]bool{}
	for _, r := range in.Graph.OpenRegion(seed.Room) {
		nearSeed[r] = true
	}
	if a := in.Graph.Area(seed.Room); a != "" {
		for _, r := range in.Graph.Rooms() {
			if in.Graph.Area(r) == a {
				nearSeed[r] = true
			}
		}
	}
	adjacent := func(room string) bool {
		if nearSeed[room] {
			return true
		}
		for _, n := range in.Graph.Neighbors(room) {
			if inBatch[n] {
				return true
			}
		}
		return false
	}
	full := func() bool { return in.MaxRooms > 0 && len(batch) >= in.MaxRooms }
	overCost := func(it PlanItem) bool { return in.MaxCost > 0 && roomsCost+it.Cost > in.MaxCost+eps }
	// Every addition may put more rooms next to the batch, so the scan starts over after each one.
	for added := true; added && !full(); {
		added = false
		for _, it := range rest {
			if inBatch[it.Room] || !adjacent(it.Room) || overCost(it) || !fits(roomsCost+it.Cost) {
				continue
			}
			batch = append(batch, it)
			inBatch[it.Room] = true
			roomsCost += it.Cost
			added = true
			break
		}
	}
	for _, it := range rest {
		switch {
		case inBatch[it.Room]:
		case !adjacent(it.Room):
			skip(it, "not next to this run's rooms (seed "+seed.Room+")")
		case full():
			skip(it, fmt.Sprintf("this run is full: %d rooms (batch.max_rooms)", in.MaxRooms))
		case overCost(it):
			skip(it, fmt.Sprintf("this run's rooms would cost %.1f%%, over %g%% (batch.max_cost)", roomsCost+it.Cost,
				in.MaxCost))
		default:
			skip(it, batteryReason(roomsCost+it.Cost))
		}
	}

	// Step 6.
	tour, dropped := orderTour(in.Graph, in.DockRoom, batch, restr.NoEnter)
	for _, d := range dropped {
		skip(d.item, d.reason)
	}
	inTour := map[string]bool{}
	plan.Cost = in.TripCost
	for _, it := range tour {
		inTour[it.Room] = true
		plan.Rooms = append(plan.Rooms, it.Room)
		plan.Segments = append(plan.Segments, in.Segments[it.Room])
		plan.Items = append(plan.Items, it)
		plan.Cost += it.Cost
		plan.RoomsCost += it.Cost
	}
	for _, room := range sortedKeys(vacuumOf) {
		v := vacuumOf[room]
		if inTour[room] {
			v.Cost = 0
			plan.Items = append(plan.Items, v)
			continue
		}
		skip(v, "this run is full and does not include the room")
	}
	if len(plan.Rooms) == 0 {
		plan.Treatment, plan.Seed = "", ""
		plan.Cost, plan.RoomsCost = 0, 0
		plan.Items = nil
		plan.Reason = "no dirty room fits an available tour"
	}
	return plan
}

// ineligibleReason says why a room may not be in a run now, or "". These are the room rules of step 2 and 3:
// the map, the restrictions, the way from the dock, and the room's backoff.
func ineligibleReason(in PlanInput, restr Restrictions, room string) string {
	switch {
	case !in.Graph.Has(room):
		return "room is not in the house map"
	case in.Segments[room] == "":
		return "room has no segment id"
	}
	if r, bad := restr.NoClean[room]; bad {
		return r
	}
	crossed, ok := LegCrosses(in.Graph, in.DockRoom, room, restr.NoEnter)
	switch {
	case !ok:
		return "no way from the dock"
	case crossed != "":
		return "way from the dock enters " + crossed + " (" + restr.NoEnter[crossed] + ")"
	}
	return in.Backoff[room]
}

type droppedItem struct {
	item   PlanItem
	reason string
}

// orderTour orders items as a nearest-neighbour tour from the dock, then checks every leg, dock to rooms to
// dock. A room whose incoming leg enters a blocked room is dropped, and so is the last room if the way home
// does. The tour is rebuilt until every leg is clear.
func orderTour(g RoomGraph, dock string, items []PlanItem, noEnter map[string]string) ([]PlanItem, []droppedItem) {
	var dropped []droppedItem
	remaining := append([]PlanItem(nil), items...)
	for len(remaining) > 0 {
		tour := nearestNeighbour(g, dock, remaining)
		bad := -1
		reason := ""
		prev := dock
		for i, it := range tour {
			if crossed, ok := LegCrosses(g, prev, it.Room, noEnter); !ok || crossed != "" {
				bad, reason = i, legReason(prev, it.Room, crossed, noEnter[crossed], ok)
				break
			}
			prev = it.Room
		}
		if bad < 0 {
			last := tour[len(tour)-1].Room
			if crossed, ok := LegCrosses(g, last, dock, noEnter); !ok || crossed != "" {
				bad, reason = len(tour)-1, legReason(last, dock, crossed, noEnter[crossed], ok)
			}
		}
		if bad < 0 {
			return tour, dropped
		}
		dropped = append(dropped, droppedItem{item: tour[bad], reason: reason})
		remaining = remaining[:0]
		for i, it := range tour {
			if i != bad {
				remaining = append(remaining, it)
			}
		}
	}
	return nil, dropped
}

func legReason(from, to, crossed, why string, ok bool) string {
	if !ok {
		return fmt.Sprintf("no way from %s to %s", from, to)
	}
	return fmt.Sprintf("way from %s to %s enters %s (%s)", from, to, crossed, why)
}

// nearestNeighbour orders items by always driving to the closest room next. Ties go by room name.
func nearestNeighbour(g RoomGraph, start string, items []PlanItem) []PlanItem {
	left := append([]PlanItem(nil), items...)
	var out []PlanItem
	at := start
	for len(left) > 0 {
		best, bestD := -1, math.Inf(1)
		for i, it := range left {
			_, d, ok := g.ShortestPath(at, it.Room, nil)
			if !ok {
				d = math.Inf(1)
			}
			if best < 0 || d < bestD || (d == bestD && it.Room < left[best].Room) {
				best, bestD = i, d
			}
		}
		out = append(out, left[best])
		at = left[best].Room
		left = append(left[:best], left[best+1:]...)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
