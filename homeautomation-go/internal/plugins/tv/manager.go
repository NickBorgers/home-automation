package tv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"

	"go.uber.org/zap"
)

// Sync box recovery constants
const (
	// SyncBoxDebounceDelay is the time to wait after detecting unavailable state
	// before initiating recovery (prevents false positives during HA restarts)
	SyncBoxDebounceDelay = 30 * time.Second

	// SyncBoxRebootCooldown is the minimum time between power cycle attempts
	SyncBoxRebootCooldown = 10 * time.Minute

	// SyncBoxPowerCycleDelay is the time to wait between turning off and on
	SyncBoxPowerCycleDelay = 5 * time.Second

	// SyncBoxPowerOnMaxRetries is the number of attempts to turn on physical power
	SyncBoxPowerOnMaxRetries = 3

	// SyncBoxPowerOnRetryBaseDelay is the base delay between power-on retries (exponential backoff: 5s, 10s, 20s)
	SyncBoxPowerOnRetryBaseDelay = 5 * time.Second

	// SyncBoxMaxDailyReboots is the maximum number of reboots allowed per day
	SyncBoxMaxDailyReboots = 10

	// ManualResetAppleTVBootDelay is how long to wait after a manual sync box
	// power cycle before turning Apple TV back on. Gives the sync box time to
	// finish booting and re-establish the HDMI signal so the Apple TV's wake-up
	// command actually reaches the TV.
	ManualResetAppleTVBootDelay = 10 * time.Second

	// AppleTVEntity is the Home Assistant media_player entity for the Apple TV.
	AppleTVEntity = "media_player.big_beautiful_oled"

	// Entity IDs for sync box recovery
	SyncBoxSoftwarePowerEntity = "switch.sync_box_power"
	SyncBoxPhysicalPowerEntity = "switch.hue_sync_box_power"
	SyncBoxHDMIInputEntity     = "select.sync_box_hdmi_input"

	// Entity ID for sync box light sync control
	SyncBoxLightSyncEntity = "switch.sync_box_light_sync"

	// Entity ID for the TV remote (actual TV power state)
	TVRemoteEntity = "media_player.sony_xr_65a80k"

	// braviaRemoteEntity accepts Sony IRCC commands for the TV.
	braviaRemoteEntity     = "remote.sony_xr_65a80k"
	audioSystemCommand     = "AudioOutput_AudioSystem"
	audioSystemRetryDelay  = 5 * time.Second
	audioSystemCallTimeout = 10 * time.Second

	// LightSyncOffDebounce is how long to wait before turning off light sync
	// after Apple TV reports "paused". Prevents flapping due to Apple TV
	// integration briefly reporting "paused" state during active playback.
	LightSyncOffDebounce = 60 * time.Second

	soundbarAudioFormatEntity = "sensor.soundbar_audio_input_format"
	soundbarQuietDebounce     = 270 * time.Second // quiet after playback
	// soundbarSwitchQuietDebounce covers the wait for the first live audio report after a source switch.
	soundbarSwitchQuietDebounce = 6 * time.Minute

	// appleTVGameDebounce is how long PCM audio without reported playback must last before it counts
	// as a game stream. The soundbar sensor lags a pause by up to 30 seconds.
	appleTVGameDebounce = time.Minute
)

// Manager handles TV monitoring and manipulation
type Manager struct {
	ctx          context.Context
	haClient     ha.HAClient
	stateManager *state.Manager
	logger       *zap.Logger
	readOnly     bool

	// Shadow state tracking
	shadowTracker *shadowstate.TVTracker

	// Subscription helper for automatic shadow state input capture
	subHelper *shadowstate.SubscriptionHelper

	// Sync box recovery state
	recoveryMu         sync.Mutex
	lastSyncBoxReboot  time.Time
	dailyRebootCount   int
	rebootCountResetAt time.Time
	recoveryInProgress bool

	// TV remote (panel power) state — tracked locally to avoid HA GetState races
	tvPowerUpdateMu   sync.Mutex // serializes power events and reconnect snapshots
	tvRemoteMu        sync.RWMutex
	tvRemoteOn        bool   // last-known boolean state of media_player.sony_xr_65a80k
	tvRemoteRawState  string // last-known raw state ("on"/"off"/"standby"/"unavailable"/...)
	tvRemoteStateSeen bool   // distinguishes an initial state snapshot from an observed power edge

	// Home Assistant's last_changed times, used to tell a stale "off" panel from a real one.
	// A panel that went off BEFORE the Apple TV began playing is not credible: the Bravia
	// integration can freeze on "off" while the TV is in use. Both fields use HA's timestamps,
	// not the time this process first saw the entity, so they stay valid across restarts.
	tvRemoteChangedAt   time.Time // when the panel entity last changed state
	appleTVPlayingSince time.Time // when the Apple TV began playing; zero when not playing

	playbackMu          sync.Mutex
	soundbarAudioFormat string
	soundbarQuietUntil  time.Time
	soundbarQuietTimer  clock.Timer
	clock               clock.Clock // times the soundbar quiet hold and the game detection

	// Game stream detection on the Apple TV input. playbackMu guards the timer and its generation.
	// The flag is atomic because the brightness code reads it without playbackMu.
	appleTVGame      atomic.Bool
	appleTVGameTimer clock.Timer
	appleTVGameGen   uint64

	// Light sync debounce state
	lightSyncOffMu       sync.Mutex
	lightSyncOffPending  bool          // true if a turn_off is pending
	lightSyncOffCancel   chan struct{} // signal to cancel pending turn_off
	lightSyncOffDebounce time.Duration // configurable debounce duration

	// TV and sync box brightness that follow the room's target lux (brightness.go)
	bright brightnessControl

	// For testing: injectable time and sleep functions
	timeNow               func() time.Time
	sleepFunc             func(time.Duration)
	audioSystemRetryDelay time.Duration
	audioSystemMu         sync.Mutex
	audioSystemSelected   bool
	audioSystemGeneration uint64 // incremented on session reset to invalidate in-flight goroutines
}

// NewManager creates a new TV manager
func NewManager(ctx context.Context, haClient ha.HAClient, stateManager *state.Manager, logger *zap.Logger, readOnly bool, registry *shadowstate.SubscriptionRegistry) *Manager {
	shadowTracker := shadowstate.NewTVTracker()

	m := &Manager{
		ctx:           ctx,
		haClient:      haClient,
		stateManager:  stateManager,
		logger:        logger.Named("tv"),
		readOnly:      readOnly,
		shadowTracker: shadowTracker,
		subHelper:     shadowstate.NewSubscriptionHelper(haClient, stateManager, registry, shadowTracker, "tv", logger.Named("tv")),
		// Initialize time functions with defaults
		timeNow:               time.Now,
		sleepFunc:             time.Sleep,
		audioSystemRetryDelay: audioSystemRetryDelay,
		lightSyncOffDebounce:  LightSyncOffDebounce,
		clock:                 clock.NewRealClock(),
	}
	m.bright.powerOnDelay = BrightnessPowerOnDelay
	m.bright.mismatchRecoveryDelay = brightnessMismatchRecoveryDelay
	return m
}

// GetShadowState returns the current shadow state
func (m *Manager) GetShadowState() *shadowstate.TVShadowState {
	return m.shadowTracker.GetState()
}

// Start begins monitoring TV-related entities
func (m *Manager) Start() error {
	m.logger.Info("Starting TV Manager")

	// Subscribe to Apple TV media player state changes (shadow inputs captured automatically)
	if err := m.subHelper.SubscribeToEntity("media_player.big_beautiful_oled", m.handleAppleTVStateChange); err != nil {
		return fmt.Errorf("failed to subscribe to media_player.big_beautiful_oled: %w", err)
	}

	// Subscribe to TV remote entity (actual TV power state)
	if err := m.subHelper.SubscribeToEntity(TVRemoteEntity, m.handleTVRemoteChange); err != nil {
		return fmt.Errorf("failed to subscribe to %s: %w", TVRemoteEntity, err)
	}

	// Subscribe to sync box software power state changes (detects crash/unavailable)
	if err := m.subHelper.SubscribeToEntity(SyncBoxSoftwarePowerEntity, m.handleSyncBoxPowerChange); err != nil {
		return fmt.Errorf("failed to subscribe to %s: %w", SyncBoxSoftwarePowerEntity, err)
	}
	if err := m.subHelper.SubscribeToEntity(SyncBoxLightSyncEntity, m.handleSyncBoxLightSyncChange); err != nil {
		return fmt.Errorf("failed to subscribe to %s: %w", SyncBoxLightSyncEntity, err)
	}

	// Subscribe to sync box physical power switch (Z-Wave smart plug)
	if err := m.subHelper.SubscribeToEntity(SyncBoxPhysicalPowerEntity, m.handlePhysicalPowerChange); err != nil {
		return fmt.Errorf("failed to subscribe to %s: %w", SyncBoxPhysicalPowerEntity, err)
	}

	// Subscribe to HDMI input selector changes
	if err := m.subHelper.SubscribeToEntity(SyncBoxHDMIInputEntity, m.handleHDMIInputChange); err != nil {
		return fmt.Errorf("failed to subscribe to %s: %w", SyncBoxHDMIInputEntity, err)
	}

	// Subscribe to isAppleTVPlaying state changes to recalculate isTVPlaying
	if err := m.subHelper.SubscribeToState("isAppleTVPlaying", m.handleAppleTVPlayingChange); err != nil {
		return fmt.Errorf("failed to subscribe to isAppleTVPlaying: %w", err)
	}

	if err := m.subHelper.SubscribeToEntity(soundbarAudioFormatEntity, func(_ string, oldState, newState *ha.State) {
		if newState != nil && newState.State != "unknown" && newState.State != "unavailable" &&
			(oldState == nil || newState.State != oldState.State) {
			m.recalculateTVPlaying(true)
		}
	}); err != nil {
		return fmt.Errorf("failed to subscribe to %s: %w", soundbarAudioFormatEntity, err)
	}

	// Subscribe to resetTV for the manual "Reset TV" HomeKit button. When the
	// boolean flips on we power-cycle the sync box and bounce the Apple TV.
	if err := m.subHelper.SubscribeToState("resetTV", m.handleResetTVChange); err != nil {
		return fmt.Errorf("failed to subscribe to resetTV: %w", err)
	}

	// tvRoomTargetLux is captured for shadow state only; applyBrightness is triggered by tvRoomBrightnessPct.
	if err := m.subHelper.SubscribeToState("tvRoomTargetLux", func(string, interface{}, interface{}) {}); err != nil {
		return fmt.Errorf("failed to subscribe to tvRoomTargetLux: %w", err)
	}
	if err := m.subHelper.SubscribeToState("tvRoomBrightnessPct", m.handleRoomBrightnessChange); err != nil {
		return fmt.Errorf("failed to subscribe to tvRoomBrightnessPct: %w", err)
	}

	// Initialize shadow state with current input values (after subscriptions registered)
	m.subHelper.CaptureInitialInputs()

	// Initialize current states
	m.logger.Info("Initializing TV states from current HA entities")
	if err := m.initializeStates(); err != nil {
		m.logger.Warn("Failed to initialize some TV states", zap.Error(err))
	}

	m.logger.Info("TV Manager started successfully")
	return nil
}

// SetSleepFunc replaces the manager's delay function. Call it before Start.
func (m *Manager) SetSleepFunc(sleep func(time.Duration)) {
	m.sleepFunc = sleep
}

// SetClock replaces the clock that times the soundbar quiet hold and the game detection. Call it before Start.
func (m *Manager) SetClock(c clock.Clock) {
	m.clock = c
}

// Stop stops the TV Manager and cleans up subscriptions
func (m *Manager) Stop() {
	m.logger.Info("Stopping TV Manager")

	// Unsubscribe from all subscriptions
	m.subHelper.UnsubscribeAll()
	m.playbackMu.Lock()
	m.resetSoundbarQuiet()
	m.resetAppleTVGame()
	m.playbackMu.Unlock()

	m.logger.Info("TV Manager stopped")
}

// initializeStates fetches current HA entity states and initializes state variables
func (m *Manager) initializeStates() error {
	// Get Apple TV state
	appleTVState, err := m.haClient.GetState("media_player.big_beautiful_oled")
	if err == nil && appleTVState != nil {
		m.handleAppleTVStateChange("media_player.big_beautiful_oled", nil, appleTVState)
	} else if err != nil {
		m.logger.Warn("Failed to get initial Apple TV state", zap.Error(err))
	}

	// Get TV remote state (actual TV power)
	tvRemoteState, err := m.haClient.GetState(TVRemoteEntity)
	if err == nil && tvRemoteState != nil {
		m.handleTVRemoteChange(TVRemoteEntity, nil, tvRemoteState)
	} else if err != nil {
		m.logger.Warn("Failed to get initial TV remote state", zap.Error(err))
	}

	// Get sync box power state
	syncBoxState, err := m.haClient.GetState("switch.sync_box_power")
	if err == nil && syncBoxState != nil {
		m.handleSyncBoxPowerChange("switch.sync_box_power", nil, syncBoxState)
	} else if err != nil {
		m.logger.Warn("Failed to get initial sync box state", zap.Error(err))
	}

	// Get HDMI input state
	hdmiInputState, err := m.haClient.GetState("select.sync_box_hdmi_input")
	if err == nil && hdmiInputState != nil {
		m.handleHDMIInputChange("select.sync_box_hdmi_input", nil, hdmiInputState)
	} else if err != nil {
		m.logger.Warn("Failed to get initial HDMI input state", zap.Error(err))
	}

	return nil
}

// handleAppleTVStateChange processes media_player.big_beautiful_oled state changes
func (m *Manager) handleAppleTVStateChange(entityID string, oldState, newState *ha.State) {
	if newState == nil {
		return
	}

	// Update shadow state inputs with raw HA entity value
	// Shadow state inputs are automatically captured by SubscriptionHelper

	// Check if Apple TV is playing
	isPlaying := newState.State == "playing"

	// Record when playback began (HA's timestamp) before the recalculation that follows.
	m.tvRemoteMu.Lock()
	if isPlaying {
		m.appleTVPlayingSince = m.stateChangedAt(newState)
	} else {
		m.appleTVPlayingSince = time.Time{}
	}
	m.tvRemoteMu.Unlock()

	m.logger.Debug("Apple TV state changed",
		zap.String("entity_id", entityID),
		zap.String("new_state", newState.State),
		zap.Bool("is_playing", isPlaying))

	// Update isAppleTVPlaying state variable
	if err := m.stateManager.SetBool("isAppleTVPlaying", isPlaying); err != nil {
		if errors.Is(err, state.ErrReadOnlyMode) {
			m.logger.Debug("Skipping isAppleTVPlaying update in read-only mode",
				zap.Bool("is_playing", isPlaying))
		} else {
			m.logger.Error("Failed to set isAppleTVPlaying", zap.Error(err))
		}
	}

	// Update shadow state
	m.shadowTracker.UpdateAppleTVState(isPlaying, newState.State)
}

func tvPowerStateIsOn(powerState string) bool {
	return powerState != "off" && powerState != "standby" && powerState != "unavailable" && powerState != "unknown"
}

// handleTVRemoteChange processes media_player.sony_xr_65a80k state changes (TV panel power).
// The TV media_player acts as a kill switch: when the TV panel turns off, light sync is forced off.
// Turning on recalculates isTVPlaying from the sync box state, which still decides light sync.
func (m *Manager) handleTVRemoteChange(entityID string, _, newState *ha.State) {
	m.tvPowerUpdateMu.Lock()
	defer m.tvPowerUpdateMu.Unlock()
	m.updateTVPower(entityID, newState)
}

// updateTVPower processes a power observation while tvPowerUpdateMu is held.
func (m *Manager) updateTVPower(entityID string, newState *ha.State) {
	if newState == nil {
		return
	}

	// media_player entities use states like "on", "playing", "paused", "idle", "standby", "off", "unavailable"
	// The TV is considered on when state is anything other than "off", "standby", "unavailable", or "unknown"
	// For Sony Bravia, "standby" means the TV screen is off (low power mode)
	isOn := tvPowerStateIsOn(newState.State)
	m.tvRemoteMu.Lock()
	wasOn := m.tvRemoteOn
	wasSeen := m.tvRemoteStateSeen
	m.tvRemoteOn = isOn
	m.tvRemoteRawState = newState.State
	m.tvRemoteStateSeen = true
	m.tvRemoteChangedAt = m.stateChangedAt(newState)
	m.tvRemoteMu.Unlock()

	if isOn && !wasOn {
		m.brightnessOnPowerOn(wasSeen)
	} else if !isOn && wasOn {
		m.brightnessOnPowerOff(newState.State)
		m.audioSystemMu.Lock()
		m.audioSystemSelected = false
		m.audioSystemGeneration++ // invalidate any goroutine sleeping between its two attempts
		m.audioSystemMu.Unlock()
	}

	m.logger.Debug("TV media_player state changed",
		zap.String("entity_id", entityID),
		zap.String("new_state", newState.State),
		zap.Bool("is_on", isOn))

	// The sync box can report power on before the panel does, and a console input then changes
	// nothing else. Recalculate when the panel wakes, so the earlier "panel off" result does not stick.
	if isOn && !wasOn {
		m.recalculateTVPlaying(false)
	}

	// Turning off forces isTVPlaying=false and light sync off.
	if !isOn {
		m.playbackMu.Lock()
		defer m.playbackMu.Unlock()
		m.resetSoundbarQuiet()
		m.resetAppleTVGame()
		m.logger.Info("TV panel turned off, forcing isTVPlaying=false and light sync off",
			zap.String("tv_state", newState.State))

		if err := m.stateManager.SetBool("isTVPlaying", false); err != nil {
			if errors.Is(err, state.ErrReadOnlyMode) {
				m.logger.Debug("Skipping isTVPlaying update in read-only mode",
					zap.Bool("is_playing", false))
			} else {
				m.logger.Error("Failed to set isTVPlaying to false", zap.Error(err))
			}
		}
		m.shadowTracker.UpdateTVPlaying(false)
		m.controlSyncBoxLightSync(false)
	}
}

// selectAudioSystem asks the Bravia to use its HDMI audio system. The second
// attempt covers TVs that are not ready immediately after power-on. Failure is
// observable but does not alter TV power or playback state.
// generation must match m.audioSystemGeneration after the inter-attempt sleep;
// if the TV turned off in the meantime, the generation advances and this goroutine exits.
func (m *Manager) selectAudioSystem(generation uint64) {
	if m.readOnly {
		m.logger.Debug("Skipping TV audio system selection in read-only mode")
		return
	}

	for attempt := 1; attempt <= 2; attempt++ {
		if attempt > 1 {
			m.sleepFunc(m.audioSystemRetryDelay)
			m.audioSystemMu.Lock()
			superseded := m.audioSystemGeneration != generation
			m.audioSystemMu.Unlock()
			if superseded {
				m.logger.Debug("Audio system selection superseded by session reset, aborting")
				return
			}
		}

		ctx, cancel := context.WithTimeout(m.ctx, audioSystemCallTimeout)
		err := m.haClient.CallService(ctx, "remote", "send_command", map[string]interface{}{
			"entity_id": braviaRemoteEntity,
			"command":   audioSystemCommand,
		})
		cancel()
		if err != nil {
			m.logger.Warn("Failed to select TV audio system", zap.Int("attempt", attempt), zap.Error(err))
			continue
		}
		m.logger.Info("Selected TV audio system", zap.Int("attempt", attempt))
	}
}

// handleSyncBoxPowerChange processes switch.sync_box_power state changes
func (m *Manager) handleSyncBoxPowerChange(entityID string, oldState, newState *ha.State) {
	if newState == nil {
		return
	}

	// Update shadow state inputs with raw HA entity value
	// Shadow state inputs are automatically captured by SubscriptionHelper

	// Check for unavailable state (indicates sync box crash)
	if newState.State == "unavailable" {
		m.logger.Warn("Sync box software power is unavailable - may indicate crash",
			zap.String("entity_id", entityID))
		m.shadowTracker.UpdateSyncBoxAvailable(false)

		m.playbackMu.Lock()
		defer m.playbackMu.Unlock()
		m.resetSoundbarQuiet()
		m.resetAppleTVGame()
		// Clear TV states immediately — the sync box is down, so nothing is playing
		if err := m.stateManager.SetBool("isTVon", false); err != nil {
			if errors.Is(err, state.ErrReadOnlyMode) {
				m.logger.Debug("Skipping isTVon update in read-only mode")
			} else {
				m.logger.Error("Failed to set isTVon to false", zap.Error(err))
			}
		}
		m.shadowTracker.UpdateTVPower(false)

		if err := m.stateManager.SetBool("isTVPlaying", false); err != nil {
			if errors.Is(err, state.ErrReadOnlyMode) {
				m.logger.Debug("Skipping isTVPlaying update in read-only mode")
			} else {
				m.logger.Error("Failed to set isTVPlaying to false", zap.Error(err))
			}
		}
		m.shadowTracker.UpdateTVPlaying(false)
		m.controlSyncBoxLightSync(false)

		// Trigger recovery check asynchronously
		go m.checkAndRecoverSyncBox()
		return
	}

	// Detect recovery from unavailable — the entertainment area may have overridden light states
	recoveredFromUnavailable := oldState != nil && oldState.State == "unavailable"

	// Sync box is available
	m.shadowTracker.UpdateSyncBoxAvailable(true)

	// Check if sync box is on
	isTVOn := newState.State == "on"

	m.logger.Debug("Sync box power state changed",
		zap.String("entity_id", entityID),
		zap.String("new_state", newState.State),
		zap.Bool("is_tv_on", isTVOn),
		zap.Bool("recovered_from_unavailable", recoveredFromUnavailable))

	// Update isTVon state variable
	if err := m.stateManager.SetBool("isTVon", isTVOn); err != nil {
		if errors.Is(err, state.ErrReadOnlyMode) {
			m.logger.Debug("Skipping isTVon update in read-only mode",
				zap.Bool("is_tv_on", isTVOn))
		} else {
			m.logger.Error("Failed to set isTVon", zap.Error(err))
		}
	}

	// Update shadow state
	m.shadowTracker.UpdateTVPower(isTVOn)

	// If sync box is off, then it's definitely not playing
	if !isTVOn {
		m.playbackMu.Lock()
		defer m.playbackMu.Unlock()
		m.resetSoundbarQuiet()
		m.resetAppleTVGame()
		if err := m.stateManager.SetBool("isTVPlaying", false); err != nil {
			if errors.Is(err, state.ErrReadOnlyMode) {
				m.logger.Debug("Skipping isTVPlaying update in read-only mode",
					zap.Bool("is_playing", false))
			} else {
				m.logger.Error("Failed to set isTVPlaying to false", zap.Error(err))
			}
		}
		// Update shadow state
		m.shadowTracker.UpdateTVPlaying(false)
	} else {
		// Sync box turned on — recalculate isTVPlaying based on current HDMI input.
		// This handles the race where HDMI input change arrives before power change
		// (both at the same second), so the HDMI handler saw isTVon=false.
		hdmiInputState, err := m.haClient.GetState("select.sync_box_hdmi_input")
		if err != nil {
			m.logger.Warn("Failed to get HDMI input state for recalculation", zap.Error(err))
			return
		}
		if hdmiInputState != nil {
			m.calculateTVPlaying(hdmiInputState, soundbarQuietDebounce)
		}
	}

	// After sync box recovery, the Hue entertainment area reconnects and can override
	// light states. Force-notify isTVPlaying so the lighting plugin re-applies the
	// correct scene, even if the value hasn't changed.
	if recoveredFromUnavailable {
		m.logger.Info("Sync box recovered from unavailable, force-notifying isTVPlaying to restore lighting",
			zap.Bool("is_tv_on", isTVOn))
		if err := m.stateManager.ForceNotifyBool("isTVPlaying"); err != nil {
			m.logger.Error("Failed to force-notify isTVPlaying after recovery", zap.Error(err))
		}
	}
}

// handlePhysicalPowerChange processes switch.hue_sync_box_power (Z-Wave plug) state changes
func (m *Manager) handlePhysicalPowerChange(entityID string, oldState, newState *ha.State) {
	if newState == nil {
		return
	}

	// Update shadow state inputs
	// Shadow state inputs are automatically captured by SubscriptionHelper

	m.logger.Debug("Sync box physical power state changed",
		zap.String("entity_id", entityID),
		zap.String("new_state", newState.State))
}

// handleHDMIInputChange processes select.sync_box_hdmi_input state changes
func (m *Manager) handleHDMIInputChange(entityID string, oldState, newState *ha.State) {
	if newState == nil {
		return
	}

	// Update shadow state inputs with raw HA entity value
	// Shadow state inputs are automatically captured by SubscriptionHelper

	hdmiInput := newState.State

	m.logger.Debug("HDMI input changed",
		zap.String("entity_id", entityID),
		zap.String("new_input", hdmiInput))

	// Update shadow state
	m.shadowTracker.UpdateHDMIInput(hdmiInput)

	// A genuine switch from another source gets the longer quiet hold.
	quietHold := soundbarQuietDebounce
	if oldState != nil && oldState.State != "" && oldState.State != "unavailable" && oldState.State != "unknown" &&
		!strings.Contains(oldState.State, "AppleTV") {
		quietHold = soundbarSwitchQuietDebounce
	}

	// Calculate isTVPlaying based on HDMI input
	m.calculateTVPlaying(newState, quietHold)

	// A sync box dropout is not an input change.
	if hdmiInput != "unavailable" && hdmiInput != "unknown" && (oldState == nil || oldState.State != hdmiInput) {
		go m.brightnessOnInputChange()
	}
}

// handleAppleTVPlayingChange is called when isAppleTVPlaying state variable changes
func (m *Manager) handleAppleTVPlayingChange(key string, oldValue, newValue interface{}) {
	m.logger.Debug("isAppleTVPlaying state changed",
		zap.String("key", key),
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	m.recalculateTVPlaying(false)
}

func (m *Manager) recalculateTVPlaying(appleTVOnly bool) {
	hdmiInputState, err := m.haClient.GetState(SyncBoxHDMIInputEntity)
	if err != nil {
		m.logger.Warn("Failed to get HDMI input state", zap.Error(err))
		return
	}

	if hdmiInputState != nil && (!appleTVOnly || strings.Contains(hdmiInputState.State, "AppleTV")) {
		m.calculateTVPlaying(hdmiInputState, soundbarQuietDebounce)
	}
}

// calculateTVPlaying determines isTVPlaying based on HDMI input and Apple TV state.
// quietHold is how long the Apple TV input keeps playing if this call starts a hold.
func (m *Manager) calculateTVPlaying(hdmiInputState *ha.State, quietHold time.Duration) {
	m.playbackMu.Lock()
	defer m.playbackMu.Unlock()
	hdmiInput := hdmiInputState.State

	// First check if TV is on - if not, nothing is playing
	isTVOn, err := m.stateManager.GetBool("isTVon")
	if err != nil {
		m.logger.Error("Failed to get isTVon", zap.Error(err))
		return
	}

	// If sync box is off, it's definitely not playing
	if !isTVOn {
		m.resetAppleTVGame()
		m.logger.Debug("Sync box is off, setting isTVPlaying to false",
			zap.String("hdmi_input", hdmiInput))

		if err := m.stateManager.SetBool("isTVPlaying", false); err != nil {
			if errors.Is(err, state.ErrReadOnlyMode) {
				m.logger.Debug("Skipping isTVPlaying update in read-only mode",
					zap.Bool("is_playing", false))
			} else {
				m.logger.Error("Failed to set isTVPlaying", zap.Error(err))
			}
		}
		m.shadowTracker.UpdateTVPlaying(false)
		m.controlSyncBoxLightSync(false)
		return
	}

	// Also check if TV panel is actually on (tracked locally from remote entity).
	// Prevents enabling light sync when sync box is on but TV is off
	// (e.g., sync box powers on overnight while TV is off).
	m.tvRemoteMu.RLock()
	tvPanelOn := m.tvRemoteOn
	tvRemoteRaw := m.tvRemoteRawState
	m.tvRemoteMu.RUnlock()

	if !tvPanelOn {
		// When the Bravia integration is unavailable we can't trust its panel-off
		// signal — the integrationwatchdog plugin will reload it shortly. In the
		// meantime fall through and trust the sync box's state.
		if tvRemoteRaw == "unavailable" || tvRemoteRaw == "unknown" {
			m.logger.Warn("TV panel reports unavailable/unknown — trusting sync box state",
				zap.String("hdmi_input", hdmiInput),
				zap.String("tv_remote_state", tvRemoteRaw))
			// Fall through to normal HDMI input / Apple TV calculation below
		} else if m.panelOffIsStale(hdmiInput) {
			m.logger.Warn("TV panel says off, but the Apple TV began playing after it did — ignoring panel",
				zap.String("hdmi_input", hdmiInput),
				zap.String("tv_remote_state", tvRemoteRaw))
			// Fall through to normal HDMI input / Apple TV calculation below
		} else {
			m.resetAppleTVGame()
			m.logger.Debug("TV panel is off, setting isTVPlaying to false",
				zap.String("hdmi_input", hdmiInput))

			if err := m.stateManager.SetBool("isTVPlaying", false); err != nil {
				if errors.Is(err, state.ErrReadOnlyMode) {
					m.logger.Debug("Skipping isTVPlaying update in read-only mode",
						zap.Bool("is_playing", false))
				} else {
					m.logger.Error("Failed to set isTVPlaying", zap.Error(err))
				}
			}
			m.shadowTracker.UpdateTVPlaying(false)
			m.controlSyncBoxLightSync(false)
			return
		}
	}

	// Check if Apple TV is the current input
	isAppleTVInput := strings.Contains(hdmiInput, "AppleTV")

	wasTVPlaying, err := m.stateManager.GetBool("isTVPlaying")
	if err != nil {
		m.logger.Error("Failed to get current isTVPlaying, defaulting to false", zap.Error(err))
		wasTVPlaying = false
	}

	var isTVPlaying bool

	if isAppleTVInput {
		isAppleTVPlaying, err := m.stateManager.GetBool("isAppleTVPlaying")
		if err != nil {
			m.logger.Error("Failed to get isAppleTVPlaying", zap.Error(err))
			return
		}
		var formatUpdatedSinceSwitch bool
		formatState, err := m.haClient.GetState(soundbarAudioFormatEntity)
		if err != nil {
			m.logger.Debug("Failed to get soundbar audio format", zap.Error(err))
		} else if formatState != nil {
			format := strings.ToLower(strings.TrimSpace(formatState.State))
			if format != "" && format != "unknown" && format != "unavailable" {
				m.soundbarAudioFormat = format
				formatUpdatedSinceSwitch = formatState.LastChanged.After(hdmiInputState.LastChanged)
			}
		}
		format := m.soundbarAudioFormat
		quiet := format == "no input" || format == "no input connected" || strings.HasSuffix(format, "no audio")
		isTVPlaying = isAppleTVPlaying || (format != "" && !quiet)
		switchGrace := quietHold == soundbarSwitchQuietDebounce || !m.soundbarQuietUntil.IsZero()
		if wasTVPlaying && !isAppleTVPlaying && (quiet || (isTVPlaying && switchGrace && !formatUpdatedSinceSwitch)) {
			if m.soundbarQuietUntil.IsZero() {
				m.soundbarQuietUntil = m.clock.Now().Add(quietHold)
				m.soundbarQuietTimer = m.clock.AfterFunc(quietHold, func() {
					m.recalculateTVPlaying(true)
				})
			}
			if m.clock.Now().Before(m.soundbarQuietUntil) {
				isTVPlaying = true
			} else {
				m.resetSoundbarQuiet()
			}
		} else if isTVPlaying {
			m.resetSoundbarQuiet()
		}
		pcm := !quiet && strings.Contains(format, "pcm")
		m.updateAppleTVGame(isAppleTVPlaying || !isTVPlaying || (!quiet && !pcm), pcm)
	} else {
		m.resetSoundbarQuiet()
		m.resetAppleTVGame()
		// If other input (e.g., console, cable), assume TV is playing
		isTVPlaying = true
	}

	m.logger.Debug("Calculated isTVPlaying",
		zap.String("hdmi_input", hdmiInput),
		zap.Bool("is_appletv_input", isAppleTVInput),
		zap.Bool("is_tv_playing", isTVPlaying))

	// Update isTVPlaying state variable
	if err := m.stateManager.SetBool("isTVPlaying", isTVPlaying); err != nil {
		if errors.Is(err, state.ErrReadOnlyMode) {
			m.logger.Debug("Skipping isTVPlaying update in read-only mode",
				zap.Bool("is_playing", isTVPlaying))
		} else {
			m.logger.Error("Failed to set isTVPlaying", zap.Error(err))
		}
	}

	// Update shadow state
	m.shadowTracker.UpdateTVPlaying(isTVPlaying)

	// The first playback transition in a TV-use session selects the soundbar.
	// The session latch prevents pause/play state churn from replaying commands.
	if isTVPlaying && !wasTVPlaying {
		m.audioSystemMu.Lock()
		if !m.audioSystemSelected {
			m.audioSystemSelected = true
			gen := m.audioSystemGeneration
			go m.selectAudioSystem(gen)
		}
		m.audioSystemMu.Unlock()
	}

	// Control sync box light sync based on TV playing state
	m.controlSyncBoxLightSync(isTVPlaying)
}

func (m *Manager) resetSoundbarQuiet() {
	if m.soundbarQuietTimer != nil {
		m.soundbarQuietTimer.Stop()
		m.soundbarQuietTimer = nil
	}
	m.soundbarQuietUntil = time.Time{}
}

// updateAppleTVGame tracks a game stream on the Apple TV input. The player does not report playback
// for one, but the soundbar gets PCM audio. Silence keeps a detected session, and cancels a
// detection that is still waiting. Caller holds playbackMu.
func (m *Manager) updateAppleTVGame(ended, pcm bool) {
	switch {
	case ended:
		m.resetAppleTVGame()
	case m.appleTVGame.Load():
	case !pcm:
		m.stopAppleTVGameTimer()
	case m.appleTVGameTimer == nil:
		gen := m.appleTVGameGen
		m.appleTVGameTimer = m.clock.AfterFunc(appleTVGameDebounce, func() {
			m.playbackMu.Lock()
			defer m.playbackMu.Unlock()
			if m.appleTVGameGen != gen {
				return // cancelled while this callback waited
			}
			m.appleTVGame.Store(true)
			m.logger.Info("PCM audio without reported playback, treating the Apple TV as a game stream")
			go m.applyBrightness("apple_tv_game")
		})
	}
}

// stopAppleTVGameTimer cancels a waiting detection. Caller holds playbackMu.
func (m *Manager) stopAppleTVGameTimer() {
	if m.appleTVGameTimer != nil {
		m.appleTVGameTimer.Stop()
		m.appleTVGameTimer = nil
	}
	m.appleTVGameGen++
}

// resetAppleTVGame ends game detection and any detected session. Caller holds playbackMu.
func (m *Manager) resetAppleTVGame() {
	m.stopAppleTVGameTimer()
	if !m.appleTVGame.Swap(false) {
		return
	}
	// A TV that is off already cleared its brightness session.
	m.tvRemoteMu.RLock()
	on := m.tvRemoteOn
	m.tvRemoteMu.RUnlock()
	if on {
		go m.applyBrightness("apple_tv_game_end")
	}
}

// stateChangedAt returns Home Assistant's last_changed time for a state, or the current
// time when HA sent none.
func (m *Manager) stateChangedAt(s *ha.State) time.Time {
	if s.LastChanged.IsZero() {
		return m.timeNow()
	}
	return s.LastChanged
}

// panelOffIsStale reports whether the panel's "off" is not credible. It is stale when the
// Apple TV is the active input and began playing after the panel last changed. Someone is
// watching, so the panel entity is frozen. When the panel turns off DURING playback, the Apple
// TV began playing first, so the panel stays credible and the kill switch holds.
func (m *Manager) panelOffIsStale(hdmiInput string) bool {
	if !strings.Contains(hdmiInput, "AppleTV") {
		return false
	}
	m.tvRemoteMu.RLock()
	defer m.tvRemoteMu.RUnlock()
	return !m.appleTVPlayingSince.IsZero() && m.appleTVPlayingSince.After(m.tvRemoteChangedAt)
}

// controlSyncBoxLightSync turns the sync box light sync on or off based on TV playing state.
// Turn ON happens immediately; turn OFF is debounced to prevent flapping.
func (m *Manager) controlSyncBoxLightSync(isTVPlaying bool) {
	if m.readOnly {
		m.logger.Debug("Skipping sync box light sync control in read-only mode",
			zap.Bool("would_sync", isTVPlaying))
		return
	}

	if isTVPlaying {
		// Turn ON immediately, and cancel any pending turn-off
		m.cancelPendingLightSyncOff()

		m.logger.Info("Controlling sync box light sync",
			zap.String("action", "turn_on"),
			zap.String("entity_id", SyncBoxLightSyncEntity))

		err := m.haClient.CallService(m.ctx, "switch", "turn_on", map[string]interface{}{
			"entity_id": SyncBoxLightSyncEntity,
		})
		if err != nil {
			m.logger.Error("Failed to turn on sync box light sync", zap.Error(err))
		}
	} else {
		// Turn OFF with debounce to prevent flapping
		m.scheduleLightSyncOff()
	}
}

// scheduleLightSyncOff schedules a debounced turn-off for the sync box light sync.
// If a turn-off is already pending, this is a no-op.
func (m *Manager) scheduleLightSyncOff() {
	m.lightSyncOffMu.Lock()

	// If already pending, do nothing
	if m.lightSyncOffPending {
		m.logger.Debug("Light sync turn-off already pending, skipping duplicate")
		m.lightSyncOffMu.Unlock()
		return
	}

	m.lightSyncOffPending = true
	m.lightSyncOffCancel = make(chan struct{})
	cancelCh := m.lightSyncOffCancel
	m.lightSyncOffMu.Unlock()

	debounce := m.lightSyncOffDebounce
	m.logger.Debug("Scheduling light sync turn-off with debounce",
		zap.Duration("debounce", debounce))

	go func() {
		// Use a timer so we can cancel it
		timer := time.NewTimer(debounce)
		defer timer.Stop()

		select {
		case <-cancelCh:
			m.logger.Debug("Light sync turn-off cancelled")
			return
		case <-timer.C:
			// Debounce period elapsed, proceed with turn-off
		}

		m.lightSyncOffMu.Lock()
		m.lightSyncOffPending = false
		m.lightSyncOffMu.Unlock()

		m.logger.Info("Controlling sync box light sync",
			zap.String("action", "turn_off"),
			zap.String("entity_id", SyncBoxLightSyncEntity),
			zap.String("reason", "debounce elapsed"))

		err := m.haClient.CallService(m.ctx, "switch", "turn_off", map[string]interface{}{
			"entity_id": SyncBoxLightSyncEntity,
		})
		if err != nil {
			m.logger.Error("Failed to turn off sync box light sync", zap.Error(err))
		}
	}()
}

// cancelPendingLightSyncOff cancels any pending light sync turn-off.
func (m *Manager) cancelPendingLightSyncOff() {
	m.lightSyncOffMu.Lock()
	defer m.lightSyncOffMu.Unlock()

	if m.lightSyncOffPending && m.lightSyncOffCancel != nil {
		close(m.lightSyncOffCancel)
		m.lightSyncOffPending = false
		m.lightSyncOffCancel = nil
		m.logger.Debug("Cancelled pending light sync turn-off")
	}
}

// IsLightSyncOffPending returns whether a light sync turn-off is pending (for testing)
func (m *Manager) IsLightSyncOffPending() bool {
	m.lightSyncOffMu.Lock()
	defer m.lightSyncOffMu.Unlock()
	return m.lightSyncOffPending
}

// checkAndRecoverSyncBox checks if sync box recovery is needed and performs power cycle
func (m *Manager) checkAndRecoverSyncBox() {
	m.recoveryMu.Lock()

	// Check if recovery is already in progress
	if m.recoveryInProgress {
		m.logger.Debug("Recovery already in progress, skipping")
		m.recoveryMu.Unlock()
		return
	}

	m.recoveryInProgress = true
	m.recoveryMu.Unlock()

	defer func() {
		m.recoveryMu.Lock()
		m.recoveryInProgress = false
		m.recoveryMu.Unlock()
	}()

	// Debounce: wait before checking again (prevents false positives during HA restart)
	m.logger.Info("Sync box unavailable detected, waiting for debounce period",
		zap.Duration("delay", SyncBoxDebounceDelay))
	m.sleepFunc(SyncBoxDebounceDelay)

	// Re-check if sync box is still unavailable
	syncBoxState, err := m.haClient.GetState(SyncBoxSoftwarePowerEntity)
	if err != nil {
		m.logger.Error("Failed to get sync box state during recovery check", zap.Error(err))
		return
	}
	if syncBoxState == nil {
		m.logger.Error("Sync box state is nil during recovery check")
		return
	}
	if syncBoxState.State != "unavailable" {
		m.logger.Info("Sync box recovered on its own, no action needed",
			zap.String("current_state", syncBoxState.State))
		m.shadowTracker.UpdateSyncBoxAvailable(true)
		return
	}

	// Check if physical power is on - only attempt recovery if power is on
	physicalPowerState, err := m.haClient.GetState(SyncBoxPhysicalPowerEntity)
	if err != nil {
		m.logger.Error("Failed to get physical power state", zap.Error(err))
		return
	}
	if physicalPowerState == nil {
		m.logger.Error("Physical power state is nil during recovery check")
		return
	}
	if physicalPowerState.State != "on" {
		m.logger.Warn("Physical power is off - turning it back on",
			zap.String("physical_power_state", physicalPowerState.State))
		m.ensurePhysicalPowerOn()
		return
	}

	// Check recovery safeguards
	if !m.canAttemptRecovery() {
		return
	}

	// Perform the power cycle recovery
	m.performPowerCycleRecovery()
}

// canAttemptRecovery checks if we're allowed to attempt recovery based on safeguards
func (m *Manager) canAttemptRecovery() bool {
	now := m.timeNow()

	m.recoveryMu.Lock()
	defer m.recoveryMu.Unlock()

	// Reset daily counter if it's a new day
	if now.Sub(m.rebootCountResetAt) > 24*time.Hour {
		m.dailyRebootCount = 0
		m.rebootCountResetAt = now
	}

	// Check daily limit
	if m.dailyRebootCount >= SyncBoxMaxDailyReboots {
		m.logger.Error("Maximum daily reboots reached, skipping recovery",
			zap.Int("daily_count", m.dailyRebootCount),
			zap.Int("max_allowed", SyncBoxMaxDailyReboots))
		return false
	}

	// Check cooldown
	if !m.lastSyncBoxReboot.IsZero() && now.Sub(m.lastSyncBoxReboot) < SyncBoxRebootCooldown {
		m.logger.Warn("Sync box still unavailable but in cooldown period",
			zap.Duration("time_since_last_reboot", now.Sub(m.lastSyncBoxReboot)),
			zap.Duration("cooldown_required", SyncBoxRebootCooldown))
		return false
	}

	return true
}

// performPowerCycleRecovery performs the actual power cycle recovery sequence
func (m *Manager) performPowerCycleRecovery() {
	// Skip in read-only mode
	if m.readOnly {
		m.logger.Info("Skipping sync box power cycle recovery in read-only mode")
		return
	}

	m.logger.Warn("Initiating Hue Sync Box power cycle recovery")

	// Update tracking state
	m.recoveryMu.Lock()
	m.lastSyncBoxReboot = m.timeNow()
	m.dailyRebootCount++
	rebootCount := m.dailyRebootCount
	m.recoveryMu.Unlock()

	// Update shadow state with recovery info
	m.shadowTracker.UpdateLastRecovery(m.lastSyncBoxReboot, rebootCount)

	// Step 1: Turn off physical power
	m.logger.Info("Turning off sync box physical power")
	err := m.haClient.CallService(m.ctx, "switch", "turn_off", map[string]interface{}{
		"entity_id": SyncBoxPhysicalPowerEntity,
	})
	if err != nil {
		m.logger.Error("Failed to turn off sync box physical power", zap.Error(err))
		return
	}

	// Step 2: Wait for power cycle delay
	m.logger.Info("Waiting for power cycle delay",
		zap.Duration("delay", SyncBoxPowerCycleDelay))
	m.sleepFunc(SyncBoxPowerCycleDelay)

	// Step 3: Turn on physical power with retries
	for attempt := 1; attempt <= SyncBoxPowerOnMaxRetries; attempt++ {
		m.logger.Info("Turning on sync box physical power",
			zap.Int("attempt", attempt),
			zap.Int("max_attempts", SyncBoxPowerOnMaxRetries))

		err = m.haClient.CallService(m.ctx, "switch", "turn_on", map[string]interface{}{
			"entity_id": SyncBoxPhysicalPowerEntity,
		})
		if err == nil {
			m.logger.Info("Sync box power cycle recovery completed",
				zap.Int("daily_reboot_count", rebootCount),
				zap.Int("attempt", attempt))
			return
		}

		m.logger.Error("Failed to turn on sync box physical power (will retry)",
			zap.Int("attempt", attempt),
			zap.Int("max_attempts", SyncBoxPowerOnMaxRetries),
			zap.Error(err))

		if attempt < SyncBoxPowerOnMaxRetries {
			retryDelay := SyncBoxPowerOnRetryBaseDelay * time.Duration(1<<(attempt-1))
			m.logger.Info("Waiting before retry",
				zap.Duration("delay", retryDelay))
			m.sleepFunc(retryDelay)
		}
	}

	m.logger.Error("CRITICAL: All attempts to turn on sync box physical power failed during power cycle",
		zap.Int("attempts", SyncBoxPowerOnMaxRetries),
		zap.Int("daily_reboot_count", rebootCount))
}

// ensurePhysicalPowerOn turns on the Z-Wave switch with retries (no turn-off step).
// Used when physical power is found off during recovery — just needs to be turned back on.
func (m *Manager) ensurePhysicalPowerOn() {
	if m.readOnly {
		m.logger.Info("Skipping physical power-on in read-only mode")
		return
	}

	for attempt := 1; attempt <= SyncBoxPowerOnMaxRetries; attempt++ {
		m.logger.Info("Turning on sync box physical power",
			zap.Int("attempt", attempt),
			zap.Int("max_attempts", SyncBoxPowerOnMaxRetries))

		err := m.haClient.CallService(m.ctx, "switch", "turn_on", map[string]interface{}{
			"entity_id": SyncBoxPhysicalPowerEntity,
		})
		if err == nil {
			m.logger.Info("Sync box physical power turned on successfully",
				zap.Int("attempt", attempt))
			return
		}

		m.logger.Error("Failed to turn on sync box physical power (will retry)",
			zap.Int("attempt", attempt),
			zap.Int("max_attempts", SyncBoxPowerOnMaxRetries),
			zap.Error(err))

		if attempt < SyncBoxPowerOnMaxRetries {
			retryDelay := SyncBoxPowerOnRetryBaseDelay * time.Duration(1<<(attempt-1))
			m.logger.Info("Waiting before retry",
				zap.Duration("delay", retryDelay))
			m.sleepFunc(retryDelay)
		}
	}

	m.logger.Error("CRITICAL: All attempts to turn on sync box physical power failed",
		zap.Int("attempts", SyncBoxPowerOnMaxRetries))
}

// handleResetTVChange responds to the manual TV reset trigger
// (input_boolean.reset_tv, exposed to HomeKit via the Home Assistant bridge).
// Edge-detects false → true, immediately clears the boolean to prevent the
// reset from re-firing across restarts, then kicks off the reset sequence
// asynchronously so the state subscription handler returns promptly.
func (m *Manager) handleResetTVChange(key string, oldValue, newValue interface{}) {
	newReset, ok := newValue.(bool)
	if !ok {
		m.logger.Warn("resetTV value is not a boolean", zap.Any("value", newValue))
		return
	}
	if !newReset {
		return
	}

	m.logger.Info("Manual TV reset triggered via resetTV state variable")

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn resetTV boolean off")
	} else if err := m.stateManager.SetBool("resetTV", false); err != nil {
		m.logger.Error("Failed to turn resetTV off", zap.Error(err))
	}

	go m.PerformManualReset()
}

// PerformManualReset is the user-triggered counterpart to performPowerCycleRecovery.
// It restarts the Apple TV in addition to power-cycling the Hue Sync Box, recovering
// from a locked-up TV stack without waiting for the automatic unavailable-detection
// path. Unlike automatic recovery, this bypasses the cooldown/daily safeguards (the
// user is explicitly asking for action), but the daily reboot counter inside
// performPowerCycleRecovery still increments so excessive activity is visible in logs.
//
// Sequence:
//  1. Turn off Apple TV (media_player.turn_off)
//  2. Power-cycle the sync box via performPowerCycleRecovery
//  3. Wait ManualResetAppleTVBootDelay for the sync box to finish booting
//  4. Turn the Apple TV back on (media_player.turn_on)
func (m *Manager) PerformManualReset() {
	m.logger.Info("Beginning manual TV reset sequence")

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would manually reset TV (Apple TV power cycle + sync box power cycle)")
		return
	}

	// Take the recovery-in-progress flag so we don't collide with an in-flight
	// automatic recovery (or another manual press). Matches the gate used by
	// checkAndRecoverSyncBox.
	m.recoveryMu.Lock()
	if m.recoveryInProgress {
		m.recoveryMu.Unlock()
		m.logger.Info("Recovery already in progress, skipping manual reset")
		return
	}
	m.recoveryInProgress = true
	m.recoveryMu.Unlock()

	defer func() {
		m.recoveryMu.Lock()
		m.recoveryInProgress = false
		m.recoveryMu.Unlock()
	}()

	// Step 1: turn off Apple TV. Continue on error — sync box power cycle is
	// the load-bearing part of the fix.
	m.logger.Info("Turning off Apple TV", zap.String("entity_id", AppleTVEntity))
	if err := m.haClient.CallService(m.ctx, "media_player", "turn_off", map[string]interface{}{
		"entity_id": AppleTVEntity,
	}); err != nil {
		m.logger.Error("Failed to turn off Apple TV (continuing with sync box reset)", zap.Error(err))
	}

	// Step 2: power-cycle the sync box (reuses existing recovery logic).
	m.performPowerCycleRecovery()

	// Step 3: let the sync box finish booting before restoring the HDMI source.
	m.logger.Info("Waiting for sync box to finish booting before restoring Apple TV",
		zap.Duration("delay", ManualResetAppleTVBootDelay))
	m.sleepFunc(ManualResetAppleTVBootDelay)

	// Step 4: turn Apple TV back on.
	m.logger.Info("Turning Apple TV back on", zap.String("entity_id", AppleTVEntity))
	if err := m.haClient.CallService(m.ctx, "media_player", "turn_on", map[string]interface{}{
		"entity_id": AppleTVEntity,
	}); err != nil {
		m.logger.Error("Failed to turn on Apple TV after sync box reset", zap.Error(err))
		return
	}

	m.logger.Info("Manual TV reset sequence complete")
}

// GetRecoveryState returns the current recovery state for testing
func (m *Manager) GetRecoveryState() (lastReboot time.Time, dailyCount int, inProgress bool) {
	m.recoveryMu.Lock()
	defer m.recoveryMu.Unlock()
	return m.lastSyncBoxReboot, m.dailyRebootCount, m.recoveryInProgress
}
