package vacuum

import (
	"sort"
	"strings"
	"time"

	"homeautomation/internal/shadowstate"
	"homeautomation/pkg/occupancy"

	"go.uber.org/zap"
)

// This file joins the proximity model (earshot.go, listeners.go, household.go) to the scheduler. The model
// is shadow only: every tick it works out who would hear the robot and which rooms it would allow, and puts
// that next to what the legacy rules allow. It starts nothing and stops nothing.

// proximityState is what the proximity model keeps between ticks. It belongs to the tick.
type proximityState struct {
	// problem says why the proximity keys do not fit the house map. "" when they do.
	problem  string
	earshot  *Earshot
	presence *PresenceTracker
	table    map[string][]string
	// eligibleSince is when each room last became eligible.
	eligibleSince map[string]time.Time
	// logged is the last pair of allowed-room lists that was logged.
	logged string
}

// proximityVars lists the state variables only the proximity model reads: the household state variables and
// the listener variables.
func (s *Scheduler) proximityVars() []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(s.cfg.Household.Away.Variable)
	add(s.cfg.Household.Asleep.Variable)
	for _, l := range s.cfg.Listeners {
		add(l.Variable)
	}
	return out
}

// subscribeProximity wakes the scheduler when a variable the proximity model reads changes.
func (s *Scheduler) subscribeProximity() {
	for _, key := range s.proximityVars() {
		if err := s.subHelper.SubscribeToState(key, func(string, interface{}, interface{}) { s.poke() }); err != nil {
			s.logger.Warn("Cannot subscribe to a proximity state variable; it is still read on each tick",
				zap.String("key", key), zap.Error(err))
		}
	}
}

// proximity returns the model's state, built on first use. The caller holds tickMu.
func (s *Scheduler) proximity() *proximityState {
	if s.prox != nil {
		return s.prox
	}
	p := &proximityState{eligibleSince: map[string]time.Time{}}
	s.prox = p
	if p.problem = s.cfg.checkProximity(s.graph); p.problem != "" {
		s.logger.Warn("Vacuum proximity config does not fit the house map; the proximity model is off",
			zap.String("problem", p.problem))
		return p
	}
	p.earshot = NewEarshot(s.graph, s.quietFor(), s.cfg.ignoreFor())
	p.presence = NewPresenceTracker(s.graph)
	p.table = p.earshot.Table()
	return p
}

// areaStatuses reads every area of the house map from the occupancy hub. An area the hub does not have is
// left out, which makes it unknown. Without a hub every area is unknown.
func (s *Scheduler) areaStatuses() map[string]occupancy.Status {
	out := map[string]occupancy.Status{}
	if s.occupancy == nil {
		return out
	}
	for _, room := range s.graph.Rooms() {
		a := s.graph.Area(room)
		if st, ok := s.occupancy.Status(a); ok {
			out[a] = st
		}
	}
	return out
}

// household reads the household state. A variable that cannot be read counts as "not away" and "not
// asleep": awake trusts room presence the most, and the sleepers still protect their own rooms.
func (s *Scheduler) household() Household {
	h := s.cfg.Household
	anyoneHome, err := s.stateManager.GetBool(h.Away.Variable)
	if err != nil {
		s.warn("household:"+h.Away.Variable, "cannot read "+h.Away.Variable+"; the household counts as not away")
		anyoneHome = true
	}
	asleep, err := s.stateManager.GetBool(h.Asleep.Variable)
	if err != nil {
		s.warn("household:"+h.Asleep.Variable, "cannot read "+h.Asleep.Variable+
			"; the household counts as not asleep")
		asleep = false
	}
	return h.Resolve(!anyoneHome, asleep)
}

// trustedListeners lists the sleepers who are asleep and the configured variable listeners that hold. A
// sleeper variable that cannot be read counts as asleep, like the legacy rules. A listener variable that
// cannot be read does not count, like hold_while: a broken listener must not block cleaning for good.
func (s *Scheduler) trustedListeners(now time.Time, p *proximityState) []Listener {
	var out []Listener
	for _, sl := range s.cfg.Sleepers {
		asleep, err := s.stateManager.GetBool(sl.State)
		if err != nil {
			s.warn("sleeper:"+sl.State, "cannot read "+sl.State+"; its rooms count as asleep")
			asleep = true
		}
		if asleep && sl.Require != "" {
			req, err := s.stateManager.GetBool(sl.Require)
			if err != nil {
				s.warn("sleeper:"+sl.Require, "cannot read "+sl.Require+"; counted as on")
				req = true
			}
			asleep = req
		}
		if asleep {
			out = append(out, Listener{Source: "sleeper:" + sl.State, Rooms: p.earshot.Space(sl.Rooms),
				Near: append([]string(nil), sl.Near...), NoEntry: true, Confidence: ConfTrusted})
		}
	}
	for i, l := range s.cfg.Listeners {
		v, err := s.stateManager.GetBool(l.Variable)
		if err != nil {
			s.warn("listener:"+l.Variable, "cannot read listener variable "+l.Variable+" ("+err.Error()+
				"); it does not count")
		}
		if on, since := p.presence.Variable(i, now, err == nil && v == l.Value, l.OffDelay); on {
			out = append(out, Listener{Source: "variable:" + l.Variable, Areas: append([]string(nil), l.Areas...),
				Rooms: p.presence.RoomsOf(l.Areas), Confidence: ConfTrusted, Since: since})
		}
	}
	return out
}

// legacyWouldAllow lists the configured rooms the legacy room rules would let a run from the dock clean now,
// sorted. Like the proximity verdicts, it leaves out holds, battery, water and retry waits.
func (s *Scheduler) legacyWouldAllow() []string {
	out := []string{}
	restr := s.restrictions(s.blockedAreas())
	if _, blocked := restr.NoEnter[s.dockRoom]; blocked {
		return out
	}
	for _, room := range s.cfg.RoomNames() {
		if _, bad := restr.NoClean[room]; bad || !s.graph.Has(room) {
			continue
		}
		if crossed, ok := LegCrosses(s.graph, s.dockRoom, room, restr.NoEnter); ok && crossed == "" {
			out = append(out, room)
		}
	}
	return out
}

// addProximityShadow runs the proximity model for this tick and puts its view into the scheduler's shadow
// state. The model can add warnings, so the warning list is built again. The caller holds tickMu.
func (s *Scheduler) addProximityShadow(now time.Time, o *shadowstate.VacuumSchedulerOutputs) {
	o.Proximity = s.proximityShadow(now)
	o.Warnings = s.warningList()
}

// proximityShadow runs the proximity model for this tick and returns its view.
func (s *Scheduler) proximityShadow(now time.Time) *shadowstate.VacuumProximity {
	p := s.proximity()
	if s.cfg.Control == ControlProximity {
		s.warn("proximity:control", "scheduler.control is proximity, but this version only reports the proximity "+
			"model in shadow state; the legacy rules decide")
	}
	o := &shadowstate.VacuumProximity{
		Control: s.cfg.Control, Problem: p.problem,
		OffLimits: []string{}, Listeners: []shadowstate.VacuumListener{},
		Rooms: []shadowstate.VacuumRoomVerdict{}, ProximityWouldAllow: []string{},
		LegacyWouldAllow: s.legacyWouldAllow(),
	}
	if p.problem != "" {
		s.warn("proximity:config", "the proximity model is off: "+p.problem)
		return o
	}
	o.Earshot = p.table

	house := s.household()
	o.HouseholdState, o.CameraTrust = house.State, house.CameraTrust
	listeners := append(s.trustedListeners(now, p), p.presence.Observe(now, s.areaStatuses(), s.cfg.Presence)...)

	offLimits := map[string]string{}
	for _, r := range house.OffLimits {
		offLimits[r] = "the household is " + house.State
	}
	for i := range listeners {
		l := &listeners[i]
		l.Grade(now, house.CameraTrust, s.cfg.Presence)
		if l.NoEntry && l.Counts {
			for _, r := range l.Rooms {
				if _, ok := offLimits[r]; !ok {
					offLimits[r] = l.Source + " is asleep there"
				}
			}
		}
		o.Listeners = append(o.Listeners, listenerView(*l, p.earshot))
	}
	o.OffLimits = sortedKeys(offLimits)

	verdicts := EvaluateRooms(EligibilityInput{
		Graph: s.graph, Earshot: p.earshot, DockRoom: s.dockRoom, Rooms: s.cfg.RoomNames(),
		Listeners: listeners, OffLimits: offLimits, TransitThroughOccupied: s.cfg.Presence.Transit(),
	})
	for _, v := range verdicts {
		rv := shadowstate.VacuumRoomVerdict{Room: v.Room, Eligible: v.Eligible, Reason: v.Reason,
			HeardBy: append([]string{}, v.HeardBy...)}
		if v.Eligible {
			if _, ok := p.eligibleSince[v.Room]; !ok {
				p.eligibleSince[v.Room] = now
			}
			since := p.eligibleSince[v.Room]
			rv.EligibleSince = &since
			o.ProximityWouldAllow = append(o.ProximityWouldAllow, v.Room)
		} else {
			delete(p.eligibleSince, v.Room)
		}
		o.Rooms = append(o.Rooms, rv)
	}
	s.logProximityDifference(o)
	return o
}

// logProximityDifference logs once each time the rooms the two rule sets allow change, so the two can be
// compared over time from the logs.
func (s *Scheduler) logProximityDifference(o *shadowstate.VacuumProximity) {
	key := strings.Join(o.ProximityWouldAllow, ",") + "|" + strings.Join(o.LegacyWouldAllow, ",")
	if key == s.prox.logged {
		return
	}
	s.prox.logged = key
	s.logger.Info("Vacuum proximity shadow changed",
		zap.String("household", o.HouseholdState),
		zap.Strings("proximity_would_allow", o.ProximityWouldAllow),
		zap.Strings("legacy_would_allow", o.LegacyWouldAllow),
		zap.Strings("only_proximity", difference(o.ProximityWouldAllow, o.LegacyWouldAllow)),
		zap.Strings("only_legacy", difference(o.LegacyWouldAllow, o.ProximityWouldAllow)))
}

// difference lists what is in a and not in b. Both are sorted.
func difference(a, b []string) []string {
	out := []string{}
	for _, v := range a {
		if i := sort.SearchStrings(b, v); i == len(b) || b[i] != v {
			out = append(out, v)
		}
	}
	return out
}

func listenerView(l Listener, e *Earshot) shadowstate.VacuumListener {
	hears := map[string]bool{}
	for _, r := range e.HeardRooms(l.Rooms) {
		hears[r] = true
	}
	for _, r := range l.Near {
		hears[r] = true
	}
	v := shadowstate.VacuumListener{
		Source: l.Source, Areas: append([]string(nil), l.Areas...), Rooms: append([]string{}, l.Rooms...),
		Confidence: string(l.Confidence), Counts: l.Counts, Fresh: l.Fresh, Note: l.Note,
		Hears: sortedKeys(hears),
	}
	if !l.Since.IsZero() {
		since := l.Since
		v.Since = &since
	}
	if !l.LastSeen.IsZero() {
		seen := l.LastSeen
		v.LastSeen = &seen
	}
	return v
}
