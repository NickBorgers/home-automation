# State Tracking Flow

This document describes how the computed-state registry and State Tracking work together.

## Overview

The registry calculates derived presence (`isAnyoneHome`, `isAnyOwnerHome`) and sleep
(`isAnyoneAsleep`, `isEveryoneAsleep`). State Tracking requests recalculation and publishes shadow
snapshots even when those values do not change. The plugin also provides automatic sleep detection
from primary-suite lights, arrival announcements via TTS, and owner return detection for garage automation.

## Derived State Computation

The providers in [`computed_providers.go`](../../homeautomation-go/internal/state/computed_providers.go)
calculate these values, and [`ComputedStateRegistry`](../../homeautomation-go/internal/state/computed_registry.go)
owns the departure debounce timer. The application calls `SetupComputedStateV2WithEnergy` before starting any
plugin. State Tracking's [`DerivedStateHelper`](../../homeautomation-go/internal/state/helpers.go) requests
recalculation at startup, on relevant input changes, and on reset. It also publishes a shadow snapshot when
the timer changes `isAnyoneHome` without a new input event.

```mermaid
flowchart TD
    subgraph Inputs["Source States"]
        nick["isNickHome"]
        caroline["isCarolineHome"]
        assistant["isAssistantHere"]
        master["isMasterAsleep"]
        guest["isGuestAsleep"]
    end

    subgraph Presence["Presence Derived States"]
        anyOwner["isAnyOwnerHome<br/>= Nick OR Caroline"]
        departureDebounce["Departure Debounce<br/>5 min (issue #995)"]
        anyone["isAnyoneHome<br/>= anyOwner OR Assistant"]
    end

    subgraph Sleep["Sleep Derived States"]
        anyAsleep["isAnyoneAsleep<br/>= Master OR Guest"]
        everyAsleep["isEveryoneAsleep<br/>= Master AND (Guest OR no guests)"]
    end

    nick --> anyOwner
    caroline --> anyOwner
    anyOwner -->|"arrival: immediate"| anyone
    anyOwner -->|"departure"| departureDebounce
    assistant -->|"arrival: immediate"| anyone
    assistant -->|"departure"| departureDebounce
    departureDebounce -->|"5 min elapsed,<br/>still departed"| anyone
    master --> anyAsleep
    guest --> anyAsleep
    master --> everyAsleep
    guest --> everyAsleep

    style anyOwner fill:#3498db,color:#fff
    style departureDebounce fill:#e67e22,color:#fff
    style anyone fill:#27ae60,color:#fff
    style anyAsleep fill:#6c5ce7,color:#fff
    style everyAsleep fill:#1a1a2e,color:#fff
```

### Boolean Logic Table

| Nick | Caroline | Assistant | Master Asleep | Guest Asleep | isAnyOwnerHome | isAnyoneHome | isAnyoneAsleep | isEveryoneAsleep |
|------|----------|------|---------------|--------------|----------------|--------------|----------------|------------------|
| Y | N | N | N | N | Y | Y | N | N |
| N | Y | N | N | N | Y | Y | N | N |
| N | N | Y | N | N | N | Y | N | N |
| N | N | N | Y | N | N | N | Y | N |
| Y | Y | N | Y | Y | Y | Y | Y | Y |

## Automatic Sleep Detection

### Master Asleep Detection

```mermaid
flowchart TD
    subgraph Trigger["Trigger: Primary Suite Lights Off"]
        lightsOff["light.primary_suite<br/>state = off"]
    end

    subgraph Timer["1-Minute Timer"]
        start["Start timer"]
        cancel["Cancel timer<br/>(lights back on)"]
        expire["Timer expires"]
    end

    subgraph Check["Condition Check"]
        checkHomeAtStart{"isAnyoneHome?"}
        checkHomeAtExpiry{"isAnyoneHome?"}
        checkAsleep{"Already<br/>isMasterAsleep?"}
        checkLights{"Lights still off?<br/>(re-validate #1017)"}
        checkHomeFinal{"Still anyone home?"}
    end

    subgraph Action["Action"]
        setAsleep["Set isMasterAsleep = true"]
        skip["No action"]
    end

    lightsOff --> checkHomeAtStart
    checkHomeAtStart -->|No| skip
    checkHomeAtStart -->|Yes| start
    start -->|Lights turn on| cancel
    start -->|Home becomes empty| cancel
    start -->|Owner arrives home| cancel
    start -->|1 minute passes| expire
    expire --> checkHomeAtExpiry
    checkHomeAtExpiry -->|No| skip
    checkHomeAtExpiry -->|Yes| checkAsleep
    checkAsleep -->|Yes| skip
    checkAsleep -->|No| checkLights
    checkLights -->|No| skip
    checkLights -->|Yes| checkHomeFinal
    checkHomeFinal -->|No| skip
    checkHomeFinal -->|Yes| setAsleep

    style setAsleep fill:#6c5ce7,color:#fff
    style cancel fill:#e74c3c,color:#fff
```

The timer does not start while the home is empty. Once active, it cancels when the lights turn back on
(normal wake-up), the home becomes empty, or an owner arrives home. Presence and the current light state
are checked again at expiry, with a final presence check immediately before `isMasterAsleep` is set.

### Master Awake Detection

Eight Sleep bed-presence and sleep-stage sensors are deliberately not authoritative inputs to
`isMasterAsleep`. Their transient `off`, `awake`, `out`, `unknown`, and `unavailable` readings do
not change the master sleep state. The Eight Sleep alarm remains a separate wake-sequence trigger in
Sleep Hygiene.

Opening the master bedroom door wakes the master bedroom. Name a contact sensor (a `binary_sensor`,
`on` = open) as `master_bedroom_door_sensor` in `state_tracking_config.yaml`. When it changes from
`off` to `on` while `dayPhase` is `morning` and `isMasterAsleep` is true, state tracking clears
`isMasterAsleep`. `isAnyoneAsleep` and the awake latch follow, and the other plugins react to those.
A reading that returns from `unavailable` or `unknown` is not an opening. At any other day phase,
or with no sensor named, the door does nothing.

### Guest Asleep Inference

A guest who goes to bed after the master bedroom may not mark themselves asleep. The house then stays
awake all night. The optional `guest_asleep_when_empty` rule in `state_tracking_config.yaml` covers that
case. It names room presence areas (`areas`) and a wait (`empty_for`).

```mermaid
flowchart TD
    change["A state variable or<br/>an area changes"]
    cond{"isHaveGuests AND isMasterAsleep<br/>AND isAnyoneHome<br/>AND NOT isGuestAsleep?"}
    areas{"Every listed area<br/>known and empty?"}
    stop["Stop the count"]
    count["Count runs for empty_for<br/>(a running count keeps its start)"]
    recheck{"Conditions still hold<br/>at the end?"}
    setAsleep["Set isGuestAsleep = true"]

    change --> cond
    cond -->|No| stop
    cond -->|Yes| areas
    areas -->|No| stop
    areas -->|Yes| count
    count -->|"Any condition fails"| stop
    count -->|"empty_for passes"| recheck
    recheck -->|No| stop
    recheck -->|Yes| setAsleep
    setAsleep -->|"Write fails and conditions still hold"| count

    style setAsleep fill:#6c5ce7,color:#fff
    style stop fill:#e74c3c,color:#fff
```

- The areas are the rooms where a guest who is still up would be. The rule reads them from the
  occupancy hub that room presence publishes, in every room presence mode.
- Unpublished areas and areas reported as unknown never count as empty.
  After a restart during a camera outage, an unobserved area can report as empty and the rule can
  infer that a guest is asleep.
- A person in a listed area stops the count. The count starts again from zero when the areas are empty
  again. The rule cannot tell a guest from a host, so a host who gets up also stops it.
- If Home Assistant rejects the write and the conditions still hold, the rule waits another
  `empty_for` before trying again.
- The rule only sets `isGuestAsleep`. It never clears it. See
  [SLEEP_AND_GUESTS.md](./SLEEP_AND_GUESTS.md) for what clears the flag.
- `/api/shadow/statetracking` shows `timerStates.guestAsleepInferenceActive` while the count runs.

## Arrival Announcements

When someone arrives home and others are present, a TTS announcement plays:

```mermaid
flowchart TD
    subgraph Trigger["Arrival Detection"]
        nickArrives["input_boolean.nick_home<br/>changes to 'on'"]
        carolineArrives["input_boolean.caroline_home<br/>changes to 'on'"]
        assistantArrives["input_boolean.assistant_here<br/>changes to 'on'"]
    end

    subgraph Debounce["Arrival Debounce (issue #922)"]
        debounceCheck{"Departed < 5min ago?<br/>(sensor bounce)"}
        suppressed["Suppressed<br/>(presence sensor bounce)"]
    end

    subgraph Check["Announcement Check"]
        wasAnyoneHome{"Was anyone else<br/>already home?"}
    end

    subgraph Action["TTS Announcement"]
        announceNick["'Nick is home'"]
        announceCaroline["'Caroline is home'"]
        announceAssistant["'Assistant is here'"]
        skip["No announcement<br/>(no one to hear it)"]
    end

    nickArrives --> debounceCheck
    carolineArrives --> debounceCheck
    assistantArrives --> debounceCheck

    debounceCheck -->|Yes| suppressed
    debounceCheck -->|No| wasAnyoneHome

    wasAnyoneHome -->|Yes, Nick arriving| announceNick
    wasAnyoneHome -->|Yes, Caroline arriving| announceCaroline
    wasAnyoneHome -->|Yes, Assistant arriving| announceAssistant
    wasAnyoneHome -->|No| skip

    style suppressed fill:#e74c3c,color:#fff
    style skip fill:#95a5a6,color:#fff
```

### Speakers

Every arrival announcement plays on `notification.default_speakers` in `configs/notification_config.yaml`,
the one speaker list for all announcements.

## Owner Return Detection

The `didOwnerJustReturnHome` state tracks recent owner arrivals for garage automation:

```mermaid
flowchart TD
    subgraph Triggers["Return Triggers"]
        homeChange["isNickHome/isCarolineHome<br/>changes to true"]
        nearHome["nick_near_home/caroline_near_home<br/>triggers while NOT home"]
    end

    subgraph Action["Set didOwnerJustReturnHome"]
        setTrue["Set didOwnerJustReturnHome = true"]
        startTimer["Start 10-minute timer"]
    end

    subgraph Reset["Auto-Reset"]
        timerExpires["10 minutes elapsed"]
        ownerLeaves["Owner leaves home"]
        setFalse["Set didOwnerJustReturnHome = false"]
    end

    homeChange --> setTrue
    nearHome --> setTrue
    setTrue --> startTimer
    startTimer --> timerExpires
    timerExpires --> setFalse
    ownerLeaves --> setFalse

    style setTrue fill:#27ae60,color:#fff
    style setFalse fill:#e74c3c,color:#fff
```

### Near-Home Geofence Logic

The near_home trigger activates for both arrivals and departures. We filter to only act on arrivals:

```mermaid
flowchart TD
    subgraph Trigger["Near-Home Triggers"]
        nearHomeOn["near_home sensor<br/>turns on"]
    end

    subgraph Check["Direction Check"]
        isHome{"Person currently<br/>marked as home?"}
    end

    subgraph Action["Action"]
        arriving["ARRIVING: Set<br/>didOwnerJustReturnHome = true"]
        leaving["LEAVING: Ignore<br/>(no action)"]
    end

    nearHomeOn --> isHome
    isHome -->|No| arriving
    isHome -->|Yes| leaving

    style arriving fill:#27ae60,color:#fff
    style leaving fill:#95a5a6,color:#fff
```

## State Variables

### Source Inputs

| Variable | Source Entity | Description |
|----------|---------------|-------------|
| `isNickHome` | `input_boolean.nick_home` | Nick's presence |
| `isCarolineHome` | `input_boolean.caroline_home` | Caroline's presence |
| `isAssistantHere` | `input_boolean.assistant_here` | Assistant's presence |
| `isMasterAsleep` | (computed) | Primary suite occupant asleep |
| `isGuestAsleep` | (computed) | Guest room occupant asleep |

### Derived Outputs

| Variable | Formula | Description |
|----------|---------|-------------|
| `isAnyOwnerHome` | Nick OR Caroline | Any owner present |
| `isAnyoneHome` | anyOwner OR Assistant (departures debounced 5 min) | Anyone present |
| `isAnyoneAsleep` | Master OR Guest | Someone asleep |
| `isEveryoneAsleep` | Master AND Guest | Everyone asleep |
| `didOwnerJustReturnHome` | (tracked) | Owner arrived recently |

### Detection Inputs

| Entity | Timer | Action |
|--------|-------|--------|
| `light.primary_suite` | 1 minute off | Mark master asleep |
| `master_bedroom_door_sensor` (optional) | Immediate | Opens in the morning phase: mark master awake |
| `guest_asleep_when_empty` areas (optional) | `empty_for` empty | Guests present and master asleep: mark guest asleep |
| `input_boolean.nick_near_home` | Immediate | Set didOwnerJustReturnHome |
| `input_boolean.caroline_near_home` | Immediate | Set didOwnerJustReturnHome |

## Related Documentation

- [SECURITY.md](./SECURITY.md) - Uses derived states for lockdown
- [MUSIC_PLAYBACK.md](./MUSIC_PLAYBACK.md) - Uses presence for music control
- [LIGHTING_CONTROL.md](./LIGHTING_CONTROL.md) - Uses sleep state for scenes
- [SLEEP_HYGIENE.md](./SLEEP_HYGIENE.md) - Uses sleep state for wake sequence
