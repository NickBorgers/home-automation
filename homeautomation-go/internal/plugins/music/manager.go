package music

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/pkg/plugin"

	"go.uber.org/zap"
)

// CurrentlyPlayingMusic represents the currently active music playback
type CurrentlyPlayingMusic struct {
	Type         string                  `json:"type"`
	URI          string                  `json:"uri"`
	MediaType    string                  `json:"media_type"`
	LeadPlayer   string                  `json:"leadPlayer"`
	Participants []ParticipantWithVolume `json:"participants"`
}

// ParticipantWithVolume represents a speaker with calculated volume
type ParticipantWithVolume struct {
	PlayerName    string          `json:"player_name"`
	BaseVolume    int             `json:"base_volume"`
	Volume        int             `json:"volume"`
	DefaultVolume int             `json:"default_volume"`
	LeaveMutedIf  []MuteCondition `json:"leave_muted_if"`
	ExcludeIf     []MuteCondition `json:"exclude_if"` // Phase 1: Zone exclusion conditions
}

// SpeakerResult tracks whether a speaker successfully joined the group
type SpeakerResult struct {
	Participant   ParticipantWithVolume
	Active        bool
	FailureReason string
}

// SpeakerGroupResult holds the results of building a speaker group
type SpeakerGroupResult struct {
	Results     []SpeakerResult // All speakers with their join status
	ActiveCount int             // Number of speakers that successfully joined
	FailedCount int             // Number of speakers that failed to join
	LeadActive  bool            // Whether the lead speaker is available
}

// SleepFunc is a function type for sleeping (allows test injection)
type SleepFunc func(time.Duration)

// MonitorDoneCallback is called when the playback health monitor exits (for test synchronization)
type MonitorDoneCallback func()

// Manager handles music mode selection and playback coordination
type Manager struct {
	ctx          context.Context // Shutdown context for graceful cancellation
	haClient     ha.HAClient
	stateManager *state.Manager
	config       *MusicConfig
	logger       *zap.Logger
	readOnly     bool
	timeProvider plugin.TimeProvider
	timezone     *time.Location // Configured timezone for day-of-week checks
	sleepFunc    SleepFunc      // Injectable sleep function for testing

	// Playback state
	playlistNumbers    map[string]int // Tracks playlist rotation per music type
	currentlyPlaying   *CurrentlyPlayingMusic
	playbackInProgress bool
	mu                 sync.RWMutex // Protects playback state

	// Shadow state tracking
	shadowState *shadowstate.MusicShadowState
	shadowMu    sync.RWMutex // Protects shadow state

	// Subscriptions for cleanup
	subscriptions []state.Subscription

	// Available media_player entities from Home Assistant
	availableSpeakers   map[string]bool // entity_id -> exists
	availableSpeakersMu sync.RWMutex

	// Sync tracking for tests
	syncWg sync.WaitGroup // Tracks pending rotation syncs

	// Fade-in goroutine tracking for cancellation
	// Prevents concurrent fade-ins on the same speaker and false human-override detection
	fadeInContexts   map[string]context.CancelFunc // entity_id -> cancel func
	fadeInContextsMu sync.Mutex

	// Playback health monitoring for auto-pause detection
	playbackMonitorCancel context.CancelFunc
	playbackMonitorMu     sync.Mutex

	// Test hook for deterministic synchronization (called when monitor goroutine exits)
	monitorDoneCallback MonitorDoneCallback

	// SoCo-CLI client for Tidal playback (nil if not configured)
	socoClient *SoCoClient

	// Phase 2: Multi-zone support
	zoneManager      *ZoneManager
	debounceDelay    time.Duration // debounce delay for zone trigger changes
	debounceDelaySet bool          // true if SetDebounceDelay was called explicitly

	// zoneStartRetryDelays are the waits between attempts to start a zone.
	// nil means defaultZoneStartRetryDelays.
	zoneStartRetryDelays []time.Duration

	// stopped is closed by Stop so that waiting zone start retries exit.
	stopped  chan struct{}
	stopOnce sync.Once

	// Startup reconciliation: cache of m3u playlist contents (URI -> set of track URIs).
	// Populated lazily on first lookup, kept for Manager lifetime — restart re-fetches.
	m3uCache   map[string]map[string]struct{}
	m3uCacheMu sync.Mutex

	// holdCtx is the context of hold-sensitive speaker commands. Entering the music hold cancels it,
	// so a command that is still retrying stops before it resends. Protected by shadowMu.
	holdCtx    context.Context
	holdCancel context.CancelFunc

	// These track the Home Assistant helper that stores the music hold. See music_hold.go.
	holdStoreMu   sync.Mutex  // serializes writes to the helper
	holdWanted    atomic.Bool // the value the plugin last wrote or tried to write
	holdUnsaved   atomic.Bool // the last write is still running, or it failed
	holdReleasing bool        // a reset cleared the helper but has not released the hold yet; protected by shadowMu

	// tidalQueues maps a lead speaker to the queue listing that automation loaded on it.
	// A different listing means someone queued other music, even when it is also from Tidal.
	tidalQueues   map[string]string
	tidalQueuesMu sync.Mutex
}

// NewManager creates a new Music manager
// If timeProvider is nil, it defaults to plugin.RealTimeProvider
// If timezone is nil, it defaults to time.Local
func NewManager(ctx context.Context, haClient ha.HAClient, stateManager *state.Manager, config *MusicConfig, logger *zap.Logger, readOnly bool, timeProvider plugin.TimeProvider, timezone *time.Location) *Manager {
	if timeProvider == nil {
		timeProvider = plugin.RealTimeProvider{}
	}
	if timezone == nil {
		timezone = time.Local
	}
	return &Manager{
		ctx:                ctx,
		stopped:            make(chan struct{}),
		haClient:           haClient,
		stateManager:       stateManager,
		config:             config,
		logger:             logger.Named("music"),
		readOnly:           readOnly,
		timeProvider:       timeProvider,
		timezone:           timezone,
		sleepFunc:          time.Sleep,
		playlistNumbers:    make(map[string]int),
		shadowState:        shadowstate.NewMusicShadowState(),
		subscriptions:      make([]state.Subscription, 0),
		playbackInProgress: false,
		availableSpeakers:  make(map[string]bool),
		fadeInContexts:     make(map[string]context.CancelFunc),
		m3uCache:           make(map[string]map[string]struct{}),
		tidalQueues:        make(map[string]string),
	}
}

// SetSleepFunc allows overriding the sleep function for testing
func (m *Manager) SetSleepFunc(fn SleepFunc) {
	m.sleepFunc = fn
}

// SetMonitorDoneCallback sets a callback to be invoked when the playback monitor exits.
// This allows tests to wait deterministically for the monitor goroutine to complete.
func (m *Manager) SetMonitorDoneCallback(fn MonitorDoneCallback) {
	m.monitorDoneCallback = fn
}

// SetSoCoClient sets the SoCo-CLI client for Tidal playback.
func (m *Manager) SetSoCoClient(client *SoCoClient) {
	m.socoClient = client
}

// SetZoneStartRetryDelays overrides the waits between attempts to start a
// zone whose lead speaker could not be given its playlist. The last delay
// repeats for as long as the zone stays active. Call before Start().
func (m *Manager) SetZoneStartRetryDelays(delays []time.Duration) {
	m.zoneStartRetryDelays = delays
}

// SetDebounceDelay overrides the zone trigger debounce delay.
// Can be called before or after Start(). Use 0 for immediate (synchronous)
// resolution in tests. In production, Start() sets the default of 500ms.
func (m *Manager) SetDebounceDelay(d time.Duration) {
	m.debounceDelay = d
	m.debounceDelaySet = true
	if m.zoneManager != nil {
		m.zoneManager.SetDebounceDelay(d)
	}
}

// SetDebounceDoneCallback sets a callback invoked after each debounce fires.
// This allows integration tests to wait deterministically for debounce completion.
func (m *Manager) SetDebounceDoneCallback(fn func()) {
	if m.zoneManager != nil {
		m.zoneManager.SetDebounceDoneCallback(fn)
	}
}

// GetActiveZones returns a copy of all currently active music zones.
// Returns nil if the zone manager hasn't been initialized yet.
// This is primarily used for testing and debugging.
func (m *Manager) GetActiveZones() []*Zone {
	if m.zoneManager == nil {
		return nil
	}
	return m.zoneManager.GetActiveZones()
}

// IsBedroomSleepPlaybackActive reports whether the Primary Bed speaker is in
// an authoritative active sleep or sleep-prep zone.
func (m *Manager) IsBedroomSleepPlaybackActive() bool {
	if m.zoneManager == nil {
		return false
	}
	return m.zoneManager.IsBedroomSleepPlaybackActive()
}

// Start begins monitoring state changes and managing music playback
func (m *Manager) Start() error {
	m.logger.Info("Starting Music Manager")

	// Ensure zones are always populated. LoadConfig calls ensureZones at load time,
	// but programmatically-constructed configs (e.g., in tests) may not have zones.
	// This guarantees the zone-based code path is always used (#639).
	m.config.ensureZones()

	// Initialize zone manager
	m.zoneManager = NewZoneManager(m, m.config, m.logger)
	// Apply debounce delay if explicitly set via SetDebounceDelay().
	// If not set, the zone manager uses its default (0 = immediate resolution).
	// Production debouncing is configured by the plugin adapter after Start().
	if m.debounceDelaySet {
		m.zoneManager.SetDebounceDelay(m.debounceDelay)
	}

	// Load playlist rotation state from Home Assistant (before any playback)
	m.loadPlaylistRotationFromHA()

	// Subscribe to musicPlaybackType changes (for stop handling and manual zone triggers).
	// dayPhase, isAnyoneAsleep, isAnyoneHome are handled by zone trigger subscriptions below.
	sub, err := m.stateManager.Subscribe("musicPlaybackType", m.handleMusicPlaybackTypeChange)
	if err != nil {
		return fmt.Errorf("failed to subscribe to musicPlaybackType: %w", err)
	}
	m.subscriptions = append(m.subscriptions, sub)

	// Subscribe to the manual audio reset trigger (input_boolean.audio_reset, exposed to HomeKit)
	sub, err = m.stateManager.Subscribe("audioReset", m.handleAudioResetChange)
	if err != nil {
		return fmt.Errorf("failed to subscribe to audioReset: %w", err)
	}
	m.subscriptions = append(m.subscriptions, sub)

	// Subscribe to the hold helper, so that a person can start or release the hold
	sub, err = m.stateManager.Subscribe("isMusicHoldActive", m.handleMusicHoldChange)
	if err != nil {
		return fmt.Errorf("failed to subscribe to isMusicHoldActive: %w", err)
	}
	m.subscriptions = append(m.subscriptions, sub)

	// Subscribe to all mute condition variables from participant configs
	muteConditionVars := m.collectMuteConditionVariables()
	for _, varName := range muteConditionVars {
		varNameCopy := varName // Capture loop variable
		sub, err = m.stateManager.Subscribe(varNameCopy, m.handleMuteConditionChange)
		if err != nil {
			// Log warning but don't fail - variable might not exist yet
			m.logger.Warn("Failed to subscribe to mute condition variable",
				zap.String("variable", varNameCopy),
				zap.Error(err))
			continue
		}
		m.subscriptions = append(m.subscriptions, sub)
		m.logger.Debug("Subscribed to mute condition variable",
			zap.String("variable", varNameCopy))
	}

	// Subscribe to zone trigger variables for zone resolution.
	// Uses SubscribeWithContext to receive correlation IDs for cross-plugin event tracking.
	// Zones are always present (ensureZones populates them at config load time).
	zoneTriggerVars := m.collectZoneTriggerVariables()
	for _, varName := range zoneTriggerVars {
		varNameCopy := varName
		sub, err = m.stateManager.SubscribeWithContext(varNameCopy, m.handleZoneTriggerChangeWithContext)
		if err != nil {
			m.logger.Warn("Failed to subscribe to zone trigger variable",
				zap.String("variable", varNameCopy),
				zap.Error(err))
			continue
		}
		m.subscriptions = append(m.subscriptions, sub)
		m.logger.Debug("Subscribed to zone trigger variable with context",
			zap.String("variable", varNameCopy))
	}

	// Refresh available speakers from Home Assistant
	if err := m.refreshAvailableSpeakers(); err != nil {
		m.logger.Warn("Failed to refresh available speakers on startup", zap.Error(err))
	}

	// Validate configured speakers exist in Home Assistant
	m.validateConfiguredSpeakers()

	// Log which path speaker commands will use (SoCo vs HA)
	m.logSpeakerCommandPath()

	// Perform initial zone resolution to start appropriate zones
	if m.zoneManager != nil {
		if err := m.zoneManager.ResolveZones("startup"); err != nil {
			m.logger.Error("Failed initial zone resolution", zap.Error(err))
		}
	}

	// An audio reset turned on while the app was down produces no change event, so it
	// would stay on and never run. Treat it as a fresh trigger.
	if pending, err := m.stateManager.GetBool("audioReset"); err == nil && pending {
		m.logger.Info("audioReset was already on at startup")
		m.handleAudioResetChange("audioReset", false, true)
	}

	m.logger.Info("Music Manager started successfully")
	return nil
}

// handleAudioResetChange responds to the manual audio reset trigger
// (input_boolean.audio_reset, exposed to HomeKit via the Home Assistant bridge).
// The name avoids the word "music": Siri heard "turn on music reset" as "play some music".
// It acts on the false → true edge only. It clears the stored music hold and then the boolean,
// so the reset cannot fire again after a restart. If the hold cannot be cleared, the boolean stays
// on until the reset has cleared it, so that a restart runs the reset again. It then runs Reset in a goroutine, because
// Reset blocks on speaker calls and the state callback must return quickly.
func (m *Manager) handleAudioResetChange(key string, oldValue, newValue interface{}) {
	triggered, ok := newValue.(bool)
	if !ok {
		m.logger.Warn("audioReset value is not a boolean", zap.Any("value", newValue))
		return
	}
	if !triggered {
		return
	}

	m.logger.Info("Manual audio reset triggered via audioReset state variable")

	acknowledge := func() {
		if m.readOnly {
			m.logger.Info("READ-ONLY: Would turn audioReset boolean off")
		} else if err := m.stateManager.SetBool("audioReset", false); err != nil {
			m.logger.Error("Failed to turn audioReset off", zap.Error(err))
		}
	}
	holdCleared := m.storeMusicHoldRelease() == nil
	if holdCleared {
		acknowledge()
	}

	go func() {
		if err := m.Reset(); err != nil {
			m.logger.Error("Audio reset failed", zap.Error(err))
		}
		if !holdCleared && !m.holdUnsaved.Load() {
			acknowledge()
		}
	}()
}

// Stop stops the Music Manager and cleans up subscriptions
func (m *Manager) Stop() {
	m.logger.Info("Stopping Music Manager")

	// Unsubscribe from all subscriptions
	for _, sub := range m.subscriptions {
		sub.Unsubscribe()
	}
	m.subscriptions = nil

	// Stop the playback health monitor. Without this the goroutine outlives the Manager
	// (and, with a no-op sleepFunc in tests, busy-polls for its full duration).
	m.cancelPlaybackMonitor()

	// End any zone start retries that are waiting for their next attempt.
	m.stopOnce.Do(func() { close(m.stopped) })

	m.logger.Info("Music Manager stopped")
}

// handleMusicPlaybackTypeChange is called when musicPlaybackType changes.
// The zone manager orchestrates playback directly via orchestrateZonePlayback
// when zones start. musicPlaybackType is set by startZone for fade-in safety
// check consistency.
//
// When musicPlaybackType is cleared to "", this triggers zone resolution to
// re-evaluate which zones should be active. Auto-triggered zones (morning,
// evening) continue playing; manually-triggered zones (wakeup, sex) stop
// because their musicPlaybackType fallback no longer matches.
//
// For manually-triggered zones (sex, wakeup) that are activated by setting
// musicPlaybackType directly, this handler triggers zone resolution so the
// zone manager can evaluate and start the appropriate zone.
func (m *Manager) handleMusicPlaybackTypeChange(key string, oldValue, newValue interface{}) {
	m.logger.Info("Music playback type changed",
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	newType, ok := newValue.(string)
	if !ok {
		m.logger.Error("Invalid musicPlaybackType value type")
		return
	}

	// If empty string, re-evaluate zones rather than stopping everything.
	// This ensures auto-triggered zones (morning, evening, etc.) continue playing
	// while manually-triggered zones (wakeup, sex) stop because their
	// musicPlaybackType fallback no longer matches (zone_manager.go getActiveZoneConfigs).
	//
	// Fix for issue #755: Previously this called StopAllZones which killed all zones
	// including the morning zone that was already playing. The morning zone then had
	// to restart from scratch (regroup speakers, fade in over ~6 minutes).
	if newType == "" {
		m.logger.Info("musicPlaybackType cleared, resolving zones to stop manually-triggered zones")
		if m.zoneManager != nil && !m.zoneManager.IsResolving() {
			if err := m.zoneManager.ResolveZones("musicPlaybackType cleared"); err != nil {
				m.logger.Error("Failed to resolve zones after musicPlaybackType cleared",
					zap.Error(err))
			}
		} else if m.zoneManager == nil {
			// Fallback when zone manager is not initialized (startup, tests)
			m.stopPlayback()
		}
		return
	}

	// Trigger zone resolution so the zone manager can evaluate which zones
	// should be active. This handles both manually-triggered zones (sex, wakeup)
	// and explicit musicPlaybackType changes from external sources (HA, API).
	//
	// Skip resolution if it would be re-entrant: startZone calls setMusicPlaybackType
	// which triggers this handler again. The zone is already being started, so
	// re-resolving would be redundant. We detect this via the resolvingZones flag.
	if m.zoneManager != nil && !m.zoneManager.IsResolving() {
		if err := m.zoneManager.ResolveZones("musicPlaybackType:" + newType); err != nil {
			m.logger.Error("Failed to resolve zones after musicPlaybackType change",
				zap.String("type", newType),
				zap.Error(err))
		}
	}
}

// collectMuteConditionVariables collects all unique variables from participant mute and exclude conditions.
// These are variables like isNickOfficeOccupied that need subscriptions for dynamic speaker unmuting,
// and variables like isMasterAsleep that control zone exclusion (Phase 1).
func (m *Manager) collectMuteConditionVariables() []string {
	// Use a map to collect unique variables
	varMap := make(map[string]bool)

	// Standard variables that are already subscribed to via explicit handlers
	alreadySubscribed := map[string]bool{
		"dayPhase":          true,
		"isAnyoneAsleep":    true,
		"isAnyoneHome":      true,
		"musicPlaybackType": true,
	}

	for _, mode := range m.config.Music {
		for _, participant := range mode.Participants {
			// Collect leave_muted_if variables
			for _, condition := range participant.LeaveMutedIf {
				if condition.Variable != "" && !alreadySubscribed[condition.Variable] {
					varMap[condition.Variable] = true
				}
			}
			// Phase 1: Also collect exclude_if variables for zone exclusion
			for _, condition := range participant.ExcludeIf {
				if condition.Variable != "" && !alreadySubscribed[condition.Variable] {
					varMap[condition.Variable] = true
				}
			}
		}
	}
	for _, rule := range m.config.HandsOff {
		for _, condition := range rule.When {
			if condition.Variable != "" && !alreadySubscribed[condition.Variable] {
				varMap[condition.Variable] = true
			}
		}
	}

	// Convert map to slice
	result := make([]string, 0, len(varMap))
	for varName := range varMap {
		result = append(result, varName)
	}

	return result
}

// collectZoneTriggerVariables collects all unique variables from zone trigger conditions.
// These are variables like isAnyoneAsleep that control zone activation (Phase 2).
// Supports both legacy Triggers and new TriggerGroups.
//
// Note: dayPhase, isAnyoneAsleep, and isAnyoneHome are NOT filtered out here even though
// they also have subscriptions via handleStateChange. When zones are configured,
// handleStateChange returns early (skipping legacy selectAppropriateMusicMode), so these
// variables MUST be subscribed to handleZoneTriggerChangeWithContext to trigger zone
// resolution. musicPlaybackType is excluded because it has its own dedicated handler
// (handleMusicPlaybackTypeChange) that should not trigger zone resolution.
func (m *Manager) collectZoneTriggerVariables() []string {
	varMap := map[string]bool{"isMasterAsleep": true}

	// Only musicPlaybackType is excluded — it has a dedicated handler
	// (handleMusicPlaybackTypeChange) and should not trigger zone resolution.
	// dayPhase, isAnyoneAsleep, and isAnyoneHome are intentionally NOT filtered
	// because when zones are configured, handleStateChange returns early, and
	// these variables must reach handleZoneTriggerChangeWithContext to trigger
	// zone resolution for routine daily transitions.
	alreadySubscribed := map[string]bool{
		"musicPlaybackType": true,
	}

	for _, zone := range m.config.Zones {
		// Legacy: zone.Triggers
		for _, trigger := range zone.Triggers {
			if trigger.Variable != "" && !alreadySubscribed[trigger.Variable] {
				varMap[trigger.Variable] = true
			}
		}

		// New: zone.TriggerGroups
		for _, group := range zone.TriggerGroups {
			for _, trigger := range group.Triggers {
				if trigger.Variable != "" && !alreadySubscribed[trigger.Variable] {
					varMap[trigger.Variable] = true
				}
			}
		}
	}

	result := make([]string, 0, len(varMap))
	for varName := range varMap {
		result = append(result, varName)
	}
	return result
}

// handleZoneTriggerChangeWithContext processes changes to zone trigger variables (Phase 2)
// with event correlation context for cross-plugin tracking.
// This schedules a debounced zone resolution to coalesce rapid state changes from a
// single logical event (e.g., wake-up sets isAnyoneAsleep, isMasterAsleep, isWakeSequenceActive
// within ~250ms) into one resolution, avoiding duplicate Sonos commands.
func (m *Manager) handleZoneTriggerChangeWithContext(ctx *state.EventContext, key string, oldValue, newValue interface{}) {
	m.logger.Info("Zone trigger variable changed",
		zap.String("correlation_id", ctx.CorrelationID),
		zap.String("variable", key),
		zap.Any("old_value", oldValue),
		zap.Any("new_value", newValue))

	// Schedule debounced zone resolution instead of resolving immediately.
	// This coalesces rapid triggers from a single logical event into one resolution.
	if m.zoneManager != nil {
		m.zoneManager.ScheduleResolve(ctx, "trigger:"+key)
	}
}

// handleMuteConditionChange processes changes to variables used in speaker mute and exclude conditions.
// This re-evaluates speaker states during active playback.
// Phase 1: For exclude_if changes, logs that zone composition changed but doesn't migrate speakers (Phase 3).
// For leave_muted_if changes, dynamically mutes/unmutes speakers within the current zone.
func (m *Manager) handleMuteConditionChange(key string, oldValue, newValue interface{}) {
	m.logger.Debug("Mute/exclude condition variable changed",
		zap.String("key", key),
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	// Check if music is currently playing
	m.mu.RLock()
	currentlyPlaying := m.currentlyPlaying
	musicType := ""
	if currentlyPlaying != nil {
		musicType = currentlyPlaying.Type
	}
	m.mu.RUnlock()

	if currentlyPlaying == nil || musicType == "" {
		m.logger.Debug("No music currently playing, ignoring condition change",
			zap.String("key", key))
		return
	}

	// Phase 1: Check if this variable affects zone exclusion for any configured speaker
	// When an exclude_if variable changes, the zone composition may have changed
	// (speakers that were excluded may now be eligible, or vice versa)
	// Dynamic speaker migration is Phase 3 - for now, log and require manual reset
	mode, ok := m.config.Music[musicType]
	if ok {
		for _, participant := range mode.Participants {
			for _, condition := range participant.ExcludeIf {
				if condition.Variable == key {
					m.logger.Info("Zone exclusion condition changed - zone composition may have changed",
						zap.String("speaker", participant.PlayerName),
						zap.String("variable", key),
						zap.Any("new_value", newValue),
						zap.String("music_type", musicType),
						zap.String("note", "Dynamic speaker migration is Phase 3 - use /api/plugins/music/reset to re-orchestrate"))
				}
			}
		}
	}

	m.logger.Info("Re-evaluating speaker mute conditions during active playback",
		zap.String("key", key),
		zap.String("music_type", musicType))

	// Re-evaluate each participant's mute conditions (leave_muted_if only)
	// Speakers in currentlyPlaying.Participants already passed exclude_if at orchestration time
	for _, participant := range currentlyPlaying.Participants {
		// Check if this participant uses the changed variable in their mute conditions
		usesVariable := false
		for _, condition := range participant.LeaveMutedIf {
			if condition.Variable == key {
				usesVariable = true
				break
			}
		}

		if !usesVariable {
			continue
		}

		// Re-evaluate whether this speaker should be unmuted
		shouldUnmute := m.shouldUnmuteSpeaker(participant)

		m.logger.Info("Re-evaluated speaker mute condition",
			zap.String("speaker", participant.PlayerName),
			zap.String("changed_variable", key),
			zap.Bool("should_unmute", shouldUnmute))

		if shouldUnmute {
			// Unmute the speaker (volume was already set during initial playback)
			m.unmuteSpeaker(participant)
		} else {
			// Mute the speaker
			m.muteSpeaker(participant)
		}
	}
}

// unmuteSpeaker unmutes a Sonos speaker.
// This is used during active playback when a room becomes occupied.
// Volume was already set to the target during initial playback (even for muted speakers),
// so unmuting will immediately play at the correct volume level.
func (m *Manager) unmuteSpeaker(participant ParticipantWithVolume) {
	if m.readOnly {
		m.logger.Debug("Read-only mode: would unmute speaker",
			zap.String("speaker", participant.PlayerName))
		return
	}

	m.logger.Info("Unmuting speaker",
		zap.String("speaker", participant.PlayerName))

	if err := m.speakerSetMute(participant.PlayerName, false); err != nil {
		m.logger.Error("Failed to unmute speaker",
			zap.String("speaker", participant.PlayerName),
			zap.Error(err))
	}
}

// muteSpeaker mutes a Sonos speaker.
// This is used during active playback when a room becomes unoccupied.
func (m *Manager) muteSpeaker(participant ParticipantWithVolume) {
	if m.readOnly {
		m.logger.Debug("Read-only mode: would mute speaker",
			zap.String("speaker", participant.PlayerName))
		return
	}

	m.logger.Info("Muting speaker",
		zap.String("speaker", participant.PlayerName))

	if err := m.speakerSetMute(participant.PlayerName, true); err != nil {
		m.logger.Error("Failed to mute speaker",
			zap.String("speaker", participant.PlayerName),
			zap.Error(err))
	}
}

// stopPlayback stops all music playback
func (m *Manager) stopPlayback() {
	// Cancel any active playback health monitor
	m.cancelPlaybackMonitor()

	// Fade out before stopping to prevent jarring audio cutoff
	m.fadeOutSpeakers()

	m.mu.Lock()
	lastPlaying := m.currentlyPlaying // Save before clearing
	m.currentlyPlaying = nil
	m.mu.Unlock()

	// Clear the currently playing music URI in Home Assistant
	if err := m.stateManager.SetString("currentlyPlayingMusicUri", ""); err != nil {
		if !errors.Is(err, state.ErrReadOnlyMode) {
			m.logger.Error("Failed to clear currently playing music URI", zap.Error(err))
		}
	}

	if m.readOnly {
		m.logger.Debug("Skipping playback stop in read-only mode")
		return
	}

	// Only set volume to 0 for speakers that were actually playing
	if lastPlaying == nil {
		m.logger.Debug("No active playback to stop")
		return
	}

	for _, participant := range lastPlaying.Participants {
		if err := m.speakerSetVolume(participant.PlayerName, 0); err != nil {
			m.logger.Error("Failed to set speaker volume to 0",
				zap.String("speaker", participant.PlayerName),
				zap.Error(err))
		}
	}

	m.logger.Info("Music playback stopped",
		zap.String("type", lastPlaying.Type),
		zap.Int("speaker_count", len(lastPlaying.Participants)))
}
