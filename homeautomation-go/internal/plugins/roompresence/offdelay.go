package roompresence

import "time"

// offDelay decides when an output turns from true to false. True passes at once and cancels a pending off.
//
// Most outputs follow output_off_delay: the output stays true until the computed value has stayed false for
// the delay. With a delay of 0 it passes every value unchanged.
//
// An output in output_clear_after follows that rule instead: it is true until its clear time has passed since
// the last evidence of a person in its areas. The evidence comes from the tracker and is kept here, so it still
// counts after the token has left the output's areas. output_off_delay does not apply to it.
//
// It takes the time on every call and has no timer of its own. The manager runs it after every tracker
// operation, and the tick loop is one of those, so a pending off ends on the first tick at or after its
// deadline: at most tickInterval late. It is not safe for concurrent use.
type offDelay struct {
	delay      time.Duration
	clearAfter map[string]time.Duration // output_clear_after, by output
	value      map[string]bool          // last value returned, by output
	until      map[string]time.Time     // deadline of each pending off, by output
	evidence   map[string]time.Time     // last evidence, by output in clearAfter
}

func newOffDelay(delay time.Duration, clearAfter map[string]time.Duration) *offDelay {
	return &offDelay{delay: delay, clearAfter: clearAfter, value: make(map[string]bool),
		until: make(map[string]time.Time), evidence: make(map[string]time.Time)}
}

// hold starts a pending off for an output, as if it had just turned false after being true. The manager
// uses it at startup for an output that Home Assistant already shows true.
func (d *offDelay) hold(now time.Time, key string) {
	if _, ok := d.clearAfter[key]; ok {
		d.evidence[key] = now
		return
	}
	if d.delay <= 0 {
		return
	}
	d.value[key] = true
	d.until[key] = now.Add(d.delay)
}

// apply returns the outputs to report, given the values the tracker computed now and the evidence it found
// for the outputs in clearAfter.
func (d *offDelay) apply(now time.Time, computed map[string]bool, evidence map[string]Evidence) map[string]bool {
	out := make(map[string]bool, len(computed))
	for key, v := range computed {
		if after, ok := d.clearAfter[key]; ok {
			v = d.clear(now, key, after, evidence)
		} else if v || d.delay <= 0 || !d.value[key] {
			delete(d.until, key)
		} else {
			deadline, pending := d.until[key]
			if !pending {
				deadline = now.Add(d.delay)
				d.until[key] = deadline
			}
			if now.Before(deadline) {
				v = true
			} else {
				delete(d.until, key)
			}
		}
		d.value[key] = v
		out[key] = v
	}
	return out
}

// clear applies output_clear_after to one output. It is true while the last evidence is newer than after.
// Unless a person is seen now, the output's deadline is a pending off.
func (d *offDelay) clear(now time.Time, key string, after time.Duration, evidence map[string]Evidence) bool {
	e, seen := evidence[key]
	if seen && e.At.After(d.evidence[key]) {
		d.evidence[key] = e.At
	}
	last, ok := d.evidence[key]
	delete(d.until, key)
	if !ok || !now.Before(last.Add(after)) {
		return false
	}
	if !e.Live {
		d.until[key] = last.Add(after)
	}
	return true
}

// pending returns the deadline of each pending off, or nil when none is pending.
func (d *offDelay) pending() map[string]time.Time {
	if len(d.until) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(d.until))
	for k, t := range d.until {
		out[k] = t
	}
	return out
}

// lastEvidence returns the last evidence of each output in clearAfter, or nil when there is none.
func (d *offDelay) lastEvidence() map[string]time.Time {
	if len(d.evidence) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(d.evidence))
	for k, t := range d.evidence {
		out[k] = t
	}
	return out
}
