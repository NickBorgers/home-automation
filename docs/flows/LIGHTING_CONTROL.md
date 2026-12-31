# Lighting Control Flow

This document describes the lighting automation flow, which manages whole-home lighting based on day phase, presence, and sleep state.

## Overview

The lighting plugin provides intelligent lighting control by:
1. Calculating scenes based on day phase and context
2. Respecting manual overrides (rooms with active lux control) and protecting special modes
3. Managing transitions for natural light progression
4. Supporting special scenarios (wake-up, away mode)

## Cross-plugin light holds

Plugins can protect a time-limited lighting decision through the shared `pkg/lighthold` hub. When any
hold is active, the lighting plugin resolves a room area to its light entities and excludes held entities
from `light.turn_off`; other lights in the room still turn off normally. Holds are scoped by entity and
owner and must always have an end time. Expired holds are ignored, and the plugin that created a hold
decides what to do when it ends.

If a plugin turns on a light that can belong to a lighting room's Home Assistant area, it must hold that
entity for as long as it needs the light to remain on. With no active holds, lighting keeps the existing
area-based service call unchanged.

A light group (for example a Hue room) turns off every light in it. So when a group in the turn-off list
contains a held light, lighting turns off the group's other members one by one instead of the group.
Lighting finds a group's members in its `entity_id` state attribute.

## Lighting Scene Selection

```mermaid
flowchart TD
    subgraph Triggers["State Change Triggers"]
        dayPhase["dayPhase changed"]
        sunevent["sunevent changed"]
        isAnyoneHome["isAnyoneHome changed"]
        isMasterAsleep["isMasterAsleep changed"]
    end

    subgraph Priority["Priority Checks (in order)"]
        checkWake{"isWakeSequenceActive?"}
        checkHome{"isAnyoneHome?"}
        checkSleep{"isMasterAsleep?"}
        applyScene["Apply scene for dayPhase"]
    end

    subgraph Actions["Lighting Actions"]
        protect["Protect bedroom lights<br/>(wake sequence)"]
        awayMode["Turn off lights<br/>or away lighting"]
        nightScene["Night/sleep scene<br/>(dim master)"]
        normalScene["Apply normal scene"]
    end

    dayPhase --> checkWake
    sunevent --> checkWake
    isAnyoneHome --> checkWake
    isMasterAsleep --> checkWake

    checkWake -->|Yes| protect
    checkWake -->|No| checkHome
    checkHome -->|No| awayMode
    checkHome -->|Yes| checkSleep
    checkSleep -->|Yes| nightScene
    checkSleep -->|No| applyScene
    applyScene --> normalScene

    style protect fill:#f39c12,color:#fff
    style awayMode fill:#95a5a6,color:#fff
    style nightScene fill:#1a1a2e,color:#fff
    style normalScene fill:#3498db,color:#fff
```

## Day Phase to Scene Mapping

Each day phase corresponds to a pre-configured lighting scene:

```mermaid
flowchart TD
    subgraph DayPhase["Day Phase Input"]
        morning["morning"]
        day["day"]
        sunset["sunset"]
        dusk["dusk"]
        winddown["winddown"]
        night["night"]
    end

    subgraph Context["Context Modifiers"]
        sunEvent{"sunevent<br/>recent?"}
        energy{"currentEnergyLevel<br/>is red?"}
    end

    subgraph Scenes["Lighting Scenes"]
        S_morning["Morning Scene<br/>(bright, cool white)"]
        S_day["Day Scene<br/>(natural light)"]
        S_sunset["Sunset Scene<br/>(warm transition)"]
        S_dusk["Dusk Scene<br/>(dim warm)"]
        S_winddown["Winddown Scene<br/>(very dim, warm)"]
        S_night["Night Scene<br/>(minimal/off)"]
    end

    morning --> S_morning
    day --> sunEvent
    sunEvent -->|sunrise| S_morning
    sunEvent -->|other| S_day

    sunset --> S_sunset
    dusk --> S_dusk
    winddown --> S_winddown
    night --> S_night

    style S_morning fill:#ffd93d,color:#000
    style S_day fill:#fff5cc,color:#000
    style S_sunset fill:#ff8c42,color:#fff
    style S_dusk fill:#6c5ce7,color:#fff
    style S_winddown fill:#a855f7,color:#fff
    style S_night fill:#1a1a2e,color:#fff
```

### Scene Details

| Day Phase | Scene | Brightness | Color Temp | Notes |
|-----------|-------|------------|------------|-------|
| morning | Morning | 100% | 4000K (cool) | Energizing wake-up light |
| day | Day | 80-100% | 4500K (natural) | Full daylight simulation |
| sunset | Sunset | 60-80% | 3000K (warm) | Golden hour transition |
| dusk | Dusk | 40-60% | 2700K (warm) | Evening relaxation |
| winddown | Winddown | 20-40% | 2200K (candle) | Pre-sleep dimming |
| night | Night | 1-10% | 2000K (dim red) | Minimal for navigation |

### Phase change during startup

The day phase plugin starts before lighting. If a phase boundary passed while the app was down, the day
phase plugin sets the new phase before lighting subscribes. Lighting therefore compares `dayPhase` and
`sunevent` with the values Home Assistant held when the app connected. If either differs, lighting applies
the current phase's scenes once. If neither differs, lighting does not touch scenes at startup, so a deploy
does not undo manual light changes.

## Light Group Management

Lights are organized into zones with different behaviors:

```mermaid
flowchart TD
    subgraph Zones["Light Zones"]
        living["Living Areas<br/>(living room, kitchen, dining)"]
        master["Primary Suite<br/>(bedroom, bathroom)"]
        guest["Guest Areas<br/>(guest room, office)"]
        exterior["Exterior<br/>(porch, garage)"]
    end

    subgraph Behaviors["Zone Behaviors"]
        livingBehavior["Follow day phase<br/>Always respond to scene changes"]
        masterBehavior["Sleep-aware<br/>Protected during wake sequence"]
        guestBehavior["Independent<br/>Less aggressive automation"]
        exteriorBehavior["Presence-triggered<br/>Only active when isDarkOutside = true"]
    end

    living --> livingBehavior
    master --> masterBehavior
    guest --> guestBehavior
    exterior --> exteriorBehavior

    style masterBehavior fill:#f39c12,color:#fff
    style exteriorBehavior fill:#27ae60,color:#fff
```

## Wake Sequence Protection

During the wake-up sequence, bedroom lights are protected from normal lighting automation:

```mermaid
sequenceDiagram
    participant SH as Sleep Hygiene
    participant LM as Lighting Plugin
    participant HA as Home Assistant

    Note over SH: Eight Sleep alarm triggers

    SH->>SH: Set isWakeSequenceActive = true

    SH->>HA: Turn on bedroom lights<br/>(25-min fade to 100%)

    Note over LM: Day phase changes during fade

    LM->>LM: Check isWakeSequenceActive
    LM-->>LM: Skip bedroom lights<br/>(protected)

    SH->>SH: Set isWakeSequenceActive = false<br/>(when person wakes)

    Note over LM: Bedroom lights now<br/>follow normal automation
```

## Manual Override Holds

Rooms with `lux_control.mode: active` hold after a manual change. Rooms without lux control, and rooms in `log_only` mode, have no hold. See [LUX_LIGHTING.md](./LUX_LIGHTING.md).

The plugin remembers the last brightness and kelvin it sent to the room's cans and strips. A report from Home Assistant that differs from that command, after the command's transition ends, counts as a manual change. A manual change to a strip normally holds the whole room. During `night`, followers listed in `all_night_lights` [cannot start a hold](./LUX_LIGHTING.md#follower-manual-holds).

Each room stores its hold in `input_boolean.lux_hold_<room>`, so a hold survives a restart. Turning that helper off in Home Assistant releases the hold. See [LUX_LIGHTING.md](./LUX_LIGHTING.md#the-hold-survives-a-restart).

```mermaid
flowchart TD
    report["HA reports cans state"] --> window{"Inside the command's<br/>transition window?"}
    window -->|Yes| ignore["Ignore"]
    window -->|No| owned{"Room 'on'?<br/>(not TV / sleep)"}
    owned -->|No| ignore
    owned -->|Yes| compare{"Differs from last command?<br/>(5% brightness, 150 K)"}
    compare -->|No| ignore
    compare -->|Yes| held["Room held"]

    held --> keep["Lux loop and scene recalls<br/>leave the room alone"]

    cycle["Room turns off, then on"] --> clear["Hold cleared"]
    asleep["Everyone asleep"] --> clear
    away["Nobody home"] --> clear
    reset["Reset or Lighting Reset runs"] --> clear
    reset --> partial{"Active lux target on and<br/>a group member reports off?"}
    partial -->|Yes| restore["Fade the group to the computed level"]
    helper["Hold helper turned off in HA"] --> clear

    style held fill:#f39c12,color:#fff
    style keep fill:#e74c3c,color:#fff
```

A day phase or sun event change does **not** clear the hold.

## Transition Timing

Light transitions use appropriate timing for natural progression:

| Transition Type | Duration | Use Case |
|-----------------|----------|----------|
| Immediate | 0s | Emergency/security |
| Quick | 2s | Manual toggles |
| Normal | 60s | Phase transitions |
| Slow | 300s (5 min) | Sunset/dusk |
| Wake | 1500s (25 min) | Morning wake-up |

```mermaid
flowchart LR
    subgraph WakeFade["Wake-Up Fade"]
        start["1% brightness<br/>2000K warm"]
        mid["50% brightness<br/>2500K"]
        end_["100% brightness<br/>3000K cool"]
    end

    start -->|12.5 min| mid
    mid -->|12.5 min| end_

    style start fill:#1a1a2e,color:#fff
    style mid fill:#ff8c42,color:#fff
    style end_ fill:#ffd93d,color:#000
```

## Scene Activation Reliability

The lighting plugin protects against two Hue Bridge interaction quirks that
manifest when a person arrives home from an "away" state:

### Per-room debounce of evaluations

Arrival flips several presence variables in a sub-second burst — `isNickHome`,
`isAnyOwnerHome`, `isAnyoneHome`, `didOwnerJustReturnHome`,
`isAnyoneHomeAndAwake`. Each one triggers a room re-evaluation. Without
coalescing, the lighting plugin fires the same `scene.turn_on` several times
back-to-back, which destabilizes Hue scenes with `auto_dynamic: true`.

`evaluateAndActivateRoom` debounces per-room: subsequent calls within
`defaultLightingDebounceDelay` (300ms) reset the timer and accumulate the
trigger names. When the timer fires, a single evaluation runs against the
most recent state, with a `debounced:...` trigger string for log
observability. This mirrors the music plugin's zone-resolution debounce.

### Two-step recall for dynamic scenes

Rooms with `has_dynamics: true` in `hue_config.yaml` (e.g. Primary Suite)
use Hue scenes whose `auto_dynamic` flag is on — the bridge runs an animated
palette autonomously after recall. The bridge can fail to start the palette
on bulbs that were off pre-recall (still mid-transition from the on
command), leaving each bulb reverted to off at staggered times.

`activateScene` works around this by issuing two Hue integration calls:

1. `hue.activate_scene` with `dynamic: false` — static recall; bulbs settle at the
   scene's base colors and brightness.
2. After `twoStepRecallGap` (500ms), `hue.activate_scene` with `dynamic: true` —
   palette starts from a stable known state.

If the first Hue-specific call fails, the plugin falls back to a basic
`scene.turn_on` without Hue-only dynamic options so the room still receives
the requested scene.

The dynamic phase fires asynchronously via a timer callback. If the
room-scoped context is cancelled during the gap (a newer evaluation came
in), the dynamic phase is skipped.

Rooms without `has_dynamics` make a single recall, with no `dynamic` key,
deferring to the scene's own configuration.

The 2026-05-25 production incident — three rapid scene recalls during
arrival, dynamic palette failure, bedroom lights going off, statetracking
incorrectly marking the occupants as asleep — drove both protections.

### Pre-activation entity check

Home Assistant accepts a service call for a scene entity that does not exist
and returns no error. Before it recalls a scene, the plugin therefore reads
the scene entity's state:

- Missing entity, or state `unavailable`: the plugin logs a warning
  (`Failed to activate scene: scene entity does not exist` or `... is
  unavailable`) with the room, scene, entity ID and trigger. It makes no
  service call, does not log success, skips the room's companions, and
  records an `activate_scene_failed` action in the room's shadow state
  (visible at `/api/shadow/lighting`). The same check covers the single-step
  recall and the `has_dynamics` two-step recall.
- Lookup fails for another reason (for example Home Assistant is
  unreachable): the plugin logs a warning and activates as before, so a
  flaky lookup cannot keep the lights off. The service call reports its own
  error.
- In `READ_ONLY` mode the plugin only logs a warning that the scene is
  missing. The shadow action stays `activate_scene` ("would activate").

### Companion scenes

A room can list extra scenes in `companion_scenes` in `hue_config.yaml`. They
are activated right after the room's main scene, for the same day phase. Home
Assistant cannot nest scenes, so the plugin calls each one itself.

Each entry is a scene base name. Its entity ID is
`scene.` + snake_case(entry + " " + dayPhase). For example, an entry
`"Kitchen Under Cabinet"` in the `morning` phase would activate
`scene.kitchen_under_cabinet_morning` after the room's main scene.
No room in `hue_config.yaml` lists a companion now. The Kitchen did, but its under-cabinet strip (`light.kitchen_main_lights`) now follows the ceiling cans as a lux-control follower light (see `LUX_LIGHTING.md`), and the six `scene.kitchen_under_cabinet_*` scenes stay unused in Home Assistant. The Kitchen and Pantry recall no scene at all. The Front Foyer and Front Room chandeliers (brightness only, on when someone is home and awake) also recall no scene.

- Companions run only after the main scene succeeded. This includes the
  `has_dynamics` static phase and its `scene.turn_on` fallback; they do not
  wait for the dynamic phase.
- They use `scene.turn_on` with the same `transition` as the main scene,
  including the presence-trigger cap.
- A companion whose scene entity is missing or unavailable in Home Assistant
  is detected before the service call and skipped with a warning. A companion
  whose service call itself fails is also logged at warn level and skipped.
  In both cases later companions still run, and the main scene is never
  undone. A cancelled context stops the loop quietly.
- In `READ_ONLY` mode each companion is only logged ("Would activate").
- Shadow state: the room's single `activate_scene` action reason lists the
  companions that were activated (`... + companions: scene.x_morning`).
  The `has_dynamics` path logs them but does not list them, because the
  dynamic phase records that action.

## Brightness Tracking

The optional top-level `brightness_tracking` block in `hue_config.yaml` names one source light and one
target light. The names here are made-up examples:

```yaml
brightness_tracking:
  source_entity: light.example_cans
  target_entity: light.example_nook
```

The target copies the brightness and power state that Home Assistant reports for the source, with a
5 second transition. It does not copy color. Use it for a light that must match the source whoever sets
it: the lux curve, a scene, Bright mode or a person. A lux `follower_lights` entry copies only the
plugin's own commands, so it stays at its last level while a room's Christmas scene owns the room.

- A source report that keeps the same brightness sends nothing. A hand change to the target lasts until
  the source brightness changes.
- When the target turns on while the source is on, the target takes the source brightness.
- A hand change to the target does not hold the room.
- A target that is also in `all_night_lights` keeps its night level during the night phase. Tracking
  resumes when night ends. Dawn does not reapply tracking to other targets.
- Startup and the lighting reset apply the source state again.
- An unavailable source sends nothing.

The config rejects a target that a room names as `turn_off_entity_id`. It also rejects lux cans, lux
followers, away night lights, color mix lights and the color tracking target.
Keep the tracking target out of groups and areas that rooms use for shutoff. Keep it out of scenes
that would also control it. The config does not check group, area or scene membership.

The lighting shadow output `brightnessTracking` reports the entities and `lastApplied` (0 means off).

## Living-to-Back-Hall Color Tracking

The optional top-level `color_tracking` block in `hue_config.yaml` names one source light, one target
light, and an optional `kelvin_adjustment`. The checked-in configuration tracks the Living cans to
only the Back Hall bottom with a -1000 K adjustment. This color-tracking rule leaves the Back Hall top available
for independent control.

While the source is on, the lighting plugin caches its active color. Home Assistant's `color_mode`
selects `color_temp_kelvin`, `xy_color`, or `hs_color`; when `color_mode` is absent, the precedence is
color temperature, then XY, then HS. Only that one color field is sent in a `light.turn_on` call, so
brightness is preserved. Null color attributes reported after the source turns off do not replace the
cache. For color-temperature updates, the adjustment is clamped to the target light's reported
`min_color_temp_kelvin` and `max_color_temp_kelvin` attributes. If either capability attribute is
unavailable, no assumed device limit is substituted; the positive adjusted value is sent and Home
Assistant remains the capability authority. XY and HS colors are copied without a Kelvin adjustment.

The cached color is applied when the target changes from off to on and whenever the source color
changes while the target is already on. Source power changes never control target power. A manual
target color adjustment is therefore left alone until the next source color change or target
off-to-on transition. If no valid source color has been observed, activation is a no-op.

The lighting shadow output `colorTracking` reports the configured entities, `cachedColor`, and
`lastApplied` color for diagnosis.

## Away Mode Lighting

When no one is home, lighting enters away mode:

```mermaid
flowchart TD
    subgraph AwayDetection["Away Detection"]
        noHome["isAnyoneHome = false"]
        checkTime{"Time of day?"}
    end

    subgraph DayBehavior["Daytime"]
        allOff["All lights off<br/>(save energy)"]
    end

    subgraph NightBehavior["Nighttime"]
        randomLights["Random lights on/off<br/>(simulate occupancy)"]
        porchOn["Exterior lights on<br/>(security)"]
    end

    noHome --> checkTime
    checkTime -->|Day| allOff
    checkTime -->|Night| randomLights
    checkTime -->|Night| porchOn

    style allOff fill:#95a5a6,color:#fff
    style randomLights fill:#3498db,color:#fff
    style porchOn fill:#27ae60,color:#fff
```

### Away night light

A room can keep a few lights on at a very low level, instead of off, while nobody is home and it is dark
outside. This gives just enough light to see shapes and movement in an empty, dark house. Configure it per
room in `hue_config.yaml`:

```yaml
rooms:
  - hue_group: Example Den        # made-up example
    hass_area_id: example_den
    conditions:
      - action: off
        variable: isAnyoneHomeAndAwake
        value: false
    away_night_light:
      lights: [light.example_can_a]
      brightness_pct: 1           # 1-100
      kelvin: 3000                # optional; 0 or omitted sends no color temperature
```

How it works:

- The night light is active only while `isAnyoneHome` is false and `isDarkOutside` is true. Someone home and
  asleep does not count as away.
- It acts only when the room's conditions turn the room off. When the room turns off, every other light in
  the room turns off as usual. The night lights are left out of the turn-off. Then lighting turns them on at
  `brightness_pct` and `kelvin`.
- The night lights are treated like held lights (see "Cross-plugin light holds"). A light group that
  contains a night light is turned off member by member. This applies to every room's turn-off, not only
  the room that lists the light, because a light can also sit in another room's area or light group.
- Changes to `isAnyoneHome` and `isDarkOutside` re-evaluate the room. When it gets light outside, or
  someone is home and the room turns off, the night lights turn off with the rest of the room. When someone
  comes home and the room turns on, the room's normal scene or lux control takes over the lights. So pick
  night lights that the room's "on" path controls, for example lights in the room's lux-controlled cans.

### Vacuum light

A room can turn on a few lights while the robot vacuum drives through it, or next to it, in the dark. Indoor
cameras without infrared see little in a dark room, and the robot's own headlight makes shadows that a detector
can take for a person. Configure it per room in `hue_config.yaml`:

```yaml
rooms:
  - hue_group: Example Den        # made-up example
    vacuum_light:
      areas: [den, nook]          # room presence areas: the room, and the areas next to it
      lights: [light.example_can_a]
      brightness_pct: 25          # 1-100
      kelvin: 3000                # optional; 0 or omitted sends no color temperature
```

How it works:

- The vacuum plugin writes the area the robot drives in to the local variable `robotVacuumArea`. Between two
  rooms the last area stays. It is empty when the robot is docked, or has stood still or been unreachable for a
  minute.
- The light is on while the robot is in one of `areas`, `isDarkOutside` is true, and the room's conditions turn
  the room off, for example because everybody is away or asleep. A room that is on, skipped or dark-but-awake is left alone.
- List the neighbors of the room in `areas`. The light is then on before the robot comes in, and it stays on, with
  no new command, while the robot moves between them.
- It takes only lights that are off, or that are on as the away night light. A light that someone turned on by hand
  before the robot came, or that another feature holds, is left alone. A light that someone brightens while it is
  the vacuum light still turns off when the robot leaves.
- When the robot leaves, only the lights it took turn off. A light in `away_night_light` goes back to that level.
- When the room turns on, the vacuum light releases the lights it took before normal lighting starts.
  Lights held by another feature stay untouched.
- A room turn-off leaves lights in use by the vacuum light alone while the robot is nearby.
- If the app restarts while the light is on, it takes the light for one that someone turned on by hand. The light
  stays on until a normal turn-off covers it or someone turns it off.
- Use a level that the cameras can see with. A very dim light can cause more false people than no light. Do not
  light a room where someone sleeps, and do not list an all-night light.

## All-Night Lights

`all_night_lights` maps individual light entities to their minimum usable Home Assistant `brightness`
(1–255). Use the lowest value that stays on for each device; some dimmers round low values down to off.
The night command sends brightness only. Keep these entities out of scenes and other automations that
would change their brightness during the `night` day phase.

```mermaid
flowchart TD
    start[Day phase changes or lighting starts] --> night{Day phase is night?}
    night -- yes --> minimum[Set night lights to their configured minimum]
    minimum --> protect[Exclude them from room turn-offs and lux follower commands]
    night -- Leaving night --> release[Turn off night lights and resume normal control]
```

The mode is independent of presence and sleep. Unlike an away night light, it also applies to rooms
that stay on. Outside `night`, a light configured as a lux follower again follows its room. The Pico
`path_only_at_night` option lets a sleeping-house path operate without changing its night-light target.

## Related Documentation

- [DAY_PHASE_MODES.md](./DAY_PHASE_MODES.md) - Day phase calculation and schedule configuration
- [SLEEP_HYGIENE.md](./SLEEP_HYGIENE.md) - Wake-up sequence that protects bedroom lights
- [ENERGY_MANAGEMENT.md](./ENERGY_MANAGEMENT.md) - Energy-aware lighting adjustments
- [PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md) - Plugin architecture
