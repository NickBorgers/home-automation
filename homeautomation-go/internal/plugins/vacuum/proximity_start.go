package vacuum

import (
	"fmt"
	"strings"
	"time"
)

// This file is the proximity model at work. With scheduler.control: proximity, the model decides which rooms a
// run may start for, where the robot may drive, and where its virtual walls go. With control: legacy the same
// view is only reported in shadow state (proximity_shadow.go).
//
// A run that is going is watched by the in-run rules in interrupt.go, which read the same view. The virtual
// walls and the stranded-robot check read the model's rooms through restrictions.

// proximityView is what the proximity model finds on one tick.
type proximityView struct {
	house     Household
	listeners []Listener
	// offLimits maps a room the robot must not clean or drive through to the reason: the household state's
	// off_limits rooms, and the rooms of a person who is asleep.
	offLimits map[string]string
	verdicts  []RoomVerdict
	// nearSleeperUntil is when near_sleeper_delay ends. Zero when the household is not asleep, or the delay
	// is over or turned off.
	nearSleeperUntil time.Time
}

// proximityActive reports whether the proximity model decides: control is proximity and the model's config
// fits the house map. The caller holds tickMu.
func (s *Scheduler) proximityActive() bool {
	return s.cfg.Control == ControlProximity && s.proximity().problem == ""
}

// proximityNow runs the proximity model once per tick and keeps the answer until the tick publishes. It
// returns nil when the model's config does not fit the house map. The caller holds tickMu.
func (s *Scheduler) proximityNow(now time.Time) *proximityView {
	p := s.proximity()
	if p.problem != "" {
		return nil
	}
	if p.view != nil {
		return p.view
	}
	v := &proximityView{house: s.household(), offLimits: map[string]string{}}
	v.nearSleeperUntil = p.nearSleeperUntil(now, v.house.State == HouseholdAsleep,
		s.cfg.Household.Asleep.NearSleeperDelay)
	areas := s.areaStatuses()
	v.listeners = append(s.trustedListeners(now, p), p.presence.Observe(now, areas, s.cfg.Presence)...)
	for _, r := range v.house.OffLimits {
		v.offLimits[r] = "the household is " + v.house.State
	}
	robotRoom, robotSince := s.robotSpace(now)
	for i := range v.listeners {
		l := &v.listeners[i]
		l.Grade(now, v.house.CameraTrust, s.cfg.Presence)
		if v.house.State == HouseholdAway && strings.HasPrefix(l.Source, "variable:") {
			// The variable says a device is on, not that a person is there. Nobody is home.
			l.Counts, l.Note, l.Until = false, "nobody is home: a state variable does not put a person there", time.Time{}
		}
		// A person who is falling asleep hears more than one who sleeps: ignore_for waits.
		l.NoIgnore = l.NoEntry && !v.nearSleeperUntil.IsZero()
		if why := s.robotViewHold(now, *l, robotRoom, robotSince, areas); why != "" {
			l.Counts, l.Fresh, l.Held, l.Note, l.Until = false, false, true, why, time.Time{}
		}
		s.logRobotViewHold(*l)
		if l.NoEntry && l.Counts {
			for _, r := range l.Rooms {
				if _, ok := v.offLimits[r]; !ok {
					v.offLimits[r] = l.Source + " is asleep there"
				}
			}
		}
	}
	v.verdicts = EvaluateRooms(EligibilityInput{
		Graph: s.graph, Earshot: p.earshot, DockRoom: s.dockRoom, Rooms: s.cfg.RoomNames(),
		Listeners: v.listeners, OffLimits: v.offLimits, TransitThroughOccupied: s.cfg.Presence.Transit(),
	})

	// Remember since when each room is eligible, and find the next moment time alone changes the answer.
	var next time.Time
	sooner := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	sooner(v.nearSleeperUntil)
	for _, l := range v.listeners {
		if l.Counts {
			sooner(l.Until)
		}
	}
	for _, rv := range v.verdicts {
		if !rv.Eligible {
			delete(p.eligibleSince, rv.Room)
			continue
		}
		if _, ok := p.eligibleSince[rv.Room]; !ok {
			p.eligibleSince[rv.Room] = now
		}
		if settled := p.eligibleSince[rv.Room].Add(s.cfg.Settle); settled.After(now) {
			sooner(settled)
		}
	}
	p.view = v
	s.setProximityWake(now, next)
	return v
}

// setProximityWake remembers the next moment the model's answer changes with no input change, and wakes the
// loop then. A look at or after the moment that was remembered marks the model as due: the answer may have
// changed, so the tick plans again. Only proximity control acts on the model, so only it needs this.
// The caller holds tickMu.
func (s *Scheduler) setProximityWake(now, at time.Time) {
	p := s.prox
	if s.cfg.Control != ControlProximity {
		return
	}
	if !p.wakeAt.IsZero() && !now.Before(p.wakeAt) {
		p.due = true
	}
	p.wakeAt = at
	// The timer is set again on every look, so a timer that fired before the moment came is not lost.
	if p.wakeTimer != nil {
		p.wakeTimer.Stop()
		p.wakeTimer = nil
	}
	if !at.IsZero() && !s.manualTicks {
		p.wakeTimer = time.AfterFunc(at.Sub(now), s.poke)
	}
}

// proximityDue reports whether a moment the model was waiting for has come since the last plan, so the tick
// plans again. The wake timer brings the tick on time; this also works when a tick comes late or is run by
// hand. replan clears it.
func (s *Scheduler) proximityDue(now time.Time) bool {
	if s.cfg.Control != ControlProximity {
		return false
	}
	s.proximityNow(now)
	return s.prox.due
}

// stopProximityWake stops the wake timer.
func (s *Scheduler) stopProximityWake() {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()
	if s.prox != nil && s.prox.wakeTimer != nil {
		s.prox.wakeTimer.Stop()
	}
}

// proximityStartRestrictions turns the model's verdicts into the planner's terms, for a run that would start
// now. The rooms the robot must not enter are the off-limits rooms and, when transit through occupied rooms
// is off, the rooms a listener is in. The rooms it must not clean are every room the start rule refuses, and
// every room that has not been eligible for settle yet.
func (s *Scheduler) proximityStartRestrictions(now time.Time, v *proximityView) Restrictions {
	r := Restrictions{NoEnter: s.proximityNoEnter(v, true), NoClean: map[string]string{}}
	for _, rv := range v.verdicts {
		switch since := s.prox.eligibleSince[rv.Room]; {
		case !rv.Eligible:
			r.NoClean[rv.Room] = rv.Reason
		case now.Sub(since) < s.cfg.Settle:
			r.NoClean[rv.Room] = fmt.Sprintf("eligible for %s; a room starts after settle %s",
				shortDuration(now.Sub(since)), shortDuration(s.cfg.Settle))
		}
	}
	return r
}

// proximityNoEnter maps the rooms the robot must not drive into to the reason. withPresence false leaves out
// what room presence says, and keeps the off-limits rooms and the trusted listeners.
func (s *Scheduler) proximityNoEnter(v *proximityView, withPresence bool) map[string]string {
	out := map[string]string{}
	for r, why := range v.offLimits {
		out[r] = why
	}
	if s.cfg.Presence.Transit() {
		return out
	}
	for _, l := range v.listeners {
		if !l.Counts || (!withPresence && l.Confidence != ConfTrusted) {
			continue
		}
		for _, r := range l.Rooms {
			if _, ok := out[r]; !ok {
				out[r] = l.Source + " is there"
			}
		}
	}
	return out
}

// proximityRunRestrictions turns the model's view into the planner's terms for a robot that is out: the
// virtual walls and the stranded-robot check read it. A run that is going is not judged by it: see
// interrupt.go. The robot must not enter
// what proximityNoEnter lists. A room must not be cleaned while a listener who counts hears it. The rules
// that only matter at a start are left out: a listener in the dock room, the way from the dock, and settle.
func (s *Scheduler) proximityRunRestrictions(v *proximityView, withPresence bool) Restrictions {
	r := Restrictions{NoEnter: s.proximityNoEnter(v, withPresence), NoClean: map[string]string{}}
	e := s.prox.earshot
	for _, room := range s.cfg.RoomNames() {
		for _, l := range v.listeners {
			if !l.Counts || (!withPresence && l.Confidence != ConfTrusted) {
				continue
			}
			if e.heardBy(l, room) {
				r.NoClean[room] = "within earshot of " + l.Source
				break
			}
		}
	}
	for room, why := range r.NoEnter {
		r.NoClean[room] = why
	}
	return r
}
