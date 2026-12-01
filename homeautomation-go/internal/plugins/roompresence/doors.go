package roompresence

import (
	"fmt"
	"time"
)

// Outside doors. A contact sensor on a door to the outside shows that someone passed through, but not which
// way. The tokens already in the door's area tell: a door that moves while the area holds a token is that
// person at the door, and a door that moves while the area is empty lets someone in. The outdoor exit sensors
// still decide that a person went out, but only when a door moved at about the same time. With every outside
// door watched, an empty house with every door shut stays empty: while nobody is home, a camera alone cannot
// make a token.

// sealedOutcome is the outcome of a track the plugin ignores because nobody can have come in.
const sealedOutcome = "dropped: nobody home and no outside door moved"

// validateOutsideDoors checks one area's outside_doors.
func (c *Config) validateOutsideDoors(name string, a *AreaConfig) []string {
	if len(a.OutsideDoors) == 0 {
		return nil
	}
	var errs []string
	if !a.LeadsOutside {
		errs = append(errs, fmt.Sprintf("area %q: outside_doors needs leads_outside", name))
	}
	for _, d := range a.OutsideDoors {
		for _, x := range append(append(append(append([]string{}, a.ExitSensors...), a.ApproachSensors...), a.DoorSensors...), a.EntrySensors...) {
			if d == x {
				errs = append(errs, fmt.Sprintf("area %q: %s is an outside door and an exit, approach, door or entry sensor", name, d))
			}
		}
	}
	return errs
}

// outsideDoorEntities lists every outside door sensor, once each.
func (c *Config) outsideDoorEntities() []string {
	set := map[string]bool{}
	for _, a := range c.Areas {
		for _, e := range a.OutsideDoors {
			set[e] = true
		}
	}
	return sortedKeys(set)
}

// OutsideDoorState records an outside door's state without treating it as the door moving, such as its
// state at startup.
func (t *Tracker) OutsideDoorState(entity, state string) {
	if len(t.cfg.sensorAreas(entity).outsideDoors) > 0 {
		t.doorState[entity] = state
	}
}

// outsideDoorChanged applies an outside door's state change. Only a change between on and off is the door
// moving. A sensor that comes back from unavailable is not.
func (t *Tracker) outsideDoorChanged(now time.Time, entity, from, to string, areas []string) {
	if len(areas) == 0 {
		return
	}
	t.doorState[entity] = to
	if !((from == "off" && to == "on") || (from == "on" && to == "off")) {
		return
	}
	t.lastDoorMove = now
	keep := now.Add(-2*t.cfg.ExitWindow - t.cfg.HandoffWindow)
	for _, area := range areas {
		moves := t.doorMoves[area][:0]
		for _, m := range t.doorMoves[area] {
			if m.After(keep) {
				moves = append(moves, m)
			}
		}
		t.doorMoves[area] = append(moves, now)
		t.doorMoved(now, area, entity, to)
	}
}

// doorMoved decides who moved an area's outside door. A token in the area is that person at the door. A
// door that closes within exit_window after a token left the area is the person who left, closing it behind
// them. Otherwise someone came in, and the area gets a token. A door that opens just after someone left is
// not the leaver: it is someone coming back, or coming in.
func (t *Tracker) doorMoved(now time.Time, area, entity, to string) {
	if len(t.tokensIn(area)) > 0 {
		return
	}
	if left, ok := t.lastLeft[area]; ok && to == "off" && now.Sub(left) <= t.cfg.ExitWindow {
		return
	}
	tok := t.newToken(now, area, "", fmt.Sprintf("came in: %s turned %s", entity, to), true)
	tok.cameIn = now
	tok.atDoor = true
	// An approach, then an exit sensor, then this door is the same person. The entry sensor that would
	// finish that arrival must not add a second token.
	if pending := t.arrivals[area]; len(pending) > 0 {
		t.arrivals[area] = pending[1:]
		if len(t.arrivals[area]) == 0 {
			delete(t.arrivals, area)
		}
	}
}

// dropDoorTwin handles a person on the way out whose token reaches the door's area only after the door
// moved: Frigate ends a track a few seconds after the person leaves view. The door then looked like someone
// coming in. When a token arrives in the area within exit_window after a door made a token there, and that
// token has not moved and no track holds it, the door was this person's, so that token goes.
func (t *Tracker) dropDoorTwin(now time.Time, mover *token, area string) {
	if len(t.cfg.Areas[area].OutsideDoors) == 0 {
		return
	}
	for _, tok := range t.tokensIn(area) {
		if tok == mover || !tok.atDoor || t.held(tok.id) || now.Sub(tok.cameIn) > t.cfg.ExitWindow {
			continue
		}
		t.removeToken(now, tok, fmt.Sprintf("the outside door moved for %s on the way out", mover.id))
		return
	}
}

// exitDoorOK reports whether an exit sensor that turned on at `at` can mean a person went out of the area.
// With outside doors, one of them must be open, or have moved at most exit_window before or handoff_window
// after. Without outside doors, or while one of them is unavailable or has not reported, the exit sensor
// counts alone.
func (t *Tracker) exitDoorOK(area string, at time.Time) bool {
	doors := t.cfg.Areas[area].OutsideDoors
	if len(doors) == 0 {
		return true
	}
	for _, d := range doors {
		if t.doorState[d] != "off" {
			return true // open, unavailable, or not reported yet
		}
	}
	for _, m := range t.doorMoves[area] {
		if !m.Before(at.Add(-t.cfg.ExitWindow)) && !m.After(at.Add(t.cfg.HandoffWindow)) {
			return true
		}
	}
	return false
}

// reachedDoor is when a token's person last reached the area's outside door before an exit sensor turned
// on at `at`: the last outside door move after the token arrived and no later than `at`, else its arrival.
// A person who waited in the area and then opened the door can still be matched. A door that moves only
// after the exit sensor turned on does not count, so a visitor already outside when someone inside opens the
// door does not remove that person's token.
func (t *Tracker) reachedDoor(tok *token, area string, at time.Time) time.Time {
	ref := tok.since
	for _, m := range t.doorMoves[area] {
		if m.After(ref) && !m.After(at) {
			ref = m
		}
	}
	return ref
}

// sealedHouse reports whether nobody can be inside: every outside door is watched, shut, and has not moved
// for arrival_window, nobody is home, no guests are flagged, and the house holds no token.
func (t *Tracker) sealedHouse(now time.Time) bool {
	if !t.cfg.OutsideDoorsComplete || !t.peopleKnown || t.anyoneHome || t.guests || len(t.tokens) > 0 {
		return false
	}
	if !t.lastDoorMove.IsZero() && now.Sub(t.lastDoorMove) <= t.cfg.ArrivalWindow {
		return false
	}
	for _, d := range t.cfg.outsideDoorEntities() {
		if t.doorState[d] != "off" {
			return false // open, unavailable, or not reported yet
		}
	}
	return true
}

// holdSealedTrack follows a track in a sealed house without giving it a token. It still learns where the
// track is, so if a door opens while it runs, the usual rules can confirm it.
func (t *Tracker) holdSealedTrack(now time.Time, tr *track, obj FrigateObject, typ string) {
	if !tr.started {
		if first, ok := t.firstZone(obj); ok {
			tr.started = true
			tr.startArea, tr.area = first.Area, first.Area
			tr.rule = ruleUnconfirmed
		}
	} else if cur, ok := t.currentZone(obj); ok {
		tr.area = cur.Area
	}
	tr.confirmed = false
	tr.outcome = sealedOutcome
	if typ == "end" {
		t.finishTrack(now, tr)
	}
}

// cameInWhileAway reports whether an outside door let this token's person in while nobody was home. A
// visitor who came in through a watched door is real, so the nobody-home sweeps keep their token.
func (t *Tracker) cameInWhileAway(tok *token) bool {
	return !tok.cameIn.IsZero() && !t.anyoneHome && !tok.cameIn.Before(t.nobodySince)
}
