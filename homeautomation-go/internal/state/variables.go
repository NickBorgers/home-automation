package state

// StateType represents the type of a state variable
type StateType string

const (
	TypeBool   StateType = "bool"
	TypeString StateType = "string"
	TypeNumber StateType = "number"
	TypeJSON   StateType = "json"
)

// StateVariable defines metadata for a state variable
type StateVariable struct {
	Key            string      // Go variable name (e.g., "isNickHome")
	EntityID       string      // HA entity ID (e.g., "input_boolean.nick_home")
	Type           StateType   // bool, string, number, json
	Default        interface{} // Default value
	ReadOnly       bool        // Whether it's read-only from HA
	LocalOnly      bool        // If true, only exists in memory, not synced with HA
	ComputedOutput bool        // If true, can be written even in read-only mode (for computed values)
}

// AllVariables contains every state variable: those synced with HA and the local-only ones.
var AllVariables = []StateVariable{
	// Booleans
	{Key: "isNickHome", EntityID: "input_boolean.nick_home", Type: TypeBool, Default: false},
	{Key: "isCarolineHome", EntityID: "input_boolean.caroline_home", Type: TypeBool, Default: false},
	{Key: "isAssistantHere", EntityID: "input_boolean.assistant_here", Type: TypeBool, Default: false},
	{Key: "isAnyOwnerHome", EntityID: "input_boolean.any_owner_home", Type: TypeBool, Default: false, ComputedOutput: true},
	{Key: "isAnyoneHome", EntityID: "input_boolean.anyone_home", Type: TypeBool, Default: false, ComputedOutput: true},
	{Key: "isAnyoneHomeAndAwake", EntityID: "input_boolean.anyone_home_and_awake", Type: TypeBool, Default: false, ComputedOutput: true},
	{Key: "isMasterAsleep", EntityID: "input_boolean.master_asleep", Type: TypeBool, Default: false},
	{Key: "isGuestAsleep", EntityID: "input_boolean.guest_asleep", Type: TypeBool, Default: false, ComputedOutput: true},
	{Key: "isAnyoneAsleep", EntityID: "input_boolean.anyone_asleep", Type: TypeBool, Default: false, ComputedOutput: true},
	{Key: "isEveryoneAsleep", EntityID: "input_boolean.everyone_asleep", Type: TypeBool, Default: false, ComputedOutput: true},
	{Key: "isGuestBedroomDoorOpen", EntityID: "input_boolean.guest_bedroom_door_open", Type: TypeBool, Default: false},
	{Key: "isHaveGuests", EntityID: "input_boolean.have_guests", Type: TypeBool, Default: false},
	{Key: "isAppleTVPlaying", EntityID: "input_boolean.apple_tv_playing", Type: TypeBool, Default: false},
	{Key: "isTVPlaying", EntityID: "input_boolean.tv_playing", Type: TypeBool, Default: false},
	{Key: "isTVon", EntityID: "input_boolean.tv_on", Type: TypeBool, Default: false},
	{Key: "isFadeOutInProgress", EntityID: "input_boolean.fade_out_in_progress", Type: TypeBool, Default: false},
	{Key: "isWakeSequenceActive", EntityID: "input_boolean.wake_sequence_active", Type: TypeBool, Default: false},
	// isEarlyWakeActive: someone is up while a bedroom still sleeps. It latches
	// isAnyoneHomeAndAwake (see WakeSequenceLatch) without starting the bedroom wake
	// sequence. Set by the earlywake and picos plugins, cleared on a normal wake.
	{Key: "isEarlyWakeActive", EntityID: "input_boolean.early_wake_active", Type: TypeBool, Default: false},
	{Key: "isSleepPrepActive", EntityID: "input_boolean.sleep_prep_active", Type: TypeBool, Default: false},
	{Key: "isFreeEnergyAvailable", EntityID: "input_boolean.free_energy_available", Type: TypeBool, Default: false},
	{Key: "isGridAvailable", EntityID: "input_boolean.grid_available", Type: TypeBool, Default: true, ComputedOutput: true},
	{Key: "isExpectingSomeone", EntityID: "input_boolean.expecting_someone", Type: TypeBool, Default: false},
	{Key: "isNickOfficeOccupied", EntityID: "input_boolean.nick_office_occupied", Type: TypeBool, Default: false},
	{Key: "isKitchenOccupied", EntityID: "input_boolean.kitchen_occupied", Type: TypeBool, Default: false},
	{Key: "isPantryOccupied", EntityID: "input_boolean.pantry_occupied", Type: TypeBool, Default: false},
	{Key: "isNickNearHome", EntityID: "input_boolean.nick_near_home", Type: TypeBool, Default: false},
	{Key: "isCarolineNearHome", EntityID: "input_boolean.caroline_near_home", Type: TypeBool, Default: false},
	{Key: "isLockdown", EntityID: "input_boolean.lockdown", Type: TypeBool, Default: false},
	{Key: "reset", EntityID: "input_boolean.reset", Type: TypeBool, Default: false},
	{Key: "resetTV", EntityID: "input_boolean.reset_tv", Type: TypeBool, Default: false},
	{Key: "lightingReset", EntityID: "input_boolean.lighting_reset", Type: TypeBool, Default: false},
	{Key: "audioReset", EntityID: "input_boolean.audio_reset", Type: TypeBool, Default: false},
	// isMusicHoldActive stores the music plugin's manual hold, so that it survives a restart.
	{Key: "isMusicHoldActive", EntityID: "input_boolean.music_hold", Type: TypeBool, Default: false},
	{Key: "isFrontOfHousePersonPresent", EntityID: "input_boolean.front_of_house_person_present", Type: TypeBool, Default: false},
	// isChristmasMode is a durable seasonal mode set by a person (HomeKit). No plugin writes it.
	// While it is on, lighting prefers scene.<id>_christmas over scene.<id> when it exists.
	{Key: "isChristmasMode", EntityID: "input_boolean.christmas", Type: TypeBool, Default: false},
	{Key: "isDarkButAwake", EntityID: "input_boolean.dark_but_awake", Type: TypeBool, Default: false},
	// isBrightMode is a durable toggle set by a person (HomeKit). No plugin writes it.
	// While it is on, lighting recalls scene.<group>_bright in rooms that are on and drives lux cans to 100%.
	{Key: "isBrightMode", EntityID: "input_boolean.bright", Type: TypeBool, Default: false},
	{Key: "isDarkOutside", EntityID: "input_boolean.dark_outside", Type: TypeBool, Default: false, ComputedOutput: true},

	// Numbers
	{Key: "alarmTime", EntityID: "input_number.alarm_time", Type: TypeNumber, Default: 0.0},
	{Key: "remainingSolarGeneration", EntityID: "input_number.remaining_solar_generation", Type: TypeNumber, Default: 0.0},
	{Key: "thisHourSolarGeneration", EntityID: "input_number.this_hour_solar_generation", Type: TypeNumber, Default: 0.0},

	// Text
	{Key: "dayPhase", EntityID: "input_text.day_phase", Type: TypeString, Default: ""},
	{Key: "sunevent", EntityID: "input_text.sun_event", Type: TypeString, Default: ""},
	{Key: "musicPlaybackType", EntityID: "input_text.music_playback_type", Type: TypeString, Default: ""},
	{Key: "currentlyPlayingMusicUri", EntityID: "input_text.currently_playing_music_uri", Type: TypeString, Default: ""},
	{Key: "musicPlaylistRotation", EntityID: "input_text.music_playlist_rotation", Type: TypeString, Default: "{}"},
	{Key: "batteryEnergyLevel", EntityID: "input_text.battery_energy_level", Type: TypeString, Default: "", ComputedOutput: true},
	{Key: "currentEnergyLevel", EntityID: "input_text.current_energy_level", Type: TypeString, Default: "", ComputedOutput: true},
	{Key: "solarProductionEnergyLevel", EntityID: "input_text.solar_production_energy_level", Type: TypeString, Default: "", ComputedOutput: true},

	// Local-only variables (not synced with HA)
	{Key: "didOwnerJustReturnHome", EntityID: "", Type: TypeBool, Default: false, LocalOnly: true},
	{Key: "currentlyPlayingMusic", EntityID: "", Type: TypeJSON, Default: map[string]interface{}{}, LocalOnly: true},
	// tvRoomTargetLux is the lux target of the lux room marked tv_room (0 until the first tick).
	{Key: "tvRoomTargetLux", EntityID: "", Type: TypeNumber, Default: 0.0, LocalOnly: true},
	// tvRoomBrightnessPct is that room's calibrated brightness after ambient light is subtracted.
	{Key: "tvRoomBrightnessPct", EntityID: "", Type: TypeNumber, Default: 0.0, LocalOnly: true},
	// isFrontDoorSuspect is true while a downstream security plugin suspects, but has not
	// confirmed, a person at the front door. That plugin sets it and clears it after a hold.
	// No plugin in this repo writes it. Lighting configs may name it in a room condition.
	{Key: "isFrontDoorSuspect", EntityID: "", Type: TypeBool, Default: false, LocalOnly: true},
	// robotVacuumArea is the area the robot vacuum is in while it drives, or "" when it does not drive or its
	// area is not known. The vacuum plugin writes it. Lighting reads it for vacuum lights.
	{Key: "robotVacuumArea", EntityID: "", Type: TypeString, Default: "", LocalOnly: true},
}

// keyAliases maps deprecated state keys to their canonical replacements.
// The deprecated keys remain usable for downstream plugins until they migrate.
var keyAliases = map[string]string{
	"isToriHere": "isAssistantHere",
}

// entityFallbacks maps canonical entity IDs to the deprecated entity IDs that
// should be used when the new entity has not been provisioned yet. This allows
// a transitional deployment where Home Assistant still exposes the legacy
// entity name while the Go application has already migrated.
var entityFallbacks = map[string]string{
	"input_boolean.assistant_here": "input_boolean.tori_here",
}

// CanonicalKey returns the canonical state key for the given key, applying
// any compatibility aliases that remain available for downstream integrations.
func CanonicalKey(key string) string {
	if canonical, ok := keyAliases[key]; ok {
		return canonical
	}
	return key
}

// KeyAliases exposes a copy of the key alias mapping for callers that need to
// enumerate available compatibility aliases (primarily for tests and tooling).
func KeyAliases() map[string]string {
	cp := make(map[string]string, len(keyAliases))
	for alias, canonical := range keyAliases {
		cp[alias] = canonical
	}
	return cp
}

// EntityFallback returns the legacy entity ID that should be used if the
// provided canonical entity ID is not yet available. The boolean indicates
// whether a fallback exists.
func EntityFallback(entityID string) (string, bool) {
	fallback, ok := entityFallbacks[entityID]
	return fallback, ok
}

// VariablesByKey creates a map of variables by their key
func VariablesByKey() map[string]StateVariable {
	vars := make(map[string]StateVariable)
	for _, v := range AllVariables {
		vars[v.Key] = v
	}

	for alias, canonical := range keyAliases {
		if canonicalVar, ok := vars[canonical]; ok {
			aliasVar := canonicalVar
			aliasVar.Key = alias
			vars[alias] = aliasVar
		}
	}
	return vars
}

// VariablesByEntityID creates a map of variables by their entity ID
func VariablesByEntityID() map[string]StateVariable {
	vars := make(map[string]StateVariable)
	for _, v := range AllVariables {
		vars[v.EntityID] = v

		if fallback, ok := entityFallbacks[v.EntityID]; ok && fallback != "" {
			aliasVar := v
			aliasVar.EntityID = fallback
			vars[fallback] = aliasVar
		}
	}
	return vars
}
