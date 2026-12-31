# Node Red to Home Assistant Variable Mapping

This document maps Node Red global state variables to their Home Assistant entity equivalents.

**Last Updated:** 2026-12-25

## Migration Summary

- **Total state variables in Go implementation**: 54
- **Synced with Home Assistant**: 49
- **Local-only (memory only)**: 5
- **Booleans**: 38
- **Numbers**: 3
- **Text/String**: 8
- **JSON (local-only)**: 1

---

## Complete State Variable Reference

All 54 state variables currently implemented in the Go application, organized by type.

### Boolean Variables (38)

| Variable | Home Assistant Entity | Description | Flags |
|----------|----------------------|-------------|-------|
| isNickHome | input_boolean.nick_home | Nick's presence status | - |
| isCarolineHome | input_boolean.caroline_home | Caroline's presence status | - |
| isAssistantHere | input_boolean.assistant_here | Assistant's presence status | - |
| isAnyOwnerHome | input_boolean.any_owner_home | Whether any owner is home | ComputedOutput |
| isAnyoneHome | input_boolean.anyone_home | Whether anyone is home | ComputedOutput |
| isAnyoneHomeAndAwake | input_boolean.anyone_home_and_awake | Anyone home, and not everyone asleep | ComputedOutput |
| isMasterAsleep | input_boolean.master_asleep | Master bedroom sleep status | - |
| isGuestAsleep | input_boolean.guest_asleep | A guest is here and asleep. Always false when isHaveGuests is false | ComputedOutput |
| isAnyoneAsleep | input_boolean.anyone_asleep | Whether anyone is asleep | ComputedOutput |
| isEveryoneAsleep | input_boolean.everyone_asleep | isMasterAsleep AND (isGuestAsleep OR NOT isHaveGuests) | ComputedOutput |
| isGuestBedroomDoorOpen | input_boolean.guest_bedroom_door_open | Guest bedroom door state | - |
| isHaveGuests | input_boolean.have_guests | Guest presence flag | - |
| isAppleTVPlaying | input_boolean.apple_tv_playing | Apple TV playback status | - |
| isTVPlaying | input_boolean.tv_playing | TV playback status | - |
| isTVon | input_boolean.tv_on | TV power status | - |
| isFadeOutInProgress | input_boolean.fade_out_in_progress | Music fade out status | - |
| isWakeSequenceActive | input_boolean.wake_sequence_active | Wake lights fade-in active | - |
| isEarlyWakeActive | input_boolean.early_wake_active | Someone is up while a bedroom sleeps; latches isAnyoneHomeAndAwake (set by earlywake/picos, cleared on normal wake or at bedtime) | - |
| isSleepPrepActive | input_boolean.sleep_prep_active | Sleep prep in progress (go_to_bed fired, waiting for sleep detection) | - |
| isFreeEnergyAvailable | input_boolean.free_energy_available | Legacy metered-grid flag, retired (always false) | - |
| isGridAvailable | input_boolean.grid_available | Grid power availability, set by the Tesla plugin from the Powerwalls' grid state | ComputedOutput |
| isExpectingSomeone | input_boolean.expecting_someone | Expecting a visitor | - |
| isNickOfficeOccupied | input_boolean.nick_office_occupied | Nick's office occupancy sensor | - |
| isKitchenOccupied | input_boolean.kitchen_occupied | Logical kitchen occupancy emitted by the room-presence plugin from Frigate camera events | ComputedOutput |
| isPantryOccupied | input_boolean.pantry_occupied | Logical pantry occupancy emitted by the room-presence plugin | ComputedOutput |
| isNickNearHome | input_boolean.nick_near_home | Nick proximity geofence trigger | - |
| isCarolineNearHome | input_boolean.caroline_near_home | Caroline proximity geofence trigger | - |
| isLockdown | input_boolean.lockdown | Security lockdown momentary trigger | - |
| reset | input_boolean.reset | System reset trigger. A reset left on while the app was down runs at startup | - |
| resetTV | input_boolean.reset_tv | Manual TV/Sync Box restart trigger (HomeKit Reset button) | - |
| lightingReset | input_boolean.lighting_reset | Manual lighting reset trigger. Re-applies scenes for the current day phase (HomeKit "Lighting Reset" button). A reset left on while the app was down runs at startup | - |
| audioReset | input_boolean.audio_reset | Manual audio reset trigger. Stops music and re-resolves it for the current mode (HomeKit "Audio Reset" button). A reset left on while the app was down runs at startup | - |
| isMusicHoldActive | input_boolean.music_hold | Stored manual music hold. The music plugin writes it when a hold starts or ends and reads it only at startup, to restore the hold. Changing it by hand does not start or release a hold. Primary sleep and Audio Reset clear it | - |
| isFrontOfHousePersonPresent | input_boolean.front_of_house_person_present | Front porch presence | - |
| isChristmasMode | input_boolean.christmas | Durable Christmas mode, set by a person (HomeKit). No plugin writes it. Lighting prefers `scene.<id>_christmas` variants while it is on, and turns `holiday_light` lights on with their room; the christmas plugin turns them all off when it turns off | - |
| isDarkButAwake | input_boolean.dark_but_awake | Persistent HomeKit lighting toggle. Turns off opted-in rooms and suppresses their automated lighting until cleared by the user, sleep detection, or Lighting Reset | - |
| isBrightMode | input_boolean.bright | Durable Bright mode, set by a person (HomeKit). No plugin writes it. While it is on, lighting recalls `scene.<group>_bright` in rooms whose conditions say "on" (falling back to the phase or Christmas scene when there is none) and drives lux-controlled cans to 100% | - |
| isDarkOutside | input_boolean.dark_outside | Smoothed outdoor illuminance is below 30 lux; remains unchanged until above 80 lux. Falls back to dusk, winddown, or night day phases when unavailable. | ComputedOutput |

### Numeric Variables (3)

| Variable | Home Assistant Entity | Description | Range | Unit |
|----------|----------------------|-------------|-------|------|
| alarmTime | input_number.alarm_time | Wake-up alarm timestamp | 0 - 2147483647 | ms |
| remainingSolarGeneration | input_number.remaining_solar_generation | Remaining solar for day | 0 - 100000 | kWh |
| thisHourSolarGeneration | input_number.this_hour_solar_generation | Current hour solar | 0 - 100000 | kW |

### Text/String Variables (8)

| Variable | Home Assistant Entity | Description | Flags |
|----------|----------------------|-------------|-------|
| dayPhase | input_text.day_phase | Current day phase (morning, day, sunset, dusk, winddown, night) | - |
| sunevent | input_text.sun_event | Current sun event | - |
| musicPlaybackType | input_text.music_playback_type | Current music mode (day, evening, sleep, etc.) | - |
| currentlyPlayingMusicUri | input_text.currently_playing_music_uri | Playlist in each music zone that plays, sorted by zone, for Home Assistant history. `none` when no zone plays. See [MUSIC_PLAYBACK.md](../flows/MUSIC_PLAYBACK.md#what-plays-in-home-assistant-history) | - |
| musicPlaylistRotation | input_text.music_playlist_rotation | Playlist rotation state (JSON) | - |
| batteryEnergyLevel | input_text.battery_energy_level | Battery level category | ComputedOutput |
| currentEnergyLevel | input_text.current_energy_level | Overall energy level | ComputedOutput |
| solarProductionEnergyLevel | input_text.solar_production_energy_level | Solar production level | ComputedOutput |

### Local-Only Variables (5)

These variables exist only in memory and are not synced with Home Assistant.

| Variable | Type | Description |
|----------|------|-------------|
| didOwnerJustReturnHome | Boolean | Flag for owner arrival announcements |
| currentlyPlayingMusic | JSON | Current music playback metadata |
| tvRoomTargetLux | Number | Target lux of the lux room marked `tv_room` (Living). Written by lighting, read by tv. See [TV_BRIGHTNESS.md](../flows/TV_BRIGHTNESS.md) |
| tvRoomBrightnessPct | Number | Calibrated post-ambient brightness percentage of the `tv_room`. Written by lighting, read by tv for Hue Sync brightness. See [TV_BRIGHTNESS.md](../flows/TV_BRIGHTNESS.md) |
| isFrontDoorSuspect | Boolean | A possible, unconfirmed person at the front door. Written by a downstream security plugin, which clears it after a hold. A lighting room condition may read it |
| robotVacuumArea | String | The area the robot vacuum is in while it drives, or empty. Written by vacuum, read by lighting for vacuum lights. See [LIGHTING_CONTROL.md](../flows/LIGHTING_CONTROL.md) |

---

## Variable Flags Explained

| Flag | Description |
|------|-------------|
| **ComputedOutput** | Variable is computed from other inputs. Can be written even in read-only mode. |
| **LocalOnly** | Variable exists only in Go application memory, not synced with Home Assistant. |

---

## ⏭️ SKIPPED - Variables Only in Disabled Flows (25)

These variables are only referenced in disabled Node Red flows and will NOT be migrated.

| Node Red Variable | Disabled Flow | Reason |
|------------------|---------------|--------|
| currentClimate | Air Condition | Flow disabled |
| desiredHumidityOfMasterBedroom | Air Condition | Flow disabled |
| formaldehydeOfBedroom | Air Condition | Flow disabled |
| formaldehydeOfLivingRoom | Air Condition | Flow disabled |
| formaldehydeOfMasterBedroom | Air Condition | Flow disabled |
| humidityOfBedroom | Air Condition | Flow disabled |
| humidityOfLivingRoomCenter | Air Condition | Flow disabled |
| humidityOfLivingRoomWindow | Air Condition | Flow disabled |
| humidityOfMasterBedroom | Air Condition | Flow disabled |
| humidityOfOutside | Air Condition | Flow disabled |
| isHumidifierOn | Air Condition | Flow disabled |
| keepPoolPumpOnFor24Hours | Pool Pump | Flow disabled |
| lastVacuumingTimestamp | Vacuum | Replaced by the vacuum scheduler's per-room helpers (`input_datetime.vacuum_cleaned_<room>`); see [VACUUM.md](../flows/VACUUM.md) |
| outdoorTemperature | Air Condition | Flow disabled |
| pm25OfBedroom | Air Condition | Flow disabled |
| pm25OfLivingRoom | Air Condition | Flow disabled |
| pm25OfMasterBedroom | Air Condition | Flow disabled |
| temperatureOfBedroom | Air Condition | Flow disabled |
| temperatureOfLivingRoomCenter | Air Condition | Flow disabled |
| temperatureOfLivingRoomWindow | Air Condition | Flow disabled |
| temperatureOfMasterBedroom | Air Condition | Flow disabled |
| temperatureOfOutside | Air Condition | Flow disabled |
| vocOfBedroom | Air Condition | Flow disabled |
| vocOfLivingRoom | Air Condition | Flow disabled |
| vocOfMasterBedroom | Air Condition | Flow disabled |

---

## ⚠️ Special Variable Behaviors

### isLockdown - Momentary Security Trigger

**Behavior**: Acts as a momentary "pulse" trigger for security actions

- **Trigger**: Automatically activated when `isEveryoneAsleep` becomes `true`
- **Auto-Reset**: Stays `true` for **5 seconds**, then automatically resets to `false`
- **Purpose**: Triggers security measures (garage door close, door locks, etc.) when everyone goes to sleep
- **Implementation**: Node-RED uses a 5-second delay before auto-resetting
- **Flow**: Security flow (`7097dab4eb91af0f`)

### isNickNearHome / isCarolineNearHome - Proximity Geofence

**Behavior**: Geofence triggers that activate home presence

- **Trigger**: Set by Home Assistant proximity/geofence sensors
- **Effect**: When `true`, these variables set `isNickHome` / `isCarolineHome` to `true`
- **Important**: Automations (announcements, lights, music) trigger on `isHome`, **NOT** `isNearHome`
- **Purpose**: Provides advance warning before someone arrives home, allowing preparation time
- **Implementation**: `isNearHome` is input-only, `isHome` is the computed output used by automations
- **Flow**: State Tracking flow (`d7a3510d.e93d98`)

### Room Occupancy Sensors

**Behavior**: Logical room-presence variables consumed by downstream plugins

- **isNickOfficeOccupied**: Used by lighting plugin to control N Office lights (2-second transition)
- **isKitchenOccupied**: Emitted by the room-presence plugin from Frigate camera person events. It raises the Kitchen lux target in the evening and at night (`lux_control.presence_override` in `hue_config.yaml`); Kitchen on/off follows `isAnyoneHomeAndAwake`. The compatibility helper name does not identify a physical radar sensor.
- **isPantryOccupied**: Emitted by the room-presence plugin. It raises the Pantry lux target the same way. The Pantry and the Kitchen are separate rooms, so each uses its own variable.
- **Purpose**: Provide stable logical occupancy to downstream automation
- **Configuration**: See `configs/hue_config.yaml` for room-specific lighting rules

### Eight Sleep Pod Alarm Sensors

**Behavior**: Direct HA sensor inputs for Eight Sleep mattress alarm state

| Sensor Entity | Description |
|--------------|-------------|
| `sensor.nick_s_eight_sleep_side_bed_state_type` | Nick's Eight Sleep bed state (off, awake, alarm, etc.) |
| `sensor.caroline_s_eight_sleep_side_bed_state_type` | Caroline's Eight Sleep bed state |

- **Purpose**: Provides instant wake-up trigger when Eight Sleep Pod alarm activates
- **Trigger State**: When sensor state becomes `"alarm"`, triggers `begin_wake` sequence immediately
- **Plugin**: Sleep Hygiene (`internal/plugins/sleephygiene/manager.go`)
- **Fallback**: Time-based triggers from `alarmTime` state variable remain as backup
- **Deduplication**: Only triggers once per day; subsequent alarms (from either sensor) are ignored

---

## Implementation Notes

### Entity Creation
- Entities will be created via Home Assistant REST API
- input_boolean: Simple on/off entities
- input_number: Numeric entities with appropriate min/max/step values
- input_text: Text entities for strings and JSON-serialized objects

### Synchronization Strategy
1. **On Go application startup**: Read all 39 synced variables from Home Assistant → initialize state cache
2. **On state variable change**: Write value to corresponding Home Assistant entity
3. **For local-only variables**: Maintain only in memory, not synced with HA
4. **For computed outputs**: Can be written even in read-only mode to publish derived state
