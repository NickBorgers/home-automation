package vacuum

import (
	"fmt"
	"time"

	"go.uber.org/zap"
)

// The run cooldown is the least time between the end of a run the scheduler started and the start of its next
// one (scheduler.run_cooldown). Without it the next settled plan starts stable_for, or with control: proximity
// settle, after the robot docks, so the robot can run with hardly a break for as long as rooms are dirty.
//
// The cooldown is a start gate, not a room rule: the scheduler plans as always, and a plan that would start
// waits. So stable_for and settle run at the same time as the cooldown, and are not added to it. The end time
// is kept in memory only: a restart forgets it.

// runCooldown is the wait after the last scheduler run. until is when it ends; timer wakes the loop then.
type runCooldown struct {
	until time.Time
	timer *time.Timer
}

// startCooldown begins the wait after a run the scheduler started has ended, with any outcome. A run that
// somebody else started begins no wait. The caller holds tickMu.
func (s *Scheduler) startCooldown(now time.Time, r *run) {
	if r.origin != originScheduler || s.cfg.RunCooldown <= 0 {
		return
	}
	s.cooldown.until = now.Add(s.cfg.RunCooldown)
	s.logger.Info("Vacuum run cooldown started", zap.Time("cooldown_until", s.cooldown.until),
		zap.Duration("run_cooldown", s.cfg.RunCooldown), zap.String("outcome", r.outcome))
	// Wake the loop when the wait is over, so a plan that waits starts on time and not on the next poll.
	if s.cooldown.timer != nil {
		s.cooldown.timer.Stop()
		s.cooldown.timer = nil
	}
	if !s.manualTicks {
		s.cooldown.timer = time.AfterFunc(s.cfg.RunCooldown, s.poke)
	}
}

// cooldownEnd is when the wait after the last scheduler run ends, or the zero time when no wait is on.
func (s *Scheduler) cooldownEnd(now time.Time) time.Time {
	if now.Before(s.cooldown.until) {
		return s.cooldown.until
	}
	return time.Time{}
}

// cooldownBlock says why a plan that would start must wait for the cooldown, or "". A plan with a taint the
// owner turned on by hand does not wait: the owner asked for that room now.
func (s *Scheduler) cooldownBlock(now time.Time, p Plan) string {
	until := s.cooldownEnd(now)
	if until.IsZero() {
		return ""
	}
	for _, it := range p.Items {
		if it.Manual {
			return ""
		}
	}
	return fmt.Sprintf("cooldown until %s after the last run", until.Format(time.RFC3339))
}

// stopCooldownWake stops the wake timer.
func (s *Scheduler) stopCooldownWake() {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()
	if s.cooldown.timer != nil {
		s.cooldown.timer.Stop()
	}
}
