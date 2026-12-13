package vacuum

import (
	"fmt"
	"time"

	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// roomBackoff is one room's wait after runs that ended without credit for it. It is kept in memory only: a
// restart forgets it.
type roomBackoff struct {
	// attempts counts the scheduler runs in a row that ended without credit for the room.
	attempts int
	// until is when the room may be in a run again.
	until  time.Time
	reason string
	// over is set once a tick has seen the wait end, so the end triggers one replan.
	over bool
}

// backoffDelay is how long a room waits after n runs in a row ended without credit for it: retry_backoff
// after the first, doubling with every further one, up to retry_backoff_max.
func (s *Scheduler) backoffDelay(n int) time.Duration {
	if n < 1 {
		return 0
	}
	d := s.cfg.RetryBackoff
	for i := 1; i < n && d < s.cfg.RetryBackoffMax; i++ {
		d *= 2
	}
	return min(d, s.cfg.RetryBackoffMax)
}

// noteRunForBackoff updates the per-room backoffs when a run ends. todo is what the robot still had to do when
// the run ended, the room in progress first (run.todo, read before the run's state is cleared).
//
//   - Every room the run credited leaves its backoff, whoever started the run.
//   - A run the scheduler did not start, and a run ended by the water error, put no room in a backoff. The
//     next run after the water error is vacuum only, so it is not a retry of the same work.
//   - A run that completed without credit for a target backs that target off: the robot said it was done, so
//     the same run would fail the same way.
//   - An interrupted run backs off the room in progress. The rooms it did not reach back off too, but only
//     when the run credited no room at all. A run that finished a room and was then stopped points at the
//     room it was in. A run that finished nothing does not say which room was the problem; its rooms are
//     next to each other, so what stopped it (a person close by, a robot that cannot leave the dock) most
//     likely holds for all of them, and one attempt per wait is enough to find out.
//
// Rooms outside the run are never held back.
func (s *Scheduler) noteRunForBackoff(now time.Time, r *run, outcome, reason string, todo []string) {
	for _, room := range r.done {
		s.clearBackoff(room, "room was cleaned")
	}
	if r.origin != originScheduler || outcome == outcomeNoWater {
		return
	}
	if reason == "" {
		reason = "run ended with outcome " + outcome
	}
	var rooms []string
	switch {
	case outcome == outcomeCompleted:
		rooms = r.remaining()
		reason = "run completed without evidence that the room was cleaned"
	case len(r.done) > 0 && len(todo) > 0:
		rooms = todo[:1]
	default:
		rooms = todo
	}
	for _, room := range rooms {
		b := s.backoff[room]
		if b == nil {
			b = &roomBackoff{}
			s.backoff[room] = b
		}
		b.attempts++
		b.until, b.reason, b.over = now.Add(s.backoffDelay(b.attempts)), reason, false
		s.logger.Warn("Vacuum room backs off", zap.String("room", room), zap.Int("attempts", b.attempts),
			zap.Time("backoff_until", b.until), zap.String("outcome", outcome), zap.String("reason", reason))
	}
}

// clearBackoff ends a room's backoff and forgets its attempts.
func (s *Scheduler) clearBackoff(room, why string) {
	b := s.backoff[room]
	if b == nil {
		return
	}
	delete(s.backoff, room)
	s.logger.Info("Vacuum room backoff reset", zap.String("room", room), zap.Int("attempts", b.attempts),
		zap.String("why", why))
}

// backoffEnded reports whether a room's wait ended since the last call, so the tick plans again.
func (s *Scheduler) backoffEnded(now time.Time) bool {
	ended := false
	for _, room := range sortedKeys(s.backoff) {
		if b := s.backoff[room]; !b.over && !now.Before(b.until) {
			b.over, ended = true, true
			s.logger.Info("Vacuum room backoff is over", zap.String("room", room), zap.Int("attempts", b.attempts))
		}
	}
	return ended
}

// backoffReasons maps every room that still waits to the skip reason for the planner.
func (s *Scheduler) backoffReasons(now time.Time) map[string]string {
	out := map[string]string{}
	for room, b := range s.backoff {
		if now.Before(b.until) {
			out[room] = fmt.Sprintf("backoff until %s after %d interrupted runs: %s", b.until.Format(time.RFC3339),
				b.attempts, b.reason)
		}
	}
	return out
}

// backoffView lists the rooms that still wait, for shadow state. A room whose wait is over keeps its attempts
// in memory until it is credited, so the next wait doubles, but it is not listed.
func (s *Scheduler) backoffView(now time.Time) []shadowstate.VacuumRoomBackoff {
	var out []shadowstate.VacuumRoomBackoff
	for _, room := range sortedKeys(s.backoff) {
		if b := s.backoff[room]; now.Before(b.until) {
			out = append(out, shadowstate.VacuumRoomBackoff{Room: room, Attempts: b.attempts, BackoffUntil: b.until,
				Reason: b.reason})
		}
	}
	return out
}
