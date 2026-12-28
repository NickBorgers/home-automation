package shadowstate

import (
	"time"

	pkgshadow "homeautomation/pkg/shadowstate"
)

// Re-export public types from pkg/shadowstate for internal use.
// This allows internal code to continue importing from internal/shadowstate
// while the actual interface types are defined in the public pkg/shadowstate.
type (
	// PluginShadowState is re-exported from pkg/shadowstate.
	// See pkg/shadowstate.PluginShadowState for documentation.
	PluginShadowState = pkgshadow.PluginShadowState

	// StateMetadata is re-exported from pkg/shadowstate.
	// See pkg/shadowstate.StateMetadata for documentation.
	StateMetadata = pkgshadow.StateMetadata

	// InputSnapshot is re-exported from pkg/shadowstate.
	// See pkg/shadowstate.InputSnapshot for documentation.
	InputSnapshot = pkgshadow.InputSnapshot
)

// ============================================================================
// Generic Shadow State Types
// ============================================================================

// ShadowInputs is the interface that input types must implement.
type ShadowInputs interface {
	// GetCurrent returns the current input values.
	GetCurrent() map[string]interface{}
	// GetAtLastAction returns the input values at the time of the last action.
	// For read-heavy plugins, this returns the same as GetCurrent.
	GetAtLastAction() map[string]interface{}
}

// ActionInputs tracks current and last-action input values for action-heavy plugins.
type ActionInputs struct {
	Current      map[string]interface{} `json:"current"`
	AtLastAction map[string]interface{} `json:"atLastAction"`
}

// GetCurrent implements ShadowInputs.
func (a ActionInputs) GetCurrent() map[string]interface{} { return a.Current }

// GetAtLastAction implements ShadowInputs.
func (a ActionInputs) GetAtLastAction() map[string]interface{} { return a.AtLastAction }

// ReadOnlyInputs tracks current input values for read-heavy plugins
// that don't have action snapshots.
type ReadOnlyInputs struct {
	Current map[string]interface{} `json:"current"`
}

// GetCurrent implements ShadowInputs.
func (r ReadOnlyInputs) GetCurrent() map[string]interface{} { return r.Current }

// GetAtLastAction implements ShadowInputs. Returns Current (no action tracking).
func (r ReadOnlyInputs) GetAtLastAction() map[string]interface{} { return r.Current }

// ShadowState is a generic shadow state container for any plugin.
// I is the inputs type (ActionInputs or ReadOnlyInputs).
// O is the plugin-specific outputs type.
type ShadowState[I ShadowInputs, O any] struct {
	Plugin   string        `json:"plugin"`
	Inputs   I             `json:"inputs"`
	Outputs  O             `json:"outputs"`
	Metadata StateMetadata `json:"metadata"`
}

// GetCurrentInputs implements PluginShadowState.
func (s *ShadowState[I, O]) GetCurrentInputs() map[string]interface{} {
	return s.Inputs.GetCurrent()
}

// GetLastActionInputs implements PluginShadowState.
func (s *ShadowState[I, O]) GetLastActionInputs() map[string]interface{} {
	return s.Inputs.GetAtLastAction()
}

// GetOutputs implements PluginShadowState.
func (s *ShadowState[I, O]) GetOutputs() interface{} {
	return s.Outputs
}

// GetMetadata implements PluginShadowState.
func (s *ShadowState[I, O]) GetMetadata() StateMetadata {
	return s.Metadata
}

// ============================================================================
// Plugin Shadow State Type Aliases
// ============================================================================

// Action-heavy plugin shadow states (have AtLastAction snapshot)
type LightingShadowState = ShadowState[ActionInputs, LightingOutputs]
type MusicShadowState = ShadowState[ActionInputs, MusicOutputs]
type SecurityShadowState = ShadowState[ActionInputs, SecurityOutputs]
type LoadSheddingShadowState = ShadowState[ActionInputs, LoadSheddingOutputs]
type SleepHygieneShadowState = ShadowState[ActionInputs, SleepHygieneOutputs]
type SexModeShadowState = ShadowState[ActionInputs, SexModeOutputs]
type ChristmasShadowState = ShadowState[ActionInputs, ChristmasOutputs]

// Read-heavy plugin shadow states (current inputs only, no action snapshot)
type EnergyShadowState = ShadowState[ReadOnlyInputs, EnergyOutputs]
type StateTrackingShadowState = ShadowState[ReadOnlyInputs, StateTrackingOutputs]
type DayPhaseShadowState = ShadowState[ReadOnlyInputs, DayPhaseOutputs]
type TVShadowState = ShadowState[ReadOnlyInputs, TVOutputs]
type SystemShadowState = ShadowState[ReadOnlyInputs, SystemOutputs]
type EnvironmentalShadowState = ShadowState[ReadOnlyInputs, EnvironmentalOutputs]
type SensorHealthShadowState = ShadowState[ReadOnlyInputs, SensorHealthOutputs]
type InfrastructureShadowState = ShadowState[ReadOnlyInputs, InfrastructureOutputs]
type SensorConfigShadowState = ShadowState[ReadOnlyInputs, SensorConfigOutputs]
type WaterFlowShadowState = ShadowState[ReadOnlyInputs, WaterFlowOutputs]
type EVChargerShadowState = ShadowState[ReadOnlyInputs, EVChargerOutputs]
type VacuumShadowState = ShadowState[ReadOnlyInputs, VacuumOutputs]
type IntegrationWatchdogShadowState = ShadowState[ReadOnlyInputs, IntegrationWatchdogOutputs]
type TeslaShadowState = ShadowState[ReadOnlyInputs, TeslaOutputs]
type PicosShadowState = ShadowState[ReadOnlyInputs, PicosOutputs]
type RoomPresenceShadowState = ShadowState[ReadOnlyInputs, RoomPresenceOutputs]
type EarlyWakeShadowState = ShadowState[ActionInputs, EarlyWakeOutputs]

// SystemInputs is used by cmd/app/run.go for system plugin shadow state.
type SystemInputs = ReadOnlyInputs

// ============================================================================
// Constructors
// ============================================================================

// newActionShadowState creates a new shadow state for action-heavy plugins.
func newActionShadowState[O any](pluginName string, outputs O) *ShadowState[ActionInputs, O] {
	return &ShadowState[ActionInputs, O]{
		Plugin: pluginName,
		Inputs: ActionInputs{
			Current:      make(map[string]interface{}),
			AtLastAction: make(map[string]interface{}),
		},
		Outputs: outputs,
		Metadata: StateMetadata{
			LastUpdated: time.Now(),
			PluginName:  pluginName,
		},
	}
}

// newReadOnlyShadowState creates a new shadow state for read-heavy plugins.
func newReadOnlyShadowState[O any](pluginName string, outputs O) *ShadowState[ReadOnlyInputs, O] {
	return &ShadowState[ReadOnlyInputs, O]{
		Plugin: pluginName,
		Inputs: ReadOnlyInputs{
			Current: make(map[string]interface{}),
		},
		Outputs: outputs,
		Metadata: StateMetadata{
			LastUpdated: time.Now(),
			PluginName:  pluginName,
		},
	}
}

// NewLightingShadowState creates a new lighting shadow state.
func NewLightingShadowState() *LightingShadowState {
	return newActionShadowState("lighting", LightingOutputs{
		Rooms:          make(map[string]RoomState),
		LastActionTime: time.Time{},
	})
}

// NewMusicShadowState creates a new music shadow state.
func NewMusicShadowState() *MusicShadowState {
	return newActionShadowState("music", MusicOutputs{
		SpeakerGroup:     make([]SpeakerState, 0),
		PlaylistRotation: make(map[string]int),
		FadeState:        "idle",
		FadeInProgress:   make(map[string]SpeakerFadeIn),
	})
}

// NewSecurityShadowState creates a new security shadow state.
func NewSecurityShadowState() *SecurityShadowState {
	return newActionShadowState("security", SecurityOutputs{
		Lockdown:       LockdownState{},
		LastActionTime: time.Time{},
	})
}

// NewLoadSheddingShadowState creates a new load shedding shadow state.
func NewLoadSheddingShadowState() *LoadSheddingShadowState {
	return newActionShadowState("loadshedding", LoadSheddingOutputs{
		Active:         false,
		LastActionTime: time.Time{},
	})
}

// NewSleepHygieneShadowState creates a new sleep hygiene shadow state.
func NewSleepHygieneShadowState() *SleepHygieneShadowState {
	return newActionShadowState("sleephygiene", SleepHygieneOutputs{
		WakeSequenceStatus: "inactive",
		FadeOutProgress:    make(map[string]SpeakerFadeOut),
	})
}

// NewSexModeShadowState creates a new sex mode shadow state.
func NewSexModeShadowState() *SexModeShadowState {
	return newActionShadowState("sexmode", SexModeOutputs{
		IsActive:       false,
		LastActionTime: time.Time{},
	})
}

// NewChristmasShadowState creates a new christmas shadow state.
func NewChristmasShadowState() *ChristmasShadowState {
	return newActionShadowState("christmas", ChristmasOutputs{})
}

// NewEnergyShadowState creates a new energy shadow state.
func NewEnergyShadowState() *EnergyShadowState {
	return newReadOnlyShadowState("energy", EnergyOutputs{
		LastComputations: EnergyComputations{},
		SensorReadings:   EnergySensorReadings{},
	})
}

// NewStateTrackingShadowState creates a new state tracking shadow state.
func NewStateTrackingShadowState() *StateTrackingShadowState {
	return newReadOnlyShadowState("statetracking", StateTrackingOutputs{
		DerivedStates: DerivedStates{},
		TimerStates:   StateTrackingTimers{},
	})
}

// NewDayPhaseShadowState creates a new day phase shadow state.
func NewDayPhaseShadowState() *DayPhaseShadowState {
	return newReadOnlyShadowState("dayphase", DayPhaseOutputs{})
}

// NewTVShadowState creates a new TV shadow state.
func NewTVShadowState() *TVShadowState {
	return newReadOnlyShadowState("tv", TVOutputs{
		SyncBoxAvailable: true, // Assume available until proven otherwise
	})
}

// NewSystemShadowState creates a new system shadow state.
func NewSystemShadowState() *SystemShadowState {
	return newReadOnlyShadowState("system", SystemOutputs{})
}

// NewEnvironmentalShadowState creates a new environmental shadow state.
func NewEnvironmentalShadowState() *EnvironmentalShadowState {
	return newReadOnlyShadowState("environmental", EnvironmentalOutputs{
		HumiditySensors:    make([]HumiditySensorData, 0),
		WaterLeakSensors:   make([]WaterLeakSensorData, 0),
		ActiveWaterLeaks:   make([]WaterLeakAlert, 0),
		FreezeWatchSensors: make([]FreezeWatchSensorData, 0),
		AlertLevel:         "none",
	})
}

// NewSensorHealthShadowState creates a new sensor health shadow state.
func NewSensorHealthShadowState() *SensorHealthShadowState {
	return newReadOnlyShadowState("sensorhealth", SensorHealthOutputs{
		BatterySensors:     make([]BatterySensorData, 0),
		TemperatureSensors: make([]TemperatureSensorData, 0),
		NodeStatuses:       make([]NodeStatusData, 0),
		LowBatteryAlerts:   make([]LowBatteryAlert, 0),
		DeadDeviceAlerts:   make([]DeadDeviceAlert, 0),
		Config: SensorHealthConfig{
			LowBatteryThreshold: 20,
		},
	})
}

// NewInfrastructureShadowState creates a new infrastructure shadow state.
func NewInfrastructureShadowState() *InfrastructureShadowState {
	return newReadOnlyShadowState("infrastructure", InfrastructureOutputs{
		SepticSystemStatus: SepticSystemStatus{
			SystemState: "normal",
		},
		ThermostatStatus: ThermostatStatus{},
		ActiveAlerts:     make([]InfrastructureAlert, 0),
	})
}

// NewSensorConfigShadowState creates a new sensor config shadow state.
func NewSensorConfigShadowState() *SensorConfigShadowState {
	return newReadOnlyShadowState("sensorconfig", SensorConfigOutputs{
		Configurations: make([]ThresholdConfiguration, 0),
	})
}

// NewWaterFlowShadowState creates a new water flow shadow state.
func NewWaterFlowShadowState() *WaterFlowShadowState {
	return newReadOnlyShadowState("waterflow", WaterFlowOutputs{
		AlertLevel:   "none",
		ActiveAlerts: make([]WaterFlowAlert, 0),
	})
}

// NewEVChargerShadowState creates a new EV charger shadow state.
func NewEVChargerShadowState() *EVChargerShadowState {
	return newReadOnlyShadowState("evcharger", EVChargerOutputs{})
}

// NewVacuumShadowState creates a new vacuum shadow state.
func NewVacuumShadowState() *VacuumShadowState {
	return newReadOnlyShadowState("vacuum", VacuumOutputs{})
}

// NewTeslaShadowState creates a new Tesla shadow state.
func NewTeslaShadowState() *TeslaShadowState {
	return newReadOnlyShadowState("tesla", TeslaOutputs{
		VehicleState: "unknown",
	})
}

// NewPicosShadowState creates a new Pico button shadow state.
func NewPicosShadowState() *PicosShadowState {
	return newReadOnlyShadowState("picos", PicosOutputs{
		Targets: make(map[string]PicoTargetState),
	})
}

// NewEarlyWakeShadowState creates a new early wake shadow state.
func NewEarlyWakeShadowState() *EarlyWakeShadowState {
	return newActionShadowState("earlywake", EarlyWakeOutputs{})
}

// NewRoomPresenceShadowState creates a new room presence shadow state.
func NewRoomPresenceShadowState() *RoomPresenceShadowState {
	return newReadOnlyShadowState("roompresence", RoomPresenceOutputs{})
}

// NewIntegrationWatchdogShadowState creates a new integration-watchdog shadow state.
func NewIntegrationWatchdogShadowState() *IntegrationWatchdogShadowState {
	return newReadOnlyShadowState("integrationwatchdog", IntegrationWatchdogOutputs{
		Targets: make(map[string]IntegrationWatchdogTargetState),
	})
}

// ============================================================================
// Lighting Plugin Output Types
// ============================================================================

// LightingOutputs tracks the state of lighting control outputs
type LightingOutputs struct {
	Rooms          map[string]RoomState `json:"rooms"`
	LastActionTime time.Time            `json:"lastActionTime"`
	DarkOutside    DarkOutsideState     `json:"darkOutside"`
	ColorTracking  ColorTrackingState   `json:"colorTracking,omitempty"`
	// LuxControl holds the latest lux-target decision for each lux-controlled room.
	LuxControl map[string]LuxControlState `json:"luxControl,omitempty"`
	// HolidayLights holds the latest holiday light action per room, keyed by Hue group.
	// The key HolidayLightsNoRoom holds the action on holiday lights that belong to no room.
	HolidayLights map[string]HolidayLightsAction `json:"holidayLights,omitempty"`
}

// HolidayLightsNoRoom is the HolidayLights key for holiday lights whose area matches no room.
const HolidayLightsNoRoom = "(no room)"

// HolidayLightsAction is one holiday light action of the lighting plugin.
type HolidayLightsAction struct {
	Action string    `json:"action"` // "turn_on" or "turn_off"
	Lights []string  `json:"lights,omitempty"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// TrackedLightColor is one HA light color represented in the form used by light.turn_on.
type TrackedLightColor struct {
	Mode            string    `json:"mode"`
	ColorTempKelvin int       `json:"colorTempKelvin,omitempty"`
	XYColor         []float64 `json:"xyColor,omitempty"`
	HSColor         []float64 `json:"hsColor,omitempty"`
}

// ColorTrackingState exposes the cached source color and the last color sent to the target.
type ColorTrackingState struct {
	SourceEntity string             `json:"sourceEntity,omitempty"`
	TargetEntity string             `json:"targetEntity,omitempty"`
	CachedColor  *TrackedLightColor `json:"cachedColor,omitempty"`
	LastApplied  *TrackedLightColor `json:"lastApplied,omitempty"`
}

// DarkOutsideState records the shared darkness decision published by lighting.
type DarkOutsideState struct {
	IsDark     bool    `json:"isDark"`
	OutdoorLux float64 `json:"outdoorLux,omitempty"`
	Source     string  `json:"source"`
	DarkBelow  float64 `json:"darkBelowLux"`
	LightAbove float64 `json:"lightAboveLux"`
}

// FollowerState is one follower light's last commanded percent (0 = off). A hand change to the
// strip holds its room (LuxControlState.Held).
type FollowerState struct {
	Pct float64 `json:"pct"`
	// The fields below are set for a strip with a cct_curve (and CansPct for every strip).
	CansPct         float64 `json:"cansPct,omitempty"`         // cans brightness the strip was computed from
	TargetKelvin    int     `json:"targetKelvin,omitempty"`    // the cans' commanded color temperature
	CCTFloorPct     float64 `json:"cctFloorPct,omitempty"`     // lowest brightness that reaches TargetKelvin
	CCTCeilingPct   float64 `json:"cctCeilingPct,omitempty"`   // highest brightness not cooler than TargetKelvin
	EstimatedKelvin int     `json:"estimatedKelvin,omitempty"` // strip color temperature at Pct, from the curve
	Kelvin          int     `json:"kelvin,omitempty"`          // commanded color temperature (send_kelvin only)
}

// LuxControlState records the last lux-control tick for one room.
// See docs/flows/LUX_LIGHTING.md, "Shadow state".
type LuxControlState struct {
	Mode              string    `json:"mode"`
	CurvePoint        string    `json:"curvePoint"` // e.g. "sun.noon -> sun.goldenHour @ 0.42"
	TargetLux         float64   `json:"targetLux"`
	TargetSource      string    `json:"targetSource"` // lux_curve or presence_override
	TargetKelvin      int       `json:"targetKelvin"`
	OutdoorLux        float64   `json:"outdoorLux"`
	DaylightEstimate  float64   `json:"daylightEstimate"`
	NeededLux         float64   `json:"neededLux"`
	BrightnessPct     float64   `json:"brightnessPct"`     // commanded, after the slew limit
	GoalBrightnessPct float64   `json:"goalBrightnessPct"` // before the slew limit
	Held              bool      `json:"held"`
	HeldSince         time.Time `json:"heldSince,omitempty"`
	HeldReason        string    `json:"heldReason,omitempty"`
	// Followers maps each follower light (under-cabinet strip) to its last commanded percent and hold.
	Followers map[string]FollowerState `json:"followers,omitempty"`
	Decision  string                   `json:"decision"`
	UpdatedAt time.Time                `json:"updatedAt"`
}

// RoomState represents the state of a single room
type RoomState struct {
	ActiveScene string `json:"activeScene,omitempty"`
	// SceneEntityID is the scene entity recalled for the room, such as scene.den_evening
	// or its Christmas variant scene.den_evening_christmas.
	SceneEntityID string    `json:"sceneEntityId,omitempty"`
	TurnedOff     bool      `json:"turnedOff,omitempty"`
	LastAction    time.Time `json:"lastAction"`
	ActionType    string    `json:"actionType"` // "activate_scene" or "turn_off"
	Reason        string    `json:"reason"`
}

// ============================================================================
// Music Plugin Output Types
// ============================================================================

// MusicOutputs tracks the state of music control outputs
type MusicOutputs struct {
	MusicHold            bool                        `json:"musicHold"`
	CurrentMode          string                      `json:"currentMode,omitempty"` // e.g., "morning", "working", "evening"
	ActivePlaylist       PlaylistInfo                `json:"activePlaylist,omitempty"`
	SpeakerGroup         []SpeakerState              `json:"speakerGroup,omitempty"`
	FadeState            string                      `json:"fadeState"` // "idle", "fading_in", "fading_out"
	FadeInProgress       map[string]SpeakerFadeIn    `json:"fadeInProgress,omitempty"`
	PlaylistRotation     map[string]int              `json:"playlistRotation"` // Music type -> playlist number
	LastActionTime       time.Time                   `json:"lastActionTime"`
	LastActionType       string                      `json:"lastActionType,omitempty"` // "select_mode", "start_playback", "fade_out", etc.
	LastActionReason     string                      `json:"lastActionReason,omitempty"`
	PlaybackVerification *PlaybackVerificationStatus `json:"playbackVerification,omitempty"`
	PlaybackHealth       *PlaybackHealthStatus       `json:"playbackHealth,omitempty"`
	// Phase 2: Multi-zone support
	ActiveZones []ZoneShadowState `json:"activeZones,omitempty"`
}

// ZoneShadowState represents a single active zone in shadow state
type ZoneShadowState struct {
	Name         string         `json:"name"`
	MusicType    string         `json:"musicType"`
	Priority     int            `json:"priority"`
	LeadSpeaker  string         `json:"leadSpeaker"`
	Participants []SpeakerState `json:"participants"`
	PlaylistURI  string         `json:"playlistUri"`
	StartedAt    time.Time      `json:"startedAt"`
	// PlaybackStatus is "starting", "playing", or "retrying". "retrying" means
	// the lead speaker could not be given its playlist and a retry is scheduled.
	PlaybackStatus string `json:"playbackStatus,omitempty"`
}

// SpeakerFadeIn represents the fade-in state of a single speaker
type SpeakerFadeIn struct {
	SpeakerName           string    `json:"speakerName"`
	SpeakerEntityID       string    `json:"speakerEntityID"`
	CurrentVolume         int       `json:"currentVolume"`
	TargetVolume          int       `json:"targetVolume"`
	IsActive              bool      `json:"isActive"`
	HumanOverrideDetected bool      `json:"humanOverrideDetected,omitempty"`
	ExpectedVolume        int       `json:"expectedVolume,omitempty"`
	ActualVolume          int       `json:"actualVolume,omitempty"`
	StartTime             time.Time `json:"startTime"`
	LastUpdate            time.Time `json:"lastUpdate"`
}

// PlaybackVerificationStatus tracks whether playback was verified to start
type PlaybackVerificationStatus struct {
	Verified       bool      `json:"verified"`             // Whether playback was confirmed to start
	AttemptsNeeded int       `json:"attemptsNeeded"`       // Number of attempts needed (1 = first try worked)
	FinalState     string    `json:"finalState,omitempty"` // The media_player state when verified
	VerifiedAt     time.Time `json:"verifiedAt"`           // When verification completed
	LeadSpeaker    string    `json:"leadSpeaker"`          // Which speaker was checked
}

// PlaybackHealthStatus tracks post-playback health monitoring for auto-pause detection
type PlaybackHealthStatus struct {
	IsMonitoring      bool      `json:"isMonitoring"`               // Whether monitoring is currently active
	MonitorStartTime  time.Time `json:"monitorStartTime,omitempty"` // When monitoring started
	MonitorEndTime    time.Time `json:"monitorEndTime,omitempty"`   // When monitoring will/did end
	RecoveryAttempted bool      `json:"recoveryAttempted"`          // True after single recovery attempt
	RecoveryTime      time.Time `json:"recoveryTime,omitempty"`     // When recovery was attempted
	RecoveryResult    string    `json:"recoveryResult,omitempty"`   // "success", "failed", or empty
	LastSpeakerState  string    `json:"lastSpeakerState,omitempty"` // Last observed speaker state
	LeadSpeaker       string    `json:"leadSpeaker,omitempty"`      // Which speaker is being monitored
	MusicType         string    `json:"musicType,omitempty"`        // Music type being monitored
}

// PlaylistInfo represents the currently playing playlist
type PlaylistInfo struct {
	URI       string `json:"uri"`
	Name      string `json:"name,omitempty"`
	MediaType string `json:"mediaType"`
}

// SpeakerState represents a single speaker's state
type SpeakerState struct {
	PlayerName    string `json:"playerName"`
	Volume        int    `json:"volume"`
	BaseVolume    int    `json:"baseVolume"`
	DefaultVolume int    `json:"defaultVolume"`
	IsLeader      bool   `json:"isLeader"`
	Active        bool   `json:"active"`                  // Whether the speaker successfully joined the group
	FailureReason string `json:"failureReason,omitempty"` // Reason for failure if Active is false
}

// ============================================================================
// Security Plugin Output Types
// ============================================================================

// SecurityOutputs tracks the state of security control outputs
type SecurityOutputs struct {
	Lockdown       LockdownState        `json:"lockdown"`
	LastDoorbell   *DoorbellEvent       `json:"lastDoorbell,omitempty"`
	LastVehicle    *VehicleArrivalEvent `json:"lastVehicle,omitempty"`
	LastGarageOpen *GarageOpenEvent     `json:"lastGarageOpen,omitempty"`
	LastActionTime time.Time            `json:"lastActionTime"`
}

// LockdownState represents the current lockdown status
type LockdownState struct {
	Active      bool      `json:"active"`
	Reason      string    `json:"reason,omitempty"`
	ActivatedAt time.Time `json:"activatedAt,omitempty"`
	WillResetAt time.Time `json:"willResetAt,omitempty"`
}

// DoorbellEvent represents a doorbell press event
type DoorbellEvent struct {
	Timestamp     time.Time `json:"timestamp"`
	RateLimited   bool      `json:"rateLimited"`
	TTSSent       bool      `json:"ttsSent"`
	LightsFlashed bool      `json:"lightsFlashed"`
}

// VehicleArrivalEvent represents a vehicle arrival notification
type VehicleArrivalEvent struct {
	Timestamp    time.Time `json:"timestamp"`
	RateLimited  bool      `json:"rateLimited"`
	TTSSent      bool      `json:"ttsSent"`
	WasExpecting bool      `json:"wasExpecting"`
}

// GarageOpenEvent represents a garage auto-open event
type GarageOpenEvent struct {
	Timestamp      time.Time `json:"timestamp"`
	Reason         string    `json:"reason"`
	GarageWasEmpty bool      `json:"garageWasEmpty"`
}

// ============================================================================
// Load Shedding Plugin Output Types
// ============================================================================

// LoadSheddingOutputs tracks the state of load shedding control outputs
type LoadSheddingOutputs struct {
	Active             bool                `json:"active"`
	LastActionType     string              `json:"lastActionType,omitempty"` // "enable" or "disable"
	LastActionReason   string              `json:"lastActionReason,omitempty"`
	ThermostatSettings ThermostatSettings  `json:"thermostatSettings,omitempty"`
	ThermalBattery     ThermalBatteryState `json:"thermalBattery,omitempty"`
	// ThermostatOwners maps each climate entity to its last recorded policy claim, not confirmed device state:
	// "schedule", "preconditioning", "preconditioning_coast", "load_shedding",
	// "windows_recovery" or "windows_open".
	ThermostatOwners map[string]string `json:"thermostatOwners,omitempty"`
	LastActionTime   time.Time         `json:"lastActionTime"`
}

// ThermostatSettings represents thermostat configuration
type ThermostatSettings struct {
	HoldMode bool    `json:"holdMode"`
	TempLow  float64 `json:"tempLow,omitempty"`
	TempHigh float64 `json:"tempHigh,omitempty"`
}

// ThermalBatteryState tracks the thermal battery pre-conditioning state
type ThermalBatteryState struct {
	Active                bool                     `json:"active"`
	OffsetApplied         float64                  `json:"offsetApplied,omitempty"` // Degrees F shifted so far
	ActivatedAt           time.Time                `json:"activatedAt,omitempty"`
	DeactivatedAt         time.Time                `json:"deactivatedAt,omitempty"`
	SkipReason            string                   `json:"skipReason,omitempty"` // Why activation was skipped
	SavedSetpoints        map[string]SavedSetpoint `json:"savedSetpoints,omitempty"`
	StepsCompleted        int                      `json:"stepsCompleted,omitempty"`
	TotalSteps            int                      `json:"totalSteps,omitempty"`
	StepSize              float64                  `json:"stepSize,omitempty"`
	Stepping              bool                     `json:"stepping,omitempty"`              // true while steps remain
	Deferred              bool                     `json:"deferred,omitempty"`              // true when activation is deferred waiting for solar tail
	DeferReason           string                   `json:"deferReason,omitempty"`           // human-readable reason activation is deferred
	StressDirection       string                   `json:"stressDirection,omitempty"`       // "up" (pre-heat) or "down" (pre-cool)
	ForecastStress        string                   `json:"forecastStress,omitempty"`        // description of the upcoming stress event
	RemainingSolarKWh     float64                  `json:"remainingSolarKWh,omitempty"`     // remaining solar production forecast at defer time
	SolarTailThresholdKWh float64                  `json:"solarTailThresholdKWh,omitempty"` // configured activation threshold

	// Hysteresis state: after a transient white→green dip, the band is widened so HVAC
	// stays idle. Active=true throughout; HysteresisActive distinguishes coast from charge.
	HysteresisActive    bool      `json:"hysteresisActive,omitempty"`
	HysteresisExpiresAt time.Time `json:"hysteresisExpiresAt,omitempty"`
}

// SavedSetpoint records the original thermostat setpoint before thermal battery offset was applied
type SavedSetpoint struct {
	EntityID   string  `json:"entityId"`
	HVACMode   string  `json:"hvacMode"`             // "heat", "cool", "heat_cool", etc.
	TargetTemp float64 `json:"targetTemp,omitempty"` // Single setpoint (heat or cool mode)
	TargetLow  float64 `json:"targetLow,omitempty"`  // Low setpoint (heat_cool mode)
	TargetHigh float64 `json:"targetHigh,omitempty"` // High setpoint (heat_cool mode)
}

// ============================================================================
// Sleep Hygiene Plugin Output Types
// ============================================================================

// SleepHygieneOutputs tracks the state of sleep hygiene outputs
type SleepHygieneOutputs struct {
	WakeSequenceStatus    string                    `json:"wakeSequenceStatus"` // "inactive", "begin_wake", "wake_in_progress", "complete"
	FadeOutProgress       map[string]SpeakerFadeOut `json:"fadeOutProgress"`    // Speaker entity ID -> fade out state
	LastTTSAnnouncement   *TTSAnnouncement          `json:"lastTTSAnnouncement,omitempty"`
	StopScreensReminder   *ReminderTrigger          `json:"stopScreensReminder,omitempty"`
	GoToBedReminder       *ReminderTrigger          `json:"goToBedReminder,omitempty"`
	EightSleepAvailable   bool                      `json:"eightSleepAvailable"`             // Whether Eight Sleep alarm can be used
	BackupWakeEnabled     bool                      `json:"backupWakeEnabled"`               // Whether backup wake is currently enabled (Eight Sleep unavailable)
	LastAvailabilityCheck time.Time                 `json:"lastAvailabilityCheck,omitempty"` // When Eight Sleep availability was last checked
	LastActionTime        time.Time                 `json:"lastActionTime"`
	LastActionType        string                    `json:"lastActionType,omitempty"` // "begin_wake", "wake", "stop_screens", "go_to_bed", "cancel_wake"
	LastActionReason      string                    `json:"lastActionReason,omitempty"`
}

// SpeakerFadeOut represents the fade-out state of a single speaker
type SpeakerFadeOut struct {
	SpeakerEntityID       string    `json:"speakerEntityID"`
	CurrentVolume         int       `json:"currentVolume"`
	StartVolume           int       `json:"startVolume"`
	IsActive              bool      `json:"isActive"` // Is fade-out currently in progress
	HumanOverrideDetected bool      `json:"humanOverrideDetected,omitempty"`
	ExpectedVolume        int       `json:"expectedVolume,omitempty"` // Volume we set, for override detection
	ActualVolume          int       `json:"actualVolume,omitempty"`   // Volume we read back, for override detection
	StartTime             time.Time `json:"startTime"`
	LastUpdate            time.Time `json:"lastUpdate"`
}

// TTSAnnouncement represents a TTS announcement that was made
type TTSAnnouncement struct {
	Message   string    `json:"message"`
	Speaker   string    `json:"speaker"`
	Timestamp time.Time `json:"timestamp"`
}

// ReminderTrigger represents a reminder trigger (screen stop or bedtime)
type ReminderTrigger struct {
	Triggered bool      `json:"triggered"`
	Timestamp time.Time `json:"timestamp"`
}

// ============================================================================
// Energy Plugin Output Types
// ============================================================================

// LuxSensorReading tracks a single lux sensor value
type LuxSensorReading struct {
	EntityID  string    `json:"entityId"`
	Lux       float64   `json:"lux"`
	Timestamp time.Time `json:"timestamp"`
}

// PerDeviceBrightness tracks brightness decisions per indicator light device
type PerDeviceBrightness struct {
	LightEntity     string    `json:"lightEntity"`
	LuxSensorEntity string    `json:"luxSensorEntity,omitempty"`
	CurrentLux      float64   `json:"currentLux,omitempty"`
	BrightnessPct   int       `json:"brightnessPct"`
	IsAdaptive      bool      `json:"isAdaptive"`
	LastUpdate      time.Time `json:"lastUpdate"`
}

// BaselineCalibration tracks the baseline lux calibration for a single device.
// Used to detect and correct for LED self-interference (LED light overwhelming the lux sensor).
type BaselineCalibration struct {
	LightEntity         string    `json:"lightEntity"`
	BaselineLux         float64   `json:"baselineLux"`
	LastCalibrationTime time.Time `json:"lastCalibrationTime"`
}

// EnergyOutputs tracks computed energy state values
type EnergyOutputs struct {
	BatteryEnergyLevel         string                         `json:"batteryEnergyLevel"`
	SolarProductionEnergyLevel string                         `json:"solarProductionEnergyLevel"`
	CurrentEnergyLevel         string                         `json:"currentEnergyLevel"`
	IsFreeEnergyAvailable      bool                           `json:"isFreeEnergyAvailable"`
	LastComputations           EnergyComputations             `json:"lastComputations"`
	SensorReadings             EnergySensorReadings           `json:"sensorReadings"`
	DiscoveredIndicatorLights  []string                       `json:"discoveredIndicatorLights,omitempty"`
	IndicatorLightsAction      *IndicatorLightsAction         `json:"indicatorLightsAction,omitempty"`
	LuxSensorReadings          map[string]LuxSensorReading    `json:"luxSensorReadings,omitempty"`
	PerDeviceBrightness        map[string]PerDeviceBrightness `json:"perDeviceBrightness,omitempty"`
	LightToLuxSensorMapping    map[string]string              `json:"lightToLuxSensorMapping,omitempty"`
	BaselineCalibrations       map[string]BaselineCalibration `json:"baselineCalibrations,omitempty"`
}

// IndicatorLightsAction tracks the last action taken to update indicator lights
type IndicatorLightsAction struct {
	EnergyLevel   string    `json:"energyLevel"`
	RGBColor      []int     `json:"rgbColor"`
	BrightnessPct int       `json:"brightnessPct"`
	EntityIDs     []string  `json:"entityIds"`
	Timestamp     time.Time `json:"timestamp"`
}

// EnergyComputations tracks when various energy calculations were last performed
type EnergyComputations struct {
	LastBatteryLevelCalc time.Time `json:"lastBatteryLevelCalc,omitempty"`
	LastSolarLevelCalc   time.Time `json:"lastSolarLevelCalc,omitempty"`
	LastFreeEnergyCheck  time.Time `json:"lastFreeEnergyCheck,omitempty"`
	LastOverallLevelCalc time.Time `json:"lastOverallLevelCalc,omitempty"`
}

// EnergySensorReadings tracks the latest raw values observed by the energy plugin.
// IsGridAvailable mirrors inputs.current.isGridAvailable; the input records the
// captured state dependency, while this output groups it with other sensor readings.
type EnergySensorReadings struct {
	BatteryPercentage           float64   `json:"batteryPercentage"`
	ThisHourSolarGenerationKW   float64   `json:"thisHourSolarGenerationKW"`
	RemainingSolarGenerationKWH float64   `json:"remainingSolarGenerationKWH"`
	IsGridAvailable             bool      `json:"isGridAvailable"`
	LastUpdate                  time.Time `json:"lastUpdate"`
}

// ============================================================================
// State Tracking Plugin Output Types
// ============================================================================

// StateTrackingOutputs tracks computed derived states and timer states
type StateTrackingOutputs struct {
	DerivedStates    DerivedStates        `json:"derivedStates"`
	TimerStates      StateTrackingTimers  `json:"timerStates"`
	LastAnnouncement *ArrivalAnnouncement `json:"lastAnnouncement,omitempty"`
	LastComputation  time.Time            `json:"lastComputation"`
}

// DerivedStates tracks the computed presence/sleep states
type DerivedStates struct {
	IsAnyOwnerHome   bool `json:"isAnyOwnerHome"`
	IsAnyoneHome     bool `json:"isAnyoneHome"`
	IsAnyoneAsleep   bool `json:"isAnyoneAsleep"`
	IsEveryoneAsleep bool `json:"isEveryoneAsleep"`
}

// StateTrackingTimers tracks the status of detection timers
type StateTrackingTimers struct {
	SleepDetectionActive    bool      `json:"sleepDetectionActive"`
	SleepDetectionStarted   time.Time `json:"sleepDetectionStarted,omitempty"`
	WakeDetectionActive     bool      `json:"wakeDetectionActive"`
	WakeDetectionStarted    time.Time `json:"wakeDetectionStarted,omitempty"`
	OwnerReturnResetActive  bool      `json:"ownerReturnResetActive"`
	OwnerReturnResetStarted time.Time `json:"ownerReturnResetStarted,omitempty"`
	// GuestAsleepInferenceActive is true while the watched areas are empty and the count to mark the
	// guest asleep runs.
	GuestAsleepInferenceActive  bool      `json:"guestAsleepInferenceActive"`
	GuestAsleepInferenceStarted time.Time `json:"guestAsleepInferenceStarted,omitempty"`
}

// ArrivalAnnouncement tracks the last TTS arrival announcement made
type ArrivalAnnouncement struct {
	Person    string    `json:"person"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

// ============================================================================
// Day Phase Plugin Output Types
// ============================================================================

// DayPhaseOutputs tracks computed day phase and sun event values
type DayPhaseOutputs struct {
	SunEvent            string    `json:"sunevent"`
	DayPhase            string    `json:"dayPhase"`
	LastSunEventCalc    time.Time `json:"lastSunEventCalc,omitempty"`
	LastDayPhaseCalc    time.Time `json:"lastDayPhaseCalc,omitempty"`
	NextTransitionTime  time.Time `json:"nextTransitionTime,omitempty"`
	NextTransitionPhase string    `json:"nextTransitionPhase,omitempty"`
}

// ============================================================================
// TV Plugin Output Types
// ============================================================================

// TVOutputs tracks computed TV states
type TVOutputs struct {
	IsAppleTVPlaying  bool      `json:"isAppleTVPlaying"`
	IsTVOn            bool      `json:"isTVOn"`
	IsTVPlaying       bool      `json:"isTVPlaying"`
	CurrentHDMIInput  string    `json:"currentHDMIInput,omitempty"`
	AppleTVState      string    `json:"appleTVState,omitempty"`
	LastUpdate        time.Time `json:"lastUpdate"`
	SyncBoxAvailable  bool      `json:"syncBoxAvailable"`
	LastSyncBoxReboot time.Time `json:"lastSyncBoxReboot,omitempty"`
	DailyRebootCount  int       `json:"dailyRebootCount"`
	// Brightness is the last TV and sync box brightness decision (nil until the first one).
	Brightness *TVBrightnessState `json:"brightness,omitempty"`
}

// TVBrightnessState is one decision about TV and sync box brightness.
type TVBrightnessState struct {
	Trigger              string                `json:"trigger"`
	SessionGeneration    uint64                `json:"sessionGeneration"`
	PowerState           string                `json:"powerState"`
	PowerSessionVerified bool                  `json:"powerSessionVerified"`
	StartupReady         bool                  `json:"startupReady"`
	TargetLux            float64               `json:"targetLux"` // tvRoomTargetLux from the lighting plugin
	Fraction             float64               `json:"fraction"`  // 0 = dimmest, 1 = brightest, log scale on lux
	Decision             string                `json:"decision"`
	TV                   DeviceBrightnessState `json:"tv"`
	SyncBox              DeviceBrightnessState `json:"syncBox"`
	LastUpdate           time.Time             `json:"lastUpdate"`
}

// DeviceBrightnessState is the brightness decision for one device.
type DeviceBrightnessState struct {
	Goal       int       `json:"goal"`
	Current    int       `json:"current"`
	Observed   bool      `json:"observed"`
	ObservedAt time.Time `json:"observedAt"`
	// ObservationAgeSeconds distinguishes a fresh read from a retained observation after a read failure.
	ObservationAgeSeconds float64 `json:"observationAgeSeconds"`
	Held                  bool    `json:"held"`
	HeldReason            string  `json:"heldReason,omitempty"`
	Decision              string  `json:"decision"`
	ReadSource            string  `json:"readSource,omitempty"`
	HoldEvidence          string  `json:"holdEvidence,omitempty"`
}

// ============================================================================
// Sex Mode Plugin Output Types
// ============================================================================

// SexModeOutputs tracks the state of sex mode outputs
type SexModeOutputs struct {
	IsActive         bool      `json:"isActive"`
	PreSexMusicType  string    `json:"preSexMusicType,omitempty"`
	ActivatedAt      time.Time `json:"activatedAt,omitempty"`
	LastActionTime   time.Time `json:"lastActionTime"`
	LastActionType   string    `json:"lastActionType,omitempty"` // "activate" or "deactivate"
	LastActionReason string    `json:"lastActionReason,omitempty"`
}

// ============================================================================
// Christmas Plugin Output Types
// ============================================================================

// ChristmasOutputs tracks the christmas plugin's last action. The plugin only turns
// holiday lights off when Christmas mode turns off; the lighting plugin turns them on.
type ChristmasOutputs struct {
	LastActionTime   time.Time `json:"lastActionTime,omitempty"`
	LastActionType   string    `json:"lastActionType,omitempty"`
	LastActionReason string    `json:"lastActionReason,omitempty"`
}

// ============================================================================
// System Shadow State - Connection Health Metrics
// ============================================================================

// SystemOutputs tracks system-level metrics
type SystemOutputs struct {
	ConnectionHealth ConnectionHealthMetrics `json:"connectionHealth"`
}

// ConnectionHealthMetrics tracks Home Assistant connection health
type ConnectionHealthMetrics struct {
	IsConnected         bool          `json:"isConnected"`
	IsHealthy           bool          `json:"isHealthy"`
	ReconnectCount      int           `json:"reconnectCount"`
	DisconnectCount     int           `json:"disconnectCount"`
	LastDisconnectTime  time.Time     `json:"lastDisconnectTime,omitempty"`
	WriteTimeoutCount   int           `json:"writeTimeoutCount"`
	CurrentConnDuration time.Duration `json:"currentConnDuration"`
	LastCheck           time.Time     `json:"lastCheck"`
}

// ============================================================================
// Environmental Monitoring Output Types
// ============================================================================

// EnvironmentalOutputs tracks computed environmental states and notification history
type EnvironmentalOutputs struct {
	HumiditySensors      []HumiditySensorData    `json:"humiditySensors"`                // All discovered humidity sensors
	WaterLeakSensors     []WaterLeakSensorData   `json:"waterLeakSensors"`               // All discovered water leak sensors
	ActiveWaterLeaks     []WaterLeakAlert        `json:"activeWaterLeaks,omitempty"`     // Active water leak alerts
	AlertLevel           string                  `json:"alertLevel"`                     // Overall humidity level: "none", "warning", "critical"
	ConditionStartTime   time.Time               `json:"conditionStartTime,omitempty"`   // When current condition started
	IsSustained          bool                    `json:"isSustained"`                    // Whether condition is sustained (30+ min)
	OutdoorHumidity      float64                 `json:"outdoorHumidity"`                // Current outdoor reference humidity
	OutdoorHumidityValid bool                    `json:"outdoorHumidityValid"`           // Whether outdoor reading is available
	LastNotification     *NotificationRecord     `json:"lastNotification,omitempty"`     // Last alert notification sent
	LastResolutionNotice *NotificationRecord     `json:"lastResolutionNotice,omitempty"` // Last resolution notification sent
	LastWaterLeakNotice  *WaterLeakNotification  `json:"lastWaterLeakNotice,omitempty"`  // Last water leak notification sent
	FreezeWatchSensors   []FreezeWatchSensorData `json:"freezeWatchSensors"`             // Temperature sensors on freeze_watch devices
	LastFreezeNotice     *NotificationRecord     `json:"lastFreezeNotice,omitempty"`     // Last freeze alert or recovery notice sent
	LastWindowsReminder  *NotificationRecord     `json:"lastWindowsReminder,omitempty"`  // Last windows-open mode reminder
	SolarWatch           *SolarWatchStatus       `json:"solarWatch,omitempty"`
	DailySolar           *DailySolarStatus       `json:"dailySolar,omitempty"`
	LastUpdate           time.Time               `json:"lastUpdate"`
}

// SolarWatchStatus describes the current solar watch window and incident.
type SolarWatchStatus struct {
	Status         string    `json:"status"`
	Active         bool      `json:"active"`
	SampleCount    int       `json:"sampleCount"`
	MeanIrradiance float64   `json:"meanIrradiance"`
	MeanSolarPower float64   `json:"meanSolarPower"`
	ExpectedPower  float64   `json:"expectedPower"`
	Ratio          float64   `json:"ratio"`
	LastAlert      time.Time `json:"lastAlert"`
}

// DailySolarStatus describes the last sunset evaluation and both multi-day incidents.
type DailySolarStatus struct {
	Day          string    `json:"day"`
	SideStatus   string    `json:"sideStatus"`
	SystemStatus string    `json:"systemStatus"`
	LeftKWh      float64   `json:"leftKWh"`
	RightKWh     float64   `json:"rightKWh"`
	Irradiation  float64   `json:"irradiationKWhPerSquareMeter"`
	RecentYield  float64   `json:"recentYield"`
	Baseline     float64   `json:"baseline"`
	BaselineDays int       `json:"baselineDays"`
	LowSide      string    `json:"lowSide"`
	SystemActive bool      `json:"systemActive"`
	Suppressed   bool      `json:"suppressedByNearZeroWatch"`
	SideNotice   time.Time `json:"sideNotice"`
	SystemNotice time.Time `json:"systemNotice"`
}

// HumiditySensorData represents a single humidity sensor's state for shadow tracking
type HumiditySensorData struct {
	EntityID        string  `json:"entityId"`
	FriendlyName    string  `json:"friendlyName"`
	DeviceID        string  `json:"deviceId,omitempty"`
	IsIndoor        bool    `json:"isIndoor"`        // true = alerts enabled, false = informational only
	IsUnconditioned bool    `json:"isUnconditioned"` // true = unconditioned space (barn, attic) with relaxed thresholds
	Value           float64 `json:"value"`
	Valid           bool    `json:"valid"`
}

// FreezeWatchSensorData represents a temperature sensor on a device labelled freeze_watch
type FreezeWatchSensorData struct {
	EntityID     string  `json:"entityId"`
	FriendlyName string  `json:"friendlyName"`
	DeviceID     string  `json:"deviceId,omitempty"`
	Location     string  `json:"location"` // Place name used in alerts
	ValueF       float64 `json:"valueF"`   // Last valid reading, in °F
	Valid        bool    `json:"valid"`    // Whether a valid reading has arrived
	Freezing     bool    `json:"freezing"` // true from a reading below the alert line until one at the clear line
}

// WaterLeakSensorData represents a discovered water leak sensor
type WaterLeakSensorData struct {
	EntityID     string    `json:"entityId"`
	FriendlyName string    `json:"friendlyName"`
	DeviceID     string    `json:"deviceId,omitempty"`
	State        string    `json:"state"` // "on" = leak detected, "off" = no leak
	LastChanged  time.Time `json:"lastChanged,omitempty"`
}

// WaterLeakAlert represents an active water leak alert
type WaterLeakAlert struct {
	EntityID         string    `json:"entityId"`
	FriendlyName     string    `json:"friendlyName"`
	DetectedAt       time.Time `json:"detectedAt"`
	NotificationSent bool      `json:"notificationSent"`
}

// WaterLeakNotification tracks a water leak notification that was sent
type WaterLeakNotification struct {
	EntityID     string    `json:"entityId"`
	FriendlyName string    `json:"friendlyName"`
	Message      string    `json:"message"`
	Timestamp    time.Time `json:"timestamp"`
}

// NotificationRecord tracks a notification that was sent
type NotificationRecord struct {
	Level           string    `json:"level"` // "warning", "critical", "resolved"
	Message         string    `json:"message"`
	SensorLocations []string  `json:"sensorLocations,omitempty"` // Which sensors triggered it
	Timestamp       time.Time `json:"timestamp"`
}

// ============================================================================
// Sensor Health Output Types - Battery, Staleness, and Temperature Lockup Monitoring
// ============================================================================

// SensorHealthOutputs tracks discovered sensors, alerts, and notification history
type SensorHealthOutputs struct {
	BatterySensors                 []BatterySensorData         `json:"batterySensors"`
	TemperatureSensors             []TemperatureSensorData     `json:"temperatureSensors,omitempty"` // Temperature sensors for lockup monitoring
	NodeStatuses                   []NodeStatusData            `json:"nodeStatuses,omitempty"`       // Z-Wave node status sensors
	LowBatteryAlerts               []LowBatteryAlert           `json:"lowBatteryAlerts,omitempty"`
	DeadDeviceAlerts               []DeadDeviceAlert           `json:"deadDeviceAlerts,omitempty"` // Dead Z-Wave devices
	LastNotification               *SensorHealthNotification   `json:"lastNotification,omitempty"`
	LastTemperatureLockupNotice    *TemperatureLockupNotice    `json:"lastTemperatureLockupNotice,omitempty"`    // Last temperature lockup notification sent
	LastTemperatureRecoveryNotice  *TemperatureRecoveryNotice  `json:"lastTemperatureRecoveryNotice,omitempty"`  // Last temperature recovery notification sent
	LastDeadDeviceNotification     *DeadDeviceNotification     `json:"lastDeadDeviceNotification,omitempty"`     // Last dead device notification sent
	LastDeviceRecoveryNotification *DeviceRecoveryNotification `json:"lastDeviceRecoveryNotification,omitempty"` // Last device recovery notification sent
	Config                         SensorHealthConfig          `json:"config"`
	LastUpdate                     time.Time                   `json:"lastUpdate"`
	LastDiscoveryRefresh           time.Time                   `json:"lastDiscoveryRefresh,omitempty"`
}

// SensorHealthConfig holds configurable thresholds
type SensorHealthConfig struct {
	LowBatteryThreshold int `json:"lowBatteryThreshold"` // Percentage threshold (default 20)
}

// NodeStatusData represents a Z-Wave node status sensor for shadow state tracking
type NodeStatusData struct {
	EntityID    string    `json:"entityId"`
	DeviceID    string    `json:"deviceId,omitempty"`
	DeviceName  string    `json:"deviceName"`
	Status      string    `json:"status"` // alive, asleep, awake, dead
	LastChanged time.Time `json:"lastChanged,omitempty"`
}

// DeadDeviceAlert represents an active dead device alert
type DeadDeviceAlert struct {
	EntityID         string    `json:"entityId"`
	DeviceName       string    `json:"deviceName"`
	DetectedAt       time.Time `json:"detectedAt"`
	NotificationSent bool      `json:"notificationSent"`
}

// DeadDeviceNotification tracks a dead device notification that was sent
type DeadDeviceNotification struct {
	EntityID   string    `json:"entityId"`
	DeviceName string    `json:"deviceName"`
	Message    string    `json:"message"`
	Timestamp  time.Time `json:"timestamp"`
}

// DeviceRecoveryNotification tracks a device recovery notification that was sent
type DeviceRecoveryNotification struct {
	EntityID   string    `json:"entityId"`
	DeviceName string    `json:"deviceName"`
	Message    string    `json:"message"`
	Timestamp  time.Time `json:"timestamp"`
}

// TemperatureSensorData represents a single temperature sensor's state for lockup monitoring
type TemperatureSensorData struct {
	EntityID        string    `json:"entityId"`
	FriendlyName    string    `json:"friendlyName"`
	DeviceID        string    `json:"deviceId,omitempty"`
	Value           float64   `json:"value"`
	Valid           bool      `json:"valid"`
	LastValueChange time.Time `json:"lastValueChange,omitempty"` // When the value last changed
	IsLockedUp      bool      `json:"isLockedUp"`                // Whether sensor is currently locked up
}

// TemperatureLockupNotice tracks a temperature lockup notification that was sent
type TemperatureLockupNotice struct {
	EntityID     string    `json:"entityId"`
	FriendlyName string    `json:"friendlyName"`
	Message      string    `json:"message"`
	Timestamp    time.Time `json:"timestamp"`
}

// TemperatureRecoveryNotice tracks a temperature recovery notification that was sent
type TemperatureRecoveryNotice struct {
	EntityID     string    `json:"entityId"`
	FriendlyName string    `json:"friendlyName"`
	Message      string    `json:"message"`
	Timestamp    time.Time `json:"timestamp"`
}

// SensorHealthNotification tracks a notification that was sent by sensor health plugin
type SensorHealthNotification struct {
	AlertType string    `json:"alertType"` // "low_battery", "stale_sensor", "temperature_lockup"
	EntityID  string    `json:"entityId"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

// BatterySensorData represents a discovered battery sensor
type BatterySensorData struct {
	EntityID      string    `json:"entityId"`
	FriendlyName  string    `json:"friendlyName"`
	DeviceID      string    `json:"deviceId,omitempty"`
	BatteryLevel  float64   `json:"batteryLevel"` // Percentage 0-100
	IsLow         bool      `json:"isLow"`        // True if below threshold
	LastChanged   time.Time `json:"lastChanged,omitempty"`
	LastReported  time.Time `json:"lastReported,omitempty"`
	IsUnavailable bool      `json:"isUnavailable"` // True if state is "unavailable"
}

// LowBatteryAlert represents an active low battery alert
type LowBatteryAlert struct {
	EntityID         string    `json:"entityId"`
	FriendlyName     string    `json:"friendlyName"`
	BatteryLevel     float64   `json:"batteryLevel"`
	DetectedAt       time.Time `json:"detectedAt"`
	NotificationSent bool      `json:"notificationSent"`
}

// ============================================================================
// Infrastructure Output Types - Aerobic Septic System Monitoring
// ============================================================================

// InfrastructureOutputs tracks septic system state and alerts
type InfrastructureOutputs struct {
	SepticSystemStatus  SepticSystemStatus          `json:"septicSystemStatus"`
	SepticAlarmStatus   SepticAlarmStatus           `json:"septicAlarmStatus"`
	ThermostatStatus    ThermostatStatus            `json:"thermostatStatus"`
	ActiveAlerts        []InfrastructureAlert       `json:"activeAlerts,omitempty"`
	LastNotification    *InfrastructureNotification `json:"lastNotification,omitempty"`
	LastTTSAnnouncement *InfrastructureTTS          `json:"lastTTSAnnouncement,omitempty"`
	LastUpdate          time.Time                   `json:"lastUpdate"`
}

// SepticAlarmStatus tracks the physical septic alarm sensor state
type SepticAlarmStatus struct {
	IsActive          bool      `json:"isActive"`
	LastDetected      time.Time `json:"lastDetected,omitempty"`
	LastCleared       time.Time `json:"lastCleared,omitempty"`
	NotificationCount int       `json:"notificationCount"`
}

// ThermostatStatus tracks the current state of monitored thermostats
type ThermostatStatus struct {
	WellThermostat ThermostatState `json:"wellThermostat"`
	BarnThermostat ThermostatState `json:"barnThermostat"`
}

// ThermostatState represents a single thermostat's state
type ThermostatState struct {
	EntityID    string    `json:"entityId"`
	HVACAction  string    `json:"hvacAction"`  // "heating", "cooling", "idle", "off"
	CurrentTemp float64   `json:"currentTemp"` // Current temperature
	TargetTemp  float64   `json:"targetTemp"`  // Target temperature
	LastChanged time.Time `json:"lastChanged"`
	IsActive    bool      `json:"isActive"` // true if heating/cooling
}

// SepticSystemStatus tracks the current septic system operational state
type SepticSystemStatus struct {
	CurrentPowerW       float64   `json:"currentPowerW"`
	SystemState         string    `json:"systemState"`                   // "normal", "aerator_failure", "pump_stuck"
	LastNormalPowerTime time.Time `json:"lastNormalPowerTime"`           // Last time power was in normal range (50-300W)
	AeratorFailureStart time.Time `json:"aeratorFailureStart,omitempty"` // When low power (<50W) condition started
	PumpRunningStart    time.Time `json:"pumpRunningStart,omitempty"`    // When high power (>300W) condition started
	IsAlerting          bool      `json:"isAlerting"`                    // Whether an alert is currently active
}

// InfrastructureAlert represents an active infrastructure alert
type InfrastructureAlert struct {
	AlertType  string    `json:"alertType"` // "aerator_failure", "pump_stuck"
	Message    string    `json:"message"`
	DetectedAt time.Time `json:"detectedAt"`
	Severity   string    `json:"severity"` // "warning", "urgent"
}

// InfrastructureNotification records a notification that was sent
type InfrastructureNotification struct {
	AlertType string    `json:"alertType"`
	Message   string    `json:"message"`
	Priority  string    `json:"priority"`
	Timestamp time.Time `json:"timestamp"`
}

// InfrastructureTTS records a TTS announcement that was made
type InfrastructureTTS struct {
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

// ============================================================================
// Sensor Config Output Types - Zigbee Sensor Threshold Configuration
// ============================================================================

// SensorConfigOutputs tracks what was configured and when
type SensorConfigOutputs struct {
	Configurations []ThresholdConfiguration `json:"configurations"`
	ConfiguredAt   time.Time                `json:"configuredAt,omitempty"`
	LastUpdate     time.Time                `json:"lastUpdate"`
}

// ThresholdConfiguration represents a sensor threshold configuration
type ThresholdConfiguration struct {
	ConfigType         string    `json:"configType"`         // e.g., "temperature_report_threshold"
	Description        string    `json:"description"`        // Human-readable description
	Value              float64   `json:"value"`              // The configured value
	ConfiguredEntities []string  `json:"configuredEntities"` // Successfully configured entities
	FailedEntities     []string  `json:"failedEntities"`     // Entities that failed to configure
	ConfiguredAt       time.Time `json:"configuredAt"`
}

// ============================================================================
// Water Flow Monitoring Output Types
// ============================================================================

// WaterFlowOutputs tracks water flow state and alerts
type WaterFlowOutputs struct {
	CurrentFlowRateGPM       float64          `json:"currentFlowRateGPM"`
	AlertLevel               string           `json:"alertLevel"` // "none", "warning", "urgent"
	WarningThresholdStart    *time.Time       `json:"warningThresholdStart,omitempty"`
	UrgentThresholdStart     *time.Time       `json:"urgentThresholdStart,omitempty"`
	RecoveryStart            *time.Time       `json:"recoveryStart,omitempty"` // When recovery debounce started
	IsWarningConditionMet    bool             `json:"isWarningConditionMet"`
	IsUrgentConditionMet     bool             `json:"isUrgentConditionMet"`
	ActiveAlerts             []WaterFlowAlert `json:"activeAlerts,omitempty"`
	LastNotification         *WaterFlowNotice `json:"lastNotification,omitempty"`
	LastTTSAnnouncement      *time.Time       `json:"lastTTSAnnouncement,omitempty"`
	LastRecoveryNotification *WaterFlowNotice `json:"lastRecoveryNotification,omitempty"`
	LastUpdate               time.Time        `json:"lastUpdate"`
}

// WaterFlowAlert represents an active water flow alert
type WaterFlowAlert struct {
	AlertType       string    `json:"alertType"` // "warning", "urgent"
	Message         string    `json:"message"`
	FlowRateGPM     float64   `json:"flowRateGPM"`
	DurationMinutes int       `json:"durationMinutes"`
	DetectedAt      time.Time `json:"detectedAt"`
}

// WaterFlowNotice records a notification that was sent
type WaterFlowNotice struct {
	AlertType string    `json:"alertType"`
	Message   string    `json:"message"`
	Priority  string    `json:"priority"`
	Timestamp time.Time `json:"timestamp"`
}

// ============================================================================
// EV Charger Output Types - Safety Monitoring
// ============================================================================

// EVChargerOutputs tracks the state of EV charger safety monitoring
type EVChargerOutputs struct {
	// Configured is false when no EV charger switch is configured; the plugin then watches nothing.
	Configured   bool   `json:"configured"`
	SwitchEntity string `json:"switchEntity,omitempty"`

	// Current sensor states
	IsOverheat    bool   `json:"isOverheat"`
	IsOverCurrent bool   `json:"isOverCurrent"`
	IsOverVoltage bool   `json:"isOverVoltage"`
	IsSwitchOn    bool   `json:"isSwitchOn"`
	PowerReading  string `json:"powerReading,omitempty"`

	// Safety event tracking
	LastSafetyEvent     *EVChargerSafetyEvent `json:"lastSafetyEvent,omitempty"`
	LastShutoff         *EVChargerShutoff     `json:"lastShutoff,omitempty"`
	LastNotification    *EVChargerNotice      `json:"lastNotification,omitempty"`
	LastTTSAnnouncement *time.Time            `json:"lastTTSAnnouncement,omitempty"`
	LastRecovery        *EVChargerRecovery    `json:"lastRecovery,omitempty"`

	// Counters
	SafetyEventCount int `json:"safetyEventCount"`
	ShutoffCount     int `json:"shutoffCount"`
}

// EVChargerSafetyEvent records a safety condition detection
type EVChargerSafetyEvent struct {
	ConditionType string    `json:"conditionType"` // "overheat", "over-current", "over-voltage"
	Sensor        string    `json:"sensor"`
	Timestamp     time.Time `json:"timestamp"`
}

// EVChargerShutoff records an emergency shutoff
type EVChargerShutoff struct {
	Reason    string    `json:"reason"`
	Timestamp time.Time `json:"timestamp"`
}

// EVChargerNotice records a notification that was sent
type EVChargerNotice struct {
	ConditionType string    `json:"conditionType"`
	Message       string    `json:"message"`
	Timestamp     time.Time `json:"timestamp"`
}

// EVChargerRecovery records a recovery from a safety condition
type EVChargerRecovery struct {
	ConditionType string    `json:"conditionType"`
	Timestamp     time.Time `json:"timestamp"`
}

// ============================================================================
// Vacuum Output Types - Casper Vacuum Error Announcements
// ============================================================================

// VacuumOutputs tracks the vacuum plugin: error announcements and, when
// enabled, the dirty-room scheduler.
type VacuumOutputs struct {
	// CurrentError is the active error description from the vacuum's error
	// sensor, or "" when the sensor is in its no-error state.
	CurrentError string `json:"currentError"`

	// RecoveryPending means the error sensor is nominal, but stable recovery
	// and all configured resolution conditions have not yet been verified.
	RecoveryPending bool `json:"recoveryPending"`

	// LastAnnouncementMessage is the most recent TTS message that was sent
	// (or would have been sent in read-only mode).
	LastAnnouncementMessage string `json:"lastAnnouncementMessage,omitempty"`

	// LastAnnouncementAt is the timestamp of the last announcement attempt
	// (regardless of whether it was suppressed).
	LastAnnouncementAt *time.Time `json:"lastAnnouncementAt,omitempty"`

	// AnnouncementsSinceErrorBegan counts TTS announcements emitted for the
	// currently active error (resets when CurrentError clears).
	AnnouncementsSinceErrorBegan int `json:"announcementsSinceErrorBegan"`

	// SuppressedForSleepCount counts how many announcements were suppressed to
	// protect sleep (master asleep or bedroom sleep-playback active).
	SuppressedForSleepCount int `json:"suppressedForSleepCount"`

	// Scheduler is the dirty-room scheduler's state. Nil until the scheduler
	// publishes. It is replaced whole on every update, never changed in place.
	Scheduler *VacuumSchedulerOutputs `json:"scheduler,omitempty"`
}

// VacuumSchedulerOutputs is the dirty-room scheduler's state.
type VacuumSchedulerOutputs struct {
	Mode       string `json:"mode"`
	ReadOnly   bool   `json:"readOnly"`
	Configured bool   `json:"configured"`
	// Reason says why the scheduler is not configured.
	Reason   string `json:"reason,omitempty"`
	DockRoom string `json:"dockRoom,omitempty"`

	Robot VacuumRobot `json:"robot"`
	// Items is every room and treatment the scheduler tracks.
	Items []VacuumItem `json:"items"`
	// TripCost is the learned battery percent to drive out and back.
	TripCost float64 `json:"tripCost"`
	// Plan is the latest plan, with a reason for every dirty item left out.
	Plan *VacuumPlan `json:"plan,omitempty"`
	// Run is the run being tracked now. LastRun is the one before.
	Run     *VacuumRun `json:"run,omitempty"`
	LastRun *VacuumRun `json:"lastRun,omitempty"`
	// FenceRestorePending is true while scheduler virtual walls may still be on the robot. No run starts
	// until the owner's restrictions are back.
	FenceRestorePending bool `json:"fenceRestorePending,omitempty"`
	// WaterEmpty is true while the mop dock's clean water counts as empty. Runs are vacuum only.
	WaterEmpty bool `json:"waterEmpty,omitempty"`
	// Backoff lists the rooms that wait after an interrupted run, sorted by room. A room leaves the list when
	// it is credited, or when the owner turns its taint on by hand.
	Backoff []VacuumRoomBackoff `json:"backoff,omitempty"`
	// CooldownUntil is when the wait after the last scheduler run ends (scheduler.run_cooldown). Until then
	// the scheduler starts no run, except for a room the owner asked for by hand. Not set when no wait is on.
	CooldownUntil *time.Time `json:"cooldownUntil,omitempty"`
	// Warnings lists problems such as missing helpers.
	Warnings  []string  `json:"warnings"`
	UpdatedAt time.Time `json:"updatedAt"`

	// Proximity is what the proximity model decides. With scheduler.control: legacy it is a report only.
	Proximity *VacuumProximity `json:"proximity,omitempty"`
}

// VacuumProximity is the proximity model's view of one tick: who would hear the robot, and which rooms the
// model lets a run clean. The scheduler acts on it when scheduler.control is proximity.
type VacuumProximity struct {
	// Control is the configured control value, legacy or proximity.
	Control string `json:"control"`
	// Problem says why the proximity config does not fit the house map. The other fields are then empty.
	Problem string `json:"problem,omitempty"`
	// HouseholdState is away, asleep or awake. CameraTrust is that state's trust in room presence.
	HouseholdState string `json:"householdState,omitempty"`
	CameraTrust    string `json:"cameraTrust,omitempty"`
	// NearSleeperDelayUntil is when household.asleep.near_sleeper_delay ends. Until then a room's ignore_for
	// takes nothing away from a sleeper. Nil when the household is not asleep or the delay is over.
	NearSleeperDelayUntil *time.Time `json:"nearSleeperDelayUntil,omitempty"`
	// OffLimits are the rooms the robot must not clean or drive through now.
	OffLimits []string `json:"offLimits"`
	// Listeners are the people, and possible people, who would hear the robot.
	Listeners []VacuumListener `json:"listeners"`
	// Rooms has the model's verdict for every configured room.
	Rooms []VacuumRoomVerdict `json:"rooms"`
	// ProximityWouldAllow and LegacyWouldAllow list the configured rooms each set of room rules would let a
	// run clean now. Neither looks at holds, battery, water or retry waits.
	ProximityWouldAllow []string `json:"proximityWouldAllow"`
	LegacyWouldAllow    []string `json:"legacyWouldAllow"`
	// Earshot maps each house-map area to the rooms a person in that area hears.
	Earshot map[string][]string `json:"earshot,omitempty"`
}

// VacuumListener is one person, or possible person, who would hear the robot.
type VacuumListener struct {
	// Source is "sleeper:<variable>", "variable:<variable>" or "presence:<area>".
	Source string   `json:"source"`
	Areas  []string `json:"areas,omitempty"`
	// Rooms are the rooms the listener may be in. Hears are the rooms they hear.
	Rooms []string `json:"rooms"`
	Hears []string `json:"hears"`
	// Confidence is trusted, sighted, confirmed, presumed or unknown.
	Confidence string     `json:"confidence"`
	Since      *time.Time `json:"since,omitempty"`
	LastSeen   *time.Time `json:"lastSeen,omitempty"`
	// Counts is true when the listener blocks a start now. Note says why not.
	Counts bool   `json:"counts"`
	Note   string `json:"note,omitempty"`
	// Fresh is true for a confirmed listener a camera saw a moment ago.
	Fresh bool `json:"fresh,omitempty"`
	// Held is true while interrupt.robot_view_confirm holds the sighting back: the robot is in view of the
	// camera, and the sighting has not gone on for long enough. Note says so.
	Held bool `json:"held,omitempty"`
}

// VacuumRoomVerdict is the proximity model's verdict for one room.
type VacuumRoomVerdict struct {
	Room     string `json:"room"`
	Eligible bool   `json:"eligible"`
	// Reason says why the room is not eligible.
	Reason string `json:"reason,omitempty"`
	// HeardBy lists the sources of the listeners who count and hear the room.
	HeardBy       []string   `json:"heardBy"`
	EligibleSince *time.Time `json:"eligibleSince,omitempty"`
}

// VacuumRobot is what the robot last reported.
type VacuumRobot struct {
	Status     string    `json:"status,omitempty"`
	Flag       string    `json:"flag,omitempty"`
	Battery    int       `json:"battery"`
	HasBattery bool      `json:"hasBattery"`
	Room       string    `json:"room,omitempty"`
	LastPollAt time.Time `json:"lastPollAt,omitempty"`
	LastError  string    `json:"lastError,omitempty"`
}

// VacuumItem is one room and treatment.
type VacuumItem struct {
	Room          string     `json:"room"`
	Treatment     string     `json:"treatment"`
	Dirty         bool       `json:"dirty"`
	Manual        bool       `json:"manual"`
	LastCleaned   *time.Time `json:"lastCleaned,omitempty"`
	IntervalHours float64    `json:"intervalHours"`
	Score         float64    `json:"score"`
	Cost          float64    `json:"cost"`
	// Missing lists Home Assistant helpers that do not exist. The item is skipped.
	Missing []string `json:"missing,omitempty"`
}

// VacuumPlan is one plan.
type VacuumPlan struct {
	PlannedAt time.Time    `json:"plannedAt"`
	Treatment string       `json:"treatment,omitempty"`
	Rooms     []string     `json:"rooms"`
	Segments  []string     `json:"segments"`
	Cost      float64      `json:"cost"`
	Budget    float64      `json:"budget"`
	Reason    string       `json:"reason,omitempty"`
	NoEnter   []string     `json:"noEnter"`
	NoClean   []string     `json:"noClean"`
	Skipped   []VacuumSkip `json:"skipped"`
	// Batch says how the run's rooms were picked. It is nil when the plan starts no run.
	Batch *VacuumBatch `json:"batch,omitempty"`
	// PendingSince is when this same plan was first seen. It starts once it has held for the stable time.
	PendingSince *time.Time `json:"pendingSince,omitempty"`
	StartsAt     *time.Time `json:"startsAt,omitempty"`
	// WouldStartAt is when a log_only or read-only scheduler would have started this plan. It stays set
	// until the plan changes.
	WouldStartAt *time.Time `json:"wouldStartAt,omitempty"`
}

// VacuumBatch is the unit of work of one run: a seed room and the dirty rooms next to it.
type VacuumBatch struct {
	// Seed is the eligible dirty room with the highest score. The other rooms were added around it.
	Seed  string   `json:"seed"`
	Rooms []string `json:"rooms"`
	// Cost is the battery percent of the rooms, without the trip. MaxCost and MaxRooms are the caps; 0 means
	// no cap. The seed may exceed MaxCost on its own.
	Cost     float64 `json:"cost"`
	MaxCost  float64 `json:"maxCost"`
	MaxRooms int     `json:"maxRooms"`
	// Margin is the battery safety factor. Needed is Margin times trip plus rooms; it must fit the budget.
	Margin float64 `json:"margin"`
	Needed float64 `json:"needed"`
}

// VacuumRoomBackoff is one room that waits after a run that was interrupted before the room was credited.
type VacuumRoomBackoff struct {
	Room string `json:"room"`
	// Attempts counts the runs in a row that ended without credit for the room.
	Attempts int `json:"attempts"`
	// BackoffUntil is when the room may be in a run again.
	BackoffUntil time.Time `json:"backoffUntil"`
	Reason       string    `json:"reason,omitempty"`
}

// VacuumSkip says why a dirty item is not in the plan.
type VacuumSkip struct {
	Room      string `json:"room"`
	Treatment string `json:"treatment"`
	Reason    string `json:"reason"`
}

// VacuumRun is a run the scheduler started or saw.
type VacuumRun struct {
	// Origin is scheduler, external, or adopted. Adopted means startup evidence could not establish ownership.
	Origin string `json:"origin"`
	// Accounting is segment_evidence when active segments establish the targets, or uncertain otherwise.
	Accounting string   `json:"accounting"`
	Treatment  string   `json:"treatment,omitempty"`
	Targets    []string `json:"targets,omitempty"`
	// Visited means the robot reported cleaning while its mapped position was in the target room. It does not
	// establish that the room was covered.
	Visited []string `json:"visited"`
	// Inferred means the room-order and dwell heuristic observed likely cleaning progress. Dirty helpers are
	// not cleared until the overall segment run completes.
	Inferred []string `json:"inferred"`
	// Done contains rooms confirmed by both cleaning inference and a completed segment run.
	Done []string `json:"done"`
	// Uncertain contains unfinished targets after an interrupted run or a completed run without room evidence.
	Uncertain    []string   `json:"uncertain"`
	Current      string     `json:"current,omitempty"`
	Pending      string     `json:"pending,omitempty"`
	PendingSince *time.Time `json:"pendingSince,omitempty"`
	StartedAt    time.Time  `json:"startedAt"`
	EndedAt      *time.Time `json:"endedAt,omitempty"`
	// OccupancyExempt is true for a run the owner started by hand (origin external). No rule about people
	// pauses it, shortens it or sends it home.
	OccupancyExempt bool `json:"occupancyExempt,omitempty"`
	// Outcome is how the run ended: completed, aborted, shortened, stopped, stalled, error or no_water.
	Outcome string `json:"outcome,omitempty"`
	// EndReason says why a stalled, error or no_water run ended, such as "robot in error for 30m".
	EndReason         string `json:"endReason,omitempty"`
	StartBattery      int    `json:"startBattery"`
	Battery           int    `json:"battery"`
	Aborted           bool   `json:"aborted"`
	AbortReason       string `json:"abortReason,omitempty"`
	Paused            bool   `json:"paused"`
	PositionAvailable bool   `json:"positionAvailable"`
	// HomeCommandOutcome distinguishes HTTP acknowledgement from an observed returning/docked state or a
	// bounded failure that caused the scheduler to pause the robot.
	HomeCommandAttempts int    `json:"homeCommandAttempts,omitempty"`
	HomeCommandOutcome  string `json:"homeCommandOutcome,omitempty"`
	// BlockedReturnAt is the deadline for overriding an occupancy-blocked return route. Reason describes the
	// occupancy restriction and Outcome is waiting, cleared, failed, or sent.
	BlockedReturnAt      *time.Time `json:"blockedReturnAt,omitempty"`
	BlockedReturnReason  string     `json:"blockedReturnReason,omitempty"`
	BlockedReturnOutcome string     `json:"blockedReturnOutcome,omitempty"`
	// QuietTravel is true while the scheduler switches the fan for this run: the travel fan speed between
	// rooms, the treatment's fan speed in the room being cleaned. It turns false when switching stopped.
	QuietTravel bool `json:"quietTravel"`
	// FanSpeed is the fan preset the scheduler last set for this run. "" when it set none.
	FanSpeed string `json:"fanSpeed,omitempty"`
	// FencedDoors lists the house-map doors the scheduler walled off with Valetudo virtual walls before the
	// run. The walls come off when the run ends.
	FencedDoors []string `json:"fencedDoors,omitempty"`
	// Phase is where the run is, under scheduler.control proximity: dock, travelling, cleaning, paused or
	// returning. Empty under the legacy rules.
	Phase string `json:"phase,omitempty"`
	// Pause is set while the scheduler holds the robot paused because a person came into the space it cleans.
	Pause *VacuumRunPause `json:"pause,omitempty"`
	// PauseCount is how many times this run was paused for a person.
	PauseCount int `json:"pauseCount,omitempty"`
	// RestDropped says why the run ends after the room in progress, without the rooms still to do. Empty when
	// the run goes on to them.
	RestDropped string `json:"restDropped,omitempty"`
}

// VacuumRunPause is one pause of a run for a person in the space the robot cleans.
type VacuumRunPause struct {
	// Since is when the robot was paused. Room is the room it was cleaning.
	Since time.Time `json:"since"`
	Room  string    `json:"room"`
	// Listener is the source of the listener the robot paused for.
	Listener string `json:"listener"`
	// Count is which pause of the run this is, from 1.
	Count int `json:"count"`
	// Deadline is when the robot goes home if the person is still there.
	Deadline time.Time `json:"deadline"`
	// ClearSince is since when no listener has been in the space. The robot resumes once that has held for
	// interrupt.clear_after.
	ClearSince *time.Time `json:"clearSince,omitempty"`
}

// ============================================================================
// Integration Watchdog Plugin Output Types
// ============================================================================

// IntegrationWatchdogOutputs tracks per-target staleness and reload bookkeeping
// for HA integrations the watchdog plugin is monitoring.
type IntegrationWatchdogOutputs struct {
	// Targets maps target name → per-target state.
	Targets map[string]IntegrationWatchdogTargetState `json:"targets"`
}

// IntegrationWatchdogTargetState captures the watchdog's view of one configured
// target: its currently observed entity states, when it first looked stale, the
// last reload attempt, and rate-limit counters.
type IntegrationWatchdogTargetState struct {
	// IntegrationName is the human-friendly label from config.
	IntegrationName string `json:"integrationName"`

	// ConfigEntryID is the HA config entry that gets reloaded.
	ConfigEntryID string `json:"configEntryId"`

	// EntityStates is the most recently observed raw state per watched entity.
	EntityStates map[string]string `json:"entityStates"`

	// CurrentlyStale is true when the staleness rule is currently satisfied.
	CurrentlyStale bool `json:"currentlyStale"`

	// FirstBadStateAt is when the current bad-state streak began (zero when good).
	FirstBadStateAt time.Time `json:"firstBadStateAt,omitempty"`

	// LastEntityUpdateAt is the latest last_updated timestamp seen across the watched entities.
	LastEntityUpdateAt time.Time `json:"lastEntityUpdateAt,omitempty"`

	// LastReloadAt is the time of the most recent reload attempt.
	LastReloadAt time.Time `json:"lastReloadAt,omitempty"`

	// LastReloadTrigger is a short description of what caused the most recent reload.
	LastReloadTrigger string `json:"lastReloadTrigger,omitempty"`

	// LastReloadFailed is true when the most recent reload attempt errored.
	LastReloadFailed bool `json:"lastReloadFailed"`

	// DailyReloadCount counts reload attempts within the current 24-hour window.
	DailyReloadCount int `json:"dailyReloadCount"`

	// DailyResetAt is when the daily counter window started.
	DailyResetAt time.Time `json:"dailyResetAt,omitempty"`
}

// TeslaOutputs tracks what the Tesla Fleet API integration knows about the car.
//
// Configured and Authorized are separate on purpose: the plugin can be fully
// configured but still waiting for someone to complete the browser
// authorization, and that distinction is the first thing to check when the
// integration looks dead.
type TeslaOutputs struct {
	Configured bool   `json:"configured"`
	Authorized bool   `json:"authorized"`
	VIN        string `json:"vin,omitempty"`

	// VehicleState is Tesla's own word for it: online, asleep, or offline.
	VehicleState string `json:"vehicleState"`

	BatteryLevel        int     `json:"batteryLevel"`
	ChargeLimitSOC      int     `json:"chargeLimitSoc"`
	ChargingState       string  `json:"chargingState,omitempty"`
	PluggedIn           bool    `json:"pluggedIn"`
	MinutesToFullCharge int     `json:"minutesToFullCharge"`
	InsideTemp          float64 `json:"insideTemp"`
	Locked              bool    `json:"locked"`

	LastPoll       time.Time `json:"lastPoll,omitempty"`
	LastDataUpdate time.Time `json:"lastDataUpdate,omitempty"`
	LastError      string    `json:"lastError,omitempty"`

	// RequestCount and CommandCount exist because Tesla bills per request.
	RequestCount int64 `json:"requestCount"`
	CommandCount int64 `json:"commandCount"`

	// AtHome is true when the last location Tesla reported is near the house.
	AtHome bool `json:"atHome"`
	// ChargeAmps is the charging speed the car is set to. ChargeAmpsMax is the
	// most the connected charger allows.
	ChargeAmps    int `json:"chargeAmps"`
	ChargeAmpsMax int `json:"chargeAmpsMax"`

	EnergyCharging TeslaEnergyCharging `json:"energyCharging"`

	Powerwall TeslaPowerwall `json:"powerwall"`
}

// TeslaPowerwall records the last Powerwall live status read from Tesla's
// cloud. Power values are in watts. BatteryPower is positive while the
// Powerwalls discharge. GridPower is positive while the house imports.
// LastError stays empty while reads and publishes succeed.
type TeslaPowerwall struct {
	// The power values and Charge cover every site in Sites together.
	SolarPower   float64 `json:"solarPower"`
	HomePower    float64 `json:"homePower"`
	BatteryPower float64 `json:"batteryPower"`
	GridPower    float64 `json:"gridPower"`
	Charge       float64 `json:"charge"`
	GridStatus   string  `json:"gridStatus,omitempty"`
	// LastReading is Tesla's own timestamp for the reading. LastUpdate is when
	// this process received it.
	LastReading string    `json:"lastReading,omitempty"`
	LastUpdate  time.Time `json:"lastUpdate,omitempty"`
	LastError   string    `json:"lastError,omitempty"`

	Sites []TeslaPowerwallSite `json:"sites,omitempty"`
}

// TeslaPowerwallSite is one Powerwall system's part of the last good reading.
type TeslaPowerwallSite struct {
	SiteID       int64   `json:"siteId"`
	Name         string  `json:"name,omitempty"`
	SolarPower   float64 `json:"solarPower"`
	HomePower    float64 `json:"homePower"`
	BatteryPower float64 `json:"batteryPower"`
	GridPower    float64 `json:"gridPower"`
	Charge       float64 `json:"charge"`
	GridStatus   string  `json:"gridStatus,omitempty"`
	LastReading  string  `json:"lastReading,omitempty"`
}

// TeslaEnergyCharging records what the energy-level charging control decided,
// and why. Decision is written on every evaluation. LastAction is written only
// when a command was sent, or would have been in read-only mode.
type TeslaEnergyCharging struct {
	Enabled                  bool      `json:"enabled"`
	EnergyLevel              string    `json:"energyLevel,omitempty"`
	BatteryPercent           int       `json:"batteryPercent"`
	Decision                 string    `json:"decision,omitempty"`
	PlannedAction            string    `json:"plannedAction,omitempty"`
	LastAction               string    `json:"lastAction,omitempty"`
	LastActionAt             time.Time `json:"lastActionAt,omitempty"`
	CommandResult            string    `json:"commandResult,omitempty"`
	ReconciliationStatus     string    `json:"reconciliationStatus,omitempty"`
	LastVerifiedVehicleState string    `json:"lastVerifiedVehicleState,omitempty"`
	WakesLast24h             int       `json:"wakesLast24h"`
	// ManualOverride is true while a person's action in the Tesla app keeps the plugin from changing charging.
	// Cleared on unplug or leaving home; if the charge limit is still above 80% at the next plug-in, the
	// override starts again immediately on the first poll.
	ManualOverride bool `json:"manualOverride"`
}

// ============================================================================
// Picos Plugin Output Types
// ============================================================================

// PicosOutputs tracks Lutron Pico button events and what each target did about them.
type PicosOutputs struct {
	// LastEvent is the most recent button event of any device, matched or not. An event with
	// Matched=false shows the device_id to put in the config.
	LastEvent *PicoEvent `json:"lastEvent,omitempty"`

	// Targets maps target name -> what its last press did.
	Targets map[string]PicoTargetState `json:"targets"`
}

// PicoEvent is one lutron_caseta_button_event as the plugin saw it.
type PicoEvent struct {
	At         time.Time `json:"at"`
	DeviceID   string    `json:"deviceId"`
	DeviceName string    `json:"deviceName,omitempty"`
	ButtonType string    `json:"buttonType"`
	Action     string    `json:"action"`
	Matched    bool      `json:"matched"`
}

// PicoTargetState is the outcome of the last press that reached one target.
type PicoTargetState struct {
	LastPressAt time.Time `json:"lastPressAt"`
	Button      string    `json:"button"`
	Direction   string    `json:"direction"`
	FromPct     int       `json:"fromPct"`
	ToPct       int       `json:"toPct"`
	Decision    string    `json:"decision"`
	ReadOnly    bool      `json:"readOnly,omitempty"`
	Error       string    `json:"error,omitempty"`

	// EarlyWake says whether this press started an early wake, and why not if it could have.
	EarlyWake string `json:"earlyWake,omitempty"`
	// PathLights says what this press did to the button's path lights.
	PathLights string `json:"pathLights,omitempty"`
}

// ============================================================================
// Early Wake Plugin Output Types
// ============================================================================

// EarlyWakeOutputs tracks what the early wake detector saw and did.
type EarlyWakeOutputs struct {
	// AppUserID is the Home Assistant user that owns the app's token. Light changes
	// that carry it are the app's own and never count as a wake.
	AppUserID string `json:"appUserId"`

	// WakeLights are the lights whose manual turn-on wakes the house.
	WakeLights []string `json:"wakeLights"`

	// LastLightChange is the last wake light change the detector judged.
	LastLightChange *EarlyWakeLightChange `json:"lastLightChange,omitempty"`

	// LastActivatedAt is when the detector last turned isEarlyWakeActive on.
	LastActivatedAt time.Time `json:"lastActivatedAt,omitempty"`
	// LastActivatedBy is the light that did it.
	LastActivatedBy string `json:"lastActivatedBy,omitempty"`

	// LastClearedAt is when a normal wake last cleared isEarlyWakeActive.
	LastClearedAt time.Time `json:"lastClearedAt,omitempty"`

	ReadOnly bool `json:"readOnly,omitempty"`
}

// EarlyWakeLightChange is one wake light change and the detector's verdict.
type EarlyWakeLightChange struct {
	At            time.Time `json:"at"`
	EntityID      string    `json:"entityId"`
	OldState      string    `json:"oldState"`
	NewState      string    `json:"newState"`
	ContextUserID string    `json:"contextUserId,omitempty"`
	ContextParent string    `json:"contextParentId,omitempty"`
	Manual        bool      `json:"manual"`
	Decision      string    `json:"decision"`
	Error         string    `json:"error,omitempty"`
}

// ============================================================================
// Room Presence Plugin Output Types
// ============================================================================

// RoomPresenceOutputs is what the room presence plugin knows about people in areas.
type RoomPresenceOutputs struct {
	// Configured is false when there is no config file, the config is invalid, or MQTT is unavailable.
	Configured bool   `json:"configured"`
	Reason     string `json:"reason,omitempty"`
	Mode       string `json:"mode,omitempty"`
	ReadOnly   bool   `json:"readOnly,omitempty"`

	// Outputs are the computed state variables. They are written to Home Assistant only in active mode.
	Outputs map[string]bool `json:"outputs,omitempty"`
	// PendingOff gives, for each output that output_off_delay or output_clear_after holds true, when it turns
	// false if nothing turns it true before then.
	PendingOff map[string]time.Time `json:"pendingOff,omitempty"`
	// OutputLastEvidence gives, for each output in output_clear_after, the last time a person was seen in one of
	// its areas. The output turns false output_clear_after later, unless a person is seen again.
	OutputLastEvidence map[string]time.Time `json:"outputLastEvidence,omitempty"`
	BedOn              map[string]bool      `json:"bedOn,omitempty"`
	BedOff             map[string]time.Time `json:"bedOff,omitempty"`

	Areas        map[string]RoomPresenceArea   `json:"areas,omitempty"`
	Tokens       []RoomPresenceToken           `json:"tokens"`
	ActiveTracks []RoomPresenceTrack           `json:"activeTracks"`
	RecentTracks []RoomPresenceTrack           `json:"recentTracks"`
	Removed      []RoomPresenceRemoval         `json:"removed"`
	Cameras      map[string]RoomPresenceCamera `json:"cameras,omitempty"`

	// UnknownZones are Frigate zone names that match no area, boundary or override.
	UnknownZones []string `json:"unknownZones"`

	LastEntry     *RoomPresenceEntry `json:"lastEntry,omitempty"`
	EventsHandled int                `json:"eventsHandled"`
	LastEventAt   time.Time          `json:"lastEventAt,omitempty"`

	// VacuumArea is the area the robot vacuum was in at the last Frigate event. A track that appears from
	// nowhere there is the robot, not a person.
	VacuumArea string `json:"vacuumArea,omitempty"`
}

// RoomPresenceArea is one area's state.
type RoomPresenceArea struct {
	Occupied bool `json:"occupied"`
	Tokens   int  `json:"tokens"`
	Seen     bool `json:"seen"`
	// Unknown is true while every camera that sees the area is offline. Its tokens do not expire.
	Unknown      bool      `json:"unknown,omitempty"`
	LastPersonAt time.Time `json:"lastPersonAt,omitempty"`
	// PersonSince is when the unbroken sighting began that LastPersonAt ends. Short sightings with breaks
	// between them do not add up.
	PersonSince time.Time `json:"personSince,omitempty"`
}

// RoomPresenceToken is one anonymous person.
type RoomPresenceToken struct {
	ID       string    `json:"id"`
	Area     string    `json:"area"`
	Since    time.Time `json:"since"`
	LastSeen time.Time `json:"lastSeen"`
	Camera   string    `json:"camera,omitempty"`
	Reason   string    `json:"reason"`
	Tracks   []string  `json:"tracks,omitempty"`
}

// RoomPresenceTrack is one Frigate event as the plugin read it.
type RoomPresenceTrack struct {
	ID        string    `json:"id"`
	Camera    string    `json:"camera"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end,omitempty"`
	Zones     []string  `json:"zones"`
	Rule      string    `json:"rule,omitempty"`
	Token     string    `json:"token,omitempty"`
	Confirmed bool      `json:"confirmed"`
	Outcome   string    `json:"outcome,omitempty"`
}

// RoomPresenceRemoval records why a token went away.
type RoomPresenceRemoval struct {
	Token  string    `json:"token"`
	Area   string    `json:"area"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// RoomPresenceCamera is one camera's health.
type RoomPresenceCamera struct {
	LastHeartbeat time.Time `json:"lastHeartbeat"`
	Online        bool      `json:"online"`
	Areas         []string  `json:"areas,omitempty"`
}

// RoomPresenceEntry is the latest "a person just entered this area" signal.
type RoomPresenceEntry struct {
	Area string    `json:"area"`
	At   time.Time `json:"at"`
}
