package tv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"homeautomation/internal/bravia"
	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// TV and Hue Sync box brightness follow the TV room's calibrated Hue output (see
// docs/flows/TV_BRIGHTNESS.md). The numeric percentages are not equivalent: Hue Sync receives the
// room percentage as its baseline, while Bravia uses a separately calibrated perceptual mapping.
const (
	// SyncBoxBrightnessEntity is the Hue Sync box brightness (1-100).
	SyncBoxBrightnessEntity = "number.sync_box_brightness"

	// BraviaDarkHueSyncPct is the visually calibrated dark endpoint: Hue Sync at 24% is paired
	// with Bravia brightness 0. Bravia still emits visible panel light at 0, while Hue at 0% does not.
	BraviaDarkHueSyncPct = 24.0

	// Boosted inputs set the picture to the TV's maximum. The light behind the TV gets
	// syncBoxInputBoost points above the room, up to syncBoxInputBoostCeiling: full output there is
	// too bright next to the picture.
	syncBoxInputBoost        = 30.0
	syncBoxInputBoostCeiling = 80.0

	// syncBoxMinStep is the smallest sync box change worth a command, in percentage points.
	syncBoxMinStep = 2

	// syncBoxManualTolerance absorbs rounding in the sync box's reported value.
	syncBoxManualTolerance = 1

	// BrightnessPowerOnDelay is how long to wait after the TV turns on. The Bravia API answers
	// "not power-on" for a few seconds while the panel starts. An input change waits as long before
	// its second apply, because the TV loads the new source's picture preset during that time.
	BrightnessPowerOnDelay = 10 * time.Second

	// braviaCallTimeout bounds one read-then-write against the TV.
	braviaCallTimeout = 25 * time.Second

	// brightnessMismatchRecoveryDelay preserves a possibly intentional picture adjustment before
	// calculated control resumes. Bravia reports values but not who or what changed them.
	brightnessMismatchRecoveryDelay = 2 * time.Minute
)

// PictureClient reads and sets the TV's picture brightness. *bravia.Client implements it.
type PictureClient interface {
	GetBrightness(ctx context.Context) (bravia.Setting, error)
	SetBrightness(ctx context.Context, value int) error
}

// deviceBrightness is what the plugin knows about one device's brightness.
type deviceBrightness struct {
	held         bool
	heldReason   string
	holdEvidence string
	// heldAt records when the hold started. Only the TV path checks the recovery timer;
	// for the sync box the hold is session-long and heldAt is set but never read.
	heldAt time.Time
	// last is the value the plugin last sent, or the value it found and accepted. A different
	// reading later means a person changed it. Nil means unknown (after start or power-on).
	last *int
	// observed values keep held shadow state from presenting a default zero as a fresh read.
	current     int
	goal        int
	hasObserved bool
	observedAt  time.Time
}

// brightnessControl holds the TV and sync box brightness state. mu serializes every apply, so the
// TV never gets two overlapping read-then-write sequences.
type brightnessControl struct {
	mu                    sync.Mutex
	client                PictureClient
	powerOnDelay          time.Duration
	mismatchRecoveryDelay time.Duration
	// powerOnGen is incremented each time the TV turns on, so a delayed goroutine from a prior
	// power-on cycle can detect that it has been superseded and exit without clearing state.
	powerOnGen uint64
	// inputGen is incremented on each input change, so only the latest change's delayed apply runs.
	inputGen uint64
	// powerSessionVerified is true only after this process observes an off-to-on edge. An initial
	// HA "on" snapshot may be stale and cannot establish that brightness readings share a session.
	powerSessionVerified bool
	// startupReady gates every automatic trigger until the current power session's delay ends.
	startupReady bool
	tv           deviceBrightness
	syncBox      deviceBrightness
}

// SetPictureClient enables TV brightness control. Without it, only the sync box follows the target.
func (m *Manager) SetPictureClient(c PictureClient) {
	m.bright.mu.Lock()
	defer m.bright.mu.Unlock()
	m.bright.client = c
}

// SetBrightnessPowerOnDelay sets how long to wait after the TV turns on before setting brightness.
func (m *Manager) SetBrightnessPowerOnDelay(d time.Duration) {
	m.bright.mu.Lock()
	defer m.bright.mu.Unlock()
	m.bright.powerOnDelay = d
}

// SetBrightnessMismatchRecoveryDelay sets the grace period for an unattributed TV mismatch.
func (m *Manager) SetBrightnessMismatchRecoveryDelay(d time.Duration) {
	m.bright.mu.Lock()
	defer m.bright.mu.Unlock()
	m.bright.mismatchRecoveryDelay = d
}

// handleRoomBrightnessChange runs after lighting publishes a new curve output. At that point its
// target lux has also been published. State handlers run on the publisher's goroutine, so the slow
// TV call runs on its own.
func (m *Manager) handleRoomBrightnessChange(_ string, _, _ interface{}) {
	go m.applyBrightness("target_lux")
}

func (m *Manager) handleSyncBoxLightSyncChange(_ string, _, newState *ha.State) {
	if newState != nil && newState.State == "on" {
		go m.applyBrightness("sync_active")
	}
}

// brightnessOnPowerOn applies both devices after the panel has had time to start. The off
// transition has already cleared the prior session's holds and remembered values.
//
// If the TV turns off and on again within the power-on delay, two goroutines are outstanding.
// powerOnGen lets the earlier goroutine detect it has been superseded and exit without clearing
// the state that the later goroutine (and any intervening lux handler) may have already set.
func (m *Manager) brightnessOnPowerOn(powerSessionVerified bool) {
	m.bright.mu.Lock()
	delay := m.bright.powerOnDelay
	m.bright.powerOnGen++
	m.bright.powerSessionVerified = powerSessionVerified
	m.bright.startupReady = false
	gen := m.bright.powerOnGen
	m.bright.mu.Unlock()
	go func() {
		if delay > 0 {
			m.sleepFunc(delay)
		}
		m.bright.mu.Lock()
		defer m.bright.mu.Unlock()
		if m.bright.powerOnGen != gen {
			return // superseded by a later power-on
		}
		m.bright.startupReady = true
		m.applyBrightnessLocked("tv_power_on")
	}()
}

// brightnessOnInputChange applies the new input's target now, and again after the TV has settled.
// The TV can load another picture preset when its source changes. That is not a viewer's choice, so
// both applies first forget the TV's remembered value and hold. The sync box has no such presets.
func (m *Manager) brightnessOnInputChange() {
	m.bright.mu.Lock()
	delay := m.bright.powerOnDelay
	m.bright.inputGen++
	inputGen, powerGen := m.bright.inputGen, m.bright.powerOnGen
	m.bright.tv = deviceBrightness{}
	m.applyBrightnessLocked("hdmi_input")
	m.bright.mu.Unlock()

	if delay > 0 {
		m.sleepFunc(delay)
	}
	m.bright.mu.Lock()
	defer m.bright.mu.Unlock()
	if m.ctx.Err() != nil || m.bright.inputGen != inputGen || m.bright.powerOnGen != powerGen {
		return // stopped, or superseded by a later input or power change
	}
	m.bright.tv = deviceBrightness{}
	m.applyBrightnessLocked("hdmi_input")
}

// brightnessOnPowerOff ends the current brightness session immediately. Incrementing powerOnGen
// also invalidates a delayed apply from a prior on transition.
func (m *Manager) brightnessOnPowerOff(powerState string) {
	m.bright.mu.Lock()
	defer m.bright.mu.Unlock()
	m.bright.powerOnGen++
	m.bright.powerSessionVerified = false
	m.bright.startupReady = false
	m.bright.tv = deviceBrightness{}
	m.bright.syncBox = deviceBrightness{}
	m.shadowTracker.UpdateBrightness(shadowstate.TVBrightnessState{
		Trigger:              "tv_power_off",
		SessionGeneration:    m.bright.powerOnGen,
		PowerState:           powerState,
		PowerSessionVerified: false,
		Decision:             "TV off; brightness session cleared",
		TV:                   shadowstate.DeviceBrightnessState{Decision: "session cleared"},
		SyncBox:              shadowstate.DeviceBrightnessState{Decision: "session cleared"},
		LastUpdate:           m.timeNow(),
	})
	m.logger.Debug("TV brightness session cleared",
		zap.Uint64("session_generation", m.bright.powerOnGen), zap.String("power_state", powerState))
}

// ReconcileBrightnessAfterReconnect restores a missed power transition or reapplies the current input.
func (m *Manager) ReconcileBrightnessAfterReconnect() {
	m.tvPowerUpdateMu.Lock()
	power, err := m.haClient.GetState(TVRemoteEntity)
	if err != nil || power == nil {
		m.tvPowerUpdateMu.Unlock()
		return
	}
	on := tvPowerStateIsOn(power.State)
	m.tvRemoteMu.RLock()
	unchanged := m.tvRemoteStateSeen && m.tvRemoteOn == on
	m.tvRemoteMu.RUnlock()
	if !unchanged {
		m.updateTVPower(TVRemoteEntity, power)
	}
	m.tvPowerUpdateMu.Unlock()
	if unchanged && on {
		m.applyBrightness("ha_reconnect")
	}
}

// applyBrightness sets the TV and sync box brightness for the current target.
func (m *Manager) applyBrightness(trigger string) {
	m.bright.mu.Lock()
	defer m.bright.mu.Unlock()
	m.applyBrightnessLocked(trigger)
}

// applyBrightnessLocked does the work of applyBrightness. Caller holds m.bright.mu.
func (m *Manager) applyBrightnessLocked(trigger string) {
	m.tvRemoteMu.RLock()
	on := m.tvRemoteOn
	powerState := m.tvRemoteRawState
	m.tvRemoteMu.RUnlock()
	rec := shadowstate.TVBrightnessState{
		Trigger: trigger, SessionGeneration: m.bright.powerOnGen, PowerState: powerState,
		PowerSessionVerified: m.bright.powerSessionVerified, StartupReady: m.bright.startupReady,
	}
	defer func() {
		rec.LastUpdate = m.timeNow()
		m.shadowTracker.UpdateBrightness(rec)
		m.logger.Debug("TV brightness decision",
			zap.String("trigger", trigger),
			zap.Float64("target_lux", rec.TargetLux),
			zap.String("decision", rec.Decision),
			zap.String("tv", rec.TV.Decision),
			zap.String("sync_box", rec.SyncBox.Decision))
	}()

	if !on {
		rec.Decision = "TV off"
		return
	}
	if !m.bright.startupReady {
		rec.Decision = "waiting for TV startup readiness"
		return
	}
	lux, err := m.stateManager.GetNumber("tvRoomTargetLux")
	if err != nil || lux <= 0 {
		rec.Decision = "no target lux yet"
		return
	}
	pct, err := m.stateManager.GetNumber("tvRoomBrightnessPct")
	if err != nil {
		rec.Decision = "no curve brightness yet"
		return
	}
	frac := braviaBrightnessFraction(pct)
	input, err := m.haClient.GetState(SyncBoxHDMIInputEntity)
	boosted := err == nil && input != nil && (inputBoostsBrightness(input.State) ||
		(strings.Contains(input.State, "AppleTV") && m.appleTVGame.Load()))
	rec.Boosted = boosted
	rec.TargetLux, rec.Fraction = lux, frac
	rec.Decision = "applied"
	rec.SyncBox = m.applySyncBoxBrightness(syncBoxBrightnessGoal(pct, boosted))
	rec.TV = m.applyTVBrightness(frac, boosted)
}

func inputBoostsBrightness(input string) bool {
	switch strings.ToLower(input) {
	case "nintendoswitch", "nintendo switch", "kaleidascape", "kaleidescape",
		"blu-ray", "blu ray", "bluray", "blu-ray player":
		return true
	default:
		return false
	}
}

// braviaBrightnessFraction maps the actual Hue Sync control output to the Bravia range. The
// endpoints are paired visual criteria; logarithmic interpolation keeps intermediate steps
// perceptual rather than assuming equal device percentages represent equal emitted light.
func braviaBrightnessFraction(hueSyncPct float64) float64 {
	if hueSyncPct <= BraviaDarkHueSyncPct {
		return 0
	}
	f := math.Log(hueSyncPct/BraviaDarkHueSyncPct) / math.Log(100/BraviaDarkHueSyncPct)
	return math.Min(1, f)
}

// applySyncBoxBrightness sets number.sync_box_brightness through Home Assistant.
func (m *Manager) applySyncBoxBrightness(goal int) shadowstate.DeviceBrightnessState {
	dev := &m.bright.syncBox
	out := shadowstate.DeviceBrightnessState{Goal: goal, ReadSource: SyncBoxBrightnessEntity}

	syncState, err := m.haClient.GetState(SyncBoxLightSyncEntity)
	if err != nil || syncState == nil || syncState.State != "on" {
		out.Decision = "sync inactive"
		return out
	}

	st, err := m.haClient.GetState(SyncBoxBrightnessEntity)
	if err != nil || st == nil {
		out.Decision = "sync box brightness unknown"
		return out
	}
	v, perr := strconv.ParseFloat(st.State, 64)
	if perr != nil {
		out.Decision = fmt.Sprintf("sync box brightness is %q", st.State)
		return out
	}
	cur := int(math.Round(v))
	out.Current = cur
	out.Observed = true
	if !dev.held && dev.last != nil && absInt(cur-*dev.last) > syncBoxManualTolerance &&
		cur == dev.current && st.LastChanged.Equal(dev.observedAt) {
		out.Decision = "waiting for sync box brightness report"
		return out
	}
	dev.current, dev.observedAt = cur, st.LastChanged
	return m.decideAndSend(dev, out, cur, syncBoxManualTolerance, syncBoxMinStep, "sync box", func() error {
		return m.haClient.CallService(m.ctx, "number", "set_value", map[string]interface{}{
			"entity_id": SyncBoxBrightnessEntity,
			"value":     goal,
		})
	})
}

func syncBoxBrightnessGoal(pct float64, boosted bool) int {
	if boosted {
		pct = math.Max(pct, math.Min(syncBoxInputBoostCeiling, pct+syncBoxInputBoost))
	}
	return int(math.Max(1, math.Min(100, math.Round(pct))))
}

// applyTVBrightness reads the TV's brightness and range, then sets it.
func (m *Manager) applyTVBrightness(frac float64, boosted bool) shadowstate.DeviceBrightnessState {
	dev := &m.bright.tv
	out := shadowstate.DeviceBrightnessState{ReadSource: "bravia.getPictureQualitySettings"}
	if dev.hasObserved {
		out.Current, out.Goal, out.Observed, out.ObservedAt = dev.current, dev.goal, true, dev.observedAt
		out.ObservationAgeSeconds = math.Max(0, m.timeNow().Sub(dev.observedAt).Seconds())
	}
	if m.bright.client == nil {
		out.Decision = "not configured (BRAVIA_IP or BRAVIA_PSK unset)"
		return out
	}
	ctx, cancel := context.WithTimeout(m.ctx, braviaCallTimeout)
	defer cancel()
	s, err := m.bright.client.GetBrightness(ctx)
	if errors.Is(err, bravia.ErrTurnedOff) {
		dev.last = nil
		out.Decision = "TV screen not ready"
		return out
	}
	if err != nil {
		m.logger.Warn("Failed to read TV brightness", zap.Error(err))
		out.Decision = "read failed: " + err.Error()
		return out
	}
	out.Goal = s.Min + int(math.Round(frac*float64(s.Max-s.Min)))
	if boosted {
		out.Goal = s.Max
	}
	out.Current = s.Current
	out.Observed = true
	out.ObservedAt = m.timeNow()
	out.ObservationAgeSeconds = 0
	dev.current, dev.goal, dev.hasObserved, dev.observedAt = out.Current, out.Goal, true, out.ObservedAt
	goal := out.Goal
	if dev.held {
		if dev.last != nil && s.Current == *dev.last {
			dev.held, dev.heldReason, dev.holdEvidence = false, "", ""
			dev.heldAt = time.Time{}
			m.logger.Info("Brightness mismatch cleared after a matching observation", zap.String("device", "TV"),
				zap.Int("current", s.Current), zap.Uint64("session_generation", m.bright.powerOnGen))
		} else if m.timeNow().Sub(dev.heldAt) < m.bright.mismatchRecoveryDelay {
			out.Held, out.HeldReason, out.HoldEvidence, out.Decision =
				true, dev.heldReason, dev.holdEvidence, "bounded hold: awaiting mismatch recovery"
			return out
		} else {
			m.logger.Info("Brightness mismatch recovery elapsed; resuming calculated control",
				zap.String("device", "TV"), zap.Int("current", s.Current), zap.Int("goal", goal),
				zap.Uint64("session_generation", m.bright.powerOnGen))
			dev.held, dev.heldReason, dev.holdEvidence = false, "", ""
			dev.heldAt = time.Time{}
			dev.last = nil
			out.Decision = "mismatch recovery elapsed"
		}
	}
	if !dev.held && dev.last != nil && s.Current != *dev.last && !m.readOnly {
		lastSet := *dev.last
		// A successful read can still return 0 while the panel is transitioning. Writing the
		// same value is a no-op that confirms picture settings are currently writable without
		// overwriting a real remote or picture-mode choice.
		if err := m.bright.client.SetBrightness(ctx, s.Current); err != nil {
			if errors.Is(err, bravia.ErrTurnedOff) {
				dev.last = nil
				out.Decision = "TV screen not ready"
				out.HoldEvidence = "brightness mismatch rejected by display-off probe"
				m.logger.Debug("TV brightness mismatch ignored while display is not ready",
					zap.Int("current", s.Current), zap.Int("last_set", lastSet),
					zap.Uint64("session_generation", m.bright.powerOnGen))
				return out
			}
			out.Decision = "manual change unconfirmed: " + err.Error()
			out.HoldEvidence = "brightness mismatch; no-op probe failed"
			m.logger.Warn("Could not confirm TV brightness change",
				zap.Int("current", s.Current), zap.Int("last_set", lastSet), zap.Error(err))
			return out
		}
		out.HoldEvidence = "brightness mismatch confirmed; cause unknown; writable display"
	}
	return m.decideAndSend(dev, out, s.Current, 0, 1, "TV", func() error {
		return m.bright.client.SetBrightness(ctx, goal)
	})
}

// decideAndSend applies the shared rules: hold on a manual change, skip small changes, respect
// read-only mode, then send and remember the value.
func (m *Manager) decideAndSend(dev *deviceBrightness, out shadowstate.DeviceBrightnessState, cur, tolerance,
	minStep int, name string, send func() error) shadowstate.DeviceBrightnessState {
	if !dev.held && dev.last != nil && absInt(cur-*dev.last) > tolerance {
		if out.HoldEvidence == "" {
			out.HoldEvidence = "brightness mismatch beyond device tolerance"
		}
		dev.held = true
		dev.heldAt = m.timeNow()
		dev.heldReason = fmt.Sprintf("found %d, last set %d", cur, *dev.last)
		dev.holdEvidence = out.HoldEvidence
		m.tvRemoteMu.RLock()
		powerState := m.tvRemoteRawState
		m.tvRemoteMu.RUnlock()
		m.logger.Info("Brightness mismatch, starting bounded recovery hold",
			zap.String("device", name), zap.Int("current", cur), zap.Int("last_set", *dev.last),
			zap.Uint64("session_generation", m.bright.powerOnGen), zap.String("power_state", powerState),
			zap.String("read_source", out.ReadSource), zap.String("hold_evidence", out.HoldEvidence))
	}
	if dev.held {
		out.Held, out.HeldReason, out.HoldEvidence, out.Decision =
			true, dev.heldReason, dev.holdEvidence, "held: brightness mismatch"
		return out
	}
	if absInt(out.Goal-cur) < minStep {
		if dev.last == nil {
			dev.last = &cur
		}
		out.Decision = "no change"
		return out
	}
	if m.readOnly {
		dev.last = &cur
		out.Decision = fmt.Sprintf("would set %d (read-only)", out.Goal)
		m.logger.Info("READ-ONLY: Would set brightness", zap.String("device", name), zap.Int("value", out.Goal))
		return out
	}
	if err := send(); err != nil {
		if errors.Is(err, bravia.ErrTurnedOff) {
			// The display is off. That is not a fault: the next lux change tries again.
			dev.last = nil
			m.logger.Debug("TV display is off, brightness not set", zap.String("device", name))
			out.Decision = "TV screen not ready"
			return out
		}
		m.logger.Warn("Failed to set brightness", zap.String("device", name), zap.Error(err))
		out.Decision = "send failed: " + err.Error()
		return out
	}
	goal := out.Goal
	dev.last = &goal
	out.Decision = fmt.Sprintf("set %d", goal)
	m.logger.Info("Set brightness from calibrated room curve",
		zap.String("device", name), zap.Int("from", cur), zap.Int("to", goal))
	return out
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
