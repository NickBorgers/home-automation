package lighting

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/nudge"
	"homeautomation/internal/state"

	"go.uber.org/zap"
)

const luxNudgeSampleInterval = 15 * time.Minute

// luxObservation describes a cans report. Only valid reports can become the settled level.
type luxObservation struct {
	at          time.Time
	state, mode string
	pct         float64
	hasPct      bool
	kelvin      int
	valid       bool
}

func observeLuxCans(report *ha.State, action string, now time.Time) luxObservation {
	if report == nil {
		return luxObservation{}
	}
	o := luxObservation{at: now, state: report.State}
	o.mode, _ = report.Attributes["color_mode"].(string)
	if report.State == "on" {
		if brightness, ok := numberAttr(report.Attributes, "brightness"); ok {
			o.pct, o.hasPct = brightness/255*100, true
		}
		if o.mode == "color_temp" {
			if kelvin, ok := numberAttr(report.Attributes, "color_temp_kelvin"); ok && kelvin > 0 {
				o.kelvin = int(kelvin)
			}
		}
	}
	o.valid = o.hasPct && action == "on"
	return o
}

func (o luxObservation) actualFields(room *RoomConfig) []zap.Field {
	var fields []zap.Field
	if o.state != "" {
		fields = append(fields, zap.String("actual_state", o.state))
	}
	if o.mode != "" {
		fields = append(fields, zap.String("color_mode", o.mode))
	}
	if o.hasPct {
		fields = append(fields, zap.Float64("actual_pct", o.pct))
		if cal := room.LuxControl.Calibration; len(cal) > 0 {
			fields = append(fields, zap.Float64("actual_lux", brightnessToLux(cal, o.pct)))
		}
	}
	if o.kelvin != 0 {
		fields = append(fields, zap.Int("actual_kelvin", o.kelvin))
	}
	return fields
}

// luxNudge and all its mutable contents are protected by luxMu.
type luxNudge struct {
	id                    string
	startedAt             time.Time
	seq                   int
	nextSample            time.Time
	latest, settled       luxObservation
	changes               int
	latestDisconnectCount int
	restoring             *luxNudgeStart
}

type luxNudgeStart struct {
	event               nudge.Event
	generation, reports uint64
}

func (n *luxNudge) observe(o luxObservation, disconnectCount int) {
	n.latest = o
	n.latestDisconnectCount = disconnectCount
	if o.valid {
		if n.settled.valid && math.Round(o.pct) != math.Round(n.settled.pct) {
			n.changes++
		}
		n.settled = o
	}
}

// reserve copies the fields so log writes never access mutable state after unlocking luxMu.
func (n *luxNudge) reserve(room *RoomConfig, phase string, now time.Time, fields []zap.Field) nudge.Event {
	e := nudge.Event{
		Phase: phase, ID: n.id, Seq: n.seq, Domain: "lighting", Subject: room.HueGroup,
		MeasurementEntity: room.LuxControl.Cans, StartedAt: n.startedAt,
		Fields: append([]zap.Field(nil), fields...),
	}
	n.seq++
	n.nextSample = now.Add(luxNudgeSampleInterval)
	return e
}

// enterLuxHold sets the existing hold and reserves started under luxMu. The caller passes the
// compared cans command and finishes its existing actions before emitting the event.
func (m *Manager) enterLuxHold(room *RoomConfig, st *luxRoomState, since time.Time, reason, kind string,
	cmd *luxCommand, report *ha.State, action string, fields ...zap.Field,
) *luxNudgeStart {
	wasHeld := st.held
	st.held, st.heldSince, st.heldReason = true, since, reason
	if m.readOnly || wasHeld {
		return nil
	}
	now := m.clock.Now()
	var random [16]byte
	_, _ = rand.Read(random[:]) // Go's crypto/rand.Read always fills the buffer.
	st.holdGeneration++
	n := &luxNudge{id: hex.EncodeToString(random[:]), startedAt: since}
	st.nudge = n
	fields = append(fields, zap.String("trigger_kind", kind), zap.String("hold_reason", reason))
	if cmd != nil {
		fields = append(fields, zap.Bool("commanded_on", cmd.on), zap.Float64("commanded_pct", cmd.pct))
		if cmd.kelvin != 0 {
			fields = append(fields, zap.Int("commanded_kelvin", cmd.kelvin))
		}
	}
	if kind == "cans" {
		fields = append(fields, zap.String("trigger_entity", room.LuxControl.Cans))
		if report != nil {
			fields = append(fields, zap.String("report_source", cansReportSource(report)))
		}
		n.observe(observeLuxCans(report, action, now), m.haClient.GetDisconnectCount())
		fields = append(fields, n.latest.actualFields(room)...)
	}
	if kind == "restored" {
		fields = append(fields, zap.Bool("partial", true))
	}
	values := m.stateManager.GetAllValues()
	for _, v := range state.AllVariables {
		if v.Type == state.TypeJSON {
			delete(values, v.Key)
		} else if _, ok := values[v.Key]; !ok {
			values[v.Key] = v.Default
		}
	}
	fields = append(fields, zap.Any("state", values))
	fields = append(fields, st.nudgeTarget...)
	start := &luxNudgeStart{
		event: n.reserve(room, "started", now, fields), generation: st.holdGeneration, reports: st.cansReports,
	}
	if kind == "restored" {
		n.restoring = start
	}
	return start
}

// readLuxNudgeStart runs independently of HA subscription callbacks so an observation or release
// can arrive during the read. Its reserved event remains valid even after its hold ends.
func (m *Manager) readLuxNudgeStart(room *RoomConfig, start *luxNudgeStart) {
	if start == nil {
		return
	}
	disconnectCount := m.haClient.GetDisconnectCount()
	report, err := m.haClient.GetState(room.LuxControl.Cans)
	if err == nil && report != nil {
		action, _ := m.evaluateConditions(room)
		o := observeLuxCans(report, action, m.clock.Now())
		start.event.Fields = append(start.event.Fields, o.actualFields(room)...)
		m.luxMu.Lock()
		st := m.luxRoom(room.HueGroup)
		if st.nudge != nil && st.holdGeneration == start.generation && st.cansReports == start.reports {
			st.nudge.observe(o, disconnectCount)
		}
		m.luxMu.Unlock()
	}
	start.event.Log(m.logger)
}

// applyLuxNudgeTarget applies a completed evaluation or curve failure in evaluation order.
func (m *Manager) applyLuxNudgeTarget(st *luxRoomState, ordinal uint64, fields []zap.Field) {
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	if ordinal > st.targetOrdinal {
		st.targetOrdinal, st.nudgeTarget = ordinal, fields
	}
}

func (m *Manager) sampleLuxNudge(room *RoomConfig, generation uint64, now time.Time, target []zap.Field) {
	if m.readOnly {
		return
	}
	if action, _ := m.evaluateConditions(room); action != "on" {
		return
	}
	phase, phaseErr := m.stateManager.GetString("dayPhase")
	bright, brightErr := m.stateManager.GetBool("isBrightMode")
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	n := st.nudge
	if n == nil || st.holdGeneration != generation || n.restoring != nil || now.Before(n.nextSample) ||
		!n.latest.valid || n.latestDisconnectCount != m.haClient.GetDisconnectCount() || !m.haClient.IsConnected() {
		m.luxMu.Unlock()
		return
	}
	fields := n.latest.actualFields(room)
	fields = append(fields, target...)
	if phaseErr == nil && phase != "" {
		fields = append(fields, zap.String("day_phase", phase))
	}
	if brightErr == nil {
		fields = append(fields, zap.Bool("is_bright_mode", bright))
	}
	event := n.reserve(room, "sample", now, fields)
	m.luxMu.Unlock()
	event.Log(m.logger)
}

func (n *luxNudge) end(room *RoomConfig, reason string, now time.Time, target []zap.Field) nudge.Event {
	fields := []zap.Field{zap.String("end_reason", reason),
		zap.Float64("duration_seconds", now.Sub(n.startedAt).Seconds())}
	if n.restoring != nil && reason == "room not on at startup" {
		n.seq = 0 // Replace the pending started event with the startup clear.
		fields = append(fields, zap.Bool("partial", true), zap.Bool("ended_while_down", true))
	} else {
		fields = append(fields, zap.Int("changes_while_held", n.changes))
		if o := n.settled; o.valid {
			fields = append(fields, zap.Float64("settled_pct", o.pct), zap.Time("settled_at", o.at))
			if o.kelvin != 0 {
				fields = append(fields, zap.Int("settled_kelvin", o.kelvin))
			}
			if cal := room.LuxControl.Calibration; len(cal) > 0 {
				fields = append(fields, zap.Float64("settled_lux", brightnessToLux(cal, o.pct)))
			}
		}
		fields = append(fields, target...)
	}
	return n.reserve(room, "ended", now, fields)
}
