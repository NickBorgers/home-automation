# Home Automation System Architecture

**Last Updated:** 2026-01-10
**Phase:** ✅ PRODUCTION
**Location:** `homeautomation-go/`

---

## Table of Contents

1. [Current Status](#current-status)
2. [Executive Summary](#executive-summary)
3. [System Architecture](#system-architecture)
4. [Core Components](#core-components)
5. [Automation Plugins](#automation-plugins)
6. [Data Flow](#data-flow)
7. [State Synchronization](#state-synchronization)
8. [Configuration Management](#configuration-management)
9. [Project Structure](#project-structure)
10. [Implementation Checklist](#implementation-checklist)
11. [Code Templates & Examples](#code-templates--examples)
12. [Production Roadmap](#production-roadmap)
13. [HomeKit Integration](#homekit-integration)
14. [Resources and References](#resources-and-references)

---

## Current Status

### What's Been Completed

✅ **Phase 1-5: MVP Implementation (COMPLETE)**
- ✅ Project setup with Go modules and dependencies
- ✅ Home Assistant WebSocket client implementation
- ✅ State Manager with 54 state variables
- ✅ Demo application with monitoring
- ✅ Comprehensive unit test suite
- ✅ Integration test suite with mock HA server
- ✅ Docker support with GHCR automation

✅ **Phase 6+: Plugin Implementation (COMPLETE)**
- ✅ State Tracking plugin (complete)
- ✅ Day Phase plugin (complete)
- ✅ Energy State plugin (complete)
- ✅ Lighting Control plugin (complete)
- ✅ Music Management plugin (complete)
- ✅ Sleep Hygiene plugin (complete)
- ✅ TV Monitoring plugin (complete)
- ✅ Environmental Monitoring plugin (complete)
- ✅ Security plugin (complete)
- ✅ Load Shedding plugin (complete)
- ✅ Sex Mode plugin (complete)
- ✅ Christmas plugin (complete)
- ✅ Infrastructure plugin (complete) - septic system monitoring, thermostat monitoring
- ✅ Water Flow plugin (complete) - pipe break detection
- ✅ Reset Coordinator (complete)
- ✅ Integration Watchdog plugin (complete) - periodic entity-state scanning and config-entry reload
- ✅ Picos plugin (complete) - Lutron Pico buttons step the brightness of light groups
- ✅ Early Wake plugin (complete) - a manual living-space light turn-on while a bedroom sleeps wakes the common areas

### Critical Bug Fixes

✅ **Bug #1: Concurrent WebSocket Writes (FIXED)**
- Added `writeMu` mutex to protect WebSocket writes
- Location: `internal/ha/client.go`
- Severity: CRITICAL - Would cause panics in production

✅ **Bug #2: Subscription Memory Leak & Dispatch Races (FIXED)**
- Per-subscription IDs prevent collateral unsubscriptions
- Dispatch now snapshots handlers, runs synchronously, recovers from panics
- Locations: `internal/ha/client.go`, `internal/ha/mock.go`, `internal/state/manager.go`

### Test Coverage

**Unit Tests:** All passing ✅
- HA Client: >65% coverage
- State Manager: >65% coverage
- No race conditions detected

**Integration Tests:** 11/11 passing ✅
- 50 goroutines × 100 concurrent reads
- 20 goroutines × 50 concurrent writes
- High-frequency state changes (1000+ events)

### Deployment Status

- **Mode:** READ_WRITE (primary automation system)
- **Docker:** Available with GHCR push automation
- **Production Status:** ✅ In production, Node-RED deprecated

---

## Executive Summary

### Purpose

This document describes the architecture for a Golang-based home automation system that replaces the existing Node-RED implementation. The new system maintains exact functional parity with the current Node-RED flows while providing better performance, maintainability, and type safety.

### Goals

1. **1:1 Functional Migration** - Replicate all active Node-RED flows exactly as they currently behave
2. **Home Assistant as State Store** - Use HA input helpers (49 synchronized variables) as the persistent data store
3. **Modular Architecture** - Plugin-based design allows independent development and testing
4. **Configuration Compatibility** - Reuse existing YAML configuration files without modification
5. **Seamless Transition** - Successfully migrated from Node-RED

### Architecture Principles

1. **Plugin-Based Monolith**
   - Single compiled binary for simplified deployment
   - Each automation domain is a separate plugin
   - Plugins communicate via state changes and events

2. **Event-Driven Design**
   - All state changes trigger callbacks
   - Plugins subscribe to relevant state variables
   - Loose coupling between plugins

3. **Home Assistant as Source of Truth**
   - All persistent state stored in HA input helpers
   - Golang system maintains in-memory cache for performance
   - Bidirectional synchronization ensures consistency

4. **Configuration as Code**
   - YAML configuration files define behavior
   - No hardcoded logic in business rules
   - Git-tracked configuration for version control

---

## System Architecture

### High-Level Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                    Home Automation System (Golang)               │
│                                                                   │
│  ┌──────────────┐  ┌─────────────────────────────────────────┐  │
│  │    Main      │  │         Plugin Manager                   │  │
│  │  Application │  │                                          │  │
│  │              │  │  ┌──────────┐ ┌──────────┐ ┌──────────┐ │  │
│  │  - Bootstrap │  │  │  Music   │ │ Lighting │ │ Security │ │  │
│  │  - Lifecycle │  │  │  Plugin  │ │  Plugin  │ │  Plugin  │ │  │
│  │  - Logging   │  │  └──────────┘ └──────────┘ └──────────┘ │  │
│  │              │  │  ┌──────────┐ ┌──────────┐ ┌──────────┐ │  │
│  └──────┬───────┘  │  │  Sleep   │ │  Energy  │ │    TV    │ │  │
│         │          │  │  Plugin  │ │  Plugin  │ │  Plugin  │ │  │
│         │          │  └──────────┘ └──────────┘ └──────────┘ │  │
│  ┌──────▼───────┐  │  ┌──────────┐ ┌──────────┐ ┌──────────┐ │  │
│  │    Core      │  │  │  State   │ │   Load   │ │ Calendar │ │  │
│  │  Components  │  │  │ Tracking │ │ Shedding │ │  Plugin  │ │  │
│  │              │  │  └──────────┘ └──────────┘ └──────────┘ │  │
│  │ - State Mgr  │  │  ┌──────────┐                            │  │
│  │ - Config Ldr │  │  │ Nagging  │                            │  │
│  │ - HA Client  │  │  │  Plugin  │                            │  │
│  └──────┬───────┘  │  └──────────┘                            │  │
│         │          └─────────────────────────────────────────┘  │
│         │                                                         │
└─────────┼─────────────────────────────────────────────────────────┘
          │
          │ WebSocket
          │
┌─────────▼─────────────────────────────────────────────────────────┐
│                      Home Assistant                                │
│                                                                     │
│  ┌──────────────────┐  ┌──────────────┐  ┌───────────────────┐   │
│  │  Input Helpers   │  │   Devices    │  │   Services        │   │
│  │  (49 variables)  │  │              │  │                   │   │
│  │                  │  │ - Sonos      │  │ - call_service    │   │
│  │ - Booleans (38)  │  │ - Hue        │  │ - set_value       │   │
│  │ - Numbers (3)    │  │ - Apple TV   │  │ - turn_on/off     │   │
│  │ - Text (8)       │  │ - Bravia TV  │  │ - media_player.*  │   │
│  │                  │  │ - Lutron     │  │                   │   │
│  │                  │  │ - Roborock   │  │                   │   │
│  └──────────────────┘  │ - Thermostat │  └───────────────────┘   │
│                        └──────────────┘                           │
└─────────────────────────────────────────────────────────────────────┘
```

### Visual Documentation

📊 For detailed Mermaid diagrams, see **[docs/human/VISUAL_ARCHITECTURE.md](../human/VISUAL_ARCHITECTURE.md)**

Available diagrams:
- System architecture and data flow
- Plugin architecture and interactions
- Music Manager logic flow
- Lighting Control logic flow
- Energy State logic flow
- State variable dependency graph

---

## Core Components

### 1. State Manager

**Responsibility:** Manages the 54 state variables (49 synchronized + 5 local-only) and provides thread-safe access.

**Key Features:**
- In-memory cache of all HA input helpers
- Thread-safe read/write operations using sync.RWMutex
- Automatic synchronization with Home Assistant
- Callback mechanism on state changes
- Support for atomic compare-and-swap operations

**Interface:**
```go
type StateManager interface {
    GetBool(key string) (bool, error)
    SetBool(key string, value bool) error
    GetString(key string) (string, error)
    SetString(key string, value string) error
    GetNumber(key string) (float64, error)
    SetNumber(key string, value float64) error
    GetJSON(key string, target interface{}) error
    SetJSON(key string, value interface{}) error
    CompareAndSwapBool(key string, old, new bool) (bool, error)
    Subscribe(key string, handler StateChangeHandler) Subscription
    SyncFromHA() error
}
```

**State Variables (41 total):**

See **[docs/reference/migration_mapping.md](../reference/migration_mapping.md)** for complete mapping.

- **Boolean (38), examples:** isAnyoneHome, isEveryoneAsleep, isTVPlaying, isDarkOutside
- **Number (3):** alarmTime, remainingSolarGeneration, thisHourSolarGeneration
- **Text (8):** dayPhase, sunevent, musicPlaybackType, currentlyPlayingMusicUri, musicPlaylistRotation, batteryEnergyLevel, currentEnergyLevel, solarProductionEnergyLevel
- **Local-only (5):** didOwnerJustReturnHome (bool), currentlyPlayingMusic (JSON), tvRoomTargetLux (number), tvRoomBrightnessPct (number), isFrontDoorSuspect (bool)

### 2. Home Assistant Client

**Responsibility:** Manages communication with Home Assistant via WebSocket.

**Features:**
- Connection management with auto-reconnect
- Entity state queries
- Service call execution
- Event subscription
- Rate limiting and retry logic
- **Thread-safe writes** (writeMu mutex)

**Interface:**
```go
type HAClient interface {
    Connect() error
    Disconnect() error
    IsConnected() bool
    GetState(entityID string) (*State, error)
    SetState(entityID string, state interface{}) error
    CallService(domain, service string, data map[string]interface{}) error
    SubscribeStateChanges(entityID string, handler StateChangeHandler) (Subscription, error)
    SetInputBoolean(name string, value bool) error
    SetInputNumber(name string, value float64) error
    SetInputText(name string, value string) error
}
```

### 3. Config Loader

**Responsibility:** Loads and validates YAML configuration files.

**Supported Configs:**
- `music_config.yaml` - Music playback modes and playlists
- `hue_config.yaml` - Lighting scenes and room mappings
- `schedule_config.yaml` - Time-based schedules
- `energy_config.yaml` - Energy level thresholds

---

## Automation Plugins

Each plugin corresponds to a Node-RED flow and implements domain-specific automation logic.

### 1. State Tracking Plugin

**Node-RED Flow:** State Tracking

**Responsibilities:**
- Track presence (Nick, Caroline, Assistant home/away)
- Determine derived states (any owner home, anyone home)
- Track sleep states (master asleep, guest asleep, everyone asleep)
- Monitor door states (guest bedroom door, office occupancy)
- Announce arrivals/departures via TTS

**Key Automations:**
- **Presence Detection**: Listen to HA presence triggers → Update presence booleans
- **Derived Presence**: Calculate `isAnyOwnerHome`, `isAnyoneHome` from individual states
- **Sleep Detection**: Monitor bedroom lights → Update sleep states
- **Arrival Notifications**: On owner arrival → Announce via TTS

**Events Consumed:** `ha.light.primary_suite.*.changed`

**Events Published:** `state.presence.changed`, `state.sleep.changed`

### 2. Lighting Control Plugin ✅

**Node-RED Flow:** Lighting Control

**Responsibilities:**
- Activate lighting scenes based on day phase
- Respond to sun events (sunrise, sunset, dusk)
- Protect special modes (manual override holds planned, not yet implemented)
- Prefer `_christmas` scene variants while `isChristmasMode` is on
- Recall `scene.<group>_bright` and drive lux cans to 100% while `isBrightMode` is on

**Key Automations:**
- **Sun Event Scenes**: On sun event change → Activate appropriate scene
- **Day Phase Scenes**: When `dayPhase` changes → Apply scene to each room
- **TV Brightness**: Dim TV area when TV playing

**Events Consumed:** `state.dayPhase.changed`, `state.sunevent.changed`, `state.isAnyoneHome.changed`, `state.isTVPlaying.changed`

**Config File:** `hue_config.yaml`

### 3. Music Management Plugin

**Node-RED Flow:** Music

**Responsibilities:**
- Manage Sonos speaker groups and playback
- Select appropriate music mode based on context
- Handle volume management with fade in/out
- Prevent playback when inappropriate (sleep, away)
- Direct Sonos speaker control via SoCo-CLI HTTP API (volume, mute, group, playback, shuffle, repeat)
- Tidal playlist playback via SoCo-CLI sharelink mechanism

**Key Automations:**
- **Mode Selection**: Based on `dayPhase`, presence, sleep state → Determine music mode
- **Playback Control**: Mode change → Build participant groups → Set volumes → Start playback (all speaker commands via SoCo-CLI when configured, fallback to HA)
- **Shutdown on Exit**: When everyone leaves, zone resolution stops scheduled playback if it proceeds.
  An active [manual music hold](../flows/DAY_PHASE_MODES.md#manual-music-hold) preserves playback until
  primary sleep or audio reset. The plugin stores the hold in the Music Hold helper and restores it at
  startup unless primary sleep is active or its helper's last-change time is more than one minute
  newer than the hold helper's.

**Events Consumed:** `state.dayPhase.changed`, `state.isAnyoneHome.changed`, `state.isMasterAsleep.changed`, `state.isGuestAsleep.changed`, `state.isAssistantHere.changed`, `state.isTVPlaying.changed`

**Config File:** `music_config.yaml`

### 4. Sleep Hygiene Plugin ✅

**Node-RED Flow:** Sleep Hygiene

**Responsibilities:**
- Fade out sleep sounds in the morning
- Trigger wake-up sequences
- Coordinate with lighting for gentle wake
- Handle cuddle notifications

**Key Automations:**
- **Wake Detection**: Morning time + master occupied → Begin fade out
- **Fade Out**: Gradually reduce volume → Turn on bedroom lights → Switch to day music
- **Schedule-Based**: Read wakeup time from schedule config

**Events Consumed:** `state.dayPhase.changed`, `state.isMasterAsleep.changed`, `state.alarmTime.changed`

**Config File:** `schedule_config.yaml`

### 5. Energy State Plugin ✅

**Node-RED Flow:** Energy State

**Responsibilities:**
- Calculate current energy availability level
- Track solar generation (current hour, remaining day)
- Monitor battery state
- Clear retired metered-grid free-energy state

**Key Automations:**
- **Battery Level**: HA sensor → Convert to energy level enum → Update `batteryEnergyLevel`
- **Solar Calculation**: Solar forecast → Calculate remaining generation
- **Overall Level**: Combine battery + solar → Determine `currentEnergyLevel`

**Events Consumed:** `ha.sensor.battery_percentage.changed`, `ha.sensor.solar_generation.changed`

**Config File:** `energy_config.yaml`

### 6. Load Shedding Plugin

**Node-RED Flow:** Load Shedding

**Responsibilities:**
- Adjust thermostat settings based on energy state
- Widen temperature ranges when energy is scarce
- Restore comfort settings when energy is plentiful
- Without the grid, shed at yellow too, with a lower heating target that protects the pipes
- Turn the optional EV charger off at red and back on when energy recovers (skipped when `ev_charger_config.yaml`
  configures no EV charger)
- **Thermal battery**: Pre-condition house by shifting HVAC setpoints when energy is abundant (white level)
- **Windows-open mode** (optional, needs two HA helpers): Pause eligible running zones while
  `input_boolean.hvac_windows_open` is on, then return each paused zone to its target in small steps. One reconcile
  pass computes everything from the current inputs; only the comfort targets are saved, in
  `input_text.hvac_windows_comfort`. See [LOAD_SHEDDING.md](../flows/LOAD_SHEDDING.md#windows-open-mode).
- **Gradual heat** (needs the same two helpers): When this plugin wants a heating target more than 2°F above the room,
  raise it in small steps with the same recovery, so auxiliary heat does not start. See
  [LOAD_SHEDDING.md](../flows/LOAD_SHEDDING.md#gradual-heat).
- **Thermostat arbiter**: The controllers above decide; one arbiter sends every thermostat command and records
  the last policy claim for each zone, not confirmed device state. One policy lock serializes decisions. See
  [LOAD_SHEDDING.md](../flows/LOAD_SHEDDING.md#thermostat-ownership).

**Events Consumed:** `state.currentEnergyLevel.changed`, `state.isAnyoneHome.changed`, `state.isEveryoneAsleep.changed`,
HA state changes of `input_boolean.hvac_windows_open` and the two `climate` thermostat entities

### 7. Security Plugin

**Node-RED Flow:** Security

**Responsibilities:**
- Automatic lockdown when everyone asleep or away
- Garage door automation on arrival
- Doorbell notifications
- "Expecting someone" mode

**Events Consumed:** `state.isEveryoneAsleep.changed`, `state.isAnyoneHome.changed`, `state.isExpectingSomeone.changed`

### 8. TV Monitoring Plugin ✅

**Node-RED Flow:** TV Monitoring and Manipulation

**Responsibilities:**
- Detect when TV or Apple TV is playing
- Control soundbar input selection
- Adjust TV and Hue Sync box brightness to follow the calibrated TV room curve
- Manage sync box state

**Key Automations:**
- **Playback Detection**: `isAppleTVPlaying` reflects only the Apple TV media player. On the Apple TV input,
  `isTVPlaying` also recognizes live soundbar audio and holds an active session through brief quiet periods;
  see the [TV audio quiet-hold flow](../flows/TV_AUDIO_OUTPUT.md#apple-tv-activity).
- **TV Panel Kill Switch**: The Sony panel going `off` forces `isTVPlaying=false` and light sync off. The plugin ignores a panel `off` when the Apple TV is the active input and began playing *after* the panel last changed (HA `last_changed` times). That order means the Bravia integration is frozen. The Integration Watchdog then reloads it
- **TV State Tracking**: Sync box sensors → Determine `isTVOn`
- **Brightness Adjustment**: `tvRoomBrightnessPct` → Set the Hue Sync box and Bravia base brightness, each with its own mapping. Movie and game inputs raise both. See [TV Brightness](../flows/TV_BRIGHTNESS.md)

**Events Consumed:** `ha.media_player.apple_tv.changed`, `ha.sensor.hue_sync.changed`,
`ha.sensor.soundbar_audio_input_format.changed`, `state.tvRoomBrightnessPct.changed`

### 9. Day Phase Plugin ✅

**Responsibilities:**
- Calculate current day phase based on time and sun position
- Track sun events (sunrise, sunset, dusk, etc.)
- Publish dayPhase and sunevent state variables

**Key Automations:**
- **Sun Position Tracking**: Monitor HA sun sensor → Calculate current sun event
- **Day Phase Calculation**: Combine time of day + sun position → Determine day phase (morning, day, sunset, dusk, winddown, night)

**Events Published:** `state.dayPhase.changed`, `state.sunevent.changed`

### 10. Sex Mode Plugin ✅

**Responsibilities:**
- Manage intimate mode with lighting and music coordination
- Control Eight Sleep pod temperature
- Preserve and restore previous music playback type

**Key Automations:**
- **Mode Activation**: On input_boolean.sex → Set lighting scene, switch music to "sex" mode
- **Pod Control**: Activate/deactivate Eight Sleep warming
- **State Preservation**: Store preSexMusicType for restoration after

**Events Consumed:** `input_boolean.sex`, `state.dayPhase.changed`, `state.isMasterAsleep.changed`

### 11. Christmas Plugin ✅

**Responsibilities:**
- Turn off every light labeled `holiday_light` when Christmas mode (`input_boolean.christmas`, `isChristmasMode`) turns off, and on a global reset while the mode is off
- The lighting plugin turns holiday lights on: with their room while the mode is on, and those in no room when the mode turns on. Holiday lights also turn off with their room (see "Holiday Lights Follow Their Room" in `docs/flows/DAY_PHASE_MODES.md`)
- Leave the mode alone: it is a durable toggle that a person sets. The plugin never writes it.
- The lighting plugin reads `isChristmasMode` to prefer `scene.<id>_christmas` variants (see `docs/flows/DAY_PHASE_MODES.md`)

**Events Consumed:** `input_boolean.christmas`

### 12. Reset Coordinator ✅

**Responsibilities:**
- Watch for reset boolean activation
- Orchestrate system-wide plugin resets
- Clear rate limiters and re-evaluate all conditions

**Events Consumed:** `state.reset.changed`

### 13. Sensor Config Plugin ✅

**Responsibilities:**
- Configure Zigbee sensor reporting thresholds at startup
- Set temperature reporting sensitivity (0.1°F units)
- Configure low temperature alerts for freeze prevention
- Set battery reporting thresholds

**Key Automations:**
- **Startup Configuration**: On plugin start → Configure all sensor thresholds via ZHA
- **Threshold Settings**: Temperature, battery, and alert thresholds set via number entities

**Config File:** `sensor_config.yaml`

### 14. EV Charger Safety Plugin ✅

**Responsibilities:**
- Monitor an optional EV charger plug for safety conditions
- Detect overheat, overcurrent, and overvoltage conditions
- Emergency shutoff with retry mechanism when any safety condition triggers
- Send urgent notifications via ntfy and TTS announcements

**Key Automations:**
- **Configuration**: The `ev_charger` block in `configs/ev_charger_config.yaml` names the switch and sensors. Load shedding reads the same block. With no switch configured, the plugin subscribes to nothing, calls no service and reports `configured: false` in shadow state
- **Safety Monitoring**: Subscribe to binary safety sensors → On any "on" state → Emergency shutoff
- **Emergency Shutoff**: Turn off the configured switch with up to 3 retries on failure
- **Startup Check**: On plugin start → Verify no safety conditions already active
- **Notifications**: Rate-limited (5 min cooldown) ntfy alerts + TTS announcements to all speakers

**Entities Monitored:** the configured `overheat_sensor`, `over_current_sensor`, `over_voltage_sensor`, `power_sensor` and `switch` (none when not configured)

### 15. Vacuum Plugin ✅

**Responsibilities:**
- Monitor Casper's error sensor and announce actionable errors via TTS
- Verify recovery from active errors and announce confirmed recovery when someone is home
- Suppress announcements while master is asleep
- Re-announce unresolved errors on a configurable interval (default 2 hours) until cleared

**Key Automations:**
- **Error Announcement**: On error sensor transition from "No error" to a real error → TTS on `notification.default_speakers`
- **Unavailable Debounce**: Hold transient `"unavailable"` / `"unknown"` error
  sensor states for 60 seconds; discard them if Casper recovers inside the window
- **Clear Confirmation**: A return to "No error" starts silent verification. The sensor must remain
  nominal for `clear_announcement.confirmation_delay` and every configured resolution condition must pass.
  If someone is home, the verified confirmation uses `notification.default_speakers`.
- **Quiet Hours**: When `isMasterAsleep=true` *or* while Primary Bed participates in an active `sleep`/`sleep-prep` zone → notifier returns `ErrSuppressedAsleep`; vacuum records in shadow state and preserves repeat cadence
- **Repeat Cadence**: Background ticker re-announces unresolved errors every `repeat_interval`
- **Initial State**: On plugin start → if sensor already reports an error, announce immediately

**Entities Monitored:** `sensor.valetudo_mellowslimyloris_error` (configurable);
reads `isAnyoneHome` for clear confirmations

**Dirty-room scheduler** (off unless `scheduler.mode` is `log_only` or `active`; see
[VACUUM.md](../flows/VACUUM.md)):
- Tracks per-room "dirty" taints in Home Assistant helpers: due when the room's interval passes, or turned on by hand
- Plans one small run: the eligible dirty room that has waited longest, and up to two dirty rooms next to it.
  A room is eligible when it is outside occupied or unknown areas (room presence, through the `pkg/occupancy`
  hub), is not a sleeper's room, its door neighbour or a room in that sleeper's `near` list, and does not wait
  in a backoff after an interrupted run. The run must fit battery minus floor with a safety margin
- Starts a run only at or above the start minimum, after the same plan held for `stable_for`, and not before
  `run_cooldown` has passed since its last run ended
- Reports in shadow state what the proximity model allows: a room is eligible when no person would hear
  the robot there. With `scheduler.control: proximity` the model decides which rooms a run may start for, and
  each room waits for `settle` instead of the plan waiting for `stable_for`; see "Proximity model" in VACUUM.md.
  A run that is going then stops only for a person close to the robot: it pauses for a person in the space it
  cleans, resumes when they leave, and goes home when they stay
- Talks to the robot directly over the Valetudo REST API (`internal/valetudo`): presets, segment clean, pause, home,
  virtual walls
- Before a run, puts a Valetudo virtual wall across every door into a `no_enter` room. It saves the owner's
  restrictions to `input_text.vacuum_fence_saved` first and puts them back exactly when the run ends, also after
  a restart
- Follows the robot's room from the Valetudo map and the house map frame; marks rooms clean as it leaves them;
  learns battery costs per room and for the trip
- Sends the robot home, or pauses it when the return path is blocked by an occupied or unknown room, when its
  route becomes unavailable. When only an occupied area blocks the route (and the way home too), the robot
  pauses and waits up to `route_blocked_wait` for it to clear: if it clears in time, the run resumes; if not,
  the run aborts. It goes home when the way clears, or makes a best-effort attempt at `blocked_return_after`
  despite occupancy remaining blocked or unknown. A sleeper's room, battery floor, or any other non-waitable
  block is not overridden
- With no run tracked, sends home a robot left idle or paused away from the dock for `stranded_after`, once its
  way home is clear
- `log_only` keeps helpers and costs up to date but never commands the robot; `READ_ONLY` blocks every write

**Config File:** `vacuum_config.yaml` (`vacuum:` for announcements, `vacuum.scheduler:` for the scheduler). The
scheduler also reads `house_map.yaml`.

### 16. Integration Watchdog Plugin ✅

**Responsibilities:**
- Periodically scan configured Home Assistant entities for bad states (e.g., `unavailable`, `unknown`) or stale `last_updated` timestamps
- Trigger a HA config-entry reload via `homeassistant.reload_config_entry` WebSocket call when a detection rule fires
- Enforce per-target cooldown and daily-cap safeguards to prevent reload storms
- Track reload outcomes (success/failure, count, timestamps) in shadow state

**Key Automations:**
- **Bad-State Duration**: When all watched entities for a target have been in a bad state for `bad_state_duration_min` → reload
- **Stale Timestamp**: When the newest `last_updated` across watched entities is older than `stale_last_updated_min` → reload
- **Contradiction**: When a watched entity sits in a state that another entity disproves (the Bravia panel says `off` while the Apple TV is `playing`) for `duration_min` → reload. This catches an integration that froze on a plausible state and never reports `unavailable`
- **Direct Bravia Power**: When Home Assistant reports `on` but multiple consecutive `getPowerStatus` calls report `standby` → reload. Timeouts, authentication failures, offline responses, and malformed responses are inconclusive and reset corroboration; Apple TV state is not a power signal
- **Cooldown**: Block subsequent reloads for a target within `cooldown_min` after the last reload
- **Daily Cap**: Block reloads once `daily_max` reloads have fired in the current calendar day

**Entities Monitored:** Fully configurable per target via `integration_watchdog_config.yaml`

**Config File:** `configs/integration_watchdog_config.yaml`

### 17. Tesla Plugin ✅

**Responsibilities:**
- Poll the Tesla Fleet API for the car's sleep state and charge state
- Poll the Powerwall live status and publish it to Home Assistant as sensors
- Hold the OAuth tokens, refreshing them before they expire
- Sign vehicle commands with the EC key Tesla registered for our domain

**Key Automations:**
- **Cheap Poll First**: Each cycle reads the vehicle list (one request) to learn
  whether the car is online, asleep, or offline
- **Read Only When Awake**: `vehicle_data` is requested only when the car is
  already online. A sleeping car is woken only for a stated reason (see
  Energy-Level Charging), because waking is billed separately
- **Startup Configuration**: Vehicle and reserve operations use the Fleet API and require
  Fleet credentials. The plugin can publish local Powerwall readings using only
  `POWERWALL_PROXY_URLS`. With neither it nor `TESLA_CLIENT_ID` set, the plugin stays idle
- **Energy-Level Charging**: While the car is plugged in at home, charging follows
  `currentEnergyLevel`. Below 50%, the car charges at full speed. At 50%, green and white
  also charge at full speed. Red and yellow hold at or above 50%. Above 50%, green permits
  8 A and white permits full speed. Both require fresh measured solar surplus covering the selected
  rate after removing the car's draw from home load. A missing or stale reading holds charging. See
  [Tesla energy charging](../flows/TESLA_ENERGY_CHARGING.md) for the polling settings.
  After each command the plugin polls after 15 s to verify the car applied it.
  A sleeping car is woken at most 3 times per 24 hours: once when the plugin has no online read since start,
  to resume charging a car last seen plugged in at home, or to look for an arrival when the last known battery is below 50%.
  Polls run at least every 5 minutes while the car is not known to be plugged in at home.
  A charge limit above 80%, or starting charging after the plugin stopped it, is a
  manual override: the plugin leaves charging alone until the car is unplugged. If an
  unread interval ends with charging at least five percentage points below the verified
  hold SOC, the session is ambiguous and normal charging policy resumes. See
  [TESLA_ENERGY_CHARGING.md](../flows/TESLA_ENERGY_CHARGING.md)
- **Powerwall Live Status**: The plugin publishes solar, home, battery and grid power
  and battery charge as `sensor.tesla_fleet_powerwall_*`. With `POWERWALL_PROXY_URLS`
  set, it reads local pypowerwall proxies without authenticating to them, every
  `POWERWALL_PROXY_POLL_SECONDS` (default 60 seconds). With proxy URLs unset,
  it reads each battery site's Fleet `live_status` every `TESLA_ENERGY_POLL_MINUTES`
  (default 15 minutes). Fleet reads are billed.
  With several sites the four power readings are summed. Aggregate charge is total
  remaining energy divided by total capacity when every site reports remaining energy
  and positive capacity. Otherwise, it is the arithmetic mean of the site percentages.
  A failed read publishes no number. A reading that is missing a value, or
  dated more than 30 minutes ago, counts as a failed read. After
  three failed reads in a row the sensors become `unavailable`. A failure at
  any site suppresses the readings for that poll. Fleet discovery checks again after
  24 hours if it finds no battery site. `TESLA_ENERGY_SITE_ID` lists Fleet sites and skips discovery
- **Grid Availability**: Each live-status read sets `isGridAvailable`. One site without the grid is an outage. The
  value changes back only when every site was read and reports the grid up
- **Other Commands On Request Only**: Apart from energy-level charging, the
  plugin issues no commands by itself. Charge limit, wake, and flash-lights are
  available through the Commander for callers acting on a person's request

**Entities Monitored:** None in Home Assistant. This plugin talks to Tesla
directly. It reads one state variable, `currentEnergyLevel`, for energy-level
charging, and writes one, `isGridAvailable`.

**Entities Published:** `sensor.tesla_fleet_powerwall_solar_power`, `sensor.tesla_fleet_powerwall_home_power`,
`sensor.tesla_fleet_powerwall_battery_power`, `sensor.tesla_fleet_powerwall_grid_power`, and
`sensor.tesla_fleet_powerwall_charge`, through the Home Assistant REST API. These five entities show aggregate readings.
With multiple sites, each site also gets `sensor.tesla_fleet_powerwall_<site_slug>_<metric>` for
`solar_power`, `home_power`, `battery_power`, `grid_power`, and `charge`. On the Fleet path, explicitly configured sites and sites
without usable names use `site_<id>` as the slug. Colliding Fleet names get a site ID suffix.
The local path publishes per-site entities only after it learns a usable site name.
Publishing is disabled in `READ_ONLY` mode.

**Endpoints:** `/api/tesla/login` starts authorization, `/api/tesla/callback`
completes it, `/api/shadow/tesla` shows what the plugin knows, and
`GET /api/tesla/energy/sites` lists the Powerwall systems and their site ids.

**No endpoint changes home state.** Setting a backup reserve is a capability on
the Manager, next to the vehicle Commander, and it is not reachable over HTTP.
This system decides its own behavior, so a reserve change belongs to an
automation rather than to a request from outside. `READ_ONLY=true` refuses the
change and logs what it would have sent.

**Powerwall control and Powerwall data.** Reserve changes are the one Powerwall
operation with no local path: the gateway API on the LAN is read-only, so commands
must go through Tesla's cloud. Local live-status reads use pypowerwall proxies on
the LAN and incur no Fleet API charges.

Energy commands need no signing and no virtual key, unlike vehicle commands, but they do
need a token carrying `energy_cmds`. Scopes are fixed at token issue, so adding energy
support to an already-authorized deployment requires re-running `/api/tesla/login`.

**Cost note:** Tesla bills per request against a small monthly credit, so the
poll interval (`TESLA_POLL_MINUTES`, default 5) is a recurring charge. Shadow
state reports the running request and command counts.

**Configuration:** environment only — `TESLA_CLIENT_ID`, `TESLA_CLIENT_SECRET`,
`TESLA_DOMAIN`, `TESLA_REDIRECT_URI`, `TESLA_PRIVATE_KEY`, `TESLA_TOKEN_STORE`,
`TESLA_VIN`, and `TESLA_POLL_MINUTES`. The optional polling override
`TESLA_ENERGY_SITE_ID` accepts one ID or a comma-separated list and bypasses discovery.
Backup reserve callers supply one site ID per call. Look up IDs with
`GET /api/tesla/energy/sites`, which costs one billed request.

### 18. Picos Plugin ✅

**Responsibilities:**
- Listen for `lutron_caseta_button_event` events from Lutron Pico remotes (they have no Home Assistant entities)
- Step the brightness of a group of lights up or down on each press
- Record the last event and the last press per target in shadow state

**Key Automations:**
- **Up press**: lights off → `on_pct` (30%). Lights on → `+step_pct`, capped at 100%
- **Down press**: lights at or below `off_at_or_below_pct` → off. Otherwise `-step_pct`
- **Reference light**: the first light of a target decides the next level. The other lights follow it

- **wakes_house** (target): an up-press that turns the target on from off while someone is asleep sets `isEarlyWakeActive`
- **path_lights** (button): an up-press while the house is asleep turns on dim, warm path lights that are off; a down-press to off or `off_after` turns them off

**Config File:** `configs/pico_config.yaml`. Behavior: [PICO_BUTTONS.md](../flows/PICO_BUTTONS.md)

### 19. Early Wake Plugin ✅

**Responsibilities:**
- Learn the app's Home Assistant user (`auth/current_user`) at startup
- Watch the wake lights; a manual off → on while `isAnyoneAsleep` sets `isEarlyWakeActive`
- Clear `isEarlyWakeActive` on a normal wake (`isAnyoneAsleep` true → false)

**Key Automations:**
- **Manual detection**: the change's context has no `parent_id` and a `user_id` that is not the app's. No context, or an unknown app user, never counts. An otherwise eligible group report with no user ID counts only if at least one currently lit member passes the same context checks. If no lit member qualifies, the plugin ignores the group report.
- **Latch**: `isEarlyWakeActive` activates the wake sequence latch, so `isAnyoneHomeAndAwake` is true while `isMasterAsleep` stays true

**Config File:** `configs/early_wake_config.yaml`. Behavior: [EARLY_WAKE.md](../flows/EARLY_WAKE.md)

---

## Data Flow

### Startup Sequence

```
1. Main Application Start
   ↓
2. Initialize Logger (zap)
   ↓
3. Load Configuration Files (YAML)
   ↓
4. Connect to Home Assistant (WebSocket)
   ↓
5. Initialize State Manager
   ↓
6. Sync State from HA (read all 49 synchronized state variables)
   ↓
7. Load and Initialize Plugins
   ↓
8. Start Plugins (begin subscriptions)
   ↓
9. System Ready - Begin Event Processing
```

### State Change Propagation

```
┌──────────────────┐
│  Home Assistant  │
│  Input Helper    │
│  Value Changes   │
└────────┬─────────┘
         │
         │ WebSocket Event
         ↓
┌────────────────────┐
│   HA Client        │
│  Event Listener    │
└────────┬───────────┘
         │
         │ Internal Callback
         ↓
┌────────────────────┐
│  State Manager     │
│  Update Cache      │
└────────┬───────────┘
         │
         │ Notify Subscribers
         ↓
┌────────────────────┐
│  Plugins           │
│  Event Handlers    │
│  Business Logic    │
└────────┬───────────┘
         │
         │ Actions (call HA services, update state)
         ↓
┌────────────────────┐
│   HA Client        │
│  Service Calls     │
└────────┬───────────┘
         │
         │ API Calls
         ↓
┌────────────────────┐
│  Home Assistant    │
│  Execute Action    │
└────────────────────┘
```

---

## State Synchronization

### Synchronization Strategy

**Bidirectional Sync:**
- **HA → Golang**: WebSocket events update in-memory cache immediately
- **Golang → HA**: All state changes written to HA input helpers via service calls

**Conflict Resolution:**
- Home Assistant is always the source of truth
- On startup, Golang loads all state from HA
- In case of sync failures, Golang retries with exponential backoff

### Computed State Registry

The system includes a **ComputedStateRegistry** for managing derived state variables that are automatically computed from other state variables. This provides centralized dependency tracking and automatic recomputation when inputs change.

**Registered Computed States:**

| Variable | Formula | Dependencies |
|----------|---------|--------------|
| `isAnyOwnerHome` | `isNickHome OR isCarolineHome` | isNickHome, isCarolineHome |
| `isAnyoneHome` | `isAnyOwnerHome OR isAssistantHere` (departure debounced 5 min) | isAnyOwnerHome, isAssistantHere |
| `isAnyoneAsleep` | `isMasterAsleep OR isGuestAsleep` | isMasterAsleep, isGuestAsleep |
| `isEveryoneAsleep` | `isMasterAsleep AND isGuestAsleep` | isMasterAsleep, isGuestAsleep |
| `isAnyoneHomeAndAwake` | `(isAnyoneHome && !isEveryoneAsleep) \|\| isAssistantHere \|\| wakeSequenceLatch` (the house sleeps only when everyone, guest included, is asleep) | isAnyoneHome, isEveryoneAsleep, isAssistantHere, isWakeSequenceActive, isEarlyWakeActive |
| `solarProductionEnergyLevel` | Solar level from thresholds | thisHourSolarGeneration, remainingSolarGeneration |
| `currentEnergyLevel` | Combined battery + solar level | batteryEnergyLevel, solarProductionEnergyLevel |

**Key Features:**
- **Dependency-triggered updates**: Automatically recomputes when any dependency changes
- **Topological sorting**: Ensures correct initialization order (Level 1 before Level 2)
- **Wake sequence latch**: Special handling for morning wake-up scenarios
- **Callbacks**: Optional callbacks for shadow state updates when values change

**Architecture Decision: Plugin-computed vs Registry-computed:**

Some computed states remain in their plugins rather than the registry:

| State Variable | Location | Reason |
|---------------|----------|--------|
| `batteryEnergyLevel` | Energy plugin | Depends on sensor data (not state variables) |
| `dayPhase`, `sunevent` | DayPhase plugin | Time-based periodic computation, not dependency-triggered |

---

## Configuration Management

### Configuration Files

The system reuses existing YAML configuration files:

| Config File | Purpose |
|-------------|---------|
| `music_config.yaml` | Music modes, Spotify URIs, volumes, participants |
| `hue_config.yaml` | Lighting scenes, room mappings |
| `schedule_config.yaml` | Time-based schedules, wakeup times |
| `energy_config.yaml` | Energy level thresholds |
| `sensor_config.yaml` | Zigbee sensor thresholds and alert settings |
| `ev_charger_config.yaml` | Optional EV charger switch and safety sensors (evcharger and loadshedding plugins) |

---

## Project Structure

```
homeautomation-go/
├── cmd/
│   ├── main.go                      # ✅ Entry point
│   └── housemap-render/             # ✅ Draws a house map as SVG or an HTML review page
├── internal/
│   ├── ha/                          # ✅ Home Assistant WebSocket client
│   │   ├── client.go                # ✅ Main client (with writeMu fix)
│   │   ├── client_test.go           # ✅ Comprehensive tests
│   │   ├── types.go                 # ✅ HA message types
│   │   └── mock.go                  # ✅ Mock client for testing
│   ├── state/                       # ✅ State Manager
│   │   ├── manager.go               # ✅ State manager implementation
│   │   ├── manager_test.go          # ✅ Unit tests
│   │   └── variables.go             # ✅ 54 state variable definitions
│   ├── alert/                       # ✅ Unified alert dispatcher (ntfy + TTS)
│   │   ├── alert.go                 # ✅ Alerter interface and Manager implementation
│   │   ├── alert_test.go            # ✅ Unit tests
│   │   └── mock.go                  # ✅ MockAlerter for unit tests
│   ├── debounce/                    # ✅ Shared UnavailableDebouncer — debounces transient unavailable/unknown HA states
│   │   ├── unavailable.go           # ✅ UnavailableDebouncer implementation
│   │   └── unavailable_test.go      # ✅ Unit tests
│   ├── housemap/                    # ✅ House map: geometry, checks, rendering (see HOUSE_MAP.md)
│   ├── notify/                      # ✅ Shared verbal (TTS) notifier
│   │   ├── notify.go                # ✅ Notifier implementation (Kokoro TTS + media_player.play_media announce:true)
│   │   ├── config.go                # ✅ Config loader (notification_config.yaml)
│   │   └── mock.go                  # ✅ MockNotifier for unit tests
│   ├── tts/                         # ✅ Kokoro TTS client + local MP3 file server
│   │   ├── client.go                # ✅ Kokoro HTTP client (OpenAI-compatible /audio/speech)
│   │   ├── server.go                # ✅ LAN HTTP server — serves MP3s to Sonos speakers
│   │   ├── synthesizer.go           # ✅ Synthesizer interface + Service wiring
│   │   └── mock.go                  # ✅ MockSynthesizer for unit tests
│   └── plugins/                     # ✅ Automation plugins (17 total)
│       ├── statetracking/           # ✅ State Tracking plugin
│       ├── dayphase/                # ✅ Day Phase plugin
│       ├── energy/                  # ✅ Energy State plugin
│       ├── lighting/                # ✅ Lighting Control plugin
│       ├── music/                   # ✅ Music Management plugin
│       ├── sleephygiene/            # ✅ Sleep Hygiene plugin
│       ├── tv/                      # ✅ TV Monitoring plugin
│       ├── environmental/           # ✅ Environmental plugin (humidity, water leak, freeze watch; leak alerts repeat every 15 min while wet; windows-open reminder every 4 h)
│       ├── security/                # ✅ Security plugin
│       ├── sensorhealth/            # ✅ Sensor Health plugin (battery, node status, temp lockup)
│       ├── infrastructure/          # ✅ Infrastructure plugin (septic, thermostat monitoring)
│       ├── waterflow/               # ✅ Water Flow plugin (pipe break detection)
│       ├── loadshedding/            # ✅ Load Shedding plugin
│       ├── sexmode/                 # ✅ Sex Mode plugin
│       ├── christmas/               # ✅ Christmas plugin
│       ├── reset/                   # ✅ Reset Coordinator
│       ├── integrationwatchdog/     # ✅ Integration Watchdog plugin
│       ├── picos/                   # ✅ Picos plugin (Lutron Pico buttons)
│       ├── earlywake/               # ✅ Early Wake plugin (common areas wake while a bedroom sleeps)
│       └── roompresence/            # ✅ Room presence from Frigate (see ROOM_PRESENCE.md)
├── test/
│   └── integration/                 # ✅ Integration test suite
├── Dockerfile                       # ✅ Production container
├── docker-compose.yml               # ✅ Development environment
├── go.mod                           # ✅ Go module definition
└── README.md                        # ✅ User guide
```

---

## Implementation Checklist

### Phase 1-5: MVP ✅ COMPLETE

- ✅ Project setup with Go modules
- ✅ Home Assistant WebSocket client
- ✅ State Manager with 54 variables
- ✅ Demo application
- ✅ Comprehensive test suite
- ✅ Integration tests with mock HA server
- ✅ Docker support

### Phase 6: Plugin Implementation ✅ COMPLETE

- ✅ State Tracking plugin
- ✅ Day Phase plugin
- ✅ Energy State plugin
- ✅ Lighting Control plugin
- ✅ Music Management plugin
- ✅ Sleep Hygiene plugin
- ✅ TV Monitoring plugin
- ✅ Environmental plugin (humidity, water leak; a wet leak sensor re-alerts every 15 minutes until it reads anything but "on"; a temperature sensor on a device labelled `freeze_watch` sends an urgent alert below 33°F, repeats hourly, and sends a recovery notice at 36°F or above).
  While `input_boolean.hvac_windows_open` stays on, the plugin reminds every 4 hours of on-time, counted from its `last_changed`. Read-only mode records due reminders in shadow state without sending. Otherwise, configured push is attempted without sleep suppression, and speech follows the shared deferable announcement rules, which can allow speech on eligible non-bedroom speakers during early wake.
- ✅ Security plugin
- ✅ Sensor Health plugin (battery, node status, temp lockup)
- ✅ Infrastructure plugin (septic system, thermostat monitoring)
- ✅ Water Flow plugin (pipe break detection)
- ✅ Load Shedding plugin
- ✅ Sex Mode plugin
- ✅ Christmas plugin
- ✅ Reset Coordinator

### Success Criteria for MVP ✅ ACHIEVED

1. ✅ All 49 Home Assistant-backed variables sync from HA to Golang on startup
2. ✅ State changes in HA reflected in Golang cache within 1 second
3. ✅ State changes in Golang written to HA successfully
4. ✅ WebSocket reconnection works with exponential backoff
5. ✅ All unit tests pass with >65% coverage
6. ✅ Thread-safe concurrent access verified (5,000+ operations tested)
7. ✅ Integration test suite validates correctness
8. ✅ Critical concurrency bugs fixed
9. ✅ Docker deployment ready

---

## Code Templates & Examples

### HA WebSocket Authentication Flow
```
1. Connect WebSocket to ws://homeassistant.local:8123/api/websocket
2. Receive: {"type": "auth_required"}
3. Send: {"type": "auth", "access_token": "YOUR_TOKEN"}
4. Receive: {"type": "auth_ok", "ha_version": "..."}
5. Now authenticated - can send commands
```

### HA Message Examples
```json
// Get state
{"id": 1, "type": "get_states"}

// Subscribe to events
{"id": 2, "type": "subscribe_events", "event_type": "state_changed"}

// Call service
{
  "id": 3,
  "type": "call_service",
  "domain": "input_boolean",
  "service": "turn_on",
  "service_data": {"entity_id": "input_boolean.nick_home"}
}
```

---

## Production Roadmap

### Phase 7: Production Preparation (NEXT)

1. **Parallel Testing with Node-RED**
   - Run both systems side-by-side in READ_ONLY mode
   - Compare state synchronization behavior
   - Validate identical state tracking

2. **Performance Validation**
   - Long-running stability test (24+ hours)
   - Memory leak detection
   - Connection resilience testing

### Phase 8+: Full Production

3. **Complete Plugin Implementation**
   - Port remaining plugins from Node-RED
   - Add comprehensive tests

4. **Switch to Read-Write Mode**
   - Remove READ_ONLY restriction
   - Enable full state management
   - Deploy as primary automation system

5. **Deprecate Node-RED**
   - After validation period
   - Full cutover to Golang implementation

---

## HomeKit Integration

### Current Node-RED HomeKit Accessories (14 total)

The existing Node-RED implementation exposes 14 HomeKit accessories via NRCHKB:
- State Tracking: Masters Asleep, Guest Asleep, Have Guests
- Lighting: Bright, Christmas Tree
- Music: Airplay, Sex, Volume Restore
- Vacuum: Clean Kitchen, Clean Floors, Clean Entryway, Clean Master Bath, Clean Cat Area
- Configuration: Reset

### Migration Strategy

**Recommendation:** Use Home Assistant's native HomeKit integration instead of implementing a HomeKit bridge in Golang.

**Rationale:**
- Architectural consistency (everything through HA)
- Proven reliability of HA HomeKit integration
- Simpler implementation (no HAP protocol needed)

**Implementation:**
1. Create corresponding HA entities (`input_boolean`, `input_button`)
2. Configure HA HomeKit integration to expose these entities
3. Golang plugins subscribe to entity changes and trigger actions

**Reset buttons.** Three HomeKit buttons start a reset. Each is an `input_boolean` that clears itself:

| Button | State variable | Effect |
|--------|----------------|--------|
| Reset | `reset` | Calls `Reset()` on every plugin (reset coordinator) |
| Lighting Reset | `lightingReset` | Clears Dark but awake and Bright mode, then re-applies scenes for the current day phase |
| Audio Reset | `audioReset` | Music plugin only: stops music and re-resolves it for the current mode |

---

## Resources and References

### Internal Documentation

- **[docs/human/VISUAL_ARCHITECTURE.md](../human/VISUAL_ARCHITECTURE.md)** - Mermaid diagrams
- **[docs/reference/SHADOW_STATE.md](../reference/SHADOW_STATE.md)** - Shadow state pattern
- **[docs/reference/PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md)** - Plugin interfaces
- **[docs/reference/migration_mapping.md](../reference/migration_mapping.md)** - State variable mapping
- **[docs/reference/CONCURRENCY_LESSONS.md](../reference/CONCURRENCY_LESSONS.md)** - Concurrency patterns
- **[homeautomation-go/README.md](../../homeautomation-go/README.md)** - User guide
- **[homeautomation-go/test/integration/README.md](../../homeautomation-go/test/integration/README.md)** - Integration tests

### External Documentation

- [Go Documentation](https://go.dev/doc/)
- [Home Assistant WebSocket API](https://developers.home-assistant.io/docs/api/websocket)
- [gorilla/websocket](https://pkg.go.dev/github.com/gorilla/websocket)
- [zap Logger](https://pkg.go.dev/go.uber.org/zap)

### Node-RED Reference (Archived)

- **Flow Configuration:** `docs/archive/flows.json` (archived for historical reference)

---

**Status:** PRODUCTION - Go implementation is the primary automation system
