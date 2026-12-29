package lighting

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/nudge"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// Lux-target lighting for the ceiling cans. Design: docs/flows/LUX_LIGHTING.md.

const (
	// luxTransition is the transition on routine lux commands that dim, turn off, or only
	// change color temperature, so changes are not visible as steps.
	luxTransition = 60 * time.Second
	// luxTransitionUp is the transition on lux commands that raise brightness. A room should
	// brighten quickly when its target rises, and dim gently when it falls.
	luxTransitionUp = luxTransition / 2
	// luxDefaultTick is the control loop period when tick_seconds is not set.
	luxDefaultTick = 60 * time.Second
	// luxDefaultSmoothing is the outdoor smoothing window when smoothing_minutes is not set.
	luxDefaultSmoothing = 5 * time.Minute
	// luxDefaultGuestFactor multiplies the target lux when increase_brightness_if_true holds.
	luxDefaultGuestFactor = 1.5
	// fadeReportLag is how late a state report may describe the lights. A report may show where
	// a fade was this long ago, or the level from just before the command.
	fadeReportLag = 1 * time.Second
	// manualBrightnessTolerance and manualKelvinTolerance bound how far the cans may sit past
	// the commanded values before the change counts as manual.
	manualBrightnessTolerance = 5.0
	manualKelvinTolerance     = 150
	// manualReverseBrightnessTolerance and manualReverseKelvinTolerance bound how far a report
	// may sit behind a fade, against its direction, before the change counts as manual. They are
	// small: a fade never moves backward, so a move against it is a person.
	manualReverseBrightnessTolerance = 1.5
	manualReverseKelvinTolerance     = 50
	// luxHoldConfirmDelay is how long after an off-path brightness or color report the plugin reads
	// the cans again before it holds the room. A light group's report can arrive late or out of
	// order while overlapping fades settle. A person's change stays off the fade path.
	luxHoldConfirmDelay = 5 * time.Second
	// luxFadeSettleMargin is how long after the latest commanded transition ends a follower strip
	// may still be settling. Until then a strip report within the range the running fades span is
	// not held (handleFollowerChange).
	luxFadeSettleMargin = 5 * time.Second
	// luxLateReportWindow is how long after a fade ends a report may still describe that fade. A
	// bridge can deliver a light's reports minutes late and out of order, during a fade and after
	// it. A late report can show any level the fade passed through, and its arrival time does not
	// tell how old its level is. So until this window ends, a reading within the fade's range is
	// not evidence of a person (luxFadeExplains).
	luxLateReportWindow = 3 * time.Minute
	// brightKelvin is the cans' color temperature in Bright mode. It matches the Bright Hue
	// scenes (mirek 370, about 2700 K), so the cans and the accent group's Bright scene agree.
	brightKelvin = 2700
)

// luxCommand is the last command sent (or, in log_only/READ_ONLY mode, that would be sent) to a room's cans.
type luxCommand struct {
	at         time.Time
	transition time.Duration
	on         bool
	pct        float64
	kelvin     int
	// Where the fade starts: the level the plugin expected the light at when it sent the command.
	// fromKelvin is 0 when unknown (the light was off, or is brightness-only).
	fromOn     bool
	fromPct    float64
	fromKelvin int
	// A bridge can retain different starting reports for individual group members. These
	// observations supplement the modeled group range during confirmation.
	memberStarts []*ha.State
	// followerKelvin is set on a cans command: the color temperature a send_kelvin follower gets.
	// It is the cans' kelvin, or for brightness-only cans the curve's (Bright mode's) color
	// temperature, which the cans themselves never get.
	followerKelvin int
	// Follower commands only: the cans values the strip was computed from, and the strip's
	// estimated color temperature from its cct_curve (0 without a curve). A send_kelvin follower's
	// command carries its color temperature in kelvin.
	cansPct         float64
	cansKelvin      int
	cctFloorPct     float64
	cctCeilingPct   float64
	estimatedKelvin int
	// bright is set on a command sent in Bright mode (full brightness). The first command after
	// Bright mode ends is not slew limited, so the room returns to the curve in one fade.
	bright bool
	// resent is set on a command that re-sends the previous command's targets, because a reading
	// the previous fade could explain stayed off its path (resendLuxCommand). It is sent once: a
	// mismatch after it holds the room.
	resent bool
}

// levelAt returns the brightness percent and color temperature the light shows at t, on a
// straight-line fade from the start level to the commanded one. An off light is at 0%.
// The color temperature is the commanded one when the start color temperature is unknown.
func (c *luxCommand) levelAt(t time.Time) (float64, int) {
	frac := 1.0
	if c.transition > 0 {
		frac = math.Max(0, math.Min(1, t.Sub(c.at).Seconds()/c.transition.Seconds()))
	}
	from, to := 0.0, 0.0
	if c.fromOn {
		from = c.fromPct
	}
	if c.on {
		to = c.pct
	}
	kelvin := c.kelvin
	if c.fromKelvin != 0 && c.kelvin != 0 {
		kelvin = c.fromKelvin + int(math.Round(float64(c.kelvin-c.fromKelvin)*frac))
	}
	return from + (to-from)*frac, kelvin
}

// luxRoomState is the per-room control state.
type luxRoomState struct {
	cmd      *luxCommand
	previous *luxCommand // prior command, retained until its last delayed report can arrive
	// earlier lists the commands sent before cmd, newest first, while each one's late-report window
	// is open (luxLateReportEnd). previous is the first of them until its window ends. A
	// slew-limited ramp sends a new fade every tick, and a bridge can report any of them minutes
	// late, so a hold check compares a reading with all of them (luxFadeExplains).
	earlier           []*luxCommand
	followers         map[string]*luxCommand // last command per follower light
	previousFollowers map[string]*luxCommand // prior command per follower, for overlapping fade reports
	// held is the room's manual hold. A hand change to the cans or to a follower strip sets it.
	// It is stored in the room's hold helper (luxHoldHelper) so that it survives a restart.
	held       bool
	heldSince  time.Time
	heldReason string

	holdGeneration                   uint64
	cansReports                      uint64
	nudge                            *luxNudge
	evaluationOrdinal, targetOrdinal uint64
	nudgeTarget                      []zap.Field
	// checking is set while an off-path brightness or color report waits for a fresh read of the
	// cans (confirmLuxHold). The loop sends nothing meanwhile, so a person's change is kept.
	checking *luxHoldCheck
	// lastReportAt is when the latest report from the cans arrived, on the plugin's clock. A hold
	// check uses it to tell whether the reading arrived within the late-report window
	// (luxFadeExplains). For a light group that lists its members, the check uses each member's
	// own report time instead.
	lastReportAt time.Time
	// skippedReport is the last cans report without an automation parent while another
	// controller owned the room. It is checked before control is handed back.
	skippedReport *ha.State
	// Keep the last acknowledged cans write across forgetLuxCommand for skipped-room reports.
	lastCansWrite    *luxCommand
	cansWriteContext string
	handoffTimer     clock.Timer
	// christmasScene is the room's own Christmas scene that the plugin last tried to recall.
	// christmasOwns is set from just before that recall until the recall fails or the scene stops
	// applying. While it is set, the lux curve sends the cans and followers nothing.
	christmasScene   string
	christmasOwns    bool
	christmasAttempt uint64
	christmasRetryAt time.Time
	// sendCtx is the context of the room's lux writes (luxCommandContext). The handoff to the
	// Christmas scene cancels it, so a write that waits in a service retry cannot land after the recall.
	sendCtx    context.Context
	sendCancel context.CancelFunc
}

// pushLuxCommand makes cmd the latest command. The command it replaces becomes previous and the
// first of earlier. Every command whose late-report window has ended at now leaves earlier.
// Caller must hold luxMu.
func (st *luxRoomState) pushLuxCommand(cmd *luxCommand, now time.Time) {
	earlier := make([]*luxCommand, 0, len(st.earlier)+1)
	if st.cmd != nil {
		earlier = append(earlier, st.cmd)
	}
	earlier = append(earlier, st.earlier...)
	kept := earlier[:0]
	for _, c := range earlier {
		if now.Before(luxLateReportEnd(c)) {
			kept = append(kept, c)
		}
	}
	st.previous, st.cmd, st.earlier = st.cmd, cmd, kept
}

// luxHoldCheck is a pending confirmation of a possible manual change to the cans.
type luxHoldCheck struct {
	timer  clock.Timer
	reason string    // why the first report looked manual
	last   *ha.State // the most recent report or read
	// skipped is set when an evaluation (a tick, a presence or condition change) was skipped
	// during the check. A check that clears runs it then, not at the next tick.
	skipped bool
	// targetChanged is set when a target-affecting input changed (a non-tick evaluation was
	// deferred) during this check. lux_tick is excluded: outdoor lux changes arrive slew-limited
	// through "outdoor_lux", so a bare tick never signals a sudden target shift on its own.
	targetChanged bool
}

// cancelHoldCheck drops a pending confirmation. Caller must hold luxMu.
func (st *luxRoomState) cancelHoldCheck() {
	if st.checking != nil {
		st.checking.timer.Stop()
		st.checking = nil
	}
}

// luxHoldHelper returns the Home Assistant input_boolean that stores a room's manual hold,
// for example input_boolean.lux_hold_kitchen for the Kitchen.
func luxHoldHelper(room *RoomConfig) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return '_'
	}, room.HueGroup)
	return "input_boolean.lux_hold_" + slug
}

// setLuxHoldHelper stores a room's hold in its helper. A failure is logged: the hold still works
// in memory, but it will not survive a restart. Caller must not hold luxMu.
func (m *Manager) setLuxHoldHelper(room *RoomConfig, held bool) {
	if m.readOnly {
		return
	}
	service := "turn_off"
	if held {
		service = "turn_on"
	}
	helper := luxHoldHelper(room)
	if err := m.haClient.CallService(m.ctx, "input_boolean", service, map[string]interface{}{"entity_id": helper}); err != nil {
		m.logger.Warn("Failed to store manual hold in Home Assistant",
			zap.String("room", room.HueGroup), zap.String("entity_id", helper), zap.Bool("held", held), zap.Error(err))
	}
}

// restoreLuxHold reads a room's stored hold at startup. It runs before the startup darkness
// sample, so a darkness change that sample publishes finds the room already held.
func (m *Manager) restoreLuxHold(room *RoomConfig) time.Time {
	helper := luxHoldHelper(room)
	st, err := m.haClient.GetState(helper)
	if err != nil || st == nil {
		m.logger.Warn("Manual hold helper not found; holds in this room will not survive a restart",
			zap.String("room", room.HueGroup), zap.String("entity_id", helper), zap.Error(err))
		return time.Time{}
	}
	if st.State != "on" {
		return st.LastUpdated
	}
	m.luxMu.Lock()
	rs := m.luxRoom(room.HueGroup)
	m.enterLuxHold(room, rs, st.LastChanged, "restored from "+helper, "restored", nil, nil, "")
	m.luxMu.Unlock()
	m.logger.Info("Restored manual hold", zap.String("room", room.HueGroup), zap.Time("held_since", st.LastChanged))
	return st.LastUpdated
}

// dropRestoredLuxHoldIfOff keeps a restored hold only while the room's conditions still turn it
// on. Otherwise an event that ends a hold (everyone asleep, nobody home, the room off) happened
// while the app was down, so the stored hold is cleared. It runs after the startup darkness
// sample, so conditions on isDarkOutside see the fresh value.
// Assumes: called from startLux before subHelper.CaptureInitialInputs(), so the state manager
// must already hold condition variables (e.g. isAnyoneHomeAndAwake). Start() guarantees this:
// it populates the state manager from HA before calling startLux().
func (m *Manager) dropRestoredLuxHoldIfOff(room *RoomConfig) {
	if !m.luxHeld(room) {
		return
	}
	if action, _ := m.evaluateConditions(room); action != "on" {
		m.logger.Info("Clearing stored manual hold: the room is not on",
			zap.String("room", room.HueGroup), zap.String("action", action))
		m.clearLuxHold(room, "room not on at startup")
		return
	}
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	var start *luxNudgeStart
	if st.nudge != nil {
		start, st.nudge.restoring = st.nudge.restoring, nil
	}
	m.luxMu.Unlock()
	if start != nil {
		go m.readLuxNudgeStart(room, start)
	}
}

// handleLuxHoldHelperChange follows a person's change to the hold helper in Home Assistant:
// off releases the room, on holds it. The plugin's own writes find the hold already matching.
func (m *Manager) handleLuxHoldHelperChange(room *RoomConfig, newState *ha.State) {
	if newState == nil || m.readOnly {
		return
	}
	if newState.State != "on" && newState.State != "off" {
		return
	}
	want := newState.State == "on"
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	if st.held == want {
		m.luxMu.Unlock()
		return
	}
	if want {
		start := m.enterLuxHold(room, st, m.clock.Now(), "hold helper turned on", "helper", nil, nil, "")
		m.luxMu.Unlock()
		m.logger.Info("Manual hold set from Home Assistant", zap.String("room", room.HueGroup))
		go m.readLuxNudgeStart(room, start)
		return
	}
	m.luxMu.Unlock()
	m.clearLuxHold(room, "hold helper turned off")
	m.luxEvaluate(room, luxHoldHelper(room))
}

// SetAnchorResolver sets the source of sun and schedule times for the target curve.
// Without one, lux control stays off.
func (m *Manager) SetAnchorResolver(r AnchorResolver) {
	m.anchorResolver = r
}

// luxManaged reports whether the room has lux control in any mode.
func luxManaged(room *RoomConfig) bool { return room.LuxControl != nil }

// luxActive reports whether the plugin drives this room's cans.
func luxActive(room *RoomConfig) bool {
	return room.LuxControl != nil && room.LuxControl.Mode == LuxModeActive
}

// luxRoom returns the room's control state, creating it on first use. Caller must hold luxMu.
func (m *Manager) luxRoom(name string) *luxRoomState {
	st, ok := m.luxRooms[name]
	if !ok {
		st = &luxRoomState{
			followers:         map[string]*luxCommand{},
			previousFollowers: map[string]*luxCommand{},
		}
		m.luxRooms[name] = st
	}
	return st
}

// startLux subscribes to the cans of active rooms and starts the control loop.
func (m *Manager) startLux() error {
	var rooms []*RoomConfig
	for i := range m.config.Rooms {
		if luxManaged(&m.config.Rooms[i]) {
			rooms = append(rooms, &m.config.Rooms[i])
		}
	}
	if (len(rooms) == 0 && m.config.ColorMix == nil) || m.config.LuxCurve == nil {
		return nil
	}
	if m.anchorResolver == nil {
		m.logger.Warn("Lux control configured but no anchor resolver set; lux control disabled")
		return nil
	}
	window := luxDefaultSmoothing
	if mins := m.config.LuxCurve.SmoothingMinutes; mins > 0 {
		window = time.Duration(mins) * time.Minute
	}
	m.luxOutdoor = &smoother{window: window}
	// Subscribe before reading each helper. Queue callbacks until every snapshot has been
	// restored, then ignore events already reflected in that room's cached snapshot.
	holdsRestored := make(chan struct{})
	for _, room := range rooms {
		if !luxActive(room) {
			continue
		}
		r := room
		var snapshotTime time.Time
		if err := m.subHelper.SubscribeToEntity(luxHoldHelper(r), func(_ string, _, newState *ha.State) {
			<-holdsRestored
			if newState != nil && !newState.LastUpdated.IsZero() && !newState.LastUpdated.After(snapshotTime) {
				return
			}
			m.handleLuxHoldHelperChange(r, newState)
		}); err != nil {
			close(holdsRestored)
			return fmt.Errorf("failed to subscribe to %s: %w", luxHoldHelper(r), err)
		}
		snapshotTime = m.restoreLuxHold(r)
	}
	close(holdsRestored)

	// Darkness can re-evaluate rooms through the condition subscriptions registered by Start.
	if len(rooms) > 0 {
		m.sampleOutdoor(m.clock.Now())
	}

	for _, room := range rooms {
		if !luxActive(room) {
			continue
		}
		r := room
		m.dropRestoredLuxHoldIfOff(r)
		if err := m.subHelper.SubscribeToEntity(r.LuxControl.Cans, func(_ string, _, newState *ha.State) {
			m.handleCansChange(r, newState)
		}); err != nil {
			return fmt.Errorf("failed to subscribe to %s: %w", r.LuxControl.Cans, err)
		}
		for _, f := range r.LuxControl.FollowerLights {
			sendKelvin := f.SendKelvin
			if err := m.subHelper.SubscribeToEntity(f.Entity, func(_ string, _, newState *ha.State) {
				m.handleFollowerChange(r, newState, sendKelvin)
			}); err != nil {
				return fmt.Errorf("failed to subscribe to %s: %w", f.Entity, err)
			}
		}
	}

	tick := luxDefaultTick
	if s := m.config.LuxCurve.TickSeconds; s > 0 {
		tick = time.Duration(s) * time.Second
	}
	m.luxStop = make(chan struct{})
	m.luxDone = make(chan struct{})
	go m.runLuxLoop(tick)
	return nil
}

// stopLux stops the control loop and waits for it to exit.
func (m *Manager) stopLux() {
	if m.luxStop == nil {
		return
	}
	close(m.luxStop)
	<-m.luxDone
	m.luxStop = nil
	m.luxMu.Lock()
	for _, st := range m.luxRooms {
		st.cancelHoldCheck()
		if st.handoffTimer != nil {
			st.handoffTimer.Stop()
			st.handoffTimer = nil
		}
	}
	m.luxMu.Unlock()
}

func (m *Manager) runLuxLoop(tick time.Duration) {
	defer close(m.luxDone)
	ticker := m.clock.NewTicker(tick)
	defer ticker.Stop()
	m.luxTick()
	for {
		select {
		case <-m.luxStop:
			return
		case <-m.ctx.Done():
			return
		case <-ticker.C():
			m.luxTick()
		}
	}
}

// luxTick evaluates every lux-managed room once.
func (m *Manager) luxTick() {
	if m.config.ColorMix != nil {
		m.refreshColorMix()
	}
	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if luxManaged(room) {
			m.luxEvaluate(room, "lux_tick")
		}
	}
}

// sampleOutdoor reads the outdoor sensor into the smoother. It returns the smoothed lux,
// and false when the reading is missing. A missing reading clears the smoother so old
// data cannot hide the gap; the caller then treats daylight as 0.
func (m *Manager) sampleOutdoor(now time.Time) (float64, bool) {
	st, err := m.haClient.GetState(m.config.LuxCurve.OutdoorSensor)

	m.luxMu.Lock()
	if err != nil || st == nil {
		m.luxOutdoor.reset()
		m.luxMu.Unlock()
		m.updateDarkOutside(0, false)
		return 0, false
	}
	v, perr := strconv.ParseFloat(st.State, 64)
	if perr != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		m.luxOutdoor.reset()
		m.luxMu.Unlock()
		m.updateDarkOutside(0, false)
		return 0, false
	}
	m.luxOutdoor.add(now, v)
	smoothed, ok := m.luxOutdoor.mean()
	m.luxMu.Unlock()
	m.updateDarkOutside(smoothed, ok)
	return smoothed, ok
}

// updateDarkOutside does a GetBool → decide → SetBool without a lock. luxSensorOffline uses
// atomic.Bool because sampleOutdoor is also called from debounce-timer goroutines via luxEvaluate.
func (m *Manager) updateDarkOutside(outdoorLux float64, haveOutdoor bool) {
	darkBelow := m.config.LuxCurve.darkBelowLux()
	lightAbove := m.config.LuxCurve.lightAboveLux()
	isDark, _ := m.stateManager.GetBool("isDarkOutside")
	source := "smoothed_outdoor_lux"

	if haveOutdoor {
		m.luxSensorOffline.Store(false)
		if outdoorLux < darkBelow {
			isDark = true
		} else if outdoorLux > lightAbove {
			isDark = false
		}
	} else {
		dayPhase, err := m.stateManager.GetString("dayPhase")
		isDark = err == nil && (dayPhase == "dusk" || dayPhase == "winddown" || dayPhase == "night")
		source = "day_phase_fallback"
		if !m.luxSensorOffline.Load() {
			m.logger.Warn("Outdoor illuminance unavailable; using day phase for darkness",
				zap.String("day_phase", dayPhase), zap.Bool("is_dark_outside", isDark))
			m.luxSensorOffline.Store(true)
		}
	}

	if err := m.stateManager.SetBool("isDarkOutside", isDark); err != nil {
		m.logger.Error("Failed to publish dark outside state", zap.Error(err))
	}
	m.shadowTracker.UpdateDarkOutside(shadowstate.DarkOutsideState{
		IsDark: isDark, OutdoorLux: outdoorLux, Source: source, DarkBelow: darkBelow, LightAbove: lightAbove,
	})
}

// luxEvaluate runs one control step for a room: compute the target, work out what the cans
// must supply, record the decision in shadow state, and send a command when one is due.
func (m *Manager) luxEvaluate(room *RoomConfig, trigger string) {
	lc := room.LuxControl
	now := m.clock.Now()
	rec := shadowstate.LuxControlState{Mode: lc.Mode}

	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	rec.Held, rec.HeldSince, rec.HeldReason = st.held, st.heldSince, st.heldReason
	st.evaluationOrdinal++
	ordinal, generation := st.evaluationOrdinal, st.holdGeneration
	checking := st.checking != nil
	if checking {
		st.checking.skipped = true // confirmLuxHold evaluates again if the check clears
	}
	m.luxMu.Unlock()

	finish := func(decision string) {
		rec.Decision = decision
		rec.Followers = m.followerStates(room)
		m.shadowTracker.RecordLuxControl(room.HueGroup, rec)
		m.logger.Debug("Lux control decision",
			zap.String("room", room.HueGroup),
			zap.String("mode", lc.Mode),
			zap.String("trigger", trigger),
			zap.String("decision", decision),
			zap.Float64("target_lux", rec.TargetLux),
			zap.Float64("needed_lux", rec.NeededLux),
			zap.Float64("brightness_pct", rec.BrightnessPct))
	}

	points, err := resolveCurve(m.config.LuxCurve, now, m.anchorResolver)
	if err != nil {
		m.applyLuxNudgeTarget(st, ordinal, nil)
		finish("curve error, lights left alone: " + err.Error())
		return
	}
	target, ok := targetAt(points, now)
	if !ok {
		m.applyLuxNudgeTarget(st, ordinal, nil)
		finish("curve has no points")
		return
	}
	scale := lc.LuxScale
	if scale <= 0 {
		scale = 1
	}
	rec.TargetLux = target.Lux * scale
	rec.TargetSource = "lux_curve"
	kelvin := target.Kelvin
	curveKelvin := target.Kelvin // what send_kelvin followers get, even beside brightness-only cans
	if !lc.HasColorTemp() {
		kelvin = 0 // brightness-only light: no kelvin is sent, compared or recorded
	}
	rec.TargetKelvin = kelvin
	rec.CurvePoint = fmt.Sprintf("%s -> %s @ %.2f", target.From, target.To, target.Pos)
	boosted := false
	if p := lc.PresenceOverride; p != nil {
		dayPhase, phaseErr := m.stateManager.GetString("dayPhase")
		phaseMatches := false
		for _, phase := range p.Phases {
			if phase == dayPhase {
				phaseMatches = true
				break
			}
		}
		occupied, err := m.stateManager.GetBool(p.Variable)
		if phaseErr == nil && err == nil && phaseMatches && occupied {
			// Multiply the curve's cans brightness. Daylight does not reduce the result: see below.
			pct := luxToBrightness(lc.Calibration, rec.TargetLux) * p.BrightnessMultiplierPct / 100
			rec.TargetLux = brightnessToLux(lc.Calibration, math.Min(100, pct))
			rec.TargetSource = "presence_override"
			boosted = true
		}
	}

	guestBoost := m.luxGuestsBoost(room)
	if guestBoost {
		factor := lc.GuestFactor
		if factor <= 0 {
			factor = luxDefaultGuestFactor
		}
		rec.TargetLux *= factor
	}
	if lc.TVRoom {
		// The TV picture follows the target even while the room is in skip because Hue Sync owns the lights.
		m.publishTVRoomTargetLux(rec.TargetLux)
	}

	outdoor, haveOutdoor := m.sampleOutdoor(now)
	rec.OutdoorLux = outdoor
	rec.DaylightEstimate = outdoor * lc.DaylightFactor
	rec.NeededLux = rec.TargetLux - rec.DaylightEstimate
	if boosted {
		// While the presence boost is on, the cans give the whole boosted target themselves. On a
		// bright day the daylight estimate cancelled most of the boost, so a person in the room saw
		// little change and raised the cans by hand. DaylightEstimate is still recorded.
		rec.NeededLux = rec.TargetLux
	}
	if lc.TVRoom {
		// Hue Sync gets the cans' calibrated percentage (post-ambient normally; full boosted value when
		// presence is on) even while the cans are skipped.
		m.publishTVRoomBrightnessPct(luxToBrightness(lc.Calibration, rec.NeededLux))
	}
	if m.darkButAwake(room) {
		finish("Dark but awake suppressed lux control")
		return
	}
	note := ""
	if !haveOutdoor {
		note = " (outdoor sensor missing; daylight treated as 0)"
	}

	var snapshot []zap.Field
	if !m.readOnly {
		snapshot = []zap.Field{
			zap.Time("target_at", m.clock.Now()), zap.Float64("curve_lux", target.Lux),
			zap.String("curve_point", rec.CurvePoint), zap.Float64("lux_scale", scale),
			zap.Bool("guest_boost", guestBoost), zap.String("target_source", rec.TargetSource),
			zap.Float64("target_lux", rec.TargetLux), zap.Float64("outdoor_lux", outdoor),
			zap.Bool("outdoor_valid", haveOutdoor), zap.Float64("daylight_factor", lc.DaylightFactor),
			zap.Float64("daylight_estimate_lux", rec.DaylightEstimate), zap.Bool("daylight_applied", !boosted),
			zap.Float64("needed_lux", rec.NeededLux), zap.Float64("curve_estimate_pct", luxToBrightness(lc.Calibration, rec.NeededLux)),
		}
		if lc.HasColorTemp() {
			snapshot = append(snapshot, zap.Int("target_kelvin", kelvin))
		}
		m.applyLuxNudgeTarget(st, ordinal, snapshot)
	}
	if rec.Held {
		m.sampleLuxNudge(room, generation, m.clock.Now(), snapshot)
		finish("held: manual change, lights left alone" + note)
		return
	}
	if action, _ := m.evaluateConditions(room); action != "on" {
		finish(fmt.Sprintf("room not on (conditions say %q)%s", action, note))
		return
	}
	if dayPhase, err := m.stateManager.GetString("dayPhase"); err == nil {
		switch owns, due := m.christmasSceneState(room, dayPhase); {
		case owns:
			finish("room's Christmas scene owns the cans, lights left alone" + note)
			return
		case due:
			// For example after a restart, or when the scene comes back after an outage.
			finish("recalling the room's Christmas scene, lights left alone" + note)
			m.evaluateAndActivateRoom(room, dayPhase, "christmas_scene")
			return
		}
	}
	// Bright mode: the cans go to full brightness at the Bright scenes' color temperature.
	bright := m.brightModeOn()
	if bright {
		rec.TargetSource = "bright_mode"
		curveKelvin = brightKelvin
		if lc.HasColorTemp() {
			kelvin = brightKelvin
		}
		rec.TargetKelvin = kelvin
	}

	m.luxMu.Lock()
	prev := st.cmd
	m.luxMu.Unlock()
	if prev == nil {
		// After a restart or reset the last command is gone. Lights that are already on are the
		// starting point, so the room fades from where it is instead of popping to the target.
		if prev = m.adoptLuxState(room, now, kelvin); prev != nil {
			m.luxMu.Lock()
			st.cmd = prev
			m.luxMu.Unlock()
		}
	}

	wantOn := bright || shouldBeOn(lc.Calibration, rec.NeededLux, prev != nil && prev.on)
	cmd := &luxCommand{at: now, transition: luxTransition, on: wantOn, kelvin: kelvin, bright: bright}
	if prev != nil && prev.on {
		cmd.fromOn = true
		cmd.fromPct, cmd.fromKelvin = prev.levelAt(now)
	}
	if wantOn {
		cmd.pct = math.Max(1, math.Min(100, math.Round(luxToBrightness(lc.Calibration, rec.NeededLux))))
		if bright {
			cmd.pct = 100
		}
		rec.GoalBrightnessPct = cmd.pct
		// Entering or leaving Bright mode is a person's choice, so it is not slew limited.
		if prev != nil && prev.on && !bright && !prev.bright {
			// A presence boost going up is not slew limited: a person who walks in expects the room to
			// respond in one fade. Every other change, including the drop after the room empties, is.
			if rec.TargetSource != "presence_override" || cmd.pct < prev.pct {
				cmd.pct = clampStep(prev.pct, cmd.pct, maxBrightnessStep)
			}
			if kelvin != 0 && prev.kelvin != 0 { // 0: adopted from cans showing a color
				cmd.kelvin = int(clampStep(float64(prev.kelvin), float64(kelvin), maxKelvinStep))
			}
		}
		rec.BrightnessPct = cmd.pct
	}
	cmd.followerKelvin = cmd.kelvin
	if cmd.followerKelvin == 0 {
		cmd.followerKelvin = curveKelvin
	}
	// A rise of less than the minimum step is a color-only change (or rounding noise) and keeps
	// the long transition.
	if wantOn && cmd.fromOn && cmd.pct-cmd.fromPct >= minBrightnessDelta {
		cmd.transition = luxTransitionUp
	}
	if prev == nil || !prev.on {
		// Fast profile: a room that was dark lights up with a short transition, so entering a room is
		// quick. Long ones can fail on Hue.
		cmd.transition = maxReturnHomeTransition * time.Second
	}

	// For brightness-only rooms cmd.kelvin == prev.kelvin == 0, so the kelvin delta is always zero.
	noChange := prev != nil && prev.on == cmd.on &&
		(!cmd.on || (math.Abs(prev.pct-cmd.pct) < minBrightnessDelta && abs(prev.kelvin-cmd.kelvin) < minKelvinDelta))
	reset := slices.Contains(strings.Split(strings.TrimPrefix(trigger, "debounced:"), "+"), "reset")
	if luxActive(room) && !m.readOnly && (!noChange || (reset && wantOn)) {
		if group, err := m.haClient.GetState(lc.Cans); err == nil && group != nil {
			cmd.memberStarts = m.readCansMembers(room, group)
		}
	}
	if noChange && reset && wantOn {
		// The aggregate can match the target while individual cans are still off.
		for _, member := range cmd.memberStarts {
			if member.State == "off" {
				noChange = false
				note += " (restoring off group members after reset)"
				break
			}
		}
	}
	if noChange {
		m.luxDriveFollowers(room, st, cmd)
		finish("no change: below minimum step" + note)
		return
	}

	// Re-read under lock before sending: a handleCansChange between the first unlock and here
	// may have started a hold check. Sending now would overwrite the person's change, and the
	// confirming read would see our own command and clear the check without holding.
	// The command is recorded before it is sent. A light can report the new level while the
	// service call is still in flight. That report must be compared with this command, not
	// the one before it, or it looks like a manual change.
	m.luxMu.Lock()
	if st.held {
		rec.Held, rec.HeldSince, rec.HeldReason = st.held, st.heldSince, st.heldReason
		m.luxMu.Unlock()
		finish("held: manual change, lights left alone" + note)
		return
	}
	if st.checking != nil {
		st.checking.skipped = true
		st.checking.targetChanged = st.checking.targetChanged || trigger != "lux_tick"
		m.luxMu.Unlock()
		finish("checking a possible manual change, lights left alone" + note)
		return
	}
	if st.christmasOwns { // the handoff began after the check above
		m.luxMu.Unlock()
		finish("room's Christmas scene owns the cans, lights left alone" + note)
		return
	}
	oldCmd, oldPrevious, oldEarlier := st.cmd, st.previous, st.earlier
	st.pushLuxCommand(cmd, now)
	m.luxMu.Unlock()

	if !luxActive(room) || m.readOnly {
		m.luxDriveFollowers(room, st, cmd)
		finish(fmt.Sprintf("would send %s (%s mode, read-only=%t)%s", describeLuxCommand(cmd), lc.Mode, m.readOnly, note))
		return
	}

	if err := m.sendLuxCommand(room, cmd); err != nil {
		m.luxMu.Lock()
		if st.cmd == cmd { // nothing replaced it meanwhile
			st.cmd, st.previous, st.earlier = oldCmd, oldPrevious, oldEarlier
		}
		m.luxMu.Unlock()
		finish("send failed: " + err.Error() + note)
		return
	}
	m.luxDriveFollowers(room, st, cmd)
	finish("sent " + describeLuxCommand(cmd) + note)
}

// clampStep moves from toward goal by at most step.
func clampStep(from, goal, step float64) float64 {
	return from + math.Max(-step, math.Min(step, goal-from))
}

// adoptLuxState turns the cans' reported state into a starting command when the plugin has none
// (after a restart or reset). It returns nil when the cans are off or the report has no usable
// brightness, and the room is then treated as dark. A missing color temperature takes the
// target's, so it is not slewed. Cans that show a color get kelvin 0 (unknown), so a white command
// is always due, also when the brightness already matches. The command is stamped now with no
// transition, so manual-change detection compares later reports with what the lights were already
// showing.
func (m *Manager) adoptLuxState(room *RoomConfig, now time.Time, targetKelvin int) *luxCommand {
	s, err := m.haClient.GetState(room.LuxControl.Cans)
	if err != nil || s == nil || s.State != "on" {
		return nil
	}
	b, ok := numberAttr(s.Attributes, "brightness")
	if !ok || b <= 0 {
		return nil
	}
	cmd := &luxCommand{at: now, on: true, pct: math.Max(1, math.Min(100, b/255*100)), kelvin: targetKelvin}
	if room.LuxControl.HasColorTemp() {
		if _, colored := activeColorMode(s); colored {
			cmd.kelvin = 0
		} else if k, ok := numberAttr(s.Attributes, "color_temp_kelvin"); ok && k > 0 {
			cmd.kelvin = int(k)
		}
	} else {
		cmd.kelvin = 0
	}
	return cmd
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func describeLuxCommand(c *luxCommand) string {
	if !c.on {
		return fmt.Sprintf("off, transition %s", c.transition)
	}
	if c.kelvin == 0 {
		return fmt.Sprintf("%.0f%%, transition %s", c.pct, c.transition)
	}
	return fmt.Sprintf("%.0f%% at %dK, transition %s", c.pct, c.kelvin, c.transition)
}

// luxGuestsBoost reports whether any increase_brightness_if_true variable is true.
func (m *Manager) luxGuestsBoost(room *RoomConfig) bool {
	for _, name := range room.GetIncreaseBrightnessIfTrueConditions() {
		if v, err := m.stateManager.GetBool(name); err == nil && v {
			return true
		}
	}
	return false
}

// sendLuxCommand sends the cans a light.turn_on or light.turn_off.
func (m *Manager) sendLuxCommand(room *RoomConfig, cmd *luxCommand) error {
	if m.darkButAwake(room) {
		return nil
	}
	data := map[string]interface{}{
		"entity_id":  room.LuxControl.Cans,
		"transition": cmd.transition.Seconds(),
	}
	service := "turn_off"
	if cmd.on {
		service = "turn_on"
		data["brightness_pct"] = int(cmd.pct)
		if room.LuxControl.HasColorTemp() {
			data["color_temp_kelvin"] = cmd.kelvin
		}
	}
	m.logger.Info("Lux control sending command",
		zap.String("room", room.HueGroup),
		zap.String("entity_id", room.LuxControl.Cans),
		zap.String("service", service),
		zap.Time("command_at", cmd.at),
		zap.Time("transition_end", luxFadeEnd(cmd)),
		zap.Any("data", data))
	ctx, err := m.luxCommandContext(room)
	if err != nil {
		return err
	}
	caller, ok := m.haClient.(interface {
		CallServiceWithContext(context.Context, string, string, map[string]interface{}) (string, error)
	})
	if !ok {
		return m.haClient.CallService(ctx, "light", service, data)
	}
	id, err := caller.CallServiceWithContext(ctx, "light", service, data)
	if err != nil {
		return err
	}
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	if st.lastCansWrite == nil || !cmd.at.Before(st.lastCansWrite.at) {
		st.lastCansWrite, st.cansWriteContext = cmd, id
	}
	m.luxMu.Unlock()
	return nil
}

// handleCansChange checks every report from the cans the moment it arrives. While a
// brightness-or-color hold check is running (st.checking != nil), subsequent reports for the same
// room only record their arrival time (the check reads the light itself); only the first off-path
// report triggers the loop. During a fade, a report
// counts as manual when it is not on the fade's path (manualChangeReason). A brightness or color
// report off the path is confirmed by a second read before the room is held (confirmLuxHold),
// because a light group's report can arrive late or out of order while fades settle. The loop
// sends nothing while it waits. A turn-on or turn-off against the command holds at once. A
// turn-on after a commanded off is stabilized so the stale off transition cannot win.
func (m *Manager) handleCansChange(room *RoomConfig, newState *ha.State) {
	if newState == nil || m.readOnly || !luxActive(room) {
		return
	}
	action, _ := m.evaluateConditions(room)
	now := m.clock.Now()

	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	// Every report counts toward freshness, also one that arrives while a check runs (the check
	// reads the light itself) or while another plugin owns the lights.
	st.lastReportAt = now
	st.cansReports++
	if st.nudge != nil {
		st.nudge.observe(observeLuxCans(newState, action, now), m.haClient.GetDisconnectCount())
	}
	if action == "skip" && (newState.Context == nil || newState.Context.ParentID == "") &&
		!lateOwnReport(room, st, newState, now) {
		st.skippedReport = newState
	}
	// Hue Sync and other plugins own the lights when the room is not "on".
	if action != "on" || st.held || st.cmd == nil || st.checking != nil {
		m.luxMu.Unlock()
		return
	}
	cmd := st.cmd
	contraryTurnOn := !cmd.on && newState.State == "on"
	reason := cansChangeReason(room, st, newState, now)
	if reason == "" {
		m.luxMu.Unlock()
		return
	}
	if newState.Context != nil && newState.Context.ParentID != "" {
		m.luxMu.Unlock()
		m.logger.Info("Ignoring cans report from a known Home Assistant automation",
			zap.String("room", room.HueGroup),
			zap.String("entity_id", newState.EntityID),
			zap.String("report_state", newState.State),
			zap.Time("report_received_at", now),
			zap.Time("report_last_updated", newState.LastUpdated),
			zap.String("report_source", "home_assistant_automation"),
			zap.Time("command_at", cmd.at),
			zap.Time("transition_end", luxFadeEnd(cmd)),
			zap.String("command_service", luxCommandService(cmd)),
			zap.String("difference", reason),
			zap.String("correlation_decision", "ignored: automation context has a parent"))
		return
	}
	if cmd.on && newState.State == "on" {
		// Automation reports are gated above (ParentID check); only user-attributed and
		// unknown-origin reports reach this scheduling path.
		check := &luxHoldCheck{reason: reason, last: newState}
		m.scheduleLuxHoldCheck(room, st, check)
		m.luxMu.Unlock()
		m.logger.Info("Possible manual change; reading the cans again before holding",
			zap.String("room", room.HueGroup),
			zap.String("reason", reason),
			zap.Duration("delay", luxHoldConfirmDelay))
		return
	}
	start := m.enterLuxHold(room, st, now, reason, "cans", cmd, newState, action)
	var stabilizing *luxCommand
	if contraryTurnOn {
		stabilizing = &luxCommand{at: now, on: true, kelvin: cmd.kelvin}
		if b, ok := numberAttr(newState.Attributes, "brightness"); ok {
			stabilizing.pct = math.Max(1, math.Min(100, math.Round(b/255*100)))
		}
		if k, ok := numberAttr(newState.Attributes, "color_temp_kelvin"); ok && k > 0 {
			stabilizing.kelvin = int(k)
		}
		st.cmd = stabilizing
		st.previous = nil
		st.earlier = nil
	}
	m.luxMu.Unlock()
	m.logger.Info("Uncorrelated cans change detected; holding room",
		zap.String("room", room.HueGroup),
		zap.String("entity_id", newState.EntityID),
		zap.String("reason", reason),
		zap.String("report_source", cansReportSource(newState)),
		zap.Time("report_received_at", now),
		zap.Time("report_last_updated", newState.LastUpdated),
		zap.Time("command_at", cmd.at),
		zap.Time("transition_end", luxFadeEnd(cmd)),
		zap.String("command_service", luxCommandService(cmd)),
		zap.String("correlation_decision", "accepted: report origin is not a known automation"))
	m.setLuxHoldHelper(room, true)
	if stabilizing != nil {
		if err := m.sendLuxCommand(room, stabilizing); err != nil {
			m.logger.Error("Failed to stabilize manual turn-on", zap.String("room", room.HueGroup), zap.Error(err))
		}
	}
	if start != nil {
		start.event.Log(m.logger)
	}
}

// prepareSkippedRoomHandoff resolves a possible manual choice before a skipped room is allowed
// to recall scenes or resume lux control. A quiet report is preserved. A recent ambiguous report
// gets one confirmation interval: if Hue Sync restores a different state, normal control resumes;
// if the same choice remains, the room is held.
func (m *Manager) prepareSkippedRoomHandoff(room *RoomConfig, dayPhase string) bool {
	if !luxManaged(room) {
		return true
	}
	now := m.clock.Now()
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	report := st.skippedReport
	if st.held {
		st.skippedReport = nil
		m.luxMu.Unlock()
		return true
	}
	if report == nil {
		m.luxMu.Unlock()
		return true
	}
	if report.Context != nil && report.Context.UserID != "" || now.Sub(st.lastReportAt) >= luxHoldConfirmDelay {
		// The saved report describes the trigger. The cans may have changed since then.
		start := m.enterLuxHold(room, st, now, "manual choice while external control was active",
			"cans", nil, report, "skip")
		st.skippedReport = nil
		m.luxMu.Unlock()
		m.setLuxHoldHelper(room, true)
		if start != nil {
			start.event.Log(m.logger)
		}
		return true
	}
	if st.handoffTimer == nil {
		candidate := report
		st.handoffTimer = m.clock.AfterFunc(luxHoldConfirmDelay, func() {
			current, err := m.haClient.GetState(room.LuxControl.Cans)
			action, _ := m.evaluateConditions(room)
			m.luxMu.Lock()
			state := m.luxRoom(room.HueGroup)
			state.handoffTimer = nil
			var start *luxNudgeStart
			if err != nil || sameLightChoice(candidate, current) {
				report := current
				if err != nil {
					report, action = candidate, "skip"
				}
				start = m.enterLuxHold(room, state, m.clock.Now(), "manual choice while external control was active",
					"cans", nil, report, action)
			}
			held := state.held
			state.skippedReport = nil
			m.luxMu.Unlock()
			if held {
				m.setLuxHoldHelper(room, true)
			}
			// Read dayPhase fresh: a schedule tick during the confirmation window would
			// otherwise recall the wrong scene and leave the room on a stale phase.
			freshPhase, phErr := m.stateManager.GetString("dayPhase")
			if phErr != nil {
				freshPhase = dayPhase
			}
			m.doEvaluateAndActivateRoom(room, freshPhase, "TV handoff confirmed")
			if start != nil {
				start.event.Log(m.logger)
			}
		})
	}
	m.luxMu.Unlock()
	return false
}

// lateOwnReport requires the service context of an acknowledged write. Group updates can
// lose that context, in which case the report stays on the normal handoff path.
// Caller must hold luxMu.
func lateOwnReport(room *RoomConfig, st *luxRoomState, s *ha.State, now time.Time) bool {
	cmd := st.lastCansWrite
	if cmd == nil || !now.Before(luxLateReportEnd(cmd)) || st.cansWriteContext == "" ||
		s.Context == nil || s.Context.ID != st.cansWriteContext {
		return false
	}
	if !cmd.on {
		return s.State == "off"
	}
	brightness, ok := numberAttr(s.Attributes, "brightness")
	if s.State != "on" || !ok || brightness != math.RoundToEven(float64(int(cmd.pct))*255/100) {
		return false
	}
	if !room.LuxControl.HasColorTemp() {
		return true
	}
	_, colored := activeColorMode(s)
	kelvin, ok := numberAttr(s.Attributes, "color_temp_kelvin")
	return !colored && ok && kelvin == float64(cmd.kelvin)
}

func sameLightChoice(a, b *ha.State) bool {
	if a == nil || b == nil || a.State != b.State {
		return false
	}
	for _, key := range []string{"brightness", "color_temp_kelvin", "xy_color", "hs_color", "rgb_color", "effect"} {
		if !reflect.DeepEqual(a.Attributes[key], b.Attributes[key]) {
			return false
		}
	}
	return true
}

// cansChangeReason is manualChangeReason for the cans, with the previous command's guard.
// Caller must hold luxMu.
func cansChangeReason(room *RoomConfig, st *luxRoomState, s *ha.State, now time.Time) string {
	reason := manualChangeReason(st.cmd, s, room.LuxControl.HasColorTemp(), now)
	// Suppress a false manual-hold when a delayed bridge report from the previous
	// fade arrives just after a new command is sent. The guard window is
	// previous.transition + fadeReportLag, which is correct when the lux loop
	// sends commands sequentially (new command arrives as the old one ends).
	// A mid-transition command override would leave the window open for the
	// remaining transition duration — today the lux loop never does this.
	if reason != "" && st.previous != nil &&
		now.Before(st.previous.at.Add(st.previous.transition+fadeReportLag)) &&
		manualChangeReason(st.previous, s, room.LuxControl.HasColorTemp(),
			st.previous.at.Add(fadeReportLag)) == "" {
		reason = ""
	}
	return reason
}

func luxCommandService(cmd *luxCommand) string {
	if cmd.on {
		return "turn_on"
	}
	return "turn_off"
}

func cansReportSource(s *ha.State) string {
	if s.Context == nil || s.Context.ID == "" {
		return "unknown: no Home Assistant context"
	}
	if s.Context.ParentID != "" {
		return "home_assistant_automation"
	}
	if s.Context.UserID != "" {
		return "home_assistant_user"
	}
	return "unknown: Home Assistant context has no user or parent"
}

// scheduleLuxHoldCheck reads the cans again after luxHoldConfirmDelay. Caller must hold luxMu.
func (m *Manager) scheduleLuxHoldCheck(room *RoomConfig, st *luxRoomState, check *luxHoldCheck) {
	st.checking = check
	check.timer = m.clock.AfterFunc(luxHoldConfirmDelay, func() { m.confirmLuxHold(room, check) })
}

// confirmLuxHold reads the cans again after an off-path brightness or color report, and decides
// with one rule: a reading that the plugin's own fade could explain is never evidence of a person.
//
//   - Back on the fade path: the report was a late one from the plugin's own fade. No hold.
//   - Off the path in a way the fade cannot explain (luxFadeExplains: off, outside the range the
//     fades pass through, or reported after the late-report window ended): a person. The room is
//     held.
//   - Off the path but explained by the fade: a bridge can deliver a fade's reports minutes late
//     and out of order, and the arrival time does not tell how old a report's level is. So the
//     check reads again every luxHoldConfirmDelay until luxLateReportWindow after the fade ends.
//     If the reading is still off the path then, the plugin cannot tell a late report from a
//     person, so it sends its command once more (resendLuxCommand). The bridge then reports the
//     lights again. A re-sent command is sent once: an off-path reading after it holds the room.
//
// When the cans are a light group that lists its members, each member is judged with its own
// report time: the group's level is the average of the members' last reports, so it can mix
// levels from different moments. A member on the fade path, or at the commanded values within
// the normal tolerances, agrees however old its report is. When a member cannot be read, the
// group's own report decides. When the read fails, the first report decides, so a person's change
// is not lost.
func (m *Manager) confirmLuxHold(room *RoomConfig, check *luxHoldCheck) {
	s, err := m.haClient.GetState(room.LuxControl.Cans)
	var members []*ha.State
	if err == nil && s != nil && s.State == "on" {
		members = m.readCansMembers(room, s)
	}
	action, _ := m.evaluateConditions(room)
	now := m.clock.Now()

	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	if st.checking != check {
		m.luxMu.Unlock() // cancelled: the hold was cleared or the command was forgotten
		return
	}
	st.checking = nil
	if st.held || st.cmd == nil || action != "on" {
		m.luxMu.Unlock()
		return
	}
	reason := check.reason
	offPath, unexplained := 0, 0
	var fields []zap.Field
	if err == nil && s != nil {
		if reason = cansChangeReason(room, st, s, now); reason == "" {
			m.clearLuxHoldCheck(room, check, "Possible manual change not confirmed; the cans are on the fade path")
			return
		}
		if members != nil {
			offPath, unexplained = m.luxMembersTally(room, st, members, now, cansReportSource(s) == "home_assistant_user")
			if offPath == 0 {
				// The group's report averaged members that have reported since.
				m.clearLuxHoldCheck(room, check, "Possible manual change not confirmed; every group member is on the fade path")
				return
			}
			fields = append(fields, zap.Int("members", len(members)),
				zap.Int("off_path_members", offPath), zap.Int("unexplained_members", unexplained))
		} else {
			offPath = 1
			if !luxFadeExplains(room, st, s, st.lastReportAt, false) {
				unexplained = 1
			}
		}
		if unexplained == 0 {
			if now.Before(luxLateReportEnd(st.cmd)) {
				check.last = s
				m.scheduleLuxHoldCheck(room, st, check)
				m.luxMu.Unlock()
				m.logger.Debug("Hold check waiting for late reports from the fade",
					zap.String("room", room.HueGroup), zap.Int("members", len(members)),
					zap.Int("off_path_members", offPath), zap.Time("window_end", luxLateReportEnd(st.cmd)))
				return
			}
			if !st.cmd.resent {
				if check.targetChanged {
					m.clearLuxHoldCheck(room, check,
						"Possible manual change not confirmed; applying a target change deferred during the check")
					return
				}
				if luxActive(room) && !m.readOnly {
					m.resendLuxCommand(room, st, s, members, reason, now, fields) // unlocks luxMu
					return
				}
				// The plugin may not write to the lights now, so it cannot check by re-sending.
				// An ambiguous reading never holds on its own.
				m.clearLuxHoldCheck(room, check,
					"Possible manual change not confirmed; the fade could explain it and the plugin cannot re-send")
				return
			}
		}
	}
	cmd := st.cmd
	report := check.last
	if s != nil {
		report = s
	}
	reportReceivedAt := st.lastReportAt
	start := m.enterLuxHold(room, st, now, reason, "cans", cmd, report, action, fields...)
	m.luxMu.Unlock()
	m.logger.Info("Uncorrelated cans change detected; holding room",
		zap.String("room", room.HueGroup),
		zap.String("entity_id", report.EntityID),
		zap.String("reason", reason),
		zap.String("report_state", report.State),
		zap.String("report_source", cansReportSource(report)),
		zap.Time("report_received_at", reportReceivedAt),
		zap.Time("report_last_updated", report.LastUpdated),
		zap.Time("command_at", cmd.at),
		zap.Time("transition_end", luxFadeEnd(cmd)),
		zap.String("command_service", luxCommandService(cmd)),
		zap.Bool("command_resent", cmd.resent),
		zap.String("correlation_decision", "accepted: report origin is not a known automation"),
		zap.Int("members", len(members)),
		zap.Int("off_path_members", offPath),
		zap.Int("unexplained_members", unexplained))
	m.setLuxHoldHelper(room, true)
	if start != nil {
		start.event.Log(m.logger)
	}
}

// clearLuxHoldCheck ends a hold check without holding. If an evaluation was skipped while the
// check ran, it runs now instead of at the next tick. Caller must hold luxMu; it is released here.
func (m *Manager) clearLuxHoldCheck(room *RoomConfig, check *luxHoldCheck, msg string) {
	skipped := check.skipped
	m.luxMu.Unlock()
	m.logger.Info(msg, zap.String("room", room.HueGroup), zap.String("first_reason", check.reason))
	if skipped {
		m.luxEvaluate(room, "hold check cleared")
	}
}

// readCansMembers reads the member lights of a light group from Home Assistant. A Hue room or
// zone group lists its members in the entity_id attribute. It returns nil when the cans list no
// members (a single light) or when any member cannot be read: the group's own report then decides.
// Caller must not hold luxMu.
func (m *Manager) readCansMembers(room *RoomConfig, group *ha.State) []*ha.State {
	var ids []string
	switch v := group.Attributes["entity_id"].(type) {
	case []interface{}:
		for _, id := range v {
			if s, ok := id.(string); ok {
				ids = append(ids, s)
			}
		}
	case []string:
		ids = v
	}
	if len(ids) == 0 {
		return nil
	}
	members := make([]*ha.State, 0, len(ids))
	for _, id := range ids {
		s, err := m.haClient.GetState(id)
		if err != nil || s == nil {
			m.logger.Debug("Could not read a group member; the group's report decides the hold check",
				zap.String("room", room.HueGroup), zap.String("member", id), zap.Error(err))
			return nil
		}
		members = append(members, s)
	}
	return members
}

// luxMembersTally counts the members of a light group that are off the fade path, and how many of
// those the fade cannot explain (luxFadeExplains). A member on the path, or at the commanded
// values within the normal tolerances, agrees however old its report is: a bulb that reached its
// target sends no new report. A member's report time is Home Assistant's last_updated for it.
// Caller must hold luxMu.
func (m *Manager) luxMembersTally(
	room *RoomConfig, st *luxRoomState, members []*ha.State, now time.Time, groupUserChange bool,
) (offPath, unexplained int) {
	for i, s := range members {
		reason := cansChangeReason(room, st, s, now)
		if reason == "" {
			continue
		}
		offPath++
		// An attributed adjustment keeps the modeled range used before member observations.
		useMemberStarts := !groupUserChange && cansReportSource(s) != "home_assistant_user"
		explained := luxGroupMemberFadeExplains(room, st, s, now, useMemberStarts)
		level := zap.DebugLevel
		if !explained {
			unexplained++
			level = zap.InfoLevel
		}
		m.logger.Log(level, "Off-path group member in lux hold check",
			zap.String("room", room.HueGroup), zap.Int("member_index", i),
			zap.String("reason", reason), zap.Bool("fade_explains_report", explained),
			zap.String("state", s.State), zap.Time("last_updated", s.LastUpdated),
			zap.Any("brightness", s.Attributes["brightness"]),
			zap.Any("color_mode", s.Attributes["color_mode"]),
			zap.Any("kelvin", s.Attributes["color_temp_kelvin"]))
	}
	return offPath, unexplained
}

// luxGroupMemberFadeExplains also accepts levels retained from the group's preceding off command.
// If the only prior command is an adopted level, the plugin has no earlier fade to compare.
// An on report without user attribution from during that first fade is ambiguous too.
// The existing wait-and-resend check handles both cases.
// arrived is the caller's clock.Now() so the time comparison uses the same clock as the command.
// Caller must hold luxMu.
func luxGroupMemberFadeExplains(room *RoomConfig, st *luxRoomState, s *ha.State, arrived time.Time, useMemberStarts bool) bool {
	reportAt := s.LastUpdated
	if reportAt.IsZero() {
		reportAt = arrived
	}
	if luxFadeExplains(room, st, s, reportAt, useMemberStarts) {
		return true
	}
	if useMemberStarts && s.State == "on" && reportAt.Before(luxFadeEnd(st.cmd)) &&
		len(st.earlier) == 1 && st.previous != nil && st.previous.on && st.previous.transition == 0 {
		return true
	}
	return arrived.Before(luxLateReportEnd(st.cmd)) && st.cmd.on && !st.cmd.fromOn &&
		st.previous != nil && !st.previous.on && st.previous.fromOn &&
		withinFades([]*luxCommand{st.previous}, s, room.LuxControl.HasColorTemp(), useMemberStarts)
}

// luxFadeExplains reports whether an off-path reading of the cans, whose report arrived at the
// given time, could be a late report of the plugin's own fade. It could when the light is on, lies
// within the range the fades pass through (lateReportFades), and the report arrived before the
// late-report window ended. The range covers every earlier fade whose own late-report window was
// still open when the report arrived, so a late report of an earlier step of a slew-limited ramp
// is explained. A report from before the latest command cannot describe that command's result, so
// it is explained too. Arrival time is used only to close the window:
// within it, a late report can show any level the fade passed through, so a recent arrival does
// not make a reading fresh. A light that reads off is never explained: a check is only started
// for a light that reads on, and a person may turn it off while the check waits.
// Caller must hold luxMu.
func luxFadeExplains(room *RoomConfig, st *luxRoomState, s *ha.State, arrived time.Time, useMemberStarts bool) bool {
	if s.State != "on" {
		return false
	}
	if arrived.Before(st.cmd.at) {
		return true
	}
	return arrived.Before(luxLateReportEnd(st.cmd)) &&
		withinFades(lateReportFades(st, arrived), s, room.LuxControl.HasColorTemp(), useMemberStarts)
}

// lateReportFades returns the fades a report that arrived at the given time could describe: the
// running fades (runningFades), and every earlier fade whose late-report window was still open
// when the report arrived. The latest command is first. An earlier command with no transition
// (such as the state adopted after a restart) is left out: the light passed through no levels on
// the way to it, and the next fade starts from its level.
// Caller must hold luxMu.
func lateReportFades(st *luxRoomState, arrived time.Time) []*luxCommand {
	cmds := runningFades(st.cmd, st.previous)
	for _, c := range st.earlier {
		if c.transition > 0 && arrived.Before(luxLateReportEnd(c)) && !slices.Contains(cmds, c) {
			cmds = append(cmds, c)
		}
	}
	return cmds
}

// resendLuxCommand sends the current command's targets once more, stamped now with a short
// transition that starts from the light's reported level s. It is used instead of a hold when a
// reading the fade could explain is still off the path at the end of the late-report window. The
// bridge then reports the lights again. The new command is marked as resent, so the same mismatch
// after it holds the room.
// Caller must hold luxMu; it is released here. If the send fails, the room is held as before.
func (m *Manager) resendLuxCommand(
	room *RoomConfig, st *luxRoomState, s *ha.State, members []*ha.State, reason string, now time.Time, fields []zap.Field,
) {
	cmd := st.cmd
	resend := &luxCommand{at: now, transition: maxReturnHomeTransition * time.Second, on: true,
		pct: cmd.pct, kelvin: cmd.kelvin, followerKelvin: cmd.followerKelvin, fromOn: true, fromPct: cmd.pct,
		resent: true, memberStarts: members}
	if b, ok := numberAttr(s.Attributes, "brightness"); ok {
		resend.fromPct = b / 255 * 100
	}
	if k, ok := numberAttr(s.Attributes, "color_temp_kelvin"); ok && k > 0 && cmd.kelvin != 0 {
		resend.fromKelvin = int(k)
	}
	// Recorded before the send, as for a stabilizing command, so the reports it causes are
	// compared with it.
	st.pushLuxCommand(resend, now)
	m.luxMu.Unlock()
	m.logger.Info("Cans still off the fade path after the late-report window; sending the command again instead of holding",
		zap.String("room", room.HueGroup),
		zap.String("reason", reason),
		zap.String("command", describeLuxCommand(resend)))
	if err := m.sendLuxCommand(room, resend); err != nil {
		action, _ := m.evaluateConditions(room)
		var start *luxNudgeStart
		m.luxMu.Lock()
		held := !st.held && st.cmd == resend
		if held {
			start = m.enterLuxHold(room, st, now, reason, "cans", cmd, s, action, fields...)
		}
		m.luxMu.Unlock()
		m.logger.Error("Failed to send the command again", zap.String("room", room.HueGroup), zap.Error(err))
		if held {
			m.logger.Info("Uncorrelated cans change detected; holding room",
				zap.String("room", room.HueGroup),
				zap.String("entity_id", s.EntityID),
				zap.String("reason", reason),
				zap.String("report_source", cansReportSource(s)),
				zap.Time("report_received_at", now),
				zap.Time("report_last_updated", s.LastUpdated),
				zap.Time("command_at", resend.at),
				zap.Time("transition_end", luxFadeEnd(resend)),
				zap.String("command_service", luxCommandService(resend)),
				zap.String("correlation_decision", "accepted after command resend failed"))
			m.setLuxHoldHelper(room, true)
			if start != nil {
				start.event.Log(m.logger)
			}
		}
		return
	}
	m.luxDriveFollowers(room, st, resend)
}

// luxFadeEnd is when the command's transition ends.
func luxFadeEnd(cmd *luxCommand) time.Time { return cmd.at.Add(cmd.transition) }

// luxLateReportEnd is when the late-report window of the command's fade ends: after it, a report
// cannot be a late one from that fade.
func luxLateReportEnd(cmd *luxCommand) time.Time { return luxFadeEnd(cmd).Add(luxLateReportWindow) }

// luxFadeSettled reports whether the latest command's transition, plus luxFadeSettleMargin, has ended.
func luxFadeSettled(cmd *luxCommand, now time.Time) bool {
	return !now.Before(cmd.at.Add(cmd.transition + luxFadeSettleMargin))
}

// runningFades returns the latest command, and the previous one when the latest was sent before
// the previous fade ended, since overlapping fades blend on the light.
func runningFades(cmd, previous *luxCommand) []*luxCommand {
	cmds := []*luxCommand{cmd}
	if p := previous; p != nil && cmd.at.Before(p.at.Add(p.transition)) {
		cmds = append(cmds, p)
	}
	return cmds
}

// withinRunningFades reports whether a report lies within the range of brightness, and of color
// temperature, that the running fades (runningFades) pass through, with the normal tolerance.
// Caller must hold luxMu.
func withinRunningFades(cmd, previous *luxCommand, s *ha.State, colorTemp bool) bool {
	return withinFades(runningFades(cmd, previous), s, colorTemp, false)
}

// withinFades reports whether a report lies within the range of brightness, and of color
// temperature, that the given fades pass through, with the normal tolerance. The range runs from
// each fade's start to its target. The latest command comes first. When its starting color
// temperature is unknown (the light was off when it began), the color it passed through is
// unknown too, so color does not narrow the range. An earlier command's unknown starting
// temperature is simply excluded from the range endpoints. A report outside the range is far off
// every fade, so it is not a light lagging a fade or a late report of one.
func withinFades(cmds []*luxCommand, s *ha.State, colorTemp, useMemberStarts bool) bool {
	cmd := cmds[0]
	var brightnessEnds, kelvinEnds []float64
	for _, c := range cmds {
		from, to := 0.0, 0.0
		if c.fromOn {
			from = c.fromPct
		}
		if c.on {
			to = c.pct
		}
		brightnessEnds = append(brightnessEnds, from, to)
		for _, v := range []int{c.fromKelvin, c.kelvin} {
			if v != 0 {
				kelvinEnds = append(kelvinEnds, float64(v))
			}
		}
		if !useMemberStarts {
			continue
		}
		for _, start := range c.memberStarts {
			if start.EntityID != s.EntityID || start.State != "on" {
				continue
			}
			if b, ok := numberAttr(start.Attributes, "brightness"); ok {
				brightnessEnds = append(brightnessEnds, b/255*100)
			}
			if k, ok := numberAttr(start.Attributes, "color_temp_kelvin"); ok && k > 0 {
				if _, colored := activeColorMode(start); !colored {
					kelvinEnds = append(kelvinEnds, k)
				}
			}
			break
		}
	}
	if b, ok := numberAttr(s.Attributes, "brightness"); ok &&
		!withinRange(b/255*100, brightnessEnds, manualBrightnessTolerance) {
		return false
	}
	if !colorTemp {
		return true
	}
	if cmd.kelvin != 0 && cmd.fromKelvin == 0 {
		return true // current fade started from an unknown color temperature
	}
	if _, ok := activeColorMode(s); ok {
		return false // a valid color representation is not on a Kelvin fade
	}
	if k, ok := numberAttr(s.Attributes, "color_temp_kelvin"); ok && len(kelvinEnds) > 0 &&
		!withinRange(k, kelvinEnds, manualKelvinTolerance) {
		return false
	}
	return true
}

// withinRange reports whether v lies between the smallest and largest of ends, give or take tolerance.
func withinRange(v float64, ends []float64, tolerance float64) bool {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, e := range ends {
		lo, hi = math.Min(lo, e), math.Max(hi, e)
	}
	return v >= lo-tolerance && v <= hi+tolerance
}

// handleFollowerChange is handleCansChange for a follower light: a report that is not on the
// path of what the plugin last sent it holds the whole room, the moment it arrives. A strip is
// part of its room. Color temperature is compared only for a send_kelvin follower (sendKelvin),
// the only kind the plugin sends one, so its own color is not mistaken for a person's change.
func (m *Manager) handleFollowerChange(room *RoomConfig, newState *ha.State, sendKelvin bool) {
	if newState == nil || m.readOnly || !luxActive(room) {
		return
	}
	if m.config.AllNightLights[newState.EntityID] > 0 && m.allNightLightsActive() {
		return
	}
	if action, _ := m.evaluateConditions(room); action != "on" {
		return
	}
	now := m.clock.Now()

	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	last := st.followers[newState.EntityID]
	if st.held || last == nil {
		m.luxMu.Unlock()
		return
	}
	reason := manualChangeReason(last, newState, sendKelvin, now)
	if reason == "" {
		m.luxMu.Unlock()
		return
	}
	if newState.State == "on" && !luxFadeSettled(last, now) &&
		withinRunningFades(last, st.previousFollowers[newState.EntityID], newState, sendKelvin) {
		m.luxMu.Unlock()
		return
	}
	reason = newState.EntityID + ": " + reason
	fields := []zap.Field{zap.String("trigger_entity", newState.EntityID), zap.Float64("trigger_commanded_pct", last.pct)}
	if b, ok := numberAttr(newState.Attributes, "brightness"); ok && newState.State == "on" {
		fields = append(fields, zap.Float64("trigger_actual_pct", b/255*100))
	}
	start := m.enterLuxHold(room, st, now, reason, "follower", st.cmd, nil, "", fields...)
	m.luxMu.Unlock()
	m.logger.Info("Manual change to follower light detected; holding room",
		zap.String("entity_id", newState.EntityID),
		zap.String("room", room.HueGroup),
		zap.String("reason", reason))
	m.setLuxHoldHelper(room, true)
	go m.readLuxNudgeStart(room, start)
}

// luxDriveFollowers sets each follower light from the cans command: floor + gain * cans percent,
// raised to the brightness its cct_curve needs for the cans' color temperature and capped at the
// brightest setting that is not cooler than it, or off when the cans are off. A send_kelvin follower
// also gets the cans command's followerKelvin. The minimum-step rules compare against the follower's
// own last command, so a strip is not told to move on every tick.
// In log_only and READ_ONLY mode the command is recorded and not sent.
func (m *Manager) luxDriveFollowers(room *RoomConfig, st *luxRoomState, cans *luxCommand) {
	send := luxActive(room) && !m.readOnly
	for _, f := range room.LuxControl.FollowerLights {
		if m.config.AllNightLights[f.Entity] > 0 && m.allNightLightsActive() {
			continue
		}
		next := &luxCommand{at: cans.at, transition: cans.transition, on: cans.on}
		if cans.on {
			next.pct = f.followerPct(cans.pct)
			next.cansPct, next.cansKelvin = cans.pct, cans.kelvin
			next.cctFloorPct = f.cctFloorPct(cans.kelvin)
			next.cctCeilingPct = f.cctCeilingPct(cans.kelvin)
			next.pct = math.Min(math.Round(next.cctCeilingPct), math.Max(next.pct, math.Round(next.cctFloorPct)))
			next.estimatedKelvin = f.estimateKelvin(next.pct)
			if f.SendKelvin {
				next.kelvin = cans.followerKelvin
			}
		}
		m.luxMu.Lock()
		prev := st.followers[f.Entity]
		m.luxMu.Unlock()
		if prev == nil {
			if pct, on := m.luxLightLevel(f.Entity); on {
				next.fromOn, next.fromPct = true, pct
			}
		} else if prev.on {
			next.fromOn = true
			next.fromPct, next.fromKelvin = prev.levelAt(cans.at)
			if next.kelvin == 0 {
				next.fromKelvin = 0
			}
		}
		if !next.fromOn {
			next.transition = maxReturnHomeTransition * time.Second // a dark strip lights up quickly
		}
		if prev != nil && prev.on == next.on &&
			(!next.on || (math.Abs(prev.pct-next.pct) < minBrightnessDelta && abs(prev.kelvin-next.kelvin) < minKelvinDelta)) {
			continue
		}
		// Record before sending: some lights report the new level while the service call is still
		// in flight. Compared with the old command, that report looks like a manual change.
		m.luxMu.Lock()
		if st.christmasOwns { // the room's Christmas scene took the lights meanwhile
			m.luxMu.Unlock()
			return
		}
		oldPrevious := st.previousFollowers[f.Entity]
		st.previousFollowers[f.Entity] = prev
		st.followers[f.Entity] = next
		m.luxMu.Unlock()
		if send {
			if err := m.sendFollowerCommand(room, f.Entity, next); err != nil {
				m.logger.Warn("Lux control follower command failed",
					zap.String("room", room.HueGroup), zap.String("entity_id", f.Entity), zap.Error(err))
				m.luxMu.Lock()
				if st.followers[f.Entity] == next { // nothing replaced it meanwhile
					st.followers[f.Entity] = prev
					st.previousFollowers[f.Entity] = oldPrevious
				}
				m.luxMu.Unlock()
				continue
			}
		}
	}
}

// luxLightLevel returns the light's brightness percent, and whether Home Assistant shows it on.
// A strip already lit after a restart keeps the cans' long transition instead of popping, and
// its fade starts from that brightness (100% when the report has none).
func (m *Manager) luxLightLevel(entity string) (float64, bool) {
	s, err := m.haClient.GetState(entity)
	if err != nil || s == nil || s.State != "on" {
		return 0, false
	}
	if b, ok := numberAttr(s.Attributes, "brightness"); ok {
		return b / 255 * 100, true
	}
	return 100, true
}

// sendFollowerCommand sends a follower light a light.turn_on (brightness, and color temperature for a
// send_kelvin follower) or light.turn_off.
func (m *Manager) sendFollowerCommand(room *RoomConfig, entity string, cmd *luxCommand) error {
	if m.darkButAwake(room) || (m.config.AllNightLights[entity] > 0 && m.allNightLightsActive()) {
		return nil
	}
	data := map[string]interface{}{
		"entity_id":  entity,
		"transition": cmd.transition.Seconds(),
	}
	service := "turn_off"
	if cmd.on {
		service = "turn_on"
		data["brightness_pct"] = int(cmd.pct)
		if cmd.kelvin != 0 {
			data["color_temp_kelvin"] = cmd.kelvin
		}
	}
	m.logger.Info("Lux control sending follower command",
		zap.String("room", room.HueGroup),
		zap.String("entity_id", entity),
		zap.String("service", service),
		zap.Any("data", data),
		zap.Float64("cans_pct", cmd.cansPct),
		zap.Int("target_kelvin", cmd.cansKelvin),
		zap.Float64("cct_floor_pct", cmd.cctFloorPct),
		zap.Float64("cct_ceiling_pct", cmd.cctCeilingPct),
		zap.Int("estimated_kelvin", cmd.estimatedKelvin))
	ctx, err := m.luxCommandContext(room)
	if err != nil {
		return err
	}
	return m.haClient.CallService(ctx, "light", service, data)
}

// followerStates returns each follower's last commanded percent (0 when off) and hold for shadow state.
func (m *Manager) followerStates(room *RoomConfig) map[string]shadowstate.FollowerState {
	if len(room.LuxControl.FollowerLights) == 0 {
		return nil
	}
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	st := m.luxRoom(room.HueGroup)
	out := make(map[string]shadowstate.FollowerState, len(room.LuxControl.FollowerLights))
	for _, f := range room.LuxControl.FollowerLights {
		fs := shadowstate.FollowerState{}
		if c := st.followers[f.Entity]; c != nil && c.on {
			fs.Pct = c.pct
			fs.CansPct = c.cansPct
			fs.TargetKelvin = c.cansKelvin
			fs.CCTFloorPct = c.cctFloorPct
			// CCTCeilingPct needs an explicit guard: cctCeilingPct returns 100 (not 0) when there
			// is no curve, and 100 is non-zero so omitempty would not suppress it.
			if len(f.CCTCurve) > 0 {
				fs.CCTCeilingPct = c.cctCeilingPct
			}
			fs.EstimatedKelvin = c.estimatedKelvin
			fs.Kelvin = c.kelvin
		}
		out[f.Entity] = fs
	}
	return out
}

// manualChangeReason compares a light's report, received at now, with the last command. It
// returns "" when the report is on the command's fade path. That path runs from where the fade
// was fadeReportLag ago (reports can be late) to the commanded value. A report may sit up to
// the small reverse tolerance behind that path, or up to the normal tolerance past the target.
// Anything else is a person. Reports are never ignored because a fade is running.
//
// One gap remains: when the light was off, its starting color temperature is unknown, so color
// temperature is not compared until that turn-on fade (maxReturnHomeTransition) has ended.
// Brightness is compared throughout.
func manualChangeReason(cmd *luxCommand, s *ha.State, colorTemp bool, now time.Time) string {
	// A report sent just before the command can arrive just after it.
	early := now.Before(cmd.at.Add(fadeReportLag))
	behindPct, behindKelvin := cmd.levelAt(now.Add(-fadeReportLag))
	switch s.State {
	case "on":
		if !cmd.on {
			if early && cmd.fromOn {
				return ""
			}
			return "cans turned on outside the lighting command"
		}
		if b, ok := numberAttr(s.Attributes, "brightness"); ok {
			pct := b / 255 * 100
			if !onFadePath(pct, behindPct, cmd.pct, manualReverseBrightnessTolerance, manualBrightnessTolerance) {
				return fmt.Sprintf("brightness %.0f%% differs from commanded %.0f%%", pct, cmd.pct)
			}
		}
		if !colorTemp {
			return ""
		}
		if cmd.fromKelvin == 0 && now.Before(cmd.at.Add(cmd.transition+fadeReportLag)) {
			return "" // turn-on fade from an unknown color temperature
		}
		if mode, ok := activeColorMode(s); ok {
			return fmt.Sprintf("color mode %s differs from commanded Kelvin white", mode)
		}
		if k, ok := numberAttr(s.Attributes, "color_temp_kelvin"); ok {
			if !onFadePath(k, float64(behindKelvin), float64(cmd.kelvin),
				manualReverseKelvinTolerance, manualKelvinTolerance) {
				return fmt.Sprintf("color %.0fK differs from commanded %dK", k, cmd.kelvin)
			}
		}
	case "off":
		if cmd.on {
			if early && !cmd.fromOn {
				return ""
			}
			return "cans turned off outside the lighting command"
		}
	}
	return ""
}

// activeColorMode returns a non-Kelvin mode only when its active color attribute is valid.
// Hue reports XY and HS scenes this way; missing or stale attributes are not evidence of color.
func activeColorMode(s *ha.State) (string, bool) {
	mode, _ := s.Attributes["color_mode"].(string)
	switch mode {
	case "xy":
		_, ok := twoFloats(s.Attributes["xy_color"])
		return mode, ok
	case "hs":
		_, ok := twoFloats(s.Attributes["hs_color"])
		return mode, ok
	default:
		return "", false
	}
}

// onFadePath reports whether v lies between behind (where the fade may still be) and target.
// It allows reverse past behind, against the fade's direction, and tolerance past target.
// Note: lo = min(behind-reverse, target-tolerance). During a down-fade, the binding lower bound is
// usually target-tolerance. So any value from target-tolerance up to the starting level counts as on
// the path. Example: start 100%, target 75%: a turn-down to 85% is not caught until the next tick.
func onFadePath(v, behind, target, reverse, tolerance float64) bool {
	lo := math.Min(behind-reverse, target-tolerance)
	hi := math.Max(behind+reverse, target+tolerance)
	return v >= lo && v <= hi
}

func numberAttr(attrs map[string]interface{}, key string) (float64, bool) {
	switch v := attrs[key].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	}
	return 0, false
}

// luxHeld reports whether the room is held after a manual change.
func (m *Manager) luxHeld(room *RoomConfig) bool {
	if !luxActive(room) {
		return false
	}
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	return m.luxRoom(room.HueGroup).held
}

// clearLuxHold ends the hold on one room and forgets the last command, so the next tick sends fresh values.
func (m *Manager) clearLuxHold(room *RoomConfig, reason string) {
	if !luxManaged(room) {
		return
	}
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	wasHeld := st.held
	var ended nudge.Event
	var restored *luxNudgeStart
	if wasHeld && st.nudge != nil {
		ended = st.nudge.end(room, reason, m.clock.Now(), st.nudgeTarget)
		if reason != "room not on at startup" {
			restored = st.nudge.restoring
		}
		st.nudge = nil
	}
	st.held, st.heldReason, st.heldSince = false, "", time.Time{}
	// The person had the lights, so the room's Christmas scene is recalled again.
	st.christmasScene, st.christmasOwns = "", false
	st.cancelHoldCheck()
	if st.handoffTimer != nil {
		st.handoffTimer.Stop()
		st.handoffTimer = nil
	}
	st.skippedReport = nil
	if reason != "reset" {
		st.earlier = nil
	} else if st.cmd != nil && st.cmd.transition > 0 && m.clock.Now().Before(luxLateReportEnd(st.cmd)) {
		st.earlier = append([]*luxCommand{st.cmd}, st.earlier...)
	}
	st.cmd = nil
	st.previous = nil
	st.followers = map[string]*luxCommand{}
	st.previousFollowers = map[string]*luxCommand{}
	m.luxMu.Unlock()
	if wasHeld {
		m.logger.Info("Clearing manual hold",
			zap.String("room", room.HueGroup),
			zap.String("reason", reason))
		m.setLuxHoldHelper(room, false)
		if ended.ID != "" {
			ended.Log(m.logger)
		}
		if restored != nil {
			restored.event.Log(m.logger)
		}
	}
}

// clearAllLuxHolds ends every hold. Used when everyone is asleep or the house is empty.
func (m *Manager) clearAllLuxHolds(reason string) {
	for i := range m.config.Rooms {
		m.clearLuxHold(&m.config.Rooms[i], reason)
	}
}

// beginChristmasHandoff hands the room's cans and followers to its Christmas scene, just before the
// scene is recalled. It cancels lux writes that wait in a service retry and refuses new ones
// (luxCommandContext), so none can land after the recall. It forgets the last command, or the
// scene's own light reports would look like a manual change.
func (m *Manager) beginChristmasHandoff(room *RoomConfig, scene string) uint64 {
	m.luxMu.Lock()
	st := m.luxRoom(room.HueGroup)
	st.christmasScene, st.christmasOwns = scene, true
	st.christmasAttempt++
	attempt := st.christmasAttempt
	if st.sendCancel != nil {
		st.sendCancel()
		st.sendCtx, st.sendCancel = nil, nil
	}
	m.luxMu.Unlock()
	m.forgetLuxCommand(room)
	return attempt
}

// endChristmasHandoff gives the room back to the lux curve after the recall of its Christmas scene
// failed or was canceled. A newer attempt can already own the same scene.
func (m *Manager) endChristmasHandoff(room *RoomConfig, attempt uint64) {
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	if st := m.luxRoom(room.HueGroup); st.christmasAttempt == attempt && st.christmasOwns {
		st.christmasOwns = false
		st.christmasRetryAt = m.clock.Now().Add(10 * time.Minute)
	}
}

// christmasSceneState reads whether the room's own Christmas scene applies (roomChristmasScene) and
// compares it with the last recall. owns: the plugin recalled that scene, or is recalling it now, so
// the lux curve leaves the room to it. due: the scene applies, but the plugin has not tried to
// recall it or the retry delay has elapsed. A scene that
// no longer applies gives the room back to the curve.
func (m *Manager) christmasSceneState(room *RoomConfig, dayPhase string) (owns, due bool) {
	scene, applies := m.roomChristmasScene(room, dayPhase)
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	st := m.luxRoom(room.HueGroup)
	switch {
	case !applies:
		st.christmasScene, st.christmasOwns = "", false
		return false, false
	case st.christmasScene != scene:
		return false, true
	}
	return st.christmasOwns, !st.christmasOwns && !m.clock.Now().Before(st.christmasRetryAt)
}

// forgetLuxCommand drops the remembered command, so the next tick sends fresh values.
// Used when another controller (Hue Sync) or the room's Christmas scene has the lights.
func (m *Manager) forgetLuxCommand(room *RoomConfig) {
	if !luxManaged(room) {
		return
	}
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	st := m.luxRoom(room.HueGroup)
	st.cancelHoldCheck()
	if st.handoffTimer != nil {
		st.handoffTimer.Stop()
		st.handoffTimer = nil
	}
	st.skippedReport = nil
	st.cmd = nil
	st.previous = nil
	st.earlier = nil
	st.followers = map[string]*luxCommand{}
	st.previousFollowers = map[string]*luxCommand{}
}

// noteLuxRoomOff records that the plugin turned the room off, so the cans going dark
// is not mistaken for a manual change.
func (m *Manager) noteLuxRoomOff(room *RoomConfig) {
	if !luxManaged(room) {
		return
	}
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	st := m.luxRoom(room.HueGroup)
	st.cancelHoldCheck()
	now := m.clock.Now()
	off := &luxCommand{at: now, on: false, transition: 0}
	if st.cmd != nil && st.cmd.on {
		off.fromOn = true
		off.fromPct, off.fromKelvin = st.cmd.levelAt(now)
	}
	st.cmd = off
	st.previous = nil
	st.earlier = nil
	for _, f := range room.LuxControl.FollowerLights {
		st.followers[f.Entity] = &luxCommand{at: m.clock.Now(), on: false, transition: 0}
	}
}

// publishTVRoomTargetLux shares the TV room's target lux with the TV plugin. The value is rounded to
// 0.1 lux, so subscribers hear about real changes, not float noise.
func (m *Manager) publishTVRoomTargetLux(lux float64) {
	if err := m.stateManager.SetNumber("tvRoomTargetLux", math.Round(lux*10)/10); err != nil {
		m.logger.Warn("Failed to publish tvRoomTargetLux", zap.Error(err))
	}
}

// publishTVRoomBrightnessPct shares the TV room curve's post-ambient, calibrated output.
func (m *Manager) publishTVRoomBrightnessPct(pct float64) {
	if err := m.stateManager.SetNumber("tvRoomBrightnessPct", pct); err != nil {
		m.logger.Warn("Failed to publish tvRoomBrightnessPct", zap.Error(err))
	}
}
