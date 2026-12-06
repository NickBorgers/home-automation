package vacuum

import (
	"encoding/json"
	"time"

	"go.uber.org/zap"
)

const runStateEntity = "input_text.vacuum_run_state"

// durableRun is compact because Home Assistant input_text helpers are limited to 255 characters. Room lists
// use segment IDs on write; reads also accept room names so an invalid or older value fails conservatively.
type durableRun struct {
	Origin      string    `json:"o"`
	Treatment   Treatment `json:"t"`
	Targets     []string  `json:"g,omitempty"`
	Visited     []string  `json:"v,omitempty"`
	Inferred    []string  `json:"i,omitempty"`
	Done        []string  `json:"d,omitempty"`
	StartedUnix int64     `json:"s,omitempty"`
	Accounting  string    `json:"a,omitempty"`
	Aborted     bool      `json:"x,omitempty"`
	AbortReason string    `json:"r,omitempty"`
}

func (s *Scheduler) encodeRooms(rooms []string) []string {
	out := make([]string, 0, len(rooms))
	for _, room := range rooms {
		if cfg, ok := s.cfg.Rooms[room]; ok {
			out = append(out, cfg.SegmentID)
		}
	}
	return out
}

func (s *Scheduler) decodeRooms(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := s.cfg.Rooms[value]; ok {
			out = append(out, value)
			continue
		}
		for name, cfg := range s.cfg.Rooms {
			if cfg.SegmentID == value {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

func sameRooms(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, room := range a {
		set[room] = true
	}
	for _, room := range b {
		if !set[room] {
			return false
		}
	}
	return true
}

// restoreRunState restores evidence only when the current active segments agree with the durable target set.
// A stale or conflicting record cannot establish that this is the same job.
func (s *Scheduler) restoreRunState(r *run, observedTargets []string) {
	st, ok := s.getState(runStateEntity)
	if !ok || st == nil || st.State == "" || st.State == "unknown" || st.State == "unavailable" {
		return
	}
	s.runStateValue = st.State
	var saved durableRun
	if err := json.Unmarshal([]byte(st.State), &saved); err != nil {
		s.logger.Warn("Vacuum durable run state is invalid; adopting conservatively", zap.Error(err))
		r.origin, r.accounting = originAdopted, "uncertain"
		return
	}
	savedTargets := s.decodeRooms(saved.Targets)
	if saved.Treatment != r.treatment || !sameRooms(savedTargets, observedTargets) {
		s.logger.Warn("Vacuum durable run state conflicts with the active job; adopting conservatively",
			zap.Strings("saved_targets", savedTargets), zap.Strings("active_targets", observedTargets))
		r.origin, r.accounting = originAdopted, "uncertain"
		return
	}
	if saved.Origin == originScheduler || saved.Origin == originExternal || saved.Origin == originAdopted {
		r.origin = saved.Origin
	}
	r.resumed = true
	r.accounting = saved.Accounting
	if r.accounting == "" {
		r.accounting = "uncertain"
	}
	r.visited, r.inferred, r.done = s.decodeRooms(saved.Visited), s.decodeRooms(saved.Inferred), s.decodeRooms(saved.Done)
	for _, room := range r.visited {
		r.visitedSet[room] = true
	}
	for _, room := range r.inferred {
		r.inferredSet[room] = true
	}
	for _, room := range r.done {
		r.doneSet[room] = true
	}
	if saved.StartedUnix != 0 {
		r.startedAt = time.Unix(saved.StartedUnix, 0)
	}
	r.aborted, r.abortReason = saved.Aborted, saved.AbortReason
}

func (s *Scheduler) persistRunState() {
	value := ""
	if r := s.run; r != nil {
		b, err := json.Marshal(durableRun{Origin: r.origin, Treatment: r.treatment,
			Targets: s.encodeRooms(r.targets), Visited: s.encodeRooms(r.visited), Inferred: s.encodeRooms(r.inferred),
			Done: s.encodeRooms(r.done), StartedUnix: r.startedAt.Unix(), Accounting: r.accounting,
			Aborted: r.aborted, AbortReason: r.abortReason})
		if err != nil {
			s.logger.Error("Vacuum durable run state could not be encoded", zap.Error(err))
			return
		}
		value = string(b)
		if len(value) > 255 {
			s.logger.Error("Vacuum durable run state exceeds the helper limit", zap.Int("length", len(value)))
			s.runStateValue = value // suppress repeat logs on subsequent ticks
			return
		}
	} else if s.runStateValue == "" {
		// Learn an existing value before comparing with the desired empty state. This clears a record left by a
		// process that stopped after the robot had already ended its run.
		if st, ok := s.getState(runStateEntity); ok && st != nil {
			s.runStateValue = st.State
		}
	}
	if value == s.runStateValue {
		return
	}
	if err := s.write("set "+runStateEntity, func() error {
		return s.haClient.CallService(s.ctx, "input_text", "set_value", map[string]interface{}{
			"entity_id": runStateEntity, "value": value,
		})
	}); err != nil {
		return
	}
	s.runStateValue = value
}
