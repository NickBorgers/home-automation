package roompresence

import (
	"time"

	"homeautomation/internal/state"
)

// Departures. A person who drives away from inside a garage is seen by no exit sensor, so their token stays in
// the area with the garage door until its idle limit. Door contacts and a garage's car sensor cannot say how
// many people left. A person's home flag can: when it turns from on to off, exactly one person left. The flag
// comes from a phone's geofence, which reports minutes after the person went out of the door, so the rule looks
// back departure_window for the token that person left behind.

// homeFlagEntities lists the entities behind peopleVars. The state variables read unavailable as false, so the
// departure rule reads the entities to tell a real change from on to off.
func homeFlagEntities() []string {
	vars := state.VariablesByKey()
	out := make([]string, 0, len(peopleVars))
	for _, key := range peopleVars {
		out = append(out, vars[key].EntityID)
	}
	return out
}

// isHomeFlag reports whether an entity is one of homeFlagEntities.
func isHomeFlag(entity string) bool {
	for _, e := range homeFlagEntities() {
		if e == entity {
			return true
		}
	}
	return false
}

// HomeFlagChanged applies a change of a person's home flag, such as input_boolean.<name>_home. from is the old
// state, empty when unknown. Only a change from on to off is a person leaving. A flag that goes unavailable or
// unknown, or comes back from either, is the integration losing contact, not the person leaving.
func (t *Tracker) HomeFlagChanged(now time.Time, entity, from, to string) {
	if t.cfg.DepartureWindow <= 0 || from != "on" || to != "off" {
		return
	}
	if tok := t.departureCandidate(now); tok != nil {
		t.removeToken(now, tok, "went outside: "+entity+" turned off")
	}
}

// departureCandidate picks the token of a person who just left the house. It looks at every token in an area
// with leads_outside that no track holds and that arrived in its area at most departure_window ago. In an area
// with outside_doors, one of them must also have moved since the token arrived, or at most exit_window before,
// as for an exit sensor: someone who left went through a door. A door that is open, unavailable or has not
// reported counts as moved. Of those tokens, the one that arrived first wins. A person who walks to the door
// first is the first to leave. nil means no token fits, and nothing is removed: the nobody-home sweep empties
// the house when the last person leaves.
func (t *Tracker) departureCandidate(now time.Time) *token {
	var best *token
	for _, name := range sortedKeys(t.cfg.Areas) {
		if !t.cfg.Areas[name].LeadsOutside {
			continue
		}
		for _, tok := range t.tokensIn(name) {
			if t.held(tok.id) || now.Sub(tok.since) > t.cfg.DepartureWindow || !t.wentThroughDoor(name, tok) {
				continue
			}
			if best == nil || tok.since.Before(best.since) {
				best = tok
			}
		}
	}
	return best
}

// wentThroughDoor reports whether an outside door of the area moved, or is not known to be shut, since the
// token arrived or at most exit_window before. Frigate ends a track a few seconds after the person leaves view,
// so the door can move just before the token arrives. An area without outside doors always passes. Only the
// last move matters, and the move list always keeps it.
func (t *Tracker) wentThroughDoor(area string, tok *token) bool {
	doors := t.cfg.Areas[area].OutsideDoors
	if len(doors) == 0 {
		return true
	}
	for _, d := range doors {
		if t.doorState[d] != "off" {
			return true // open, unavailable, or not reported yet
		}
	}
	moves := t.doorMoves[area]
	return len(moves) > 0 && !moves[len(moves)-1].Before(tok.since.Add(-t.cfg.ExitWindow))
}
