package vacuum

import (
	"sort"
	"strings"
	"time"

	"homeautomation/internal/shadowstate"
	"homeautomation/pkg/occupancy"

	"go.uber.org/zap"
)

// This file joins the proximity model (earshot.go, listeners.go, household.go) to the scheduler and reports
// it. Every tick the model works out who would hear the robot and which rooms it would allow, and shadow
// state shows that next to what the legacy rules allow. proximity_start.go acts on it when control is
// proximity.

// proximityState is what the proximity model keeps between ticks. It belongs to the tick.
type proximityState struct {
	// problem says why the proximity keys do not fit the house map. "" when they do.
	problem  string
	earshot  *Earshot
	presence *PresenceTracker
	table    map[string][]string
	// eligibleSince is when each room last became eligible.
	eligibleSince map[string]time.Time
	// asleepSince is when the household state was first seen as asleep. Zero while it is not. It is kept in
	// memory only: after a restart the household counts as asleep since the first look.
	asleepSince time.Time
	// logged is the last pair of allowed-room lists that was logged.
	logged string
	// heldLogged holds the listeners the robot-in-view rule holds back now, so each hold is logged once.
	heldLogged map[string]bool
	// view is this tick's answer. It is dropped when the tick publishes.
	view *proximityView
	// wakeAt is the next moment the answer changes with no input change: a listener stops counting, or a room
	// has been eligible for settle. Zero when nothing is due. wakeTimer wakes the loop then.
	wakeAt    time.Time
	wakeTimer *time.Timer
	// due is set when a look at the model came at or after wakeAt, and cleared by the next plan.
	due bool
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
	p := &proximityState{eligibleSince: map[string]time.Time{}, heldLogged: map[string]bool{}}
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

// nearSleeperUntil remembers since when the household state is asleep, and returns when near_sleeper_delay
// ends. It returns zero when the household is not asleep, and when the delay is over or 0.
func (p *proximityState) nearSleeperUntil(now time.Time, asleep bool, delay time.Duration) time.Time {
	if !asleep {
		p.asleepSince = time.Time{}
		return time.Time{}
	}
	if p.asleepSince.IsZero() {
		p.asleepSince = now
	}
	if until := p.asleepSince.Add(delay); until.After(now) {
		return until
	}
	return time.Time{}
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
				Rooms: p.presence.RoomsOf(l.Areas), Confidence: ConfTrusted, Since: since,
				Until: p.presence.VariableUntil(i, l.OffDelay)})
		}
	}
	return out
}

// legacyWouldAllow lists the configured rooms the legacy room rules would let a run from the dock clean now,
// sorted. Like the proximity verdicts, it leaves out holds, battery, water and retry waits.
func (s *Scheduler) legacyWouldAllow() []string {
	out := []string{}
	restr := s.legacyRestrictions(s.blockedAreas())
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

// addProximityShadow puts this tick's view of the proximity model into the scheduler's shadow state, and
// drops the view: the next tick looks again. The model can add warnings, so the warning list is built again.
// The caller holds tickMu.
func (s *Scheduler) addProximityShadow(now time.Time, o *shadowstate.VacuumSchedulerOutputs) {
	o.Proximity = s.proximityShadow(now)
	o.Warnings = s.warningList()
	s.prox.view = nil
}

// proximityShadow returns the proximity model's view of this tick, for shadow state.
func (s *Scheduler) proximityShadow(now time.Time) *shadowstate.VacuumProximity {
	p := s.proximity()
	o := &shadowstate.VacuumProximity{
		Control: s.cfg.Control, Problem: p.problem,
		OffLimits: []string{}, Listeners: []shadowstate.VacuumListener{},
		Rooms: []shadowstate.VacuumRoomVerdict{}, ProximityWouldAllow: []string{},
		LegacyWouldAllow: s.legacyWouldAllow(),
	}
	view := s.proximityNow(now)
	if view == nil {
		s.warn("proximity:config", "the proximity model is off: "+p.problem)
		return o
	}
	o.Earshot = p.table
	o.HouseholdState, o.CameraTrust = view.house.State, view.house.CameraTrust
	if !view.nearSleeperUntil.IsZero() {
		until := view.nearSleeperUntil
		o.NearSleeperDelayUntil = &until
	}
	for _, l := range view.listeners {
		o.Listeners = append(o.Listeners, listenerView(l, p.earshot))
	}
	o.OffLimits = sortedKeys(view.offLimits)
	for _, v := range view.verdicts {
		rv := shadowstate.VacuumRoomVerdict{Room: v.Room, Eligible: v.Eligible, Reason: v.Reason,
			HeardBy: append([]string{}, v.HeardBy...)}
		if v.Eligible {
			since := p.eligibleSince[v.Room]
			rv.EligibleSince = &since
			o.ProximityWouldAllow = append(o.ProximityWouldAllow, v.Room)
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

// logRobotViewHold logs once per hold lifecycle — when the hold begins — and resets when the hold clears,
// so the logs show how often the rule fires. For burst sightings (token persists between blips), only the
// first blip logs, until the hold releases (robot_view_confirm reached, or source clears).
func (s *Scheduler) logRobotViewHold(l Listener) {
	p := s.prox
	switch {
	case !l.Held:
		delete(p.heldLogged, l.Source)
	case !p.heldLogged[l.Source]:
		p.heldLogged[l.Source] = true
		s.logger.Info("Vacuum holds back a camera sighting while the robot is in view",
			zap.String("listener", l.Source), zap.String("robot_room", s.run.lastKnownRoom),
			zap.Duration("seen_for", l.SeenFor), zap.Duration("robot_view_confirm", s.cfg.Interrupt.RobotViewConfirm))
	}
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
	for _, r := range e.g.Rooms() {
		if e.heardBy(l, r) {
			hears[r] = true
		}
	}
	for _, r := range l.Near {
		hears[r] = true
	}
	v := shadowstate.VacuumListener{
		Source: l.Source, Areas: append([]string(nil), l.Areas...), Rooms: append([]string{}, l.Rooms...),
		Confidence: string(l.Confidence), Counts: l.Counts, Fresh: l.Fresh, Note: l.Note, Held: l.Held,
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
