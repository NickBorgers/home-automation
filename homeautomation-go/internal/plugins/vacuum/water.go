package vacuum

import (
	"fmt"
	"strings"
	"time"

	"homeautomation/internal/valetudo"

	"go.uber.org/zap"
)

// Out of water: when the mop dock's clean water tank runs dry, the robot reports an error and cannot mop. The
// scheduler then turns waterEntity on and plans vacuum-only runs until the tank is refilled. An optional dock
// component sensor ends this at once when it changes to OK, because someone just put the tank back. When that
// change was not seen, such as after a restart, the sensor must stay OK while the robot is stationary.
// Someone can also turn off the helper by hand after a refill.

// waterEntity is on while the clean water tank is empty. It survives restarts, and the owner may turn it off
// by hand.
const waterEntity = "input_boolean.vacuum_water_empty"

// outcomeNoWater ends a run that is not vacuum only when the robot reports the water error.
const outcomeNoWater = "no_water"

// waterState is what the out-of-water rule keeps between ticks.
type waterState struct {
	errorNow bool // the error sensor reports the water error
	fallback bool // the out-of-water state when its helper is missing
	// okSince is since when the freshwater dock component counts as OK; zero while it is not. Running out of
	// water while it is OK starts the time again.
	okSince time.Time
	// dryVacuumed is when each room last got a vacuum-only pass while out of water; kept in memory only.
	dryVacuumed map[string]time.Time
}

// isWaterError reports whether an error sensor state is the configured water error.
func (s *Scheduler) isWaterError(state string) bool {
	text := strings.TrimSpace(s.cfg.WaterEmptyError)
	return text != "" && strings.Contains(strings.ToLower(state), strings.ToLower(text))
}

// startWater subscribes to the water inputs and reads the initial sensor states. Without an error sensor
// the feature is off.
func (s *Scheduler) startWater() {
	if s.cfg.errorSensorID == "" {
		return
	}
	entities := []string{s.cfg.errorSensorID, waterEntity}
	if s.cfg.FreshwaterComponentEntity != "" {
		entities = append(entities, s.cfg.FreshwaterComponentEntity)
	}
	for _, entity := range entities {
		if err := s.subHelper.SubscribeToEntity(entity, s.queueBoolEvent); err != nil {
			s.logger.Warn("Cannot subscribe for the out-of-water rule", zap.String("entity", entity), zap.Error(err))
		}
	}
	if st, ok := s.getState(s.cfg.errorSensorID); ok && s.isWaterError(st.State) {
		s.tickMu.Lock()
		s.water.errorNow = true
		s.setWater(true, "the robot reports: "+st.State)
		s.tickMu.Unlock()
	}
	if s.cfg.FreshwaterComponentEntity != "" {
		if st, ok := s.getState(s.cfg.FreshwaterComponentEntity); ok &&
			strings.EqualFold(strings.TrimSpace(st.State), strings.TrimSpace(s.cfg.FreshwaterComponentOK)) {
			s.water.okSince = s.timeProvider.Now()
		}
	}
}

// handleWaterEvent handles an event for the out-of-water rule. It reports whether the event was one. The
// caller holds tickMu.
func (s *Scheduler) handleWaterEvent(ev boolEvent) bool {
	switch {
	case ev.entity == waterEntity:
		delete(s.boolOverlay, waterEntity) // Home Assistant has spoken
		if ev.from == "on" && ev.to == "off" {
			s.water.fallback = false
			s.logger.Info("Vacuum water-empty helper turned off")
		}
		return true
	case s.cfg.FreshwaterComponentEntity != "" && ev.entity == s.cfg.FreshwaterComponentEntity:
		if strings.EqualFold(strings.TrimSpace(ev.to), strings.TrimSpace(s.cfg.FreshwaterComponentOK)) {
			s.water.okSince = ev.at
			switch strings.TrimSpace(ev.from) {
			case "", "unknown", "unavailable", s.cfg.FreshwaterComponentOK:
				// The sensor came back or repeated itself. Nobody was seen to touch the tank.
			default:
				// No debounce: the person who refilled the tank is there now and wants to know that it worked.
				s.setWater(false, "the clean water tank was put back")
			}
		} else {
			s.water.okSince = time.Time{}
		}
		return true
	case s.cfg.errorSensorID == "" || ev.entity != s.cfg.errorSensorID:
		return false
	}
	switch strings.TrimSpace(ev.to) {
	case "", "unknown", "unavailable":
		return true // a blip says nothing about the water
	}
	was := s.water.errorNow
	s.water.errorNow = s.isWaterError(ev.to)
	if s.water.errorNow && !was {
		s.setWater(true, "the robot reports: "+ev.to)
	}
	return true
}

// waterEmpty reports whether runs must be vacuum only. Without the helper, the value is kept in memory only.
func (s *Scheduler) waterEmpty() bool {
	if s.cfg.errorSensorID == "" {
		return false
	}
	st, ok := s.getState(waterEntity)
	if !ok {
		if s.water.fallback {
			s.warn("missing:"+waterEntity, "missing helper "+waterEntity+"; out of water is kept in memory only")
		}
		return s.water.fallback
	}
	return s.effectiveBool(waterEntity, st.State == "on")
}

// setWater turns the out-of-water helper on or off. The caller holds tickMu.
func (s *Scheduler) setWater(on bool, why string) {
	if s.waterEmpty() == on {
		return
	}
	s.water.fallback = on
	if on {
		if !s.water.okSince.IsZero() {
			s.water.okSince = s.timeProvider.Now()
		}
		s.logger.Info("Vacuum is out of clean water; runs are vacuum only until it is refilled", zap.String("why", why))
	} else {
		s.logger.Info("Vacuum clean water counts as refilled; full runs may start again", zap.String("why", why))
	}
	if _, ok := s.getState(waterEntity); ok {
		_ = s.setBool(waterEntity, on)
	}
}

// checkFreshwaterRecovery covers a refill that handleWaterEvent did not see. It clears the latch only after the
// dock component has stayed OK for the configured interval while the robot is stationary. Generic robot errors neither confirm nor cancel this signal.
func (s *Scheduler) checkFreshwaterRecovery(now time.Time, st *valetudo.State) {
	if s.cfg.FreshwaterComponentEntity == "" {
		return
	}
	stationary := st.Docked() || st.Status == valetudo.StatusIdle || st.Status == valetudo.StatusPaused
	if !stationary {
		return
	}
	if !s.waterEmpty() || s.water.okSince.IsZero() ||
		now.Sub(s.water.okSince) < s.cfg.FreshwaterStableFor {
		return
	}
	s.setWater(false, "the freshwater dock component stayed OK while the robot was stationary")
}

// robotCanStart reports whether the robot may start a run: on the dock, or in the water error, which the
// robot reports while it stands on the dock and which does not stop a vacuum-only run.
func (s *Scheduler) robotCanStart() bool {
	st := s.robotState
	return st.Docked() || (s.water.errorNow && st.Status == valetudo.StatusError)
}

// vacuumOnly turns a plan's items into vacuum-only items while the clean water is out. A room due for a full
// clean gets one vacuum pass per full interval and stays dirty for its full clean. A room with its own vacuum
// interval relies on that instead. The caller holds tickMu.
func (s *Scheduler) vacuumOnly(now time.Time, items []PlanItem) ([]PlanItem, []Skip) {
	var out []PlanItem
	var skips []Skip
	for _, it := range items {
		if it.Treatment == TreatmentVacuum {
			out = append(out, it)
			continue
		}
		rc := s.cfg.Rooms[it.Room]
		last := s.water.dryVacuumed[it.Room]
		switch {
		case rc.Vacuum > 0:
			skips = append(skips, Skip{Room: it.Room, Treatment: it.Treatment,
				Reason: "out of water; the room's own vacuum interval covers it"})
		case !last.IsZero() && now.Sub(last) < rc.Full:
			skips = append(skips, Skip{Room: it.Room, Treatment: it.Treatment, Reason: fmt.Sprintf(
				"out of water; vacuumed while out of water at %s, again after %s",
				last.Format(time.RFC3339), last.Add(rc.Full).Format(time.RFC3339))})
		default:
			k := itemKey{Room: it.Room, Treatment: TreatmentVacuum}
			out = append(out, PlanItem{Room: it.Room, Treatment: TreatmentVacuum, Score: it.Score,
				Manual: it.Manual, Cost: s.itemCost(k, nil, false)})
		}
	}
	return out, skips
}
