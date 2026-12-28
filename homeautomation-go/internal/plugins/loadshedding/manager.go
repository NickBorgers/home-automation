package loadshedding

import (
	"context"
	"fmt"
	"sync"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/config"
	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"

	"go.uber.org/zap"
)

const (
	// Rate limiting: minimum time between actions
	minActionInterval = 1 * time.Hour

	// Energy states
	energyStateRed    = "red"
	energyStateYellow = "yellow"
	energyStateGreen  = "green"
	energyStateWhite  = "white"

	// Thermostat entities
	thermostatHoldHouse = "switch.most_of_house_thermostat_hold"
	thermostatHoldSuite = "switch.primary_suite_thermostat_hold"
	climateHouse        = "climate.most_of_house_thermostat"
	climateSuite        = "climate.primary_suite_thermostat"

	// Dehumidifier entity
	dehumidifierSwitch = "switch.barn_dehumidifier_power_control"

	// Temperature ranges
	tempLowRestricted  = 65.0
	tempHighRestricted = 80.0

	// tempLowOutage is the low target while the grid is down and the battery is at yellow or
	// red. It protects the pipes, not comfort. 55 is the lowest target that the thermostats
	// accept (their min_temp); a lower one makes Home Assistant reject the whole command.
	// The thermostats enforce it themselves, so it holds even if this app stops.
	tempLowOutage = 55.0

	// Thermal battery: setpoint offset in degrees F
	thermalBatteryOffset = 2.0

	// Outdoor temperature sensor for thermal battery direction in heat_cool mode (fallback)
	outdoorTempSensor = "sensor.weather_station_temperature"

	// Forecast weather entities for thermal battery direction planning (tried in order)
	forecastWeatherEntityPrimary   = "weather.strawberry_creek" // WeatherFlow Tempest API (local microclimate)
	forecastWeatherEntitySecondary = "weather.forecast_home_2"  // Met.no (generic grid forecast)

	// Skip margin: if forecast high AND low are within this many degrees of the comfort band, skip thermal battery
	thermalBatterySkipMargin = 20.0

	// How long to cache forecast data before refreshing
	forecastCacheDuration = 1 * time.Hour

	// How long to cache a forecast fetch failure before retrying
	forecastNegativeCacheDuration = 15 * time.Minute

	// Thermal battery stepping: apply offset gradually to avoid triggering auxiliary heat
	thermalBatteryStepSize       = 1.0              // degrees F per step
	thermalBatteryDefaultPollInt = 2 * time.Minute  // how often to check if thermostat reached target
	thermalBatteryMaxStepWait    = 30 * time.Minute // safety timeout per step

	// Restart safety: delay after reverting stale holds to let thermostat schedule take effect
	thermalBatteryDefaultHoldRevertDelay = 5 * time.Second

	// Thermal battery: solar-tail timing.
	// Goal: charge the thermal battery using the tail end of solar production, so the
	// house reaches peak thermal storage just as solar fades. Activation is deferred
	// while remainingSolarGeneration exceeds the threshold, which naturally targets
	// the afternoon solar tail.
	//
	// Note: thermalBatteryHourlyComfortMargin (5°F) is intentionally tighter than
	// thermalBatterySkipMargin (20°F). The hourly path triggers on genuine near-term
	// stress; the daily path uses a wide band to skip only on truly mild days.
	thermalBatteryDefaultSolarTailThresholdKWh = 28.0             // activate when remaining solar forecast drops below this (~3hr window before solar ends)
	thermalBatteryHourlyComfortMargin          = 5.0              // °F outside comfort band to consider "stress" (hourly)
	thermalBatteryDeferredRecheckDefault       = 15 * time.Minute // how often to re-evaluate while deferred

	// Thermal battery: hysteresis window after a transient white→green dip.
	// On a green dip, instead of reverting setpoints (which can trigger HVAC counter-runs),
	// we widen the band so neither heating nor cooling engages, and hold for this duration.
	// If energy returns to white during the window, preheat resumes; if it drops further
	// (yellow/red/black) or the window expires, holds are disabled and the schedule resumes.
	thermalBatteryHysteresisDefault = 4 * time.Hour
)

// Manager manages thermostat control based on energy state.
//
// Three controllers live in this plugin: load shedding (shedding.go), thermal battery
// preconditioning (thermal_battery.go) and windows-open mode (windows.go). None calls a
// thermostat service itself. All go through the thermostat arbiter (thermostats.go), which
// sends the commands and records the last policy claim for each zone.
//
// Lock model: mu is the policy lock. Every entry point takes it first and holds it for the
// whole decision, including the service calls: the energy, presence and windows handlers,
// Reset, Stop, and the timer goroutines (preconditioning steps, deferred activation,
// hysteresis expiry, deferred load shedding action, windows reconcile pass). Functions whose names do not say otherwise
// expect the caller to hold mu. forecastMu guards only the forecast cache. It may be taken
// while mu is held, never the other way round.
type Manager struct {
	ctx          context.Context
	haClient     ha.HAClient
	stateManager *state.Manager
	logger       *zap.Logger
	readOnly     bool
	enabled      bool

	// mu is the policy lock. It guards every field below, up to the forecast cache.
	mu sync.Mutex

	// thermostats is the only writer of the climate entities and their hold switches.
	thermostats *thermostatArbiter

	lastAction     time.Time
	loadSheddingOn bool
	// shedLow is the low target that load shedding last applied. It is only valid while
	// loadSheddingOn is true.
	shedLow float64
	// redShed is true from red until green or white. At yellow with the grid up, only
	// shedding that red started continues.
	redShed          bool
	nonHVACLoadsShed bool // Whether the last successful command turned the EV charger off, or a restore is due
	// evChargerSwitch is the EV charger switch entity. Empty means no EV charger is configured,
	// so load shedding skips the EV charger step.
	evChargerSwitch string
	// dehumidifierOff is true when the dehumidifier may be off and white must turn it on.
	// It starts true because the plug state is unknown after a restart.
	dehumidifierOff bool
	shadowTracker   *shadowstate.LoadSheddingTracker

	// Subscription helper for automatic shadow state input capture
	subHelper *shadowstate.SubscriptionHelper

	// Configurable rate limit interval (defaults to minActionInterval)
	rateLimitInterval time.Duration

	// Windows-open mode (windows.go). windows holds the zones that the mode owns, by
	// climate entity. It is nil until the saved comfort targets have been read.
	windows              map[string]*windowsZone
	windowsStorageWarned bool
	windowsHelperWarned  bool
	windowsStop          chan struct{}
	// windowsOffReports preserves each zone's latest off report across coalesced wakes.
	windowsOffReports sync.Map
	// windowsWake asks the reconciler goroutine for a pass. It is not guarded by mu.
	windowsWake chan struct{}
	// preShedComfort holds the targets that each zone had when load shedding engaged.
	// Windows-open mode returns to them when the windows open during shedding.
	preShedComfort map[string]shadowstate.SavedSetpoint

	// Deferred action mechanism for rate-limited actions
	deferredAction *deferredAction
	deferredTimer  *time.Timer

	// Thermal battery state
	thermalBatteryActive          bool
	savedSetpoints                map[string]shadowstate.SavedSetpoint
	thermalBatteryStepsDone       int
	thermalBatteryTargetSteps     int
	thermalBatteryDirection       string        // cached "up"/"down" from activation
	thermalBatteryStepCancel      chan struct{} // signal to stop stepping goroutine
	thermalBatteryPollInt         time.Duration
	thermalBatteryHoldRevertDelay time.Duration
	thermalBatteryStepStart       time.Time     // when the current step began (for safety timeout)
	thermalBatteryMaxStepWaitDur  time.Duration // configurable max wait per step (defaults to thermalBatteryMaxStepWait)

	// Solar-tail timing: deferred activation state
	thermalBatterySolarTailThresholdKWh   float64       // activate when remaining solar drops below this (configurable for tests)
	thermalBatteryDeferredRecheckInterval time.Duration // how often to re-evaluate while deferred
	thermalBatteryDeferred                bool          // true when activation is deferred waiting for solar tail
	thermalBatteryDeferCancel             chan struct{} // signal to stop deferred timer goroutine

	// Hysteresis state. When in hysteresis, thermal battery
	// is still considered "active" but setpoints are widened so HVAC stays idle.
	thermalBatteryHysteresisActive    bool
	thermalBatteryHysteresisCancel    chan struct{}
	thermalBatteryHysteresisExpiresAt time.Time
	thermalBatteryHysteresisDuration  time.Duration

	// Forecast cache for thermal battery, guarded by forecastMu and not by mu.
	// forecastMu is intentionally held across the network call in getForecastHighLow.
	// This is acceptable because: (1) callers are serialized by mu,
	// (2) the 1-hour cache and 15-minute negative cache mean the lock rarely blocks on I/O.
	forecastHigh     float64
	forecastLow      float64
	forecastCachedAt time.Time
	forecastFailedAt time.Time // negative cache: last forecast fetch failure time
	forecastMu       sync.Mutex

	// Hourly forecast cache (guarded by forecastMu)
	hourlyForecastEntries  []hourlyForecastEntry
	hourlyForecastAt       time.Time
	hourlyForecastFailedAt time.Time

	// Push notifications and TTS announcements
	alerter alert.Alerter

	// Test hooks
	deferredActionTimerForTesting  func(run func())
	deferredActionDoneCallback     func()
	thermalBatteryStepDoneCallback func(stepNumber int)
}

// NewManager creates a new Load Shedding manager
func NewManager(ctx context.Context, haClient ha.HAClient, stateManager *state.Manager, logger *zap.Logger, readOnly bool, registry *shadowstate.SubscriptionRegistry, alerter alert.Alerter, evCharger config.EVChargerConfig) *Manager {
	shadowTracker := shadowstate.NewLoadSheddingTracker()
	namedLogger := logger.Named("loadshedding")

	return &Manager{
		thermostats:                           newThermostatArbiter(ctx, haClient, namedLogger, readOnly, shadowTracker),
		windowsWake:                           make(chan struct{}, 1),
		ctx:                                   ctx,
		haClient:                              haClient,
		stateManager:                          stateManager,
		logger:                                namedLogger,
		readOnly:                              readOnly,
		enabled:                               false,
		dehumidifierOff:                       true,
		shadowTracker:                         shadowTracker,
		subHelper:                             shadowstate.NewSubscriptionHelper(haClient, stateManager, registry, shadowTracker, "loadshedding", logger.Named("loadshedding")),
		rateLimitInterval:                     minActionInterval,
		alerter:                               alerter,
		evChargerSwitch:                       evCharger.Switch,
		thermalBatteryPollInt:                 thermalBatteryDefaultPollInt,
		thermalBatteryHoldRevertDelay:         thermalBatteryDefaultHoldRevertDelay,
		thermalBatteryMaxStepWaitDur:          thermalBatteryMaxStepWait,
		thermalBatterySolarTailThresholdKWh:   thermalBatteryDefaultSolarTailThresholdKWh,
		thermalBatteryDeferredRecheckInterval: thermalBatteryDeferredRecheckDefault,
		thermalBatteryHysteresisDuration:      thermalBatteryHysteresisDefault,
	}
}

// SetRateLimitIntervalForTesting allows tests to use a shorter rate limit interval
func (m *Manager) SetRateLimitIntervalForTesting(interval time.Duration) {
	m.rateLimitInterval = interval
}

// SetDeferredActionDoneCallback sets a callback invoked after a deferred action
// completes execution. This allows tests to synchronize deterministically instead
// of using time.Sleep to wait for deferred actions.
func (m *Manager) SetDeferredActionDoneCallback(cb func()) {
	m.deferredActionDoneCallback = cb
}

// SetDeferredActionTimerForTesting lets a test gate an immediately fired timer callback.
// Set it before Start.
func (m *Manager) SetDeferredActionTimerForTesting(callback func(run func())) {
	m.deferredActionTimerForTesting = callback
}

// SetThermalBatteryPollIntervalForTesting allows tests to use a shorter poll interval
func (m *Manager) SetThermalBatteryPollIntervalForTesting(d time.Duration) {
	m.thermalBatteryPollInt = d
}

// SetThermalBatteryStepDoneCallback sets a callback invoked after each thermal battery step completes.
func (m *Manager) SetThermalBatteryStepDoneCallback(cb func(stepNumber int)) {
	m.thermalBatteryStepDoneCallback = cb
}

// SetThermalBatteryHoldRevertDelayForTesting allows tests to skip the hold revert delay.
func (m *Manager) SetThermalBatteryHoldRevertDelayForTesting(d time.Duration) {
	m.thermalBatteryHoldRevertDelay = d
}

// SetThermalBatteryMaxStepWaitForTesting allows tests to use a shorter safety timeout per step.
func (m *Manager) SetThermalBatteryMaxStepWaitForTesting(d time.Duration) {
	m.thermalBatteryMaxStepWaitDur = d
}

// SetThermalBatterySolarTailThresholdForTesting allows tests to override the solar-tail
// activation threshold (remaining kWh below which activation fires).
func (m *Manager) SetThermalBatterySolarTailThresholdForTesting(kwh float64) {
	m.thermalBatterySolarTailThresholdKWh = kwh
}

// SetThermalBatteryDeferredRecheckIntervalForTesting allows tests to use a shorter recheck interval.
func (m *Manager) SetThermalBatteryDeferredRecheckIntervalForTesting(d time.Duration) {
	m.thermalBatteryDeferredRecheckInterval = d
}

// SetThermalBatteryHysteresisDurationForTesting allows tests to use a shorter hysteresis window.
func (m *Manager) SetThermalBatteryHysteresisDurationForTesting(d time.Duration) {
	m.thermalBatteryHysteresisDuration = d
}

// IsLoadSheddingOn returns whether load shedding is currently active (thread-safe)
func (m *Manager) IsLoadSheddingOn() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadSheddingOn
}

// Start begins monitoring energy state and controlling thermostats
func (m *Manager) Start() error {
	if m.enabled {
		return fmt.Errorf("load shedding already started")
	}

	m.logger.Info("Starting Load Shedding Manager")

	// Restart safety: if a previous process left thermostat holds enabled (mid-thermal-battery
	// or mid-hysteresis), clear them so the climate schedule resumes. Skip when current
	// energy is red, or yellow without the grid — load shedding may legitimately have
	// those holds enabled, and the energy-change handler below will re-evaluate and
	// re-establish them as needed.
	// Zones that windows-open mode owns keep their holds: the saved comfort targets are
	// read first, and the arbiter then leaves those zones out.
	m.mu.Lock()
	if !m.readOnly {
		m.loadWindowsRecord()
	}
	if level, err := m.stateManager.GetString("currentEnergyLevel"); err == nil &&
		level != energyStateRed && !m.outageShedding(level) {
		m.clearStaleThermostatHolds()
	}
	m.mu.Unlock()

	// Subscribe to energy level changes (shadow inputs captured automatically)
	if err := m.subHelper.SubscribeToState("currentEnergyLevel", m.handleEnergyChange); err != nil {
		return fmt.Errorf("failed to subscribe to energy level: %w", err)
	}

	// Subscribe to grid availability: without the grid, yellow sheds too
	if err := m.subHelper.SubscribeToState("isGridAvailable", m.handleGridChange); err != nil {
		return fmt.Errorf("failed to subscribe to isGridAvailable: %w", err)
	}

	// Subscribe to presence/sleep states for thermal battery guard conditions
	// These are tracked as shadow inputs but don't trigger actions on their own
	if err := m.subHelper.SubscribeToState("isAnyoneHome", m.handlePresenceChange); err != nil {
		return fmt.Errorf("failed to subscribe to isAnyoneHome: %w", err)
	}
	if err := m.subHelper.SubscribeToState("isEveryoneAsleep", m.handlePresenceChange); err != nil {
		return fmt.Errorf("failed to subscribe to isEveryoneAsleep: %w", err)
	}

	// Windows-open mode reconciles when its helper or a thermostat report changes
	for _, entity := range []string{windowsOpenHelper, climateHouse, climateSuite} {
		if err := m.subHelper.SubscribeToEntity(entity, m.handleWindowsInput); err != nil {
			return fmt.Errorf("failed to subscribe to %s: %w", entity, err)
		}
	}

	// Initialize shadow state with current input values (after subscriptions registered)
	m.subHelper.CaptureInitialInputs()

	// Process initial state
	currentLevel, err := m.stateManager.GetString("currentEnergyLevel")
	if err != nil {
		m.logger.Warn("Failed to get initial energy level", zap.Error(err))
	} else {
		m.logger.Info("Initial energy level", zap.String("level", currentLevel))
		m.handleEnergyChange("currentEnergyLevel", "", currentLevel)
	}

	// The energy handler above ends with a windows reconcile pass. Run one here too, for
	// the case that the energy level could not be read.
	m.mu.Lock()
	m.reconcileWindows()
	m.windowsStop = make(chan struct{})
	go m.runWindowsReconciler(m.windowsStop, m.thermalBatteryPollInt)
	m.mu.Unlock()

	m.enabled = true
	m.logger.Info("Load Shedding Manager started successfully")
	return nil
}

// Stop stops the Load Shedding Manager and cleans up subscriptions
func (m *Manager) Stop() {
	if !m.enabled {
		return
	}

	m.logger.Info("Stopping Load Shedding Manager")

	// Stop any thermal battery stepping, deferred, or hysteresis timer goroutines,
	// and cancel any pending deferred action
	m.mu.Lock()
	m.stopThermalBatteryStepping()
	m.stopDeferredActivationTimer()
	m.stopHysteresisTimer()
	m.cancelDeferredAction()
	if m.windowsStop != nil {
		close(m.windowsStop)
		m.windowsStop = nil
	}
	m.mu.Unlock()

	m.subHelper.UnsubscribeAll()
	m.enabled = false
	m.logger.Info("Load Shedding Manager stopped")
}

// handleEnergyChange is called when currentEnergyLevel changes
func (m *Manager) handleEnergyChange(key string, oldValue, newValue interface{}) {
	m.handleEnergyChangeWithTrigger(key, oldValue, newValue, key)
}

// handleEnergyChangeWithTrigger processes energy level changes with a specific trigger.
// It holds mu for the whole decision, so two energy changes, a timer and a presence change
// can never interleave their thermostat commands.
func (m *Manager) handleEnergyChangeWithTrigger(key string, oldValue, newValue interface{}, trigger string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Shadow state inputs are automatically captured by SubscriptionHelper

	// Convert values to strings
	oldLevel := ""
	if oldValue != nil {
		if s, ok := oldValue.(string); ok {
			oldLevel = s
		}
	}

	newLevel := ""
	if newValue != nil {
		if s, ok := newValue.(string); ok {
			newLevel = s
		}
	}

	m.logger.Info("Energy level changed",
		zap.String("old_level", oldLevel),
		zap.String("new_level", newLevel),
		zap.String("trigger", trigger))

	// Determine action based on new state.
	// Red triggers full load shedding (HVAC band + EV charger off) — battery is below the
	// arbitrage floor (<15%) and we need to conserve aggressively.
	// Yellow with the grid up is the wide hysteresis band covering normal arbitrage
	// operation: no change to HVAC or EV charger load-shed state (carry whatever red/green
	// set), thermal battery off. Yellow without the grid sheds like red, because the battery
	// is all there is. The dehumidifier runs only at white, so every other level turns it off.
	switch newLevel {
	case energyStateRed:
		m.deactivateThermalBattery("energy level dropped to red")
		m.shedDehumidifier(newLevel)
		m.redShed = true
		m.enableLoadShedding(newLevel, trigger)
	case energyStateGreen:
		m.redShed = false
		m.shedDehumidifier(newLevel)
		// Green is still a healthy state. Don't snap thermostats back — entering
		// hysteresis widens the setpoint band so HVAC stays idle, avoiding counter-runs
		// from a transient white→green oscillation. If thermal battery isn't active,
		// this is a no-op.
		m.enterThermalBatteryHysteresis()
		m.restoreNonHVACLoads(newLevel)
		m.disableLoadShedding(newLevel, trigger)
	case energyStateWhite:
		m.redShed = false
		m.restoreDehumidifier(newLevel)
		m.restoreNonHVACLoads(newLevel)
		m.disableLoadShedding(newLevel, trigger)
		m.activateThermalBattery()
	case energyStateYellow:
		m.deactivateThermalBattery("energy level dropped to yellow")
		m.shedDehumidifier(newLevel)
		m.applyYellowShedding(trigger)
	default:
		m.logger.Warn("Unknown energy state",
			zap.String("state", newLevel))
	}

	// The energy policy may have changed the goal of a zone that windows-open mode owns.
	m.reconcileWindows()
}

// handleGridChange is called when isGridAvailable changes. Only yellow and red depend on the grid.
func (m *Manager) handleGridChange(key string, _, newValue interface{}) {
	m.mu.Lock()
	defer m.mu.Unlock()

	level, err := m.stateManager.GetString("currentEnergyLevel")
	if err != nil {
		m.logger.Warn("Failed to read the energy level after a grid change", zap.Error(err))
		return
	}
	m.logger.Info("Grid availability changed", zap.Any("available", newValue), zap.String("energy_level", level))
	m.applyGridDependentShedding(level, key)
	m.reconcileWindows()
}

// Reset re-evaluates current energy level and applies appropriate thermostat control
func (m *Manager) Reset() error {
	m.logger.Info("Resetting Load Shedding - re-evaluating thermostat control based on current energy level")

	// Get current energy level
	currentLevel, err := m.stateManager.GetString("currentEnergyLevel")
	if err != nil {
		return fmt.Errorf("failed to get current energy level: %w", err)
	}

	m.logger.Info("Re-processing energy level for reset",
		zap.String("energy_level", currentLevel))

	// Re-evaluate load shedding based on current energy level with reset trigger
	m.handleEnergyChangeWithTrigger("currentEnergyLevel", "", currentLevel, "reset")

	m.logger.Info("Successfully reset Load Shedding")
	return nil
}

// addTriggerToInputs adds the trigger field to the current shadow state inputs
// Note: Other inputs are automatically captured by SubscriptionHelper before handlers run
func (m *Manager) addTriggerToInputs(trigger string) {
	m.shadowTracker.UpdateCurrentInputs(map[string]interface{}{
		"trigger": trigger,
	})
}

// recordAction snapshots inputs and records an action in shadow state
func (m *Manager) recordAction(active bool, actionType string, reason string, holdMode bool, tempLow float64, tempHigh float64, trigger string) {
	// Add trigger to inputs (other inputs already captured by SubscriptionHelper)
	m.addTriggerToInputs(trigger)

	// Snapshot inputs for this action
	m.shadowTracker.SnapshotInputsForAction()

	// Record the action
	thermostatSettings := shadowstate.ThermostatSettings{
		HoldMode: holdMode,
		TempLow:  tempLow,
		TempHigh: tempHigh,
	}
	m.shadowTracker.RecordLoadSheddingAction(active, actionType, reason, thermostatSettings)
}

// GetShadowState returns the current shadow state
func (m *Manager) GetShadowState() *shadowstate.LoadSheddingShadowState {
	return m.shadowTracker.GetState()
}
