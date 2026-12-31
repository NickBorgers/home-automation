package lighting

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/pkg/lighthold"

	"go.uber.org/zap"
)

// defaultLightingDebounceDelay is how long evaluateAndActivateRoom waits for
// further trigger changes before actually running the room's scene logic.
// Arrival flips multiple presence variables in a ~500ms burst; without
// coalescing, the lighting plugin fires the same scene recall several times
// in quick succession and confuses the Hue Bridge's dynamic palette setup
// (see plan: 2026-05-25 incident).
const defaultLightingDebounceDelay = 300 * time.Millisecond

// twoStepRecallGap is the pause between the static and dynamic phases of a
// two-step scene recall on rooms with HasDynamics=true. Long enough for the
// bridge to settle the static recall on cold bulbs; short enough to feel
// instant to a person watching the room.
const twoStepRecallGap = 500 * time.Millisecond

// Manager handles lighting control and scene activation
type Manager struct {
	haClient      ha.HAClient
	stateManager  *state.Manager
	config        *HueConfig
	logger        *zap.Logger
	readOnly      bool
	shadowTracker *shadowstate.LightingTracker
	lightHolds    *lighthold.Hub

	// Subscription helper for automatic shadow state input capture
	subHelper *shadowstate.SubscriptionHelper

	// Context for graceful shutdown
	ctx context.Context

	// Per-room context cancellation to prevent stale commands from
	// retry loops overriding newer actions for the same room.
	roomContexts   map[string]context.CancelFunc
	roomContextsMu sync.Mutex

	// vacuumLightMu makes vacuum light commands run one at a time. See vacuumlight.go.
	vacuumLightMu sync.Mutex
	vacuumTaken   map[string][]string // by room: lights to turn off when the robot leaves; guarded by vacuumLightMu
	// vacuumCancels stops a room's vacuum light command that still retries when the room turns on.
	vacuumCancels   map[string]context.CancelFunc
	vacuumCancelsMu sync.Mutex

	// Dark but awake. darkPending holds the opted-in rooms that still owe their entry turn-off: the
	// entry was skipped (external control) or failed (a registry or state lookup). darkLuxCtx carries
	// the lux commands of opted-in rooms; entry cancels it so a command in retry backoff cannot relight.
	darkMu        sync.Mutex
	darkPending   map[string]bool
	darkLuxCtx    context.Context
	darkLuxCancel context.CancelFunc

	// Tracks the last applied action ("on" or "off") per room so an off→on session
	// can clear a manual lux hold.
	lastRoomAction   map[string]string
	lastRoomActionMu sync.Mutex

	// clock abstracts time operations for testability. Defaults to RealClock;
	// override with SetClock for tests.
	clock clock.Clock

	// Per-room debounce coalesces rapid evaluateAndActivateRoom calls into a
	// single delayed evaluation. Arrival flips multiple presence variables in
	// a sub-second burst; without this, the same scene fires several times
	// back-to-back and destabilizes the Hue Bridge.
	debounceMu    sync.Mutex
	roomDebounces map[string]*roomDebounce
	debounceDelay time.Duration

	// Lux-target control (see luxcontrol.go). luxMu guards luxRooms and luxOutdoor.
	anchorResolver   AnchorResolver
	luxMu            sync.Mutex
	luxRooms         map[string]*luxRoomState
	luxOutdoor       *smoother
	luxSensorOffline atomic.Bool
	luxStop          chan struct{}
	luxDone          chan struct{}

	colorMix        colorMixState
	colorTrackingMu sync.Mutex

	brightnessTrackingMu      sync.Mutex
	brightnessTrackingBusy    bool
	brightnessTrackingPending string // reason of a waiting apply, empty when none
	colorTargetOn             atomic.Bool
	cachedColor               *shadowstate.TrackedLightColor
	lastAppliedColor          *shadowstate.TrackedLightColor
	areaCacheMu               sync.Mutex
	areaEntities              map[string][]string
	holidayLights             map[string]string // holiday light entity ID -> its area ("" for none)
	areaCacheUpdated          time.Time
}

// roomDebounce tracks a pending coalesced evaluation for a single room.
type roomDebounce struct {
	timer           clock.Timer
	pendingDayPhase string
	pendingTriggers []string
}

// NewManager creates a new Lighting Control manager
func NewManager(ctx context.Context, haClient ha.HAClient, stateManager *state.Manager, config *HueConfig, logger *zap.Logger, readOnly bool, registry *shadowstate.SubscriptionRegistry) *Manager {
	shadowTracker := shadowstate.NewLightingTracker()

	return &Manager{
		haClient:       haClient,
		stateManager:   stateManager,
		config:         config,
		logger:         logger.Named("lighting"),
		readOnly:       readOnly,
		shadowTracker:  shadowTracker,
		subHelper:      shadowstate.NewSubscriptionHelper(haClient, stateManager, registry, shadowTracker, "lighting", logger.Named("lighting")),
		ctx:            ctx,
		vacuumTaken:    make(map[string][]string),
		vacuumCancels:  make(map[string]context.CancelFunc),
		roomContexts:   make(map[string]context.CancelFunc),
		lastRoomAction: make(map[string]string),
		clock:          clock.NewRealClock(),
		roomDebounces:  make(map[string]*roomDebounce),
		luxRooms:       make(map[string]*luxRoomState),
		areaEntities:   make(map[string][]string),
		// Default 0 means "fire synchronously"; the plugin adapter's Start()
		// sets the production delay so tests that don't go through the adapter
		// stay deterministic (no timer coordination required).
		debounceDelay: 0,
	}
}

// SetClock overrides the time source. Intended for tests using clock.MockClock.
func (m *Manager) SetClock(c clock.Clock) {
	m.clock = c
}

// SetLightHolds sets the hub used to protect lights held by other plugins.
func (m *Manager) SetLightHolds(h *lighthold.Hub) {
	m.lightHolds = h
}

// SetDebounceDelay overrides the per-room debounce delay. Intended for tests.
// Set to 0 to disable coalescing (each evaluateAndActivateRoom fires synchronously).
func (m *Manager) SetDebounceDelay(d time.Duration) {
	m.debounceMu.Lock()
	defer m.debounceMu.Unlock()
	m.debounceDelay = d
}

// Start begins monitoring lighting state and triggers
func (m *Manager) Start() error {
	m.logger.Info("Starting Lighting Control Manager")

	// Subscribe to day phase changes (shadow inputs captured automatically)
	if err := m.subHelper.SubscribeToState("dayPhase", m.handleDayPhaseChange); err != nil {
		return fmt.Errorf("failed to subscribe to dayPhase: %w", err)
	}

	// Subscribe to sun event changes
	if err := m.subHelper.SubscribeToState("sunevent", m.handleSunEventChange); err != nil {
		return fmt.Errorf("failed to subscribe to sunevent: %w", err)
	}

	// Subscribe to presence changes that might affect lighting
	if err := m.subHelper.SubscribeToState("isAnyoneHome", m.handlePresenceChange); err != nil {
		return fmt.Errorf("failed to subscribe to isAnyoneHome: %w", err)
	}

	// Subscribe to TV state for brightness adjustments
	if err := m.subHelper.SubscribeToState("isTVPlaying", m.handleTVStateChange); err != nil {
		return fmt.Errorf("failed to subscribe to isTVPlaying: %w", err)
	}

	// Subscribe to sleep state changes
	if err := m.subHelper.SubscribeToState("isEveryoneAsleep", m.handleSleepStateChange); err != nil {
		return fmt.Errorf("failed to subscribe to isEveryoneAsleep: %w", err)
	}

	if err := m.subHelper.SubscribeToState("isMasterAsleep", m.handleSleepStateChange); err != nil {
		return fmt.Errorf("failed to subscribe to isMasterAsleep: %w", err)
	}

	// Subscribe to guest presence
	if err := m.subHelper.SubscribeToState("isHaveGuests", m.handlePresenceChange); err != nil {
		return fmt.Errorf("failed to subscribe to isHaveGuests: %w", err)
	}

	if err := m.subHelper.SubscribeToState("isDarkButAwake", m.handleDarkButAwakeChange); err != nil {
		return fmt.Errorf("failed to subscribe to isDarkButAwake: %w", err)
	}

	// Subscribe to Christmas mode: scenes switch to their Christmas variants and back
	if err := m.subHelper.SubscribeToState("isChristmasMode", m.handleChristmasModeChange); err != nil {
		return fmt.Errorf("failed to subscribe to isChristmasMode: %w", err)
	}

	// Subscribe to Bright mode: rooms that are on switch to their Bright scenes and back
	if err := m.subHelper.SubscribeToState("isBrightMode", m.handleBrightModeChange); err != nil {
		return fmt.Errorf("failed to subscribe to isBrightMode: %w", err)
	}

	// Subscribe to the manual lighting reset trigger (input_boolean.lighting_reset, exposed to HomeKit)
	if err := m.subHelper.SubscribeToState("lightingReset", m.handleLightingResetChange); err != nil {
		return fmt.Errorf("failed to subscribe to lightingReset: %w", err)
	}

	// Subscribe to all occupancy and condition variables from room configs
	occupancyVars := m.collectConditionVariables()
	for _, varName := range occupancyVars {
		if err := m.subHelper.SubscribeToState(varName, m.handleOccupancyChange); err != nil {
			// Log warning but don't fail - variable might not exist yet
			m.logger.Warn("Failed to subscribe to condition variable",
				zap.String("variable", varName),
				zap.Error(err))
			continue
		}
		m.logger.Debug("Subscribed to condition variable",
			zap.String("variable", varName))
	}
	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if room.LuxControl == nil || room.LuxControl.PresenceOverride == nil {
			continue
		}
		variable := room.LuxControl.PresenceOverride.Variable
		if err := m.subHelper.SubscribeToState(variable, func(key string, oldValue, newValue interface{}) {
			m.handleLuxPresenceChange(room, key, oldValue, newValue)
		}); err != nil {
			m.logger.Warn("Failed to subscribe to lux presence variable", zap.String("variable", variable), zap.Error(err))
		}
	}

	if m.hasVacuumLights() {
		if err := m.subHelper.SubscribeToState("robotVacuumArea", m.handleVacuumAreaChange); err != nil {
			return fmt.Errorf("failed to subscribe to robotVacuumArea: %w", err)
		}
		if err := m.subHelper.SubscribeToState("isDarkOutside", m.handleVacuumDarkChange); err != nil {
			return fmt.Errorf("failed to subscribe to isDarkOutside for vacuum lights: %w", err)
		}
	}

	// Initialize shadow state with current input values (after all subscriptions registered)
	if err := m.startColorMix(); err != nil {
		return fmt.Errorf("failed to start color mix: %w", err)
	}
	if err := m.startLux(); err != nil {
		return fmt.Errorf("failed to start lux control: %w", err)
	}
	if err := m.startColorTracking(); err != nil {
		return fmt.Errorf("failed to start color tracking: %w", err)
	}
	if err := m.startBrightnessTracking(); err != nil {
		return fmt.Errorf("failed to start brightness tracking: %w", err)
	}

	m.subHelper.CaptureInitialInputs()
	if phase, err := m.stateManager.GetString("dayPhase"); err == nil {
		synced, _ := m.stateManager.SyncedString("dayPhase")
		if phase == "night" || synced == "night" {
			m.setAllNightLights(phase == "night", "startup")
		}
	}
	m.applyTrackedBrightness("startup")

	// A reset turned on while the app was down produces no change event, so it
	// would stay on and never run. Treat it as a fresh trigger. The reset
	// re-applies every scene, so the missed phase check below is not needed.
	if pending, err := m.stateManager.GetBool("lightingReset"); err == nil && pending {
		m.logger.Info("lightingReset was already on at startup")
		m.handleLightingResetChange("lightingReset", false, true)
	} else {
		if on, _ := m.stateManager.GetBool("isDarkButAwake"); on {
			m.handleDarkButAwakeChange("isDarkButAwake", false, true)
		}
		m.applyPhaseChangeMissedAtStartup()
	}

	m.logger.Info("Lighting Control Manager started successfully")
	return nil
}

// Stop stops the Lighting Control Manager and cleans up subscriptions
func (m *Manager) Stop() {
	m.logger.Info("Stopping Lighting Control Manager")

	// Cancel all pending debounce timers so callbacks don't fire after Stop.
	m.debounceMu.Lock()
	for _, rd := range m.roomDebounces {
		if rd.timer != nil {
			rd.timer.Stop()
		}
	}
	m.debounceMu.Unlock()

	m.stopLux()
	if m.colorMix.pico != nil {
		if err := m.colorMix.pico.Unsubscribe(); err != nil {
			m.logger.Warn("Failed to unsubscribe from color mix Pico", zap.Error(err))
		}
	}

	// Cancel all in-flight room operations
	m.cancelAllRoomContexts()

	// Unsubscribe from all subscriptions
	m.subHelper.UnsubscribeAll()

	m.logger.Info("Lighting Control Manager stopped")
}

// getRoomContext cancels any in-flight operation for the room and returns a fresh context.
// Follows the pattern from music plugin's startFadeInWithContext (fadein.go:570-586).
func (m *Manager) getRoomContext(roomName string) context.Context {
	m.roomContextsMu.Lock()
	defer m.roomContextsMu.Unlock()
	if cancel, exists := m.roomContexts[roomName]; exists {
		cancel()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.roomContexts[roomName] = cancel
	return ctx
}

// cancelAllRoomContexts cancels all in-flight room operations.
func (m *Manager) cancelAllRoomContexts() {
	m.roomContextsMu.Lock()
	defer m.roomContextsMu.Unlock()
	for _, cancel := range m.roomContexts {
		cancel()
	}
	m.roomContexts = make(map[string]context.CancelFunc)
}

// handleDayPhaseChange processes day phase changes and activates scenes
func (m *Manager) handleDayPhaseChange(key string, oldValue, newValue interface{}) {
	newPhase, ok := newValue.(string)
	if !ok {
		m.logger.Warn("Day phase value is not a string", zap.Any("value", newValue))
		return
	}

	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Day phase changed, activating scenes",
		zap.Any("old", oldValue),
		zap.String("new", newPhase))
	if (newPhase == "night") != (oldValue == "night") {
		m.setAllNightLights(newPhase == "night", key)
		tracking := m.config.BrightnessTracking
		if newPhase != "night" && tracking != nil && m.config.AllNightLights[tracking.TargetEntity] > 0 {
			m.applyTrackedBrightness("night ended")
		}
	}

	// Activate scenes for all rooms based on new day phase
	// dayPhase changes always affect all rooms (like "reset" in Node-RED)
	m.activateScenesForAllRooms(newPhase, key)
}

// applyPhaseChangeMissedAtStartup applies scenes once if dayPhase or sunevent changed
// after the startup sync but before lighting subscribed. The day phase plugin starts
// first, so a phase boundary that passed while the app was down is set before
// lighting listens. If neither changed, it does nothing, so a restart does not undo
// manual light changes.
func (m *Manager) applyPhaseChangeMissedAtStartup() {
	for _, key := range []string{"dayPhase", "sunevent"} {
		synced, ok := m.stateManager.SyncedString(key)
		if !ok {
			continue
		}
		current, err := m.stateManager.GetString(key)
		if err != nil || current == synced {
			continue
		}
		// When the triggering key is "dayPhase", current already holds the phase.
		// When it is "sunevent", we still need to read dayPhase separately.
		dayPhase := current
		if key != "dayPhase" {
			dayPhase, err = m.stateManager.GetString("dayPhase")
			if err != nil {
				m.logger.Error("Failed to get dayPhase", zap.Error(err))
				return
			}
		}
		m.logger.Info("Day phase changed during startup, activating scenes",
			zap.String("key", key),
			zap.String("synced", synced),
			zap.String("current", current))
		m.activateScenesForAllRooms(dayPhase, "startup:"+key)
		return
	}
}

// handleSunEventChange processes sun event changes
func (m *Manager) handleSunEventChange(key string, oldValue, newValue interface{}) {
	newEvent, ok := newValue.(string)
	if !ok {
		m.logger.Warn("Sun event value is not a string", zap.Any("value", newValue))
		return
	}

	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Sun event changed",
		zap.Any("old", oldValue),
		zap.String("new", newEvent))

	// Sun events might trigger scene changes
	// Get current day phase and reactivate scenes
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	// sunevent changes always affect all rooms (like "reset" in Node-RED)
	m.activateScenesForAllRooms(dayPhase, key)
}

// handlePresenceChange processes presence changes
func (m *Manager) handlePresenceChange(key string, oldValue, newValue interface{}) {
	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Presence state changed",
		zap.String("key", key),
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	// The house is empty: the day is over for manual holds.
	if key == "isAnyoneHome" && newValue == false {
		m.clearAllLuxHolds("everyone left")
	}

	// Re-evaluate all rooms, filtering by relevance
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	m.evaluateAllRooms(dayPhase, key)
}

// handleTVStateChange processes TV state changes
func (m *Manager) handleTVStateChange(key string, oldValue, newValue interface{}) {
	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("TV state changed",
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	// Re-evaluate rooms that depend on TV state, filtering by relevance
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	m.evaluateAllRooms(dayPhase, key)
}

// handleSleepStateChange processes sleep state changes
func (m *Manager) handleSleepStateChange(key string, oldValue, newValue interface{}) {
	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Sleep state changed",
		zap.String("key", key),
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	if key == "isMasterAsleep" && newValue == true {
		m.clearDarkButAwake()
	}

	// Everyone asleep ends the day, and with it every manual hold.
	if key == "isEveryoneAsleep" && newValue == true {
		m.clearAllLuxHolds("everyone asleep")
	}

	// Re-evaluate all rooms, filtering by relevance
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	m.evaluateAllRooms(dayPhase, key)
}

// handleDarkButAwakeChange reconciles the opted-in rooms on entry and exit.
func (m *Manager) handleDarkButAwakeChange(key string, _, newValue interface{}) {
	if asleep, _ := m.stateManager.GetBool("isMasterAsleep"); newValue == true && asleep {
		m.clearDarkButAwake()
		return
	}
	m.startDarkButAwake(newValue == true)
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}
	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if room.DarkButAwake {
			m.evaluateAndActivateRoom(room, dayPhase, key)
		}
	}
}

// startDarkButAwake marks every opted-in room as owing its entry turn-off when the mode turns on,
// and cancels their lux commands that wait in a service retry. Mode exit clears the marks.
func (m *Manager) startDarkButAwake(on bool) {
	m.darkMu.Lock()
	defer m.darkMu.Unlock()
	m.darkPending = make(map[string]bool)
	if !on {
		return
	}
	for i := range m.config.Rooms {
		if m.config.Rooms[i].DarkButAwake {
			m.darkPending[m.config.Rooms[i].HueGroup] = true
		}
	}
	if m.darkLuxCancel != nil {
		m.darkLuxCancel()
		m.darkLuxCtx, m.darkLuxCancel = nil, nil
	}
}

// darkTurnOffPending reports whether the room still owes its Dark but awake entry turn-off.
func (m *Manager) darkTurnOffPending(room *RoomConfig) bool {
	m.darkMu.Lock()
	defer m.darkMu.Unlock()
	return m.darkPending[room.HueGroup]
}

// darkTurnOffDone records that the room's entry turn-off ran, or that a manual hold replaced it.
func (m *Manager) darkTurnOffDone(room *RoomConfig) {
	m.darkMu.Lock()
	defer m.darkMu.Unlock()
	delete(m.darkPending, room.HueGroup)
}

// errChristmasSceneOwnsRoom refuses a lux write while the room's own Christmas scene has the lights.
var errChristmasSceneOwnsRoom = errors.New("the room's Christmas scene owns the lights")

// luxCommandContext returns the context for a lux command to the room's lights. The handoff to the
// room's Christmas scene cancels it (beginChristmasHandoff), and so does Dark but awake entry for an
// opted-in room. While the Christmas scene owns the room, it returns errChristmasSceneOwnsRoom.
func (m *Manager) luxCommandContext(room *RoomConfig) (context.Context, error) {
	parent := m.ctx
	if room.DarkButAwake {
		m.darkMu.Lock()
		if m.darkLuxCtx == nil {
			m.darkLuxCtx, m.darkLuxCancel = context.WithCancel(m.ctx)
		}
		parent = m.darkLuxCtx
		m.darkMu.Unlock()
	}
	m.luxMu.Lock()
	defer m.luxMu.Unlock()
	st := m.luxRoom(room.HueGroup)
	if st.christmasOwns {
		return nil, errChristmasSceneOwnsRoom
	}
	// A cancelled context (a handoff, or a cancelled parent) is replaced, so later writes can run.
	if st.sendCtx == nil || st.sendCtx.Err() != nil {
		st.sendCtx, st.sendCancel = context.WithCancel(parent)
	}
	return st.sendCtx, nil
}

func (m *Manager) clearDarkButAwake() {
	if on, _ := m.stateManager.GetBool("isDarkButAwake"); !on || m.readOnly {
		return
	}
	if err := m.stateManager.SetBool("isDarkButAwake", false); err != nil {
		m.logger.Error("Failed to clear Dark but awake", zap.Error(err))
	}
}

func (m *Manager) darkButAwake(room *RoomConfig) bool {
	if !room.DarkButAwake {
		return false
	}
	on, _ := m.stateManager.GetBool("isDarkButAwake")
	return on
}

// handleChristmasModeChange re-applies scenes when Christmas mode turns on or off, so
// the Christmas variants appear (or go away) without waiting for the next day phase.
// Only rooms whose conditions say "on" are re-applied. Rooms that are off, skipped
// (for example while the TV plays) or have no matching condition are left alone.
// When the mode turns on, holiday lights in rooms that are on, and holiday lights in
// no configured room, turn on. The christmas plugin turns them all off when it turns off.
func (m *Manager) handleChristmasModeChange(key string, oldValue, newValue interface{}) {
	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Christmas mode changed, re-applying scenes in rooms that are on",
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	// Re-read the registry so a light labelled since the last read is included.
	m.invalidateAreaCache()
	if newValue == true {
		m.turnOnUnmatchedHolidayLights(key)
	}

	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	// Re-applying a room that is on also turns on its holiday lights while the mode is on.
	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if action, _ := m.evaluateConditions(room); action != "on" {
			m.logger.Debug("Christmas mode change: room not on, leaving it alone",
				zap.String("room", room.HueGroup),
				zap.String("action", action))
			continue
		}
		m.evaluateAndActivateRoom(room, dayPhase, key)
	}
}

// handleBrightModeChange re-applies scenes when Bright mode turns on or off. Like a
// Christmas mode change, it only touches rooms whose conditions say "on": Bright never
// turns on a room that should be off, and rooms that are skipped or held keep their lights.
func (m *Manager) handleBrightModeChange(key string, oldValue, newValue interface{}) {
	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Bright mode changed, re-applying scenes in rooms that are on",
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if action, _ := m.evaluateConditions(room); action != "on" {
			m.logger.Debug("Bright mode change: room not on, leaving it alone",
				zap.String("room", room.HueGroup),
				zap.String("action", action))
			continue
		}
		m.evaluateAndActivateRoom(room, dayPhase, key)
	}
}

// collectConditionVariables collects all unique variables from room conditions
// These are variables like isNickOfficeOccupied, isKitchenOccupied that need subscriptions
func (m *Manager) collectConditionVariables() []string {
	// Use a map to collect unique variables
	varMap := make(map[string]bool)

	// Standard variables that are already subscribed to via explicit handlers
	alreadySubscribed := map[string]bool{
		"dayPhase":         true,
		"sunevent":         true,
		"isAnyoneHome":     true,
		"isTVPlaying":      true,
		"isEveryoneAsleep": true,
		"isMasterAsleep":   true,
		"isHaveGuests":     true,
		"isChristmasMode":  true,
		"isDarkButAwake":   true,
		"isBrightMode":     true,
	}

	for _, room := range m.config.Rooms {
		// Collect all condition variables from this room
		for _, varName := range room.GetConditionVariables() {
			if varName != "" && !alreadySubscribed[varName] {
				varMap[varName] = true
			}
		}
		// The away night light turns on and off as it gets dark and light outside.
		if room.AwayNightLight != nil {
			varMap["isDarkOutside"] = true
		}
	}

	// Convert map to slice
	result := make([]string, 0, len(varMap))
	for varName := range varMap {
		result = append(result, varName)
	}

	return result
}

// handleOccupancyChange processes occupancy and other room-specific condition changes
func (m *Manager) handleOccupancyChange(key string, oldValue, newValue interface{}) {
	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	m.logger.Info("Occupancy/condition state changed",
		zap.String("key", key),
		zap.Any("old", oldValue),
		zap.Any("new", newValue))

	// Get current day phase for scene activation
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		m.logger.Error("Failed to get dayPhase", zap.Error(err))
		return
	}

	// Evaluate rooms that use this variable
	m.evaluateAllRooms(dayPhase, key)
}

func (m *Manager) handleLuxPresenceChange(room *RoomConfig, key string, oldValue, newValue interface{}) {
	m.logger.Info("Lux presence state changed", zap.String("room", room.HueGroup), zap.String("key", key),
		zap.Any("old", oldValue), zap.Any("new", newValue))
	m.luxEvaluate(room, key)
}

// activateScenesForAllRooms activates scenes for all configured rooms
func (m *Manager) activateScenesForAllRooms(dayPhase string, trigger string) {
	for _, room := range m.config.Rooms {
		m.evaluateAndActivateRoom(&room, dayPhase, trigger)
	}
}

// evaluateAllRooms re-evaluates all rooms and activates scenes as needed
// Only evaluates rooms where the trigger variable is relevant (matches Node-RED)
func (m *Manager) evaluateAllRooms(dayPhase string, trigger string) {
	for _, room := range m.config.Rooms {
		// Check if this trigger is relevant to this room
		if m.isTopicRelevant(&room, trigger) {
			m.evaluateAndActivateRoom(&room, dayPhase, trigger)
		} else {
			m.logger.Debug("Skipping room evaluation - trigger not relevant",
				zap.String("room", room.HueGroup),
				zap.String("trigger", trigger))
		}
	}
}

// evaluateAndActivateRoom is the public entry point. It debounces evaluations
// per room so a burst of rapid trigger changes (e.g. multiple presence
// variables flipping during arrival) collapses to a single scene activation.
func (m *Manager) evaluateAndActivateRoom(room *RoomConfig, dayPhase string, trigger string) {
	m.debounceMu.Lock()
	delay := m.debounceDelay
	rd, exists := m.roomDebounces[room.HueGroup]
	if !exists {
		rd = &roomDebounce{}
		m.roomDebounces[room.HueGroup] = rd
	}
	rd.pendingDayPhase = dayPhase
	rd.pendingTriggers = append(rd.pendingTriggers, trigger)

	if delay <= 0 {
		// Fire synchronously — used by tests that don't want timer coordination.
		m.debounceMu.Unlock()
		m.fireRoomDebounce(room)
		return
	}

	// Stop the previous timer. If the RealClock goroutine is mid-fire it blocks on
	// debounceMu and exits cleanly once we release — no deadlock.
	if rd.timer != nil {
		rd.timer.Stop()
	}
	roomCopy := room
	rd.timer = m.clock.AfterFunc(delay, func() {
		m.fireRoomDebounce(roomCopy)
	})
	m.logger.Debug("Debounce: scheduled room evaluation",
		zap.String("room", room.HueGroup),
		zap.String("trigger", trigger),
		zap.Duration("delay", delay))
	m.debounceMu.Unlock()
}

// fireRoomDebounce runs the actual evaluation for a room using whatever
// dayPhase and triggers accumulated during the debounce window.
func (m *Manager) fireRoomDebounce(room *RoomConfig) {
	m.debounceMu.Lock()
	rd, exists := m.roomDebounces[room.HueGroup]
	if !exists || rd == nil {
		m.debounceMu.Unlock()
		return
	}
	dayPhase := rd.pendingDayPhase
	triggers := rd.pendingTriggers
	rd.pendingDayPhase = ""
	rd.pendingTriggers = nil
	rd.timer = nil
	m.debounceMu.Unlock()

	if len(triggers) == 0 {
		// Nothing pending (timer stopped before fire); skip.
		return
	}

	combinedTrigger := triggers[len(triggers)-1]
	if len(triggers) > 1 {
		combinedTrigger = "debounced:" + strings.Join(triggers, "+")
		m.logger.Info("Debounce: firing coalesced room evaluation",
			zap.String("room", room.HueGroup),
			zap.String("trigger", combinedTrigger),
			zap.Int("coalesced_count", len(triggers)))
	}

	if slices.Contains(triggers, "isDarkButAwake") {
		combinedTrigger = "isDarkButAwake"
	}
	m.doEvaluateAndActivateRoom(room, dayPhase, combinedTrigger)
}

// doEvaluateAndActivateRoom evaluates a room's conditions and activates the appropriate scene
func (m *Manager) doEvaluateAndActivateRoom(room *RoomConfig, dayPhase string, trigger string) {
	m.logger.Debug("Evaluating room",
		zap.String("room", room.HueGroup),
		zap.String("area_id", room.HASSAreaID),
		zap.String("day_phase", dayPhase),
		zap.String("trigger", trigger))

	// Evaluate conditions in order - first matching condition wins
	action, matchedVar := m.evaluateConditions(room)
	if action == "dark" && trigger != "isDarkButAwake" && !m.darkTurnOffPending(room) {
		// The entry turn-off already ran. Later phase and occupancy changes must not
		// repeat it, so a light that someone turns on by hand stays on.
		m.recordAction(room.HueGroup, "suppressed", "Dark but awake suppressed automatic lighting", "", false, trigger)
		return
	}

	// A new operation supersedes any in-flight operation for this room.
	roomCtx := m.getRoomContext(room.HueGroup)
	if room.DarkButAwake && action == "on" && trigger == "isDarkButAwake" {
		// Clearing the toggle at bedtime must not recall the awake scene, even
		// before the derived sleep variables have caught up.
		asleep, _ := m.stateManager.GetBool("isMasterAsleep")
		home, _ := m.stateManager.GetBool("isAnyoneHome")
		if asleep || !home {
			return
		}
	}

	m.logger.Debug("Room evaluation result",
		zap.String("room", room.HueGroup),
		zap.String("action", action),
		zap.String("matched_variable", matchedVar))

	// A new "session" in the room (off, then on) ends a manual hold.
	if action == "on" {
		m.lastRoomActionMu.Lock()
		lastAction := m.lastRoomAction[room.HueGroup]
		m.lastRoomActionMu.Unlock()
		// Only an explicit "off" counts. "" means no evaluation has run yet (the lux loop
		// can command the cans before the first one), which is not a new session.
		if lastAction == "off" {
			m.clearLuxHold(room, "room turned on again")
		}
	}

	// A held room keeps the person's setting. Day phase and sun events do not undo it.
	if action == "on" || action == "dark" {
		m.lastRoomActionMu.Lock()
		wasSkipped := m.lastRoomAction[room.HueGroup] == "skip"
		m.lastRoomActionMu.Unlock()
		if wasSkipped && !m.prepareSkippedRoomHandoff(room, dayPhase) {
			m.logger.Info("Waiting to resolve lighting state before external-control handoff",
				zap.String("room", room.HueGroup))
			return
		}
	}

	if action == "on" && m.luxHeld(room) {
		m.logger.Info("Skipping scene activation - room held after manual change",
			zap.String("room", room.HueGroup),
			zap.String("trigger", trigger))
		m.recordAction(room.HueGroup, "held",
			fmt.Sprintf("Room held after manual change; skipping scene (trigger=%s)", trigger),
			"", false, trigger)
		m.setLastRoomAction(room.HueGroup, "on")
		return
	}

	if action != "off" {
		m.cancelVacuumLight(room)
	}
	switch action {
	case "dark":
		if m.luxHeld(room) {
			m.recordAction(room.HueGroup, "held", "Dark but awake preserved a manual hold", "", false, trigger)
			m.darkTurnOffDone(room)
		} else {
			m.forgetLuxCommand(room)
			m.turnOffRoom(roomCtx, room, darkButAwakeEntry)
		}
	case "on":
		if room.VacuumLight != nil {
			m.vacuumLightMu.Lock()
			if roomCtx.Err() == nil {
				m.turnOffVacuumLight(roomCtx, room, trigger)
			}
			m.vacuumLightMu.Unlock()
			if roomCtx.Err() != nil {
				return
			}
		}
		m.logger.Info("Room should be turned on with scene",
			zap.String("room", room.HueGroup),
			zap.String("day_phase", dayPhase),
			zap.String("matched_condition", matchedVar))
		m.activateScene(roomCtx, room, dayPhase, trigger)
		if roomCtx.Err() != nil {
			// The newer evaluation now owns the room, including its lux fallback.
			return
		}
		m.turnOnRoomHolidayLights(roomCtx, room, trigger)
		m.setLastRoomAction(room.HueGroup, "on")
		if luxManaged(room) {
			m.luxEvaluate(room, trigger)
		}
	case "off":
		m.logger.Info("Room should be turned off",
			zap.String("room", room.HueGroup),
			zap.String("matched_condition", matchedVar))
		m.turnOffRoom(roomCtx, room, trigger)
		if room.VacuumLight != nil {
			m.applyVacuumLight(roomCtx, room, trigger)
			if roomCtx.Err() != nil {
				return // a newer evaluation of this room took over while this one waited
			}
		}
		m.noteLuxRoomOff(room)
		m.setLastRoomAction(room.HueGroup, "off")
	case "skip":
		// Skip action: do nothing for this room (e.g., when Hue Sync is controlling the lights)
		// Previous operation cancelled by getRoomContext, no new action needed
		m.logger.Info("Skipping room - external control active",
			zap.String("room", room.HueGroup),
			zap.String("matched_condition", matchedVar))
		m.forgetLuxCommand(room)
		m.setLastRoomAction(room.HueGroup, "skip")
	default:
		m.logger.Debug("No action needed for room",
			zap.String("room", room.HueGroup))
	}
}

// isTopicRelevant checks if a state variable change is relevant to a room's conditions
// Matches Node-RED behavior: dayPhase and sunevent always relevant, otherwise check if variable is used in conditions
func (m *Manager) isTopicRelevant(room *RoomConfig, trigger string) bool {
	// dayPhase and sunevent changes always affect all rooms (like "reset" in Node-RED)
	if trigger == "dayPhase" || trigger == "sunevent" || trigger == "" || trigger == "reset" {
		return true
	}

	// Check if trigger appears in any of the room's conditions
	for _, cond := range room.Conditions {
		if cond.Variable == trigger {
			return true
		}
		if trigger == "isAnyoneHome" && cond.Variable == "isAnyoneHomeAndAwake" {
			return true
		}
	}

	// The away night light depends on presence and darkness even when the conditions do not.
	if room.AwayNightLight != nil && (trigger == "isAnyoneHome" || trigger == "isDarkOutside") {
		return true
	}

	return false
}

// evaluateConditions returns the first room action and matched variable, with the
// dark action taking precedence over automatic lighting when the room is opted in.
func (m *Manager) evaluateConditions(room *RoomConfig) (action string, matchedVariable string) {
	dark := m.darkButAwake(room)
	if dark {
		home, _ := m.stateManager.GetBool("isAnyoneHome")
		asleep, _ := m.stateManager.GetBool("isEveryoneAsleep")
		dark = home && !asleep
	}
	for _, cond := range room.Conditions {
		if cond.Variable == "" {
			continue
		}

		// Get the current value of the state variable
		currentValue, err := m.getStateValue(cond.Variable)
		if err != nil {
			m.logger.Warn("Failed to get state value for condition",
				zap.String("room", room.HueGroup),
				zap.String("variable", cond.Variable),
				zap.Error(err))
			continue
		}

		// Check if the condition matches using flexible type comparison
		if valuesMatch(currentValue, cond.Value) {
			m.logger.Debug("Condition matched",
				zap.String("room", room.HueGroup),
				zap.String("variable", cond.Variable),
				zap.Any("expected", cond.Value),
				zap.Any("actual", currentValue),
				zap.String("action", cond.Action))
			if dark && cond.Action != "skip" {
				return "dark", "isDarkButAwake"
			}
			return cond.Action, cond.Variable
		}
	}

	if dark {
		return "dark", "isDarkButAwake"
	}
	return "", ""
}

// getStateValue retrieves a state variable value, trying different types
func (m *Manager) getStateValue(variable string) (interface{}, error) {
	// Try boolean first (most common for lighting conditions)
	if val, err := m.stateManager.GetBool(variable); err == nil {
		return val, nil
	}

	// Try string
	if val, err := m.stateManager.GetString(variable); err == nil {
		return val, nil
	}

	// Try number
	if val, err := m.stateManager.GetNumber(variable); err == nil {
		return val, nil
	}

	return nil, fmt.Errorf("failed to get value for variable %s", variable)
}

// toSnakeCase converts a string to snake_case format
// Matches the Node-RED implementation that converts "Primary Suite evening" to "primary_suite_evening"
func toSnakeCase(str string) string {
	// Simple approach: lowercase, replace spaces with underscores
	// This matches the Node-RED behavior for room names like "Primary Suite evening" -> "primary_suite_evening"
	result := strings.ToLower(str)
	result = strings.ReplaceAll(result, " ", "_")

	// Also handle multiple consecutive underscores
	re := regexp.MustCompile(`_+`)
	result = re.ReplaceAllString(result, "_")

	return strings.Trim(result, "_")
}

// maxReturnHomeTransition is the maximum transition (in seconds) when activating
// scenes after someone returns home. Long transitions on lights that are off can
// silently fail on Hue bridges, and users want lights up quickly when arriving.
const maxReturnHomeTransition = 5

// setLastRoomAction records the most recent action applied to a room.
func (m *Manager) setLastRoomAction(roomName, action string) {
	m.lastRoomActionMu.Lock()
	defer m.lastRoomActionMu.Unlock()
	m.lastRoomAction[roomName] = action
}

// isPresenceTrigger returns true if the trigger variable indicates a presence change
// (someone arriving/leaving), which means lights may be transitioning from off to on.
func isPresenceTrigger(trigger string) bool {
	switch trigger {
	case "isAnyoneHome", "isAnyoneHomeAndAwake", "isNickHome", "isCarolineHome", "isHaveGuests":
		return true
	default:
		return false
	}
}

// activateScene activates a Hue scene for a room
func (m *Manager) activateScene(ctx context.Context, room *RoomConfig, dayPhase string, trigger string) {
	if m.darkButAwake(room) {
		return
	}
	if scene, ok := m.roomChristmasScene(room, dayPhase); ok {
		// The room's own Christmas scene lights the whole room, cans included. The accent group can
		// hold lights outside the room, so it is recalled too, right after the room's scene.
		attempt := m.beginChristmasHandoff(room, scene)
		withAccent := *room // a copy: the config is shared
		if accent := room.LuxControl.AccentSceneGroup; accent != "" {
			withAccent.CompanionScenes = append([]string{accent}, room.CompanionScenes...)
		}
		if m.recallScene(ctx, &withAccent, room.HueGroup, dayPhase, trigger) {
			return
		}
		// Rejected: the lux curve and the accent scene keep the room.
		m.endChristmasHandoff(room, attempt)
		if ctx.Err() != nil {
			return
		}
	}
	// In active lux mode the cans follow the lux curve, so the scene covers only the accent lights.
	sceneGroup := room.HueGroup
	if luxActive(room) {
		sceneGroup = room.LuxControl.AccentSceneGroup
		if sceneGroup == "" {
			// A room with only cans (Kitchen, Pantry) has no accent scene. Only companions remain.
			m.activateCompanionScenes(ctx, room, dayPhase, nil)
			return
		}
	}
	m.recallScene(ctx, room, sceneGroup, dayPhase, trigger)
}

// recallScene recalls sceneGroup's scene for dayPhase (scene.{snake_case(group + " " + day_phase)},
// or its Bright or Christmas variant), then the room's companion scenes. It reports whether the
// scene was recalled (in READ_ONLY mode: whether it would be).
func (m *Manager) recallScene(ctx context.Context, room *RoomConfig, sceneGroup, dayPhase, trigger string) bool {
	sceneEntityID, bright := m.sceneEntityFor(sceneGroup, dayPhase)

	// Home Assistant accepts a service call for a missing entity without an error,
	// so check the entity exists before calling and before claiming success.
	sceneProblem := m.sceneProblem(sceneEntityID)

	if m.readOnly {
		if sceneProblem != "" {
			m.logger.Warn("READ-ONLY: Scene to activate has a problem: "+sceneProblem,
				zap.String("room", room.HueGroup),
				zap.String("scene", dayPhase),
				zap.String("entity_id", sceneEntityID),
				zap.String("trigger", trigger))
		}
		m.logger.Info("READ-ONLY: Would activate scene",
			zap.String("room", room.HueGroup),
			zap.String("area_id", room.HASSAreaID),
			zap.String("scene", dayPhase),
			zap.String("entity_id", sceneEntityID),
			zap.String("trigger", trigger))
		// Record shadow state even in read-only mode for consistency with music plugin
		m.recordSceneAction(room.HueGroup, "activate_scene",
			fmt.Sprintf("Would activate scene '%s'", dayPhase),
			dayPhase, sceneEntityID, trigger)
		// Mirror live mode: companions are skipped when the main scene is missing.
		if sceneProblem == "" {
			m.activateCompanionScenes(ctx, room, dayPhase, nil)
		}
		return sceneProblem == ""
	}

	if sceneProblem != "" {
		// Companions are skipped too, matching how a failed service call is handled:
		// they only run after the main scene succeeded.
		m.logger.Warn("Failed to activate scene: "+sceneProblem,
			zap.String("room", room.HueGroup),
			zap.String("scene", dayPhase),
			zap.String("entity_id", sceneEntityID),
			zap.String("trigger", trigger))
		m.recordAction(room.HueGroup, "activate_scene_failed",
			fmt.Sprintf("Scene '%s' not activated: %s (%s)", dayPhase, sceneProblem, sceneEntityID),
			"", false, trigger)
		return false
	}

	m.logger.Info("Activating scene",
		zap.String("room", room.HueGroup),
		zap.String("area_id", room.HASSAreaID),
		zap.String("scene", dayPhase),
		zap.String("entity_id", sceneEntityID),
		zap.String("trigger", trigger),
		zap.Any("transition_seconds", room.TransitionSeconds))

	// Call Home Assistant scene.turn_on service (matches Node-RED)
	// Note: Only pass entity_id for scenes. Passing area_id alongside entity_id
	// can cause Home Assistant to activate unexpected scenes.
	serviceData := map[string]interface{}{
		"entity_id": sceneEntityID,
	}

	// Add transition if specified.
	// When triggered by a presence change (someone returning home), cap the transition
	// to avoid Hue bridge issues where long transitions on off lights silently fail.
	if room.TransitionSeconds != nil {
		transition := *room.TransitionSeconds
		if isPresenceTrigger(trigger) && transition > maxReturnHomeTransition {
			m.logger.Info("Capping transition for presence-triggered scene activation",
				zap.String("room", room.HueGroup),
				zap.Int("original_transition", transition),
				zap.Int("capped_transition", maxReturnHomeTransition),
				zap.String("trigger", trigger))
			transition = maxReturnHomeTransition
		}
		serviceData["transition"] = transition
	}

	// For rooms whose Hue scene has `auto_dynamic: true`, do a two-step Hue
	// recall: first activate the scene as static so the bulbs settle at the
	// scene's base colors/brightness, then re-activate with dynamics so the
	// animated palette starts from a stable state. Generic scene.turn_on does
	// not accept Hue dynamic options; use hue.activate_scene for those phases.
	// The dynamic phase fires asynchronously via a timer callback so this
	// function does not block.
	// A Bright scene is static, so it skips the dynamic two-step recall.
	if room.HasDynamics && !bright {
		staticData := copyServiceData(serviceData)
		staticData["dynamic"] = false
		if err := m.haClient.CallService(ctx, "hue", "activate_scene", staticData); err != nil {
			if ctx.Err() != nil {
				m.logger.Info("Scene activation superseded by newer evaluation",
					zap.String("room", room.HueGroup),
					zap.String("scene", dayPhase),
					zap.String("entity_id", sceneEntityID))
				return false
			}
			m.logger.Warn("Failed to activate static phase of dynamic scene; falling back to basic scene activation",
				zap.String("room", room.HueGroup),
				zap.String("scene", dayPhase),
				zap.String("entity_id", sceneEntityID),
				zap.Error(err))
			if fallbackErr := m.haClient.CallService(ctx, "scene", "turn_on", serviceData); fallbackErr != nil {
				if ctx.Err() != nil {
					m.logger.Info("Scene activation fallback superseded by newer evaluation",
						zap.String("room", room.HueGroup),
						zap.String("scene", dayPhase),
						zap.String("entity_id", sceneEntityID))
					return false
				}
				m.logger.Error("Failed to activate fallback scene",
					zap.String("room", room.HueGroup),
					zap.String("scene", dayPhase),
					zap.String("entity_id", sceneEntityID),
					zap.Error(fallbackErr))
				return false
			}
			m.logger.Warn("Applied basic scene activation; hue.activate_scene unavailable",
				zap.String("room", room.HueGroup),
				zap.String("scene", dayPhase),
				zap.String("entity_id", sceneEntityID))
			activated := m.activateCompanionScenes(ctx, room, dayPhase, serviceData["transition"])
			m.recordSceneAction(room.HueGroup, "activate_scene",
				fmt.Sprintf("Activated scene '%s' (dynamic fallback)%s", dayPhase, companionSuffix(activated)),
				dayPhase, sceneEntityID, trigger)
			return true
		}
		m.logger.Info("Static phase of dynamic scene activated; scheduling dynamic phase",
			zap.String("room", room.HueGroup),
			zap.String("entity_id", sceneEntityID),
			zap.Duration("gap", twoStepRecallGap))

		// The main scene's static phase succeeded, so companions run now rather than
		// after the dynamic phase. Their outcome is logged but not added to the
		// shadow action, which the dynamic phase records.
		m.activateCompanionScenes(ctx, room, dayPhase, serviceData["transition"])

		// dynamicData is a fresh copy; copyServiceData ensures the static-phase
		// payload is not mutated when dynamic=true is added below.
		dynamicData := copyServiceData(serviceData)
		dynamicData["dynamic"] = true
		roomName := room.HueGroup
		m.clock.AfterFunc(twoStepRecallGap, func() {
			m.activateSceneDynamicPhase(ctx, roomName, sceneEntityID, dayPhase, trigger, dynamicData)
		})
		return true
	}

	// Single-step recall (no dynamics).
	err := m.haClient.CallService(ctx, "scene", "turn_on", serviceData)
	if err != nil {
		if ctx.Err() != nil {
			m.logger.Info("Scene activation superseded by newer evaluation",
				zap.String("room", room.HueGroup),
				zap.String("scene", dayPhase),
				zap.String("entity_id", sceneEntityID))
			return false
		}
		m.logger.Error("Failed to activate scene",
			zap.String("room", room.HueGroup),
			zap.String("scene", dayPhase),
			zap.String("entity_id", sceneEntityID),
			zap.Error(err))
		return false
	}

	m.logger.Info("Scene activated successfully",
		zap.String("room", room.HueGroup),
		zap.String("scene", dayPhase),
		zap.String("entity_id", sceneEntityID))

	activated := m.activateCompanionScenes(ctx, room, dayPhase, serviceData["transition"])

	// Record action in shadow state
	m.recordSceneAction(room.HueGroup, "activate_scene",
		fmt.Sprintf("Activated scene '%s'%s", dayPhase, companionSuffix(activated)),
		dayPhase, sceneEntityID, trigger)
	return true
}

// christmasSceneSuffix is appended to a scene entity ID to name its Christmas variant.
// A Hue scene "<Phase> Christmas" in a group appears as scene.<group>_<phase>_christmas.
const christmasSceneSuffix = "_christmas"

// resolveSceneEntity returns the scene entity to recall in place of entityID. While
// isChristmasMode is on and entityID + "_christmas" exists in Home Assistant (its
// state is known and not "unavailable"), it returns that variant. Otherwise, including
// when the lookup fails, it returns entityID unchanged.
func (m *Manager) resolveSceneEntity(entityID string) string {
	if on, err := m.stateManager.GetBool("isChristmasMode"); err != nil || !on {
		return entityID
	}
	variant := entityID + christmasSceneSuffix
	st, err := m.haClient.GetState(variant)
	if err != nil || st == nil || st.State == "unavailable" {
		m.logger.Debug("No Christmas scene variant; using the normal scene",
			zap.String("entity_id", entityID), zap.String("variant", variant))
		return entityID
	}
	return variant
}

// roomChristmasScene returns a lux-controlled room's own Christmas scene for dayPhase, and whether
// it applies: Christmas mode is on, Bright mode is off, and the scene exists. Such a scene lights
// the whole room, cans included, in place of the lux curve. Its existence is read live, never stored.
func (m *Manager) roomChristmasScene(room *RoomConfig, dayPhase string) (string, bool) {
	if !luxActive(room) || m.brightModeOn() {
		return "", false
	}
	entityID := "scene." + toSnakeCase(room.HueGroup+" "+dayPhase)
	variant := m.resolveSceneEntity(entityID)
	return variant, variant != entityID
}

// brightSceneSuffix names a group's Bright scene: a Hue scene "Bright" in a group
// appears as scene.<group>_bright. It has no day phase in its name.
const brightSceneSuffix = "_bright"

// sceneEntityFor returns the scene entity to recall for a scene group (a room, an accent
// group or a companion) in dayPhase. While isBrightMode is on and scene.<group>_bright
// exists (its state is known and not "unavailable"), it returns that scene and true.
// Otherwise it returns the phase scene, or its Christmas variant (resolveSceneEntity).
func (m *Manager) sceneEntityFor(group, dayPhase string) (string, bool) {
	if m.brightModeOn() {
		brightID := "scene." + toSnakeCase(group) + brightSceneSuffix
		if st, err := m.haClient.GetState(brightID); err == nil && st != nil && st.State != "unavailable" {
			return brightID, true
		}
		m.logger.Debug("No Bright scene; using the phase scene", zap.String("group", group),
			zap.String("bright_scene", brightID))
	}
	return m.resolveSceneEntity("scene." + toSnakeCase(group+" "+dayPhase)), false
}

// brightModeOn reports whether isBrightMode is on. A failed read counts as off.
func (m *Manager) brightModeOn() bool {
	on, err := m.stateManager.GetBool("isBrightMode")
	return err == nil && on
}

// sceneProblem returns a reason the scene entity cannot be activated, or "" if
// it can. It reports a missing entity or one whose state is "unavailable".
// If the lookup itself fails (for example Home Assistant is unreachable), it
// returns "" so activation proceeds as before: the service call will then
// succeed or fail on its own, and a flaky lookup must not stop the lights.
func (m *Manager) sceneProblem(entityID string) string {
	st, err := m.haClient.GetState(entityID)
	if err != nil {
		if errors.Is(err, ha.ErrEntityNotFound) {
			return "scene entity does not exist"
		}
		m.logger.Warn("Could not check that scene entity exists; activating anyway",
			zap.String("entity_id", entityID),
			zap.Error(err))
		return ""
	}
	if st != nil && st.State == "unavailable" {
		return "scene entity is unavailable"
	}
	return ""
}

// companionSuffix formats the companion scenes that were activated for the shadow
// state action description. It returns an empty string when there were none.
func companionSuffix(activated []string) string {
	if len(activated) == 0 {
		return ""
	}
	return " + companions: " + strings.Join(activated, ", ")
}

// activateCompanionScenes activates each of the room's companion_scenes for the
// given day phase with scene.turn_on, using the same transition (nil for none)
// as the main scene. It must only be called after the main scene succeeded.
// A companion whose scene entity is missing or unavailable is skipped with a
// warning, without a service call. A companion whose service call itself fails
// is also logged at warn level and skipped. In both cases the remaining
// companions still run. If ctx is cancelled it stops quietly. In READ_ONLY mode
// it only logs. It returns the entity IDs that were activated.
func (m *Manager) activateCompanionScenes(ctx context.Context, room *RoomConfig, dayPhase string,
	transition interface{}) []string {
	var activated []string
	for _, base := range room.CompanionScenes {
		entityID, _ := m.sceneEntityFor(base, dayPhase)

		if problem := m.sceneProblem(entityID); problem != "" {
			if m.readOnly {
				m.logger.Warn("READ-ONLY: Companion scene has a problem: "+problem,
					zap.String("room", room.HueGroup),
					zap.String("entity_id", entityID))
			} else {
				m.logger.Warn("Failed to activate companion scene: "+problem,
					zap.String("room", room.HueGroup),
					zap.String("entity_id", entityID))
			}
			continue
		}

		if m.readOnly {
			m.logger.Info("READ-ONLY: Would activate companion scene",
				zap.String("room", room.HueGroup),
				zap.String("entity_id", entityID))
			continue
		}

		data := map[string]interface{}{"entity_id": entityID}
		if transition != nil {
			data["transition"] = transition
		}
		if err := m.haClient.CallService(ctx, "scene", "turn_on", data); err != nil {
			if ctx.Err() != nil {
				m.logger.Info("Companion scene activation superseded by newer evaluation",
					zap.String("room", room.HueGroup),
					zap.String("entity_id", entityID))
				return activated
			}
			m.logger.Warn("Failed to activate companion scene",
				zap.String("room", room.HueGroup),
				zap.String("entity_id", entityID),
				zap.Error(err))
			continue
		}
		m.logger.Info("Companion scene activated",
			zap.String("room", room.HueGroup),
			zap.String("entity_id", entityID))
		activated = append(activated, entityID)
	}
	return activated
}

// activateSceneDynamicPhase issues the second `hue.activate_scene` call of a
// two-step recall, with `dynamic: true`, after the inter-phase gap has
// elapsed. If the room-scoped context has been cancelled by a newer
// evaluation in the meantime, the dynamic phase is skipped.
func (m *Manager) activateSceneDynamicPhase(ctx context.Context, roomName, sceneEntityID, dayPhase, trigger string, dynamicData map[string]interface{}) {
	if ctx.Err() != nil {
		m.logger.Info("Two-step recall aborted before dynamic phase",
			zap.String("room", roomName),
			zap.String("entity_id", sceneEntityID))
		return
	}
	// No scene.turn_on fallback here: scene.turn_on cannot start a Hue dynamic
	// palette, so falling back would just silently leave the room with static
	// colors — the same outcome as a do-nothing. The static phase already
	// ensured the room is lit; this failure only means the palette won't animate.
	if err := m.haClient.CallService(ctx, "hue", "activate_scene", dynamicData); err != nil {
		if ctx.Err() != nil {
			m.logger.Info("Dynamic phase superseded by newer evaluation",
				zap.String("room", roomName),
				zap.String("entity_id", sceneEntityID))
			return
		}
		m.logger.Error("Failed to activate dynamic phase of scene",
			zap.String("room", roomName),
			zap.String("scene", dayPhase),
			zap.String("entity_id", sceneEntityID),
			zap.Error(err))
		return
	}
	m.logger.Info("Scene activated successfully (dynamic phase)",
		zap.String("room", roomName),
		zap.String("scene", dayPhase),
		zap.String("entity_id", sceneEntityID))
	m.recordSceneAction(roomName, "activate_scene",
		fmt.Sprintf("Activated scene '%s' (with dynamics)", dayPhase),
		dayPhase, sceneEntityID, trigger)
}

// copyServiceData returns a shallow copy of a service data map. Used by the
// two-step recall to keep the static-phase call's payload independent from
// the dynamic-phase call's payload.
func copyServiceData(src map[string]interface{}) map[string]interface{} {
	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// turnOffRoom turns off lights in a room
const darkButAwakeEntry = "dark_but_awake_entry"

func (m *Manager) turnOffRoom(ctx context.Context, room *RoomConfig, trigger string) {
	// Use light.turn_off with area_id
	// Note: We intentionally do NOT apply transition_seconds to turn_off commands.
	// The transition setting is designed for pleasant scene changes during waking hours,
	// but when turning off (especially for sleep), users expect immediate darkness.
	serviceData := map[string]interface{}{
		"area_id": room.HASSAreaID,
	}
	if room.TurnOffEntityID != "" {
		serviceData = map[string]interface{}{"entity_id": room.TurnOffEntityID}
		m.logger.Info("Turning off room", zap.String("room", room.HueGroup),
			zap.String("entity_id", room.TurnOffEntityID), zap.String("trigger", trigger))
	} else if room.HASSAreaID == "" && luxManaged(room) {
		// A room with no Home Assistant area (the Pantry) turns off its cans directly.
		delete(serviceData, "area_id")
		serviceData["entity_id"] = room.LuxControl.Cans
		m.logger.Info("Turning off room", zap.String("room", room.HueGroup),
			zap.String("entity_id", room.LuxControl.Cans), zap.String("trigger", trigger))
	} else {
		m.logger.Info("Turning off room", zap.String("room", room.HueGroup),
			zap.String("area_id", room.HASSAreaID), zap.String("trigger", trigger))
	}
	if luxManaged(room) && len(room.LuxControl.FollowerLights) > 0 {
		// Follower lights are named explicitly, so turn-off does not depend on their area.
		entities := make([]string, 0, len(room.LuxControl.FollowerLights)+1)
		if id, ok := serviceData["entity_id"].(string); ok {
			entities = append(entities, id)
		}
		for _, f := range room.LuxControl.FollowerLights {
			entities = append(entities, f.Entity)
		}
		serviceData["entity_id"] = entities
	}
	var holidayOff []string
	reason := "Turned off room"
	if trigger == darkButAwakeEntry {
		reason = "Turned off room for Dark but awake"
		delay := time.Second
		for ctx.Err() == nil {
			action, _ := m.evaluateConditions(room)
			if action != "dark" || !m.darkTurnOffPending(room) {
				return
			}
			if m.luxHeld(room) {
				m.darkTurnOffDone(room)
				return
			}
			entities, holiday, err := m.darkTurnOffTargets(room, serviceData)
			if err == nil {
				if len(entities) == 0 {
					m.recordAction(room.HueGroup, "suppressed", "Dark but awake found no individual lights", "", false, trigger)
					m.darkTurnOffDone(room)
					return
				}
				serviceData = map[string]interface{}{"entity_id": entities}
				holidayOff = holiday
				break
			}
			m.logger.Warn("Could not resolve lights for Dark but awake",
				zap.String("room", room.HueGroup), zap.Duration("retry_in", delay), zap.Error(err))
			select {
			case <-ctx.Done():
				return
			case <-m.clock.After(delay):
				delay = min(2*delay, 15*time.Second)
			}
		}
		if ctx.Err() != nil || !m.darkButAwake(room) {
			return
		}
	} else if _, usesArea := serviceData["area_id"]; !usesArea && room.HASSAreaID != "" {
		// An area turn-off already reaches holiday lights. For entity targets, name those lights.
		holidayOff = m.holidayLightsInArea(room.HASSAreaID)
		if len(holidayOff) > 0 {
			serviceData["entity_id"] = append(entityIDList(serviceData["entity_id"]), holidayOff...)
		}
	}
	held := map[string][]string(nil)
	if m.lightHolds != nil {
		held = m.lightHolds.HeldEntities(m.clock.Now())
		if trigger == darkButAwakeEntry {
			// An area turn-off uses individual lights in this mode. A hold on a
			// group also protects its members from those individual commands.
			for group, owners := range maps.Clone(held) {
				for _, member := range m.groupMembers(group) {
					held[member] = append(held[member], owners...)
				}
			}
		}
	}
	if m.allNightLightsActive() {
		if held == nil {
			held = make(map[string][]string)
		}
		for light := range m.config.AllNightLights {
			held[light] = append(held[light], "all-night lights")
		}
	}
	// While the away night light is active, no room's turn-off may cover any room's night lights: a
	// night light can also sit in another room's area or light group.
	nightActive := m.awayNightLightActive()
	var nightLights []string
	if nightActive {
		if room.AwayNightLight != nil {
			nightLights = room.AwayNightLight.Lights
		}
		for _, r := range m.config.Rooms {
			if r.AwayNightLight == nil {
				continue
			}
			if held == nil {
				held = make(map[string][]string)
			}
			for _, light := range r.AwayNightLight.Lights {
				held[light] = append(held[light], awayNightLightOwner)
			}
		}
	}
	// The same goes for vacuum lights. They win over the away night light: a light in both lists gets the
	// vacuum light's level while the robot is near.
	for i := range m.config.Rooms {
		r := &m.config.Rooms[i]
		if !m.vacuumLightActive(r) {
			continue
		}
		if held == nil {
			held = make(map[string][]string)
		}
		m.vacuumLightMu.Lock()
		lights := m.freeVacuumLights(r)
		m.vacuumLightMu.Unlock()
		for _, light := range lights {
			held[light] = append(held[light], vacuumLightOwner)
		}
		nightLights = without(nightLights, lights)
	}
	if len(held) > 0 {
		entities, err := m.turnOffEntities(room, serviceData)
		if err != nil {
			m.logger.Warn("Could not resolve room area while light holds are active; turning off explicit entities only",
				zap.String("room", room.HueGroup), zap.String("area_id", room.HASSAreaID), zap.Error(err))
			entities = entityIDList(serviceData["entity_id"])
		}
		entities, split := m.splitGroupsAround(room, entities, held)
		kept := make(map[string][]string)
		remaining := entities[:0]
		for _, entityID := range entities {
			if owners, ok := held[entityID]; ok {
				kept[entityID] = owners
				continue
			}
			remaining = append(remaining, entityID)
		}
		if len(kept) > 0 {
			m.logger.Info("Keeping held lights on", zap.String("room", room.HueGroup), zap.Any("held_lights", kept))
			reason = fmt.Sprintf("Turned off room while keeping held lights on: %v", kept)
		}
		// An area that resolves to no light entities has nothing held in it, so it keeps its area call.
		// All-night lights make "held" non-empty every night, so this matters for every such room.
		if len(remaining) == 0 && (len(kept) > 0 || err != nil) {
			if len(nightLights) > 0 && !m.readOnly {
				reason += m.turnOnAwayNightLight(ctx, room, nightLights)
			}
			if trigger == darkButAwakeEntry {
				m.darkTurnOffDone(room)
			}
			m.recordAction(room.HueGroup, "turn_off", reason, "", true, trigger)
			return
		}
		// Only switch from area_id to entity_id when at least one entity in
		// this room is held, or a group was split around one. If no held entity
		// belongs to this room, keep the original area-based call so lights absent
		// from the registry (disabled, briefly disconnected) are not silently missed.
		if len(kept) > 0 || split {
			serviceData = map[string]interface{}{"entity_id": remaining}
			// Update holidayOff to reflect the lights actually turned off, so the
			// shadow record matches reality.
			remainingSet := make(map[string]bool, len(remaining))
			for _, r := range remaining {
				remainingSet[r] = true
			}
			if len(holidayOff) > 0 {
				// Entity-based: a held holiday light was recorded but kept on.
				var actualOff []string
				for _, h := range holidayOff {
					if remainingSet[h] {
						actualOff = append(actualOff, h)
					}
				}
				holidayOff = actualOff
			} else if room.HASSAreaID != "" {
				// Area→entity conversion: find holiday lights among the remaining entities.
				for _, h := range m.holidayLightsInArea(room.HASSAreaID) {
					if remainingSet[h] {
						holidayOff = append(holidayOff, h)
					}
				}
			}
		}
	}

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn off room", zap.String("room", room.HueGroup),
			zap.Any("service_data", serviceData), zap.Strings("away_night_lights", nightLights),
			zap.String("trigger", trigger))
		m.recordAction(room.HueGroup, "turn_off", "Would "+reason, "", true, trigger)
		if trigger == darkButAwakeEntry {
			m.darkTurnOffDone(room)
		}
		return
	}

	// Call the service with the room-scoped context (cancelled if room is re-evaluated)
	err := m.haClient.CallService(ctx, "light", "turn_off", serviceData)
	if err != nil {
		if ctx.Err() != nil {
			m.logger.Info("Room turn-off superseded by newer evaluation",
				zap.String("room", room.HueGroup),
				zap.String("area_id", room.HASSAreaID))
			return
		}
		m.logger.Error("Failed to turn off room",
			zap.String("room", room.HueGroup),
			zap.String("area_id", room.HASSAreaID),
			zap.Error(err))
		return
	}

	m.logger.Info("Room turned off successfully",
		zap.String("room", room.HueGroup))
	if trigger == darkButAwakeEntry {
		m.darkTurnOffDone(room)
	}
	m.recordHolidayLightsOff(room, holidayOff, serviceData)

	if len(nightLights) > 0 {
		reason += m.turnOnAwayNightLight(ctx, room, nightLights)
	}

	// Record action in shadow state
	m.recordAction(room.HueGroup, "turn_off", reason, "", true, trigger)
}

// awayNightLightOwner names the away night light where held lights are logged.
const awayNightLightOwner = "away night light"

func (m *Manager) allNightLightsActive() bool {
	if len(m.config.AllNightLights) == 0 {
		return false
	}
	phase, err := m.stateManager.GetString("dayPhase")
	return err == nil && phase == "night"
}

func (m *Manager) setAllNightLights(on bool, trigger string) {
	const name = "All-night lights"
	lights := slices.Sorted(maps.Keys(m.config.AllNightLights))
	if len(lights) == 0 {
		return
	}
	service, reason := "turn_off", "Released at the end of night"
	if on {
		service, reason = "turn_on", "Set to minimum for night"
	}
	if m.readOnly {
		m.recordAction(name, service, "Would: "+reason, "", false, trigger)
		return
	}
	m.luxMu.Lock()
	for _, room := range m.luxRooms {
		for _, light := range lights {
			delete(room.followers, light)
			delete(room.previousFollowers, light)
		}
	}
	m.luxMu.Unlock()
	var err error
	if on {
		for _, light := range lights {
			data := map[string]interface{}{"entity_id": light, "brightness": m.config.AllNightLights[light]}
			if callErr := m.haClient.CallService(m.ctx, "light", service, data); callErr != nil {
				err = errors.Join(err, fmt.Errorf("turn on %s: %w", light, callErr))
			}
		}
	} else {
		err = m.haClient.CallService(m.ctx, "light", service, map[string]interface{}{"entity_id": lights})
	}
	if err != nil {
		m.logger.Error("All-night lights command failed", zap.String("service", service), zap.Error(err))
		m.recordAction(name, "error", err.Error(), "", false, trigger)
		return
	}
	m.recordAction(name, service, reason, "", !on, trigger)
}

// awayNightLightActive reports whether nobody is home and it is dark outside. It is false when either
// state cannot be read, so rooms then turn off fully.
func (m *Manager) awayNightLightActive() bool {
	if home, err := m.stateManager.GetBool("isAnyoneHome"); err != nil || home {
		return false
	}
	dark, err := m.stateManager.GetBool("isDarkOutside")
	return err == nil && dark
}

// turnOnAwayNightLight sets the given away night lights of the room to their low level. It returns a note to add
// to the room's recorded action.
func (m *Manager) turnOnAwayNightLight(ctx context.Context, room *RoomConfig, lights []string) string {
	n := room.AwayNightLight
	data := map[string]interface{}{"entity_id": lights, "brightness_pct": n.BrightnessPct}
	if n.Kelvin > 0 {
		data["color_temp_kelvin"] = n.Kelvin
	}
	if err := m.haClient.CallService(ctx, "light", "turn_on", data); err != nil {
		m.logger.Error("Failed to turn on away night light", zap.String("room", room.HueGroup), zap.Error(err))
		return "; away night light failed: " + err.Error()
	}
	m.logger.Info("Away night light on", zap.String("room", room.HueGroup), zap.Strings("lights", lights),
		zap.Float64("brightness_pct", n.BrightnessPct), zap.Int("kelvin", n.Kelvin))
	return fmt.Sprintf("; away night light on at %g%%: %v", n.BrightnessPct, lights)
}

// splitGroupsAround replaces each light group in entities that contains a kept light with the group's
// members, so that turning the group off cannot turn a kept light off. The caller then drops the kept
// members. It reports whether it split any group. A group whose state cannot be read is not split, so a
// turn-off of that group can still reach the kept lights inside it.
func (m *Manager) splitGroupsAround(room *RoomConfig, entities []string, keep map[string][]string) ([]string, bool) {
	out := make([]string, 0, len(entities))
	seen := make(map[string]bool, len(entities))
	add := func(entityID string) {
		if !seen[entityID] {
			seen[entityID] = true
			out = append(out, entityID)
		}
	}
	split := false
	for _, entityID := range entities {
		members := m.groupMembers(entityID)
		containsKept := false
		for _, member := range members {
			if _, ok := keep[member]; ok {
				containsKept = true
				break
			}
		}
		if !containsKept {
			add(entityID)
			continue
		}
		split = true
		m.logger.Info("Turning off a light group member by member to keep a light on",
			zap.String("room", room.HueGroup), zap.String("group", entityID), zap.Strings("members", members))
		for _, member := range members {
			add(member)
		}
	}
	return out, split
}

// groupMembers returns the member lights of a light group (its entity_id attribute), or nil for a
// single light or a state that cannot be read.
func (m *Manager) groupMembers(entityID string) []string {
	st, err := m.haClient.GetState(entityID)
	if err != nil || st == nil {
		return nil
	}
	list, ok := st.Attributes["entity_id"].([]interface{})
	if !ok {
		return nil
	}
	members := make([]string, 0, len(list))
	for _, member := range list {
		if s, ok := member.(string); ok && s != entityID {
			members = append(members, s)
		}
	}
	return members
}

// darkTurnOffTargets resolves room-only targets before dispatching the entry turn-off.
func (m *Manager) darkTurnOffTargets(room *RoomConfig, serviceData map[string]interface{}) ([]string, []string, error) {
	entities, err := m.turnOffEntities(room, serviceData)
	if err != nil {
		return nil, nil, err
	}
	var holiday []string
	if room.HASSAreaID != "" {
		m.areaCacheMu.Lock()
		err = m.refreshAreaCacheLocked()
		if err == nil {
			for id, area := range m.holidayLights {
				if area == room.HASSAreaID {
					holiday = append(holiday, id)
				}
			}
		}
		m.areaCacheMu.Unlock()
		if err != nil {
			return nil, nil, err
		}
		sort.Strings(holiday)
	}
	if _, usesArea := serviceData["area_id"]; !usesArea {
		return append(entities, holiday...), holiday, nil
	}

	// Exclude area groups that may span other rooms. Explicit targets are declared room-only.
	explicit := explicitTurnOffEntities(room)
	individual := entities[:0]
	for _, id := range entities {
		if !slices.Contains(explicit, id) {
			st, err := m.haClient.GetState(id)
			if err != nil {
				return nil, nil, fmt.Errorf("read light %s: %w", id, err)
			}
			if st == nil {
				continue
			}
			hueGroup, _ := st.Attributes["is_hue_group"].(bool)
			members, _ := st.Attributes["entity_id"].([]interface{})
			if hueGroup || len(members) > 0 {
				continue
			}
		}
		individual = append(individual, id)
	}
	holiday = slices.DeleteFunc(holiday, func(id string) bool { return !slices.Contains(individual, id) })
	return individual, holiday, nil
}

const areaEntityCacheTTL = 5 * time.Minute

func (m *Manager) turnOffEntities(room *RoomConfig, serviceData map[string]interface{}) ([]string, error) {
	if _, usesArea := serviceData["area_id"]; !usesArea {
		return entityIDList(serviceData["entity_id"]), nil
	}
	m.areaCacheMu.Lock()
	defer m.areaCacheMu.Unlock()
	if err := m.refreshAreaCacheLocked(); err != nil {
		return nil, err
	}
	result := append([]string(nil), m.areaEntities[room.HASSAreaID]...)
	result = append(result, explicitTurnOffEntities(room)...)
	return result, nil
}

// refreshAreaCacheLocked re-reads the entity and device registries when the cache is older than
// areaEntityCacheTTL. It maps each enabled light to its area (the entity's own area, else its
// device's area) and finds the holiday lights (holiday_light label on the entity or its device).
// Caller must hold areaCacheMu.
func (m *Manager) refreshAreaCacheLocked() error {
	if !m.areaCacheUpdated.IsZero() && m.clock.Since(m.areaCacheUpdated) < areaEntityCacheTTL {
		return nil
	}
	entities, err := m.haClient.GetEntityRegistry()
	if err != nil {
		return fmt.Errorf("get entity registry: %w", err)
	}
	devices, err := m.haClient.GetDevices()
	if err != nil {
		return fmt.Errorf("get device registry: %w", err)
	}
	deviceByID := make(map[string]*ha.Device, len(devices))
	for _, device := range devices {
		deviceByID[device.ID] = device
	}
	m.areaEntities = make(map[string][]string)
	m.holidayLights = make(map[string]string)
	for _, entity := range entities {
		if !strings.HasPrefix(entity.EntityID, "light.") || entity.DisabledBy != "" {
			continue
		}
		device := deviceByID[entity.DeviceID]
		areaID := entity.AreaID
		if areaID == "" && device != nil {
			areaID = device.AreaID
		}
		if areaID != "" {
			m.areaEntities[areaID] = append(m.areaEntities[areaID], entity.EntityID)
		}
		if hasLabel(entity.Labels, ha.HolidayLightLabel) ||
			(device != nil && hasLabel(device.Labels, ha.HolidayLightLabel)) {
			m.holidayLights[entity.EntityID] = areaID
		}
	}
	m.areaCacheUpdated = m.clock.Now()
	return nil
}

// invalidateAreaCache makes the next lookup re-read the registries.
func (m *Manager) invalidateAreaCache() {
	m.areaCacheMu.Lock()
	defer m.areaCacheMu.Unlock()
	m.areaCacheUpdated = time.Time{}
}

func hasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if l == label {
			return true
		}
	}
	return false
}

// holidayLightsWhere returns the holiday lights whose area satisfies match, sorted. A registry
// failure is logged and returns nil, so the caller acts as if there were no holiday lights.
func (m *Manager) holidayLightsWhere(match func(areaID string) bool) []string {
	m.areaCacheMu.Lock()
	defer m.areaCacheMu.Unlock()
	if err := m.refreshAreaCacheLocked(); err != nil {
		m.logger.Warn("Could not read the registries to find holiday lights", zap.Error(err))
		return nil
	}
	var lights []string
	for entityID, areaID := range m.holidayLights {
		if match(areaID) {
			lights = append(lights, entityID)
		}
	}
	sort.Strings(lights)
	return lights
}

// holidayLightsInArea returns the holiday lights in the Home Assistant area.
func (m *Manager) holidayLightsInArea(areaID string) []string {
	return m.holidayLightsWhere(func(a string) bool { return a == areaID })
}

// turnOnRoomHolidayLights turns on the holiday lights in the room's area while Christmas mode is on.
func (m *Manager) turnOnRoomHolidayLights(ctx context.Context, room *RoomConfig, trigger string) {
	if room.HASSAreaID == "" || m.darkButAwake(room) {
		return
	}
	if on, err := m.stateManager.GetBool("isChristmasMode"); err != nil || !on {
		return
	}
	m.turnOnHolidayLights(ctx, room.HueGroup, m.holidayLightsInArea(room.HASSAreaID),
		fmt.Sprintf("room turned on while Christmas mode is on (trigger=%s)", trigger))
}

// turnOnUnmatchedHolidayLights turns on the holiday lights whose area matches no configured room,
// including those with no area. Holiday lights in a room's area follow that room instead.
func (m *Manager) turnOnUnmatchedHolidayLights(trigger string) {
	roomAreas := make(map[string]bool, len(m.config.Rooms))
	for _, room := range m.config.Rooms {
		if room.HASSAreaID != "" {
			roomAreas[room.HASSAreaID] = true
		}
	}
	lights := m.holidayLightsWhere(func(a string) bool { return !roomAreas[a] })
	m.turnOnHolidayLights(m.ctx, shadowstate.HolidayLightsNoRoom, lights,
		fmt.Sprintf("Christmas mode is on; these holiday lights belong to no room (trigger=%s)", trigger))
}

// turnOnHolidayLights sends light.turn_on for the lights by entity ID and records it under key.
// It names the lights explicitly: a target with both area_id and label_id is a union in Home
// Assistant, not an intersection.
func (m *Manager) turnOnHolidayLights(ctx context.Context, key string, lights []string, reason string) {
	if len(lights) == 0 {
		return
	}
	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn on holiday lights", zap.String("room", key),
			zap.Strings("lights", lights), zap.String("reason", reason))
		m.shadowTracker.RecordHolidayLights(key, shadowstate.HolidayLightsAction{
			Action: "turn_on", Lights: lights, Reason: "Would turn on: " + reason})
		return
	}
	if err := m.haClient.CallService(ctx, "light", "turn_on", map[string]interface{}{"entity_id": lights}); err != nil {
		if ctx.Err() != nil {
			m.logger.Info("Holiday light turn-on superseded by newer evaluation", zap.String("room", key))
			return
		}
		m.logger.Error("Failed to turn on holiday lights", zap.String("room", key),
			zap.Strings("lights", lights), zap.Error(err))
		return
	}
	m.logger.Info("Holiday lights turned on", zap.String("room", key), zap.Strings("lights", lights),
		zap.String("reason", reason))
	m.shadowTracker.RecordHolidayLights(key, shadowstate.HolidayLightsAction{
		Action: "turn_on", Lights: lights, Reason: reason})
}

// recordHolidayLightsOff records in shadow state how a room turn-off reached the room's holiday
// lights: by name (holidayOff) or through the area target.
func (m *Manager) recordHolidayLightsOff(room *RoomConfig, holidayOff []string, serviceData map[string]interface{}) {
	if room.HASSAreaID == "" {
		return
	}
	if _, usesArea := serviceData["area_id"]; usesArea {
		m.shadowTracker.RecordHolidayLights(room.HueGroup, shadowstate.HolidayLightsAction{
			Action: "turn_off",
			Reason: "room turned off by area " + room.HASSAreaID + ", which includes its holiday lights"})
		return
	}
	if len(holidayOff) > 0 {
		m.shadowTracker.RecordHolidayLights(room.HueGroup, shadowstate.HolidayLightsAction{
			Action: "turn_off", Lights: holidayOff, Reason: "room turned off"})
	}
}

// entityIDList returns a service call's entity_id value (a string or a list) as a new list.
func entityIDList(v interface{}) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []string:
		return append([]string(nil), x...)
	}
	return nil
}

func explicitTurnOffEntities(room *RoomConfig) []string {
	entities := make([]string, 0, 1)
	if room.TurnOffEntityID != "" {
		entities = append(entities, room.TurnOffEntityID)
	} else if room.HASSAreaID == "" && luxManaged(room) {
		entities = append(entities, room.LuxControl.Cans)
	}
	if luxManaged(room) {
		for _, follower := range room.LuxControl.FollowerLights {
			entities = append(entities, follower.Entity)
		}
	}
	return entities
}

// handleLightingResetChange responds to the manual lighting reset trigger
// (input_boolean.lighting_reset, exposed to HomeKit via the Home Assistant bridge).
// It acts on the false → true edge only. It clears the boolean first, so the reset
// cannot fire again after a restart. It then runs Reset in a goroutine, so the
// state callback returns quickly.
func (m *Manager) handleLightingResetChange(key string, oldValue, newValue interface{}) {
	triggered, ok := newValue.(bool)
	if !ok {
		m.logger.Warn("lightingReset value is not a boolean", zap.Any("value", newValue))
		return
	}
	if !triggered {
		return
	}

	m.logger.Info("Manual lighting reset triggered via lightingReset state variable")

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn isBrightMode boolean off")
		m.logger.Info("READ-ONLY: Would turn lightingReset boolean off")
	} else {
		if err := m.stateManager.SetBool("lightingReset", false); err != nil {
			m.logger.Error("Failed to turn lightingReset off", zap.Error(err))
		}
		if err := m.stateManager.SetBool("isBrightMode", false); err != nil {
			m.logger.Error("Failed to turn Bright mode off", zap.Error(err))
			return
		}
	}

	go func() {
		if err := m.Reset(); err != nil {
			m.logger.Error("Lighting reset failed", zap.Error(err))
		}
	}()
}

// Reset re-applies lighting scenes for all rooms based on current day phase
func (m *Manager) Reset() error {
	m.logger.Info("Resetting Lighting Control - re-applying scenes for all rooms")
	m.clearDarkButAwake()

	// Get current day phase
	dayPhase, err := m.stateManager.GetString("dayPhase")
	if err != nil {
		return fmt.Errorf("failed to get dayPhase: %w", err)
	}

	m.logger.Info("Re-activating scenes for current day phase",
		zap.String("day_phase", dayPhase))

	// Reset acts like turning every room off and on: end manual holds and forget the last
	// lux command, so scenes and the next lux tick apply fresh values.
	m.clearAllLuxHolds("reset")

	// Re-apply scenes for all rooms (like the comment says: "like reset in Node-RED").
	// Rooms that are on turn their holiday lights on while Christmas mode is on.
	m.activateScenesForAllRooms(dayPhase, "reset")
	if on, err := m.stateManager.GetBool("isChristmasMode"); err == nil && on {
		m.turnOnUnmatchedHolidayLights("reset")
	}
	m.applyTrackedBrightness("reset")

	m.logger.Info("Successfully reset Lighting Control")
	return nil
}

// addTriggerToInputs adds the trigger field to the current shadow state inputs
// Note: Other inputs are automatically captured by SubscriptionHelper before handlers run
func (m *Manager) addTriggerToInputs(trigger string) {
	m.shadowTracker.UpdateCurrentInputs(map[string]interface{}{
		"trigger": trigger,
	})
}

// recordAction captures the current inputs and records an action in shadow state
func (m *Manager) recordAction(roomName string, actionType string, reason string, activeScene string, turnedOff bool, trigger string) {
	// Add trigger to inputs (other inputs already captured by SubscriptionHelper)
	m.addTriggerToInputs(trigger)

	// Snapshot inputs for this action
	m.shadowTracker.SnapshotInputsForAction()

	// Record the action
	m.shadowTracker.RecordRoomAction(roomName, actionType, reason, activeScene, turnedOff)
}

// recordSceneAction is recordAction for a scene recall. It also stores the scene entity
// that was chosen, which can be a Christmas variant.
func (m *Manager) recordSceneAction(roomName, actionType, reason, activeScene, sceneEntityID, trigger string) {
	m.addTriggerToInputs(trigger)
	m.shadowTracker.SnapshotInputsForAction()
	m.shadowTracker.RecordRoomScene(roomName, actionType, reason, activeScene, sceneEntityID)
}

// GetShadowState returns the current shadow state
func (m *Manager) GetShadowState() *shadowstate.LightingShadowState {
	return m.shadowTracker.GetState()
}
