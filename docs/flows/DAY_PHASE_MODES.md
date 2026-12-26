# Day Phase, Music Mode, and Lighting Scene Relationships

This document describes how the `dayPhase` state variable controls music playback and lighting scenes throughout the home automation system.

## Overview

The system uses a cascading relationship:

1. **Sun Events** (astronomical) - Calculated from solar position
2. **Day Phases** (schedule-adjusted) - Sun events modified by user schedule
3. **Music Modes** - Mapped from day phases with context
4. **Lighting Scenes** - Directly use day phase names

```mermaid
flowchart TB
    subgraph Astronomical["Astronomical Events (suncalc)"]
        dawn["dawn"]
        goldenHourEnd["goldenHourEnd"]
        goldenHour["goldenHour"]
        dusk["dusk"]
        night["night (astronomical)"]
    end

    subgraph SunEvents["Sun Events (simplified)"]
        SE_night["night"]
        SE_morning["morning"]
        SE_day["day"]
        SE_sunset["sunset"]
        SE_dusk["dusk"]
    end

    subgraph DayPhases["Day Phases (schedule-adjusted)"]
        DP_night["night"]
        DP_morning["morning"]
        DP_day["day"]
        DP_sunset["sunset"]
        DP_dusk["dusk"]
        DP_winddown["winddown"]
    end

    dawn --> SE_morning
    noon["noon (12:00)"] --> SE_day
    goldenHour --> SE_sunset
    dusk --> SE_dusk
    night --> SE_night

    SE_night --> DP_night
    SE_morning --> DP_morning
    SE_day --> DP_day
    SE_sunset --> DP_sunset
    SE_dusk --> DP_dusk
    SE_night --> DP_winddown

    style Astronomical fill:#1a1a2e
    style SunEvents fill:#16213e
    style DayPhases fill:#0f3460
```

**Sun times are for the local calendar day.** The calculator asks suncalc for local noon of the local date and refreshes its cache every 6 hours and whenever the local date changes. suncalc's own day rolls over at solar midnight (about 01:30 local), so asking with "now" gave yesterday's times between 00:00 and then, and the sun event flipped from `night` to `morning` at 00:04.

## Day Phase Cycle

The daily cycle of phases based on astronomical events and schedule configuration:

```mermaid
flowchart LR
    night["night<br/>(00:00-dawn)"]
    morning["morning<br/>(dawn-noon)"]
    day["day<br/>(noon-goldenHour)"]
    sunset["sunset<br/>(goldenHour-dusk)"]
    dusk["dusk<br/>(dusk-schedule.winddown)"]
    winddown["winddown<br/>(schedule.winddown-schedule.night)"]

    night --> morning
    morning --> day
    day --> sunset
    sunset --> dusk
    dusk --> winddown
    winddown --> night

    style night fill:#1a1a2e,color:#fff
    style morning fill:#ff6b6b,color:#fff
    style day fill:#ffd93d,color:#000
    style sunset fill:#ff8c42,color:#fff
    style dusk fill:#6c5ce7,color:#fff
    style winddown fill:#2d3436,color:#fff
```

## Day Phase to Music Mode Mapping

The music plugin maps day phases to music modes with additional context awareness:

```mermaid
flowchart TD
    subgraph DayPhase["Day Phase Input"]
        DP_morning["morning"]
        DP_day["day"]
        DP_sunset["sunset"]
        DP_dusk["dusk"]
        DP_winddown["winddown"]
        DP_night["night"]
    end

    subgraph Context["Context Checks"]
        wakeup{"Wake-up<br/>event?"}
        sunday{"Sunday?"}
        sleeping{"Sleep music<br/>already playing?"}
    end

    subgraph MusicMode["Music Mode Output"]
        MM_morning["morning<br/>(energetic instrumental)"]
        MM_day["day<br/>(upbeat/chill)"]
        MM_evening["evening<br/>(jazz/classical)"]
        MM_winddown["winddown<br/>(ambient/relaxing)"]
        MM_sleep["sleep<br/>(rain sounds)"]
    end

    DP_morning --> wakeup
    wakeup -->|Yes| sunday
    wakeup -->|No| MM_day
    sunday -->|Yes| MM_day
    sunday -->|No| MM_morning

    DP_day --> MM_day

    DP_sunset --> MM_evening
    DP_dusk --> MM_evening

    DP_winddown --> sleeping
    DP_night --> sleeping
    sleeping -->|Yes| MM_sleep
    sleeping -->|No| MM_winddown

    style MM_morning fill:#ff6b6b,color:#fff
    style MM_day fill:#ffd93d,color:#000
    style MM_evening fill:#ff8c42,color:#fff
    style MM_winddown fill:#6c5ce7,color:#fff
    style MM_sleep fill:#1a1a2e,color:#fff
```

### Manual Music Hold

Before applying a zone change, the music plugin checks the playback source on active zone leads. When it
finds a playing source that differs from the scheduled playlist, it holds automatic playback, grouping,
and volume changes until the primary sleep state becomes active or someone runs audio reset. The plugin
resolves the schedule again on release.

To restore holds after an app restart, create two Home Assistant helpers: the **Music Hold** Toggle
(`input_boolean.music_hold`, tracked as `isMusicHoldActive`) and the **Music Hold Speakers** Text helper
(`input_text.music_hold_speakers`, maximum length 255). Leave both initial values unset so Home
Assistant restores them after its own restart. Without the helpers, the hold still works in memory.

The plugin saves the names of the managed speakers before it sets the hold toggle. On release it
attempts to clear the toggle before it sends speaker commands or acknowledges Audio Reset. The
persistence attempt has a one-second budget, including response waits and retries. If the clear fails,
speaker control proceeds and the next resolution retries it. Editing the helpers by hand does not
start or release a hold. Use Audio Reset to release one.

After an app restart, a stored hold continues whatever the speakers are playing, even if the music is paused.
On release, the plugin uses the restored speaker scope to quiet previously managed speakers excluded
by the new schedule, even if the schedule changed during the hold. Startup requires a valid saved
scope. It clears the stored hold instead if primary sleep is active or its helper's last-change time is
more than one minute newer than the hold helper's. This timestamp check is a proxy for sleep during downtime.

When startup does not restore a hold and primary sleep is inactive, the plugin checks for manual playback
before it starts any zone. It holds when the lead speaker of a scheduled zone is playing a source that no configured mode could
have started, such as a Spotify Connect stream. Music from another configured mode does not start the hold,
because it may be left over from before the restart. If the plugin cannot fetch a playlist that it needs for
this check, it treats the playback as scheduled. Paused music does not start the hold. A Tidal playlist that
a listener chose does not start the hold at startup when a configured mode uses Tidal, because Sonos reports
the same track URI format for both sources.

```mermaid
flowchart TD
    Resolve["Resolve music zones"] --> Release{"Primary sleep or audio reset?"}
    Release -->|Yes| Resume["Attempt bounded clear, quiet excluded held speakers, and apply schedule"]
    Release -->|No| Held{"Music hold active in memory?"}
    Held -->|Yes| Preserve["Leave playback alone"]
    Held -->|No| Stored{"Startup with a stored hold not rejected by the sleep timestamp check?"}
    Stored -->|Yes| Scope{"Valid saved speaker scope?"}
    Scope -->|Yes| Preserve
    Scope -->|No| Override
    Stored -->|No| Override{"Manual source on an active lead, or on a scheduled lead at startup?"}
    Override -->|Yes| Enable["Enable music hold and attempt to save scope and toggle"]
    Enable --> Preserve
    Override -->|No| Schedule["Apply schedule"]
```

Detection uses the track URI reported by Sonos or Home Assistant. Sonos reports the same kind of track URI
for every Tidal playlist, so the URI alone cannot show a switch from the scheduled Tidal playlist to another
one. For Tidal, the plugin also compares the lead's queue (SoCo-CLI `list_queue`) with the queue it saved
after it loaded the scheduled playlist. The comparison ignores the current-track marker, which moves
as playback advances. The Sonos app replaces the queue when someone plays another playlist, so a
different queue starts the hold. If the plugin has no saved queue, or cannot read the queue,
it treats Tidal playback as scheduled. On startup, adopting existing Tidal playback records the
current queue as the baseline without confirming which playlist loaded it.

Entering the hold cancels retries of Home Assistant speaker commands and pending SoCo-CLI volume,
mute, shuffle, repeat, and follower grouping commands. Best-effort unjoin uses the hold context on
both transports, with a short Home Assistant timeout and a single SoCo-CLI attempt. SoCo-CLI
commands already sent may finish. A Tidal or M3U start via SoCo-CLI keeps the same context through queue clear,
playlist load, and playback start.
A Home Assistant command keeps the same cancellation context across the speaker refresh and retry,
so even a reset during the refresh cannot renew a pending command.

#### Known limits of the stored hold

Each of these needs a failed write, a restart in a short window, or a hand edit. A hold that startup
restores by mistake ends at the next primary sleep or audio reset.

- If storing a new hold fails, including when the speaker list exceeds the text helper's limit, startup
  cannot restore it from storage, but it can still detect manual playback and start a new hold.
- If the write that stores a release fails, and the app restarts before the next zone resolution writes it
  again, startup restores the released hold.
- A restart in the middle of a system-wide reset, before the music plugin's part of it runs, can restore
  the hold.
- A restart soon after someone changes the helper by hand uses the hand-set value.
- The plugin detects manual playback only when the schedule changes or the app starts. A Tidal playlist
  that a listener chose since the last schedule change has no stored hold yet, so a restart treats it as
  scheduled music, as it did before the helper existed.

### Music Mode Details

| Music Mode | Day Phases | Playlist Style | Notes |
|------------|------------|----------------|-------|
| `morning` | morning (wake-up only) | Instrumental melodic house/techno, epic classical | Only plays on wake-up events; skipped on Sundays |
| `day` | morning (no wake-up), day | Kygo, chill tracks, soft house, country | Default daytime music |
| `evening` | sunset, dusk | Instrumental study, jazz, classical, chilled jazz | Calmer evening music |
| `winddown` | winddown, night | Floating through space, ambient relaxation, sleep prep | Pre-sleep relaxation |
| `sleep` | (manual trigger) | Rain sounds | Triggered by sleep state, not day phase |
| `wakeup` | (alarm trigger) | Ambient relaxation | Gentle wake-up music |

## Day Phase to Lighting Scene Mapping

The lighting plugin uses day phases directly as Hue scene names:

```mermaid
flowchart LR
    subgraph DayPhase["Day Phase"]
        DP["dayPhase<br/>state variable"]
    end

    subgraph SceneConstruction["Scene Name Construction"]
        construct["scene.{room}_{dayPhase}"]
    end

    subgraph Examples["Example Scenes"]
        ex1["scene.living_morning"]
        ex2["scene.living_day"]
        ex3["scene.living_sunset"]
        ex4["scene.living_dusk"]
        ex5["scene.living_winddown"]
        ex6["scene.living_night"]
    end

    DP --> construct
    construct --> ex1
    construct --> ex2
    construct --> ex3
    construct --> ex4
    construct --> ex5
    construct --> ex6

    style construct fill:#e17055,color:#fff
```

### Christmas Scene Variants

While `isChristmasMode` (`input_boolean.christmas`) is on, the plugin first looks for
`scene.{room}_{dayPhase}_christmas` before it recalls `scene.{room}_{dayPhase}`. A Hue scene
named `<Phase> Christmas` in the group appears in Home Assistant under that ID. The same rule
covers companion scenes and lux accent scenes.

- The variant is used only when its entity exists and is not `unavailable`. Otherwise, or when
  the lookup fails, the normal scene is used.
- The existence of a `_christmas` scene is the per-room, per-phase opt-in. Delete the Hue scene
  to turn Christmas colors off for that room and phase. The check reads the current Home
  Assistant state at each activation, so a deletion takes effect at the next activation, with
  no restart.
- When the mode changes, the plugin re-applies scenes at once in every room whose conditions
  say `on`. Rooms that are off, skipped (for example while the TV plays) or held after a manual
  change are left alone.
- A lux-controlled room can have its own Christmas scene, `scene.{room}_{dayPhase}_christmas`.
  While that scene exists, the plugin recalls it for the whole room, ceiling cans included. Then it
  recalls the accent scene (its Christmas variant if there is one), because an accent zone can hold
  lights outside the room. The accent scene sets a light that is in both, except in a
  `has_dynamics` room: there the delayed dynamic recall of the room scene comes last. When the mode
  ends, or the phase has no such scene, the lux curve drives the cans again.
  - The scene's existence opts the room in. The lux curve hands the cans and follower lights to the
    scene only when the plugin recalls the scene for the current phase. Until that recall succeeds,
    the curve drives them and the accent scene is recalled as usual.
  - When the scene applies but has not been recalled, the next lux tick asks for a room evaluation,
    which recalls it. This covers a start while the mode is on, and a scene that comes back after an
    outage. When the scene becomes `unavailable`, the curve takes the room back at the next tick.
  - If Home Assistant rejects the recall, the plugin recalls the accent scene and the curve keeps
    the room. Ticks retry after ten minutes if the scene still applies. A room evaluation can
    trigger an earlier attempt. When a newer evaluation cancels a pending room recall, that evaluation
    decides whether to recall the scene or use the fallback.
  - Just before the recall, the plugin cancels lux writes to the cans and followers that wait in a
    service retry, for example during a reconnect, and sends no new ones during the recall or while the scene owns the room.
  - The entity ID must match exactly. The room name is the room's `hue_group`, not its accent group.
  - Lights that neither scene contains stay at their last level during the recall or while the scene owns the room.
    Examples are a non-Hue dimmer used as the cans, and follower strips. Remove a leftover
    `<Phase> Christmas` scene from the room where you do not want this.
  - A manual change to the cans does not hold the room while the scene owns it. The change lasts
    until the next room evaluation. A hold that is already set still wins. When a hold ends, the
    room's scene is recalled again.
- The lighting shadow state records the recalled entity in `rooms.<room>.sceneEntityId`.

### Bright Mode

While `isBrightMode` (`input_boolean.bright`, a HomeKit toggle) is on, every room the plugin
turns on recalls `scene.{group}_bright` in place of its phase scene. A Hue scene named `Bright`
in the group appears in Home Assistant under that ID. The ID has no day phase in it, so one
Bright scene serves every phase.

- Bright wins over Christmas mode. A room without a Bright scene (missing or `unavailable`)
  keeps its phase scene, or its Christmas variant. Existence is read at each activation.
- Companion scenes use `scene.{companion}_bright` the same way.
- A Bright scene is static. A room with `has_dynamics` recalls it with a plain `scene.turn_on`.
- Lux-controlled rooms: the accent group recalls `scene.{accent_scene_group}_bright`, and the
  cans go to 100% at 2700 K (the color temperature of the Bright Hue scenes). Brightness-only
  cans go to 100%. Entering and leaving Bright mode is not slew limited, so the cans go back to
  the curve in one fade. Put the Bright scene in the accent group, not in the room that holds the
  cans: the cans belong to lux control.
- When the mode changes, the plugin re-applies scenes at once in every room whose conditions say
  `on`. Rooms that are off, skipped (for example while the TV plays) or held after a manual
  change are left alone. Bright never turns a room on.
- Lighting Reset turns Bright mode off before it clears holds and re-applies the current phase,
  so the reset restores normal phase scenes and lux control. Reset is unchanged when Bright is off.
- Lighting shadow state shows `isBrightMode` in its inputs, the recalled entity in
  `rooms.<room>.sceneEntityId`, and `targetSource: bright_mode` in `luxControl.<room>`.

### Dark but awake

Create a Home Assistant Toggle helper named **Dark but awake** with entity ID
`input_boolean.dark_but_awake` and include it in the HomeKit bridge. Leave the helper's
initial value unset so Home Assistant restores it after a restart. Opt rooms in with
`dark_but_awake: true` in the lighting configuration.

On entry and startup reconciliation, lighting turns off the selected rooms and their
holiday lights. Area targets use individual lights assigned to the area. Explicit
turn-off entities, lux cans and followers should contain only lights belonging to the
selected room. Leave bedroom and exterior groups outside the mode's targets.

While the toggle is on, the selected rooms skip automatic scenes, Bright mode, holiday
turn-on and lux control. An individual light can still be turned on by hand. TV control,
manual lux holds and cross-plugin turn-off holds take precedence when the mode starts.
Away and asleep conditions still apply, including configured away night lights.

A room that could not go dark on entry still owes its turn-off. This happens when the room
is under TV control at entry, or when Home Assistant cannot list the room's lights.
Lighting waits for playback to end and honors manual adjustments made during playback.
Transient lookup failures retry with backoff while the room still owes its turn-off.
Mode exit cancels the pending turn-off. Entry also cancels lux commands for the selected
rooms that wait in a service retry, so an old turn-on cannot relight a room.

Turning off the toggle evaluates the selected rooms for the current phase and conditions.
Lighting Reset clears both lighting toggles before reapplying the current phase using
the existing reset behavior. Actual primary-suite sleep clears Dark but awake without
recalling an awake scene. The primary-suite lights and one-minute sleep detector follow
their existing rules, as do sleep preparation, music and lockdown.

Lighting shadow state records `isDarkButAwake` and the resulting room and lux decisions.

### Holiday Lights Follow Their Room

Holiday lights turn off when the other lights in their room turn off. A holiday light is a light
with the Home Assistant label `holiday_light`, on the entity or on its device. Its room is the
configured room whose `hass_area_id` equals the light's area: the entity's own area, or its
device's area when the entity has none.

| Event | What happens to holiday lights | Owner |
|-------|-------------------------------|-------|
| A room turns on while the mode is on | The holiday lights in the room's area turn on | lighting |
| A room turns off (any off condition, mode on or off) | The holiday lights in the room's area turn off | lighting |
| The mode turns on | Holiday lights in rooms that are on turn on. Holiday lights whose area matches no room, or that have no area, turn on | lighting |
| The mode turns off | Every `holiday_light` light turns off | christmas |
| Global reset | Mode on: same as the mode turning on. Mode off: every holiday light turns off | lighting (on), christmas (off) |

- Rooms that are off, skipped (for example while the TV plays) or held after a manual change
  keep their holiday lights as they are when the mode turns on. A room that turns on while the
  mode is off leaves its holiday lights off.
- A room that Bright mode re-applies is still on, so its holiday lights stay on while Christmas
  mode is on.
- A turn-off by area already reaches the holiday lights in that area. A turn-off by entity
  (`turn_off_entity_id`, or the entity list used while another plugin holds a light) adds the
  area's holiday lights to the list by name.
- Turn-ons name each light by entity ID. A Home Assistant target with both `area_id` and
  `label_id` reaches the union of the two, not the lights that match both.
- If several rooms share one area, a holiday light in that area turns on when any of them turns
  on and turns off when any of them turns off.
- The lighting plugin reads the entity and device registries and keeps them for 5 minutes. It
  reads them again whenever the mode changes. A light labelled while the mode is on is picked up
  within 5 minutes, or at once if the mode is turned off and on. A label on an area (not on the
  light or its device) is not used to find a light's room; the mode-off turn-off still reaches it.
- The lighting shadow state records each action in `holidayLights.<room>`. Holiday lights that
  belong to no room are under `holidayLights["(no room)"]`. The christmas plugin records its
  turn-off in `lastActionType`.

### Lighting Scene Characteristics

| Day Phase | Typical Scene Characteristics |
|-----------|------------------------------|
| `morning` | Bright, cool white, energizing |
| `day` | Full brightness, natural daylight |
| `sunset` | Warm colors, dimming begins |
| `dusk` | Warmer, lower brightness |
| `winddown` | Very warm, low brightness |
| `night` | Minimal light, very warm tones |

## Complete System Flow

```mermaid
flowchart TB
    subgraph Inputs["External Inputs"]
        sun["Solar Position<br/>(suncalc library)"]
        schedule["Schedule Config<br/>(schedule_config.yaml)"]
        presence["Presence State<br/>(isAnyoneHome, etc.)"]
        sleep["Sleep State<br/>(isMasterAsleep, etc.)"]
    end

    darkButAwake["isDarkButAwake"]

    subgraph DayPhasePlugin["Day Phase Plugin"]
        calc["Calculator"]
        merge["Merge sun events<br/>with schedule"]
        dayPhase["dayPhase<br/>state variable"]
    end

    subgraph MusicPlugin["Music Plugin"]
        musicLogic["determineMusicModeFromDayPhase()"]
        musicMode["musicPlaybackType<br/>state variable"]
        speakers["Sonos Speakers"]
    end

    subgraph LightingPlugin["Lighting Plugin"]
        lightLogic["evaluateAndActivateRoom()"]
        darkRoom{"Dark but awake applies<br/>to this room?"}
        suppress["Suppress scene recall"]
        scenes["Hue Scenes"]
        lights["Philips Hue Lights"]
    end

    sun --> calc
    schedule --> merge
    calc --> merge
    merge --> dayPhase

    dayPhase --> musicLogic
    presence --> musicLogic
    sleep --> musicLogic
    musicLogic --> musicMode
    musicMode --> speakers

    dayPhase --> lightLogic
    presence --> lightLogic
    sleep --> lightLogic
    darkButAwake --> lightLogic
    lightLogic --> darkRoom
    darkRoom -->|Yes| suppress
    darkRoom -->|No, room conditions allow on| scenes
    scenes --> lights

    style dayPhase fill:#e74c3c,color:#fff
    style musicMode fill:#3498db,color:#fff
    style scenes fill:#f39c12,color:#fff
```

## Schedule Configuration

The schedule config (`configs/schedule_config.yaml`) defines when phase transitions occur:

| Field | Purpose | Sun–Thu | Fri–Sat |
|-------|---------|---------|---------|
| `dusk` | Lux curve anchor `schedule.dusk` only. Does not change the day phase | 19:30 | 19:30 |
| `winddown` | Override dusk→winddown transition | 22:30 | 22:45 |
| `night` | Force night phase | 23:15 | 23:45 |
| `stop_screens` | Reminder to stop screen time | 22:45 | 23:15 |
| `go_to_bed` | Start sleep music (rain sounds) | 23:45 | 23:45 |
| `begin_backup_wake` | **BACKUP** start wake sequence (if Eight Sleep unavailable) | 07:50 (Sun 08:50) | 07:50 (Sat 08:50) |
| `backup_wake_time` | **BACKUP** target wake time (if Eight Sleep unavailable) | 08:15 (Sun 09:15) | 08:15 (Sat 09:15) |

The evening times follow the household's measured bedtime. From 2026-10-22 to 2026-11-18, the bedroom
lights went out at about 00:15 on Sun–Thu nights and about 00:30–01:45 on Fri–Sat nights.

Each time is a clock time on that day's calendar date, so a time cannot be later than 23:59. Keep
`go_to_bed` at 23:45 or earlier. The trigger checks once per minute and stops at local midnight, when the
next day's schedule takes over, so a later time can miss its only check.

**Phase Transition Logic:**
- Sunset and dusk follow the sun. Sunset starts at golden hour. Dusk starts at civil dusk (-6°).
- Before `winddown`: Stay at dusk phase (even if astronomical night has occurred)
- After `winddown`, before `night`: Transition to winddown phase
- The reported next transition uses civil dusk for dusk, and the schedule for winddown and night
- After `night`: Force night phase

> **Wake-up behavior**: The primary wake trigger is the Eight Sleep Pod alarm. The `begin_backup_wake` and `backup_wake_time` values are **fallback only** and activate only when the Eight Sleep integration is unavailable (sensor shows `"unavailable"`). This ensures reliable wake-up even during Internet outages.

## Special Music Modes

These modes are not tied to day phases:

```mermaid
flowchart LR
    subgraph Triggers["Special Triggers"]
        alarm["Alarm fires"]
        nightPhase["Night, someone home, bedroom awake"]
        guestNight["Night, someone home, guests present and awake"]
        sleepState["isMasterAsleep=true +<br/>isWakeSequenceActive=false"]
        manual["Manual selection"]
    end

    subgraph SpecialModes["Special Music Modes"]
        wakeup["wakeup"]
        sleepPrep["sleep-prep (night rain)"]
        sleep["sleep<br/>(bedroom-only rain)"]
        sex["sex"]
    end

    alarm --> wakeup
    nightPhase --> sleepPrep
    guestNight -->|"Common areas while the bedroom sleeps"| sleepPrep
    sleepState --> sleep
    manual --> sex

    style wakeup fill:#ff6b6b,color:#fff
    style sleepPrep fill:#2d2d44,color:#fff
    style sleep fill:#1a1a2e,color:#fff
    style sex fill:#e84393,color:#fff
```

> The sleep music zones can run together. While both are active, the shared playback type
> reports the higher-priority sleep zone so the scheduled bedroom wake fade can begin.
> - **sleep-prep**: Rain during the night phase. While the primary bedroom sleeps, the zone continues in common areas if guests are present and awake.
> - **sleep**: Primary Bed and Primary Bath rain sounds after master is asleep, but NOT during wake sequence (sleephygiene manages the bedroom fade-out during wake)

The shared notifier reads the music manager's authoritative active-zone membership. While Primary Bed participates in either zone, deferable spoken announcements are suppressed even before `isMasterAsleep` becomes true. Urgent speech still plays, and push/ntfy delivery is unchanged. Suppression logs include `reason=bedroom_sleep_playback_active` (or `master_asleep`).

## Wake Sequence Multi-Zone Music

When the wake sequence activates (`isWakeSequenceActive=true`) during morning dayPhase, the sleep zone **stops** (because it requires `isWakeSequenceActive=false`). The sleephygiene plugin manages the bedroom's gentle fade-out separately, while morning music plays in the rest of the house:

```mermaid
flowchart TB
    subgraph Initial["Night State"]
        sleepBed["Primary Bed, Primary Bath: Sleep music<br/>(isMasterAsleep=true)"]
    end

    subgraph WakeSequence["Wake Sequence Active"]
        fadeBed["Primary Bed, Primary Bath: Fade-out<br/>(managed by sleephygiene)"]
        morningRest["Pantry, Utility, Lounge, Sitting, Kids Bathroom: Morning music<br/>(priority 50)"]
    end

    subgraph FullyAwake["Person Wakes Up"]
        morningAll["Morning music everywhere<br/>(isAnyoneAsleep=false)"]
    end

    Initial -->|"isWakeSequenceActive=true<br/>dayPhase=morning"| WakeSequence
    WakeSequence -->|"isMasterAsleep=false<br/>isAnyoneAsleep=false"| FullyAwake

    style sleepBed fill:#1a1a2e,color:#fff
    style fadeBed fill:#4a4a6a,color:#fff
    style morningRest fill:#ff6b6b,color:#fff
    style morningAll fill:#ff6b6b,color:#fff
```

### Zone Priority and Speaker Assignment

| Zone | Priority | Trigger Conditions | Speakers |
|------|----------|-------------------|----------|
| `sleep-prep` | 90 | `dayPhase=night` + `isAnyoneHome=true` + either `isMasterAsleep=false` or `isHaveGuests=true` and `isGuestAsleep=false` | Pantry, Utility, Lounge, Kitchen, Soundbar, Primary Bed, Primary Bath, Sitting. Primary Bed and Primary Bath participate only while the bedroom is awake. |
| `sleep` | 100 | `isMasterAsleep=true` + `isAnyoneHome=true` + `isWakeSequenceActive=false` | Primary Bed, Primary Bath |
| `wakeup` | 110 | Manually triggered via `musicPlaybackType=wakeup` | Primary Bed, Primary Bath |
| `morning` | 50 | `dayPhase=morning` + `isAnyoneAsleep=false` + `isAnyoneHome=true` **OR** `isWakeSequenceActive=true` + `dayPhase=morning` + `isAnyoneHome=true` **OR** `dayPhase=morning` + `isAnyoneHomeAndAwake=true` (wake latch) **OR** `isEarlyWakeActive=true` + `isAnyoneHome=true` (early wake, any day phase) | Pantry, Utility, Lounge, Kids Bathroom, Sitting (Primary Bed and Primary Bath excluded via `exclude_if: isMasterAsleep=true`) |

Primary Bath follows Primary Bed into every household zone: morning, day, evening, winddown, sleep-prep, sleep, and wakeup.
It uses the same mute and exclude rules as Primary Bed.

### Key Behaviors

1. **Sleep zone stops during wake**: The sleep zone requires `isWakeSequenceActive=false`, so it deactivates when the wake sequence starts. This prevents sleep music from restarting during wake.

2. **Bedroom fade-out via sleephygiene**: During wake sequence, the sleephygiene plugin fades out every sleep-zone speaker (Primary Bed and Primary Bath), independent of the music zone system. The music plugin skips its own fade-out when it stops the sleep zone, so a sleep-zone speaker that sleephygiene does not fade keeps playing rain.

3. **OR logic in morning triggers**: The morning zone uses `trigger_groups` with OR logic:
   - Group 1: Normal morning conditions (`isAnyoneAsleep=false`)
   - Group 2: Wake sequence active (`isWakeSequenceActive=true`)
   - Group 3: Wake latch (`isAnyoneHomeAndAwake=true`) — keeps morning music active in common areas after wake cancellation
   - Group 4: Early wake (`isEarlyWakeActive=true` + `isAnyoneHome=true`, any day phase) — someone got up while the bedroom sleeps. Before 06:00 or dawn `dayPhase` is still `night`, so this group does not check it. See [EARLY_WAKE.md](./EARLY_WAKE.md)

4. **Wake cancellation clears musicPlaybackType**: When bedroom lights are turned off during wake sequence, sleephygiene clears `musicPlaybackType` to `""` (instead of setting it to `"sleep"`). This lets zone-based resolution take over: the sleep zone activates for bedroom speakers, while the morning zone continues in common areas via the wake latch trigger group.

5. **Seamless join**: When `isMasterAsleep` becomes false, the Primary Bed and Primary Bath speakers join the existing morning zone rather than starting new playback.

6. **Verified sleep handoff**: When `isMasterAsleep` becomes true and the sleep-prep zone stops, a seamless handoff removes non-bedroom speakers from the `sleep-prep` group with Pantry removed last. The promoted Primary Bed coordinator must report `playing` before the `sleep` transition completes. If it is idle or temporarily unavailable, music sends a targeted play command and verifies recovery without replacing the rain queue or restarting a healthy speaker.

7. **Soundbar hands-off during TV playback**: While `isTVPlaying=true`, the music plugin sends no command to the Soundbar: no group, ungroup, volume, mute, or playback. It is excluded from the zone entirely and joins music at the next zone start once the TV stops. This is enforced by a top-level `hands_off` rule in `music_config.yaml`, which is checked in every speaker command path. See [MULTI_ZONE_MUSIC.md](../architecture/MULTI_ZONE_MUSIC.md) for the config schema.

### Timeline Example

```
Time    Event                           Primary Bed              Pantry
────    ─────                           ───────              ──────
T0      Night, isMasterAsleep=true      Sleep music          (silent)
        isWakeSequenceActive=false      (sleep zone)

T1      Alarm triggers                  Fade-out             Morning music
        isWakeSequenceActive=true       (sleephygiene)       (morning zone)
        dayPhase=morning                sleep zone STOPS

T2      Person wakes up                 Morning music        Morning music
        isMasterAsleep=false            (joins morning)      (continues)
        isAnyoneAsleep=false
```

## Early Wake

Someone turns on a main-living-space light by hand (or presses the kitchen or living Pico) while a
bedroom sleeps. `isEarlyWakeActive` turns on and activates the wake latch without starting the wake
sequence. The `sleep` zone keeps Primary Bed on rain sounds, and the `morning` zone plays on the other
speakers whatever the day phase. Lighting wakes the common areas because `isAnyoneHomeAndAwake` is
true; the Primary Suite skips while `isMasterAsleep`. A normal wake clears it. Details:
[EARLY_WAKE.md](./EARLY_WAKE.md).

## Related Documentation

### Detailed Flow Documentation

- [MUSIC_PLAYBACK.md](./MUSIC_PLAYBACK.md) - Music playback orchestration, speaker grouping, volume fading
- [LIGHTING_CONTROL.md](./LIGHTING_CONTROL.md) - Scene management, manual overrides, wake protection
- [SLEEP_HYGIENE.md](./SLEEP_HYGIENE.md) - Wake sequence, Eight Sleep integration, bedtime triggers
- [EARLY_WAKE.md](./EARLY_WAKE.md) - Common areas wake while a bedroom sleeps

### Reference

- [PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md) - Plugin architecture details
- [SHADOW_STATE.md](../reference/SHADOW_STATE.md) - Shadow state pattern for debugging
- [migration_mapping.md](../reference/migration_mapping.md) - State variable reference
- [VISUAL_ARCHITECTURE.md](../human/VISUAL_ARCHITECTURE.md) - System architecture diagrams
