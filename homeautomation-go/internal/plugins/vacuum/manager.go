// Package vacuum monitors Casper's error sensor and announces
// actionable errors and recovery confirmations via TTS.
//
// The plugin is structured (Manager + YAML config + shadow tracker) so future
// features — scheduling, room sequencing, per-room vacuum/mop parameters,
// service-call triggering — slot in without restructuring.
package vacuum

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/debounce"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/pkg/plugin"

	"go.uber.org/zap"
)

// Default cadence for the background ticker that re-evaluates whether a stale
// error needs to be re-announced. The ticker only fires the announcement if
// (now - lastAnnouncedAt) >= config.Announcement.RepeatInterval, so this can
// be small without spamming.
const defaultRepeatCheckInterval = 1 * time.Minute

// defaultUnavailableDebounceDelay covers typical Casper reboot/network blips
// before treating unavailable/unknown as a real sensor state.
const defaultUnavailableDebounceDelay = 1 * time.Minute

// Manager handles vacuum error announcements.
type Manager struct {
	ctx          context.Context
	haClient     ha.HAClient
	stateManager *state.Manager
	alerter      alert.Alerter
	notifier     notify.Notifier
	logger       *zap.Logger
	readOnly     bool
	timeProvider plugin.TimeProvider

	cfg *Config

	shadowTracker *shadowstate.VacuumTracker
	subHelper     *shadowstate.SubscriptionHelper
	errDebouncer  *debounce.UnavailableDebouncer

	// repeatCheckInterval controls how often the background ticker re-checks
	// for repeat announcements. Tests inject a smaller value via SetRepeatCheckIntervalForTest.
	repeatCheckInterval      time.Duration
	unavailableDebounceDelay time.Duration
	unavailableDebounceClock clock.Clock

	mu                 sync.Mutex
	currentError       string
	currentErrorTarget string
	lastAnnouncedAt    time.Time
	clearClock         clock.Clock
	clearTimer         clock.Timer
	clearGen           uint64
	recoveryPending    bool
	// conditionResolved is set when a resolution condition resolves while the error sensor is nominal. It
	// shows that someone fixed something, even if the last error was one the robot clears by itself.
	conditionResolved bool
	nominalSince      time.Time // when the error sensor last became nominal; zero while an error is active

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewManager constructs a Manager.
//
// timeProvider may be nil (defaults to plugin.RealTimeProvider). cfg must be
// non-nil and already validated by LoadConfig.
func NewManager(
	ctx context.Context,
	haClient ha.HAClient,
	stateManager *state.Manager,
	alerter alert.Alerter,
	notifier notify.Notifier,
	cfg *Config,
	logger *zap.Logger,
	readOnly bool,
	timeProvider plugin.TimeProvider,
	registry *shadowstate.SubscriptionRegistry,
) *Manager {
	if timeProvider == nil {
		timeProvider = plugin.RealTimeProvider{}
	}
	tracker := shadowstate.NewVacuumTracker()
	return &Manager{
		ctx:           ctx,
		haClient:      haClient,
		stateManager:  stateManager,
		alerter:       alerter,
		notifier:      notifier,
		logger:        logger.Named("vacuum"),
		readOnly:      readOnly,
		timeProvider:  timeProvider,
		cfg:           cfg,
		shadowTracker: tracker,
		subHelper: shadowstate.NewSubscriptionHelper(
			haClient,
			stateManager,
			registry,
			tracker,
			"vacuum",
			logger.Named("vacuum"),
		),
		repeatCheckInterval:      defaultRepeatCheckInterval,
		unavailableDebounceDelay: defaultUnavailableDebounceDelay,
		unavailableDebounceClock: clock.NewRealClock(),
		clearClock:               clock.NewRealClock(),
		stopCh:                   make(chan struct{}),
	}
}

// GetShadowState returns the current shadow state snapshot.
func (m *Manager) GetShadowState() *shadowstate.VacuumShadowState {
	return m.shadowTracker.GetState()
}

// Start subscribes to the error sensor, captures initial state, and launches
// the repeat-check goroutine.
func (m *Manager) Start() error {
	m.logger.Info("Starting Vacuum Manager",
		zap.String("error_sensor", m.cfg.Vacuum.ErrorSensorID),
		zap.Duration("repeat_interval", m.cfg.Vacuum.Announcement.RepeatInterval))

	if m.errDebouncer == nil {
		m.errDebouncer = debounce.NewUnavailableDebouncer(
			m.unavailableDebounceDelay,
			m.unavailableDebounceClock,
			m.handleErrorChange,
		)
	}

	if err := m.subHelper.SubscribeToEntity(m.cfg.Vacuum.ErrorSensorID, m.errDebouncer.HandleStateChange); err != nil {
		return fmt.Errorf("subscribe to vacuum error sensor: %w", err)
	}
	// Empty handler: registered solely to capture isAnyoneHome into shadow inputs.
	if err := m.subHelper.SubscribeToState("isAnyoneHome", func(_ string, _, _ interface{}) {}); err != nil {
		return fmt.Errorf("subscribe to isAnyoneHome: %w", err)
	}
	for _, condition := range m.cfg.Vacuum.ClearAnnouncement.ResolutionConditions {
		condition := condition
		if err := m.subHelper.SubscribeToEntity(condition.EntityID, func(_ string, oldState, newState *ha.State) {
			if newState != nil && strings.TrimSpace(newState.State) == condition.ResolvedValue {
				sensor, getErr := m.haClient.GetState(m.cfg.Vacuum.ErrorSensorID)
				if getErr == nil && sensor != nil && strings.TrimSpace(sensor.State) == m.cfg.Vacuum.NoErrorValue {
					if isUnresolved(oldState, condition.ResolvedValue) {
						m.mu.Lock()
						m.conditionResolved = true
						m.mu.Unlock()
					}
					m.scheduleClearVerification()
				}
			}
		}); err != nil {
			return fmt.Errorf("subscribe to vacuum recovery condition %s: %w", condition.EntityID, err)
		}
	}
	m.subHelper.CaptureInitialInputs()

	// Treat the sensor's current state as if we just received it. If the vacuum
	// already has an active error when we start up, announce it.
	if cur, err := m.haClient.GetState(m.cfg.Vacuum.ErrorSensorID); err == nil && cur != nil {
		m.errDebouncer.HandleStateChange(m.cfg.Vacuum.ErrorSensorID, nil, cur)
	} else if err != nil {
		m.logger.Warn("Failed to read initial vacuum error sensor state",
			zap.String("entity", m.cfg.Vacuum.ErrorSensorID),
			zap.Error(err))
	}

	m.wg.Add(1)
	go m.runRepeatLoop()

	m.logger.Info("Vacuum Manager started")
	return nil
}

// Stop tears down subscriptions and stops the repeat goroutine.
func (m *Manager) Stop() {
	m.logger.Info("Stopping Vacuum Manager")
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	if m.errDebouncer != nil {
		m.errDebouncer.Stop()
	}
	m.mu.Lock()
	m.cancelRecoveryLocked()
	m.mu.Unlock()
	m.subHelper.UnsubscribeAll()
	m.wg.Wait()
	m.logger.Info("Vacuum Manager stopped")
}

// Reset clears the cached error so the next sensor change is treated as fresh.
func (m *Manager) Reset() error {
	m.mu.Lock()
	m.currentError = ""
	m.currentErrorTarget = ""
	m.lastAnnouncedAt = time.Time{}
	m.cancelRecoveryLocked()
	m.mu.Unlock()
	m.shadowTracker.SetCurrentError("")
	return nil
}

// handleErrorChange responds to error sensor changes.
//
// State transitions:
//   - real error → "No error":     clear, TTS confirmation when someone is home. Silent for an error the
//     robot clears by itself (self_clearing_errors).
//   - "No error" → "No error":     no-op.
//   - "No error" → real error:     announce + arm repeat.
//   - real error A → real error A: no-op (timer keeps cadence).
//   - real error A → real error B: announce (message updated).
func (m *Manager) handleErrorChange(entityID string, oldState, newState *ha.State) {
	if newState == nil {
		return
	}

	value := strings.TrimSpace(newState.State)
	if value == "" {
		// Skip transient empty/unknown states.
		return
	}

	if value == m.cfg.Vacuum.NoErrorValue {
		m.mu.Lock()
		if m.nominalSince.IsZero() {
			m.nominalSince = m.clearClock.Now()
		}
		hadError := m.currentError != ""
		m.mu.Unlock()

		if hadError {
			m.logger.Info("Vacuum error nominal; verifying recovery", zap.String("entity", entityID))
			m.scheduleClearVerification()
		}
		return
	}

	m.mu.Lock()
	sameError := value == m.currentError
	if !sameError || !m.nominalSince.IsZero() {
		m.currentErrorTarget = ""
		if value == "Cannot reach target" {
			scheduler := m.shadowTracker.GetState().Outputs.Scheduler
			if scheduler != nil && scheduler.Run != nil && scheduler.Run.Origin == originScheduler &&
				len(scheduler.Run.Targets) == 1 {
				m.currentErrorTarget = strings.ReplaceAll(scheduler.Run.Targets[0], "_", " ")
			}
		}
	}
	m.nominalSince = time.Time{}
	m.cancelRecoveryLocked()
	if sameError {
		m.mu.Unlock()
		return
	}
	m.currentError = value
	target := m.currentErrorTarget
	m.mu.Unlock()

	m.shadowTracker.SetCurrentError(value)
	m.logger.Info("Vacuum error active",
		zap.String("entity", entityID),
		zap.String("error", value))

	m.maybeAnnounce(value, target)
}

// isUnresolved reports whether a resolution condition held a real, unresolved value. A return from
// unavailable or unknown is not a fix.
func isUnresolved(st *ha.State, resolvedValue string) bool {
	if st == nil {
		return false
	}
	switch value := strings.TrimSpace(st.State); value {
	case "", "unavailable", "unknown", resolvedValue:
		return false
	default:
		return true
	}
}

func (m *Manager) cancelRecoveryLocked() {
	if m.clearTimer != nil {
		m.clearTimer.Stop()
		m.clearTimer = nil
	}
	m.recoveryPending = false
	m.conditionResolved = false
	m.shadowTracker.SetRecoveryPending(false)
}

// scheduleClearVerification confirms the recovery once the error sensor has been nominal for the confirmation
// delay. Time the sensor was already nominal counts, so a person who resolves the last condition hears the
// confirmation at once.
func (m *Manager) scheduleClearVerification() {
	m.mu.Lock()
	if m.currentError == "" {
		m.mu.Unlock()
		return
	}
	if m.clearTimer != nil {
		m.clearTimer.Stop()
	}
	m.recoveryPending = true
	m.shadowTracker.SetRecoveryPending(true)
	m.clearGen++
	gen := m.clearGen
	delay := m.cfg.Vacuum.ClearAnnouncement.ConfirmationDelay
	if !m.nominalSince.IsZero() {
		delay -= m.clearClock.Since(m.nominalSince)
	}
	if delay > 0 {
		m.clearTimer = m.clearClock.AfterFunc(delay, func() { m.verifyClear(gen) })
	}
	m.mu.Unlock()
	if delay <= 0 {
		m.verifyClear(gen)
	}
}

func (m *Manager) verifyClear(gen uint64) {
	sensor, err := m.haClient.GetState(m.cfg.Vacuum.ErrorSensorID)
	if err != nil || sensor == nil || strings.TrimSpace(sensor.State) != m.cfg.Vacuum.NoErrorValue {
		return
	}
	for _, condition := range m.cfg.Vacuum.ClearAnnouncement.ResolutionConditions {
		state, err := m.haClient.GetState(condition.EntityID)
		if err != nil || state == nil || strings.TrimSpace(state.State) != condition.ResolvedValue {
			m.logger.Info("Vacuum recovery remains unresolved", zap.String("condition", condition.EntityID))
			// Clear recoveryPending so that when the condition later resolves, the
			// subscription callback can re-arm the timer and the test/production code
			// can synchronize on the transition false→true.
			m.mu.Lock()
			cleared := m.clearGen == gen
			if cleared {
				m.recoveryPending = false
				m.clearTimer = nil
			}
			m.mu.Unlock()
			if cleared {
				m.shadowTracker.SetRecoveryPending(false)
			}
			return
		}
	}
	m.mu.Lock()
	// Guard against a stale timer: if the generation counter advanced (a new error
	// arrived and rescheduled verification) or recovery was already cancelled, bail out.
	if !m.recoveryPending || m.currentError == "" || m.clearGen != gen {
		m.mu.Unlock()
		return
	}
	clearedError := m.currentError
	selfCleared := !m.conditionResolved &&
		slices.Contains(m.cfg.Vacuum.ClearAnnouncement.SelfClearingErrors, clearedError)
	m.currentError = ""
	m.currentErrorTarget = ""
	m.lastAnnouncedAt = time.Time{}
	m.clearTimer = nil
	m.recoveryPending = false
	m.conditionResolved = false
	m.mu.Unlock()
	m.shadowTracker.SetCurrentError("")
	m.shadowTracker.SetRecoveryPending(false)
	if selfCleared {
		m.logger.Info("Vacuum cleared its own error; no recovery confirmation", zap.String("error", clearedError))
		return
	}
	m.logger.Info("Vacuum recovery verified")
	m.maybeAnnounceClear()
}

func (m *Manager) maybeAnnounceClear() {
	if m.stateManager == nil {
		m.logger.Warn("state manager not configured, skipping vacuum clear announcement")
		return
	}
	anyoneHome, err := m.stateManager.GetBool("isAnyoneHome")
	if err != nil {
		m.logger.Warn("Failed to read isAnyoneHome, skipping vacuum clear announcement", zap.Error(err))
		return
	}
	if !anyoneHome {
		m.logger.Info("Skipping vacuum clear announcement because nobody is home")
		return
	}
	if m.notifier == nil {
		m.logger.Warn("notifier not configured, skipping vacuum clear announcement")
		return
	}

	message := m.cfg.Vacuum.ClearAnnouncement.Message
	err = m.notifier.Announce(m.ctx, message,
		notify.WithUrgency(notify.UrgencyDeferable))
	switch {
	case errors.Is(err, notify.ErrSuppressedAsleep):
		m.logger.Info("Vacuum clear TTS suppressed (sleep protected)")
	case err != nil:
		m.logger.Error("Failed to send vacuum clear announcement",
			zap.String("message", message),
			zap.Error(err))
	default:
		m.logger.Info("Vacuum clear announcement sent",
			zap.String("message", message))
	}
}

// maybeAnnounce sends an alert (TTS + push) for errorDesc as a Deferable
// announcement. When the alerter returns notify.ErrSuppressedAsleep (sleep
// protected), we track suppression in shadow state so the announcement replays
// on wake.
func (m *Manager) maybeAnnounce(errorDesc, target string) {
	now := m.timeProvider.Now()
	message := fmt.Sprintf("%s: %s", m.cfg.Vacuum.Announcement.MessagePrefix, errorDesc)
	if target != "" {
		message += ". Scheduled room: " + target + "."
	}

	if m.alerter == nil {
		m.logger.Warn("alerter not configured, skipping vacuum announcement")
		return
	}

	err := m.alerter.Send(m.ctx, alert.Alert{
		Title:    "Casper Needs Attention",
		Body:     message,
		Urgency:  notify.UrgencyDeferable,
		Tags:     []string{"robot"},
		Priority: ntfy.PriorityDefault,
		Speakers: m.cfg.Vacuum.Announcement.Speakers,
	})
	switch {
	case errors.Is(err, notify.ErrSuppressedAsleep):
		m.logger.Info("Vacuum error TTS suppressed (sleep protected)",
			zap.String("error", errorDesc))
		m.shadowTracker.RecordSuppressedForSleep(now)
		m.mu.Lock()
		m.lastAnnouncedAt = now
		m.mu.Unlock()
	case err != nil:
		m.logger.Error("Failed to send vacuum announcement",
			zap.String("message", message),
			zap.Error(err))
		// Still record the attempt so the repeat timer doesn't immediately retry.
		m.recordAnnounced(now, message)
	default:
		m.logger.Info("Vacuum announcement sent",
			zap.String("message", message))
		m.recordAnnounced(now, message)
	}
}

func (m *Manager) recordAnnounced(at time.Time, message string) {
	m.mu.Lock()
	m.lastAnnouncedAt = at
	m.mu.Unlock()
	m.shadowTracker.RecordAnnouncement(message, at)
}

// runRepeatLoop periodically re-evaluates whether to re-announce a stale error.
func (m *Manager) runRepeatLoop() {
	defer m.wg.Done()

	ticker := time.NewTicker(m.repeatCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.tickRepeat()
		}
	}
}

// tickRepeat checks whether the current error has been unresolved long enough
// to deserve a re-announcement, and if so sends one.
func (m *Manager) tickRepeat() {
	m.mu.Lock()
	currentErr := m.currentError
	last := m.lastAnnouncedAt
	m.mu.Unlock()

	if currentErr == "" {
		return
	}

	now := m.timeProvider.Now()
	if last.IsZero() || now.Sub(last) >= m.cfg.Vacuum.Announcement.RepeatInterval {
		// Re-validate under lock: error may have cleared between the snapshot above and now.
		m.mu.Lock()
		if m.currentError != currentErr {
			m.mu.Unlock()
			return
		}
		target := m.currentErrorTarget
		m.mu.Unlock()
		m.maybeAnnounce(currentErr, target)
	}
}

// SetRepeatCheckIntervalForTest overrides the background tick cadence. Tests
// only — never call from production code.
func (m *Manager) SetRepeatCheckIntervalForTest(d time.Duration) {
	m.repeatCheckInterval = d
}

// SetUnavailableDebounceForTest overrides the unavailable-state debounce.
// Tests only — never call from production code.
func (m *Manager) SetUnavailableDebounceForTest(d time.Duration, clk clock.Clock) {
	if clk == nil {
		clk = clock.NewRealClock()
	}
	if m.errDebouncer != nil {
		m.errDebouncer.Stop()
	}
	m.unavailableDebounceDelay = d
	m.unavailableDebounceClock = clk
	m.errDebouncer = debounce.NewUnavailableDebouncer(d, clk, m.handleErrorChange)
}

// SetClearConfirmationForTest supplies the delay and clock used to verify recovery.
func (m *Manager) SetClearConfirmationForTest(delay time.Duration, clk clock.Clock) {
	m.cfg.Vacuum.ClearAnnouncement.ConfirmationDelay = delay
	if clk != nil {
		m.clearClock = clk
	}
}

// TickRepeatForTest invokes the periodic check synchronously. Tests only.
func (m *Manager) TickRepeatForTest() {
	m.tickRepeat()
}

// DebouncerHasPendingForTest reports whether the error-sensor debouncer is
// holding an unavailable state. Tests only — used to synchronize on the
// debouncer state instead of real-time HA WebSocket dispatch.
func (m *Manager) DebouncerHasPendingForTest() bool {
	return m.errDebouncer.HasPendingForTest()
}
