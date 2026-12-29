# Load Shedding Flow

This document describes the load shedding automation flow, which manages HVAC thermostat control and EV charger based on energy availability.

## Overview

The load shedding plugin controls thermostats, the EV charger, and the dehumidifier based on energy levels to:
1. Restrict HVAC, disable EV charger, and disable dehumidifier when battery is low (red, <15%), or already at yellow when the grid is down
2. Return HVAC and the EV charger to their existing policy when energy is available (green/white)
3. **Thermal battery**: Pre-condition the house by shifting HVAC setpoints when energy is abundant (white)
4. Run the dehumidifier only at white, independently of both EV charging policies
5. **Windows-open mode**: Pause heating and cooling while an optional helper is on, then return to the target in small steps

The EV charger is optional. Its switch comes from the `ev_charger` block in `configs/ev_charger_config.yaml`, which the `evcharger` safety plugin reads too. With no EV charger configured, load shedding skips the EV charger step and runs every other step. This plugin controls no other EV.

Tesla charging is controlled separately through the Tesla Fleet API. Above the vehicle reserve, red and yellow hold.
Green uses the minimum charging current when fresh solar surplus covers it. White uses the highest 8 A step the fresh
surplus covers, or the vehicle maximum when fully covered. See [Tesla energy charging](./TESLA_ENERGY_CHARGING.md)
for the reserve rules. The dehumidifier policy does not change either charger policy.

## Energy Level Response

```mermaid
flowchart TD
    subgraph Input["Energy Level Input"]
        currentLevel["currentEnergyLevel changed"]
    end

    subgraph Decision["Load Shedding Decision"]
        checkLevel{"Energy level?"}
        enableLS["Enable load shedding"]
        disableLS["Disable load shedding"]
    end

    currentLevel --> checkLevel
    checkLevel -->|red| enableLS
    checkLevel -->|green| greenAction["Turn off dehumidifier<br/>Disable load shedding<br/>+ Thermal battery: enter hysteresis if active"]
    checkLevel -->|white| thermalBattery["Restore dehumidifier<br/>Disable load shedding<br/>+ Activate thermal battery"]
    checkLevel -->|yellow| gridCheck{"Grid up?"}
    gridCheck -->|No| outageLS["Turn off dehumidifier<br/>Enable load shedding<br/>at the outage band<br/>Deactivate thermal battery"]
    gridCheck -->|Yes| maintain
    maintain["Turn off dehumidifier<br/>Maintain HVAC and EV charger state<br/>(hysteresis carry)<br/>Deactivate thermal battery"]

    style enableLS fill:#e74c3c,color:#fff
    style outageLS fill:#e74c3c,color:#fff
    style greenAction fill:#27ae60,color:#fff
    style thermalBattery fill:#3498db,color:#fff
    style shedPartial fill:#f39c12,color:#fff
```

## Thermostat Control

### Enable Load Shedding (Low Energy)

With the grid up, both modes adopt existing holds unless a zone still has the outage low target.
Adopting a hold does not start a new delay. Read-only mode records the decision without sending device commands.

```mermaid
flowchart TD
    subgraph Check["Pre-Action Checks"]
        alreadyOn{"Load shedding<br/>already enabled?"}
        outage{"Grid down?"}
        checkHold{"Thermostat holds<br/>already on?"}
        rateLimit{"Rate limit<br/>(< 1 hour)?"}
    end

    subgraph Skip["Skip Actions"]
        skipOn["Change the band if the grid<br/>state changed, else skip"]
        skipHold["Adopt existing holds<br/>without starting a delay"]
        skipRate["Skip<br/>(rate limited)"]
    end

    subgraph Actions["Enable Actions"]
        turnOnHold["Turn on thermostat hold<br/>(both zones)"]
        setTemp["Set temperature range<br/>65°F - 80°F (grid up)<br/>55°F - 80°F (grid down)"]
        turnOffEV["Turn off EV charger<br/>(if configured)"]
    end

    alreadyOn -->|Yes| skipOn
    alreadyOn -->|No| outage
    outage -->|Yes: skip the other checks| turnOnHold
    outage -->|No| checkHold
    checkHold -->|Yes, no outage target| skipHold
    checkHold -->|No, or outage target still set| rateLimit
    rateLimit -->|Yes| skipRate
    rateLimit -->|No| turnOnHold
    turnOnHold --> setTemp
    setTemp --> turnOffEV

    style skipOn fill:#95a5a6,color:#fff
    style skipHold fill:#95a5a6,color:#fff
    style skipRate fill:#f39c12,color:#fff
    style setTemp fill:#e74c3c,color:#fff
    style turnOffEV fill:#e74c3c,color:#fff
```

### Disable Load Shedding (Energy Restored)

```mermaid
flowchart TD
    subgraph Check["Pre-Action Checks"]
        alreadyOff{"Load shedding<br/>already disabled?"}
        checkHold{"Thermostat holds<br/>already off?"}
        rateLimit{"Rate limit<br/>(< 1 hour)?"}
    end

    subgraph Skip["Skip Actions"]
        skipOff["Skip<br/>(already disabled)"]
        skipHold["Skip<br/>(holds already off)"]
        skipRate["Defer release until the delay ends"]
    end

    subgraph Actions["Disable Actions"]
        turnOffHold["Turn off thermostat hold<br/>(both zones)"]
        turnOnEV["Turn on EV charger<br/>(if configured)"]
    end

    alreadyOff -->|Yes| skipOff
    alreadyOff -->|No| checkHold
    checkHold -->|Yes| skipHold
    checkHold -->|No| rateLimit
    rateLimit -->|Yes| skipRate
    skipRate -->|Release succeeds, energy still white| readOnly{"Read-only?"}
    readOnly -->|Yes| retryPreconditioning["Reevaluate preconditioning"]
    readOnly -->|No| waitForSchedule["Wait until released zones report<br/>other targets than shedding wrote<br/>(at most 5 minutes)"]
    waitForSchedule -->|No paced recovery needed, energy still white| retryPreconditioning
    rateLimit -->|No| turnOffHold
    turnOffHold --> turnOnEV
    turnOnEV -->|Energy white| readOnly

    style skipOff fill:#95a5a6,color:#fff
    style skipHold fill:#95a5a6,color:#fff
    style skipRate fill:#f39c12,color:#fff
    style turnOffHold fill:#27ae60,color:#fff
    style turnOnEV fill:#27ae60,color:#fff
```

## Thermal Battery (Energy Level White)

When energy is abundant (white level), the plugin pre-conditions the house by shifting HVAC setpoints, storing thermal energy in the building mass. This reduces HVAC demand later if energy levels drop.

After load shedding releases a zone, the zone can still report the load shedding targets. The report can be new,
for example because the room temperature changed. Preconditioning must not start from those targets.

- **The check compares values.** The plugin remembers the last targets that load shedding wrote to each zone. While a
  released zone still reports them, preconditioning does not start. This holds for every path that starts it.
- **The wait ends by itself.** When all released zones report their schedules, the plugin checks for preconditioning
  again. It needs no new energy event. Paced recovery takes priority.
- **The wait has a limit.** A schedule can have the same targets as load shedding. So 5 minutes after the release, the
  plugin accepts the reported targets at its next pass.

In read-only mode, the plugin checks for preconditioning right away because it does not release any holds.

### Activation Guards

```mermaid
flowchart TD
    whiteLevel["Energy level = white"]
    checkLS{"Load shedding<br/>active?"}
    checkStaleHolds{"Stale holds<br/>from previous<br/>session?"}
    revertHolds["Revert holds to<br/>get schedule setpoints"]
    checkHome{"Anyone<br/>home?"}
    checkSleep{"Everyone<br/>asleep?"}
    checkShed{"Released zone still at<br/>the shedding targets?"}
    checkHVAC{"Thermostats<br/>on?"}
    checkMode{"heat_cool<br/>mode?"}
    checkHourly{"Hourly forecast<br/>available?"}
    checkStress{"Stress event<br/>in window?"}
    checkSolarTail{"Solar tail reached?<br/>(remaining &lt; 28 kWh)"}
    deferred["Defer activation<br/>Re-check every 15 min"]
    checkDaily{"Daily forecast<br/>available?"}
    checkOutdoor{"Outdoor temp<br/>within ±20°F of<br/>comfort band?"}
    activate["Activate thermal battery<br/>Apply first 1°F step"]
    skip["Skip activation"]

    whiteLevel --> checkLS
    checkLS -->|Yes| skip
    checkLS -->|No| checkStaleHolds
    checkStaleHolds -->|Yes| revertHolds
    checkStaleHolds -->|No| checkHome
    revertHolds --> checkHome
    checkHome -->|No| skip
    checkHome -->|Yes| checkSleep
    checkSleep -->|Yes| skip
    checkSleep -->|No| checkShed
    checkShed -->|Yes, under 5 min| skip
    checkShed -->|No| checkHVAC
    checkHVAC -->|Off| skip
    checkHVAC -->|On| checkMode
    checkMode -->|No| activate
    checkMode -->|Yes| checkHourly
    checkHourly -->|Yes| checkStress
    checkStress -->|No stress| skip
    checkStress -->|Stress found| checkSolarTail
    checkSolarTail -->|No: solar still high| deferred
    checkSolarTail -->|Yes: tail reached| activate
    checkHourly -->|No| checkDaily
    checkDaily -->|Yes: mild forecast| skip
    checkDaily -->|Yes: hot/cold forecast| activate
    checkDaily -->|No| checkOutdoor
    checkOutdoor -->|Yes: mild| skip
    checkOutdoor -->|No: hot/cold| activate

    style activate fill:#3498db,color:#fff
    style skip fill:#95a5a6,color:#fff
    style deferred fill:#f39c12,color:#fff
    style revertHolds fill:#f39c12,color:#fff
```

### Gradual Stepping

To avoid triggering auxiliary heat strips, the total offset (2°F) is applied **gradually in 1°F steps** rather than all at once. After each step, a background goroutine polls the thermostat's `current_temperature` to confirm the house has nearly reached the new setpoint before applying the next step.

```mermaid
flowchart TD
    activate["Thermal battery activated"]
    step1["Apply step 1: shift 1°F"]
    poll{"Current temp<br/>within 0.5°F<br/>of target?"}
    wait["Wait 2 min, re-poll"]
    timeout{"Step wait<br/>> 30 min?"}
    step2["Apply step 2: shift 2°F<br/>(full offset reached)"]
    done["Stepping complete"]

    activate --> step1
    step1 --> poll
    poll -->|No| timeout
    timeout -->|No| wait
    wait --> poll
    timeout -->|Yes| step2
    poll -->|Yes| step2
    step2 --> done

    style step1 fill:#3498db,color:#fff
    style step2 fill:#3498db,color:#fff
    style done fill:#27ae60,color:#fff
    style timeout fill:#f39c12,color:#fff
```

| Parameter | Value | Description |
|-----------|-------|-------------|
| Step size | 1°F | Offset applied per step |
| Total offset | 2°F | Full thermal battery shift |
| Poll interval | 2 min | How often to check thermostat temperature |
| Proximity threshold | 0.5°F | How close current temp must be to target |
| Safety timeout | 30 min | Max wait per step before forcing next step |

### Setpoint Shifting

| HVAC Mode | Offset Direction | Effect |
|-----------|-----------------|--------|
| `cool` | Setpoint **down** 2°F | Pre-cool the house |
| `heat` | Setpoint **up** 2°F | Pre-heat the house |
| `heat_cool`/`auto` | Entire band shifts based on weather forecast (or outdoor temp fallback) | See below |

**`heat_cool`/`auto` mode** uses a three-level forecast cascade to determine shift direction and timing:

1. **Hourly forecast** (primary) — `weather.get_forecasts` with `type=hourly`. Scans forward from now for the first hour where outdoor temp falls outside the comfort band ± 5°F margin.
   - **No stress in window** → skip entirely.
   - **Stress found, remaining solar > 28 kWh** → defer activation; re-check every 15 min while activation remains deferred.
   - **Solar tail reached (remaining ≤ 28 kWh)** → activate now.
   - Direction: temp below band → pre-heat (shift **up**); temp above band → pre-cool (shift **down**).
   - Note: the hourly comfort margin (±5°F) is intentionally tighter than the daily skip margin (±20°F); the two paths use different thresholds by design.

2. **Daily forecast** (fallback when hourly unavailable) — `weather.get_forecasts` with `type=daily`. Tries `weather.strawberry_creek` first, then `weather.forecast_home_2`.
   - **Skip logic**: Skip only if **both** forecast high AND low fall within the comfort band ± 20°F margin.
   - **Direction**: If forecast high exceeds the skip zone → pre-cool (shift **down**). If forecast low falls below → pre-heat (shift **up**).

3. **Outdoor temp sensor** (tertiary fallback) — `sensor.weather_station_temperature`. Single-point logic: cold (below comfort band - 20°F) → shift **up**; hot (above + 20°F) → shift **down**; mild → **skipped**.

| Parameter | Value | Description |
|-----------|-------|-------------|
| Hourly comfort margin | 5°F | Outside comfort band to consider "stress" (hourly path) |
| Solar tail threshold | 28 kWh | Activate when remaining solar forecast drops below this |
| Deferral recheck interval | 15 min | How often to re-evaluate while deferred |
| Daily skip margin | 20°F | Comfort band expansion for daily skip logic |

Original setpoints are saved and restored on deactivation.

### Deactivation Triggers

Thermal battery **hard-deactivates** — or, if deferred, the pending activation is cancelled — when:
- Energy level drops to **yellow or red**
- Nobody is home (`isAnyoneHome` → false)
- Everyone falls asleep (`isEveryoneAsleep` → true)

**Green dip → Hysteresis (not deactivation)**

When energy dips white→green while the thermal battery is active, the plugin enters a 4-hour hysteresis window instead of reverting setpoints. During hysteresis:
- `heat_cool`/`auto` thermostats: band is widened (saved low + shifted high, or shifted low + saved high) so neither heating nor cooling engages
- `heat`/`cool` thermostats: setpoint reverts to saved value to stop the equipment
- Thermostat holds **remain enabled**
- If energy returns to white during the window, preheat resumes (saved setpoints and step counter are still valid)
- If energy drops to yellow/red, hard deactivation runs immediately (hysteresis timer cancelled, setpoints reverted)
- If the window expires without recovery, holds are released and the climate schedule resumes (no explicit setpoint revert — the schedule is more correct than a stale saved value)

Any in-progress stepping goroutine and any deferred-activation recheck timer are cancelled on deactivation. The recheck timer also stops when preconditioning starts, whichever forecast source or thermostat mode started it.

## Grid Outage — Freeze Protection Band

While the grid is down (`isGridAvailable` is false), the battery and solar are the only energy sources. Load
shedding then starts at **yellow** instead of red, and it uses the **outage band, 55-80°F**. The goal is to make
the battery last while the pipes stay safe. Comfort is not a goal.

| Energy level | Grid up | Grid down |
|--------------|---------|-----------|
| white, green | Schedule | Schedule |
| yellow | Schedule, or 65-80°F if red started shedding | 55-80°F, EV charger off |
| red | 65-80°F, EV charger off | 55-80°F, EV charger off |

- **Why 55°F.** It is the lowest target that the controlled thermostats accept (`min_temp`). Home Assistant
  rejects a lower one. The thermostat enforces its own target, so heating continues if this app stops. The plugin
  does not turn the heat off and on to reach a lower temperature, because a stopped app could then freeze the house.
- **No delay at the start.** The plugin applies the outage band directly, even in a cold room. It skips the
  one-hour rate limit. The rate limit still applies when the plugin returns to the schedule.
- **When the grid returns at yellow,** shedding that only the outage started ends. Shedding that red started
  continues at 65-80°F until green.
- **Failed commands.** An outage can interrupt the network path to the thermostats. The plugin repeats a failed
  command every 2 minutes, both at the start and at the end of shedding. The EV charger is handled on its own: during an
  outage it turns off even if the thermostats cannot be reached. No command can arrive while that path is down, so the thermostats
  keep their last targets until it works again.
- **Hold release after a failed band write.** If the holds turn on but the band write fails, recovery still releases them.
- **A person has the last word.** After the band is applied, the plugin does not overwrite a manual target change
  until the energy level or the grid state changes the policy.

The Tesla plugin sets `isGridAvailable` from the Powerwalls. See
[ENERGY_MANAGEMENT.md](./ENERGY_MANAGEMENT.md#grid-availability).

## Yellow State — Hysteresis Carry

This section describes yellow with the grid up. The yellow (15-59%) energy state is the wide hysteresis band that covers normal nightly arbitrage operation. It does **not** shed HVAC or the EV charger — it carries whatever state red (engage) or green (release) last set. The dehumidifier runs only at white and remains off at yellow.

**Yellow actions:**
- Deactivate thermal battery (energy is declining, stop pre-conditioning)
- Turn off the dehumidifier (`switch.barn_dehumidifier_power_control`)
- No change to HVAC holds or the EV charger (red's holds stay engaged; green's restored state stays)

**Dehumidifier policy:** Green, yellow, and red turn the dehumidifier off immediately, outside the HVAC/EV rate limit. White turns it on when it may be off. After a restart the plug state is unknown, so the first white level turns it on. A white level that follows an already-restored dehumidifier sends no command, so a manual "off" is not repeatedly overridden. Deferred HVAC/EV actions never restore the dehumidifier.

```mermaid
sequenceDiagram
    participant Battery as Battery Level
    participant EM as Energy Manager
    participant LS as Load Shedding
    participant HVAC as Thermostats
    participant NonHVAC as EV Charger / Dehumidifier

    Note over Battery: Battery drops to 10%

    Battery->>EM: Battery = 10% (red)
    EM->>LS: currentEnergyLevel = red
    LS->>HVAC: Enable hold mode<br/>Set 65-80°F range
    LS->>NonHVAC: Turn off

    Note over Battery: Battery recovers to 25%

    Battery->>EM: Battery = 25% (yellow)
    EM->>LS: currentEnergyLevel = yellow
    LS->>LS: HVAC and EV charger state unchanged<br/>(hysteresis carry)
    LS->>NonHVAC: Dehumidifier stays off<br/>EV charger stays off<br/>(red's action persists)

    Note over Battery: Battery recovers to 65%

    Battery->>EM: Battery = 65% (green)
    EM->>LS: currentEnergyLevel = green
    LS->>HVAC: Disable hold mode<br/>(resume schedule)
    LS->>NonHVAC: EV charger on<br/>Dehumidifier stays off

    Note over Battery: Energy becomes abundant

    EM->>LS: currentEnergyLevel = white
    LS->>NonHVAC: Restore dehumidifier
```

The wide yellow band (15-59%) absorbs normal arbitrage cycling without engaging load shed. HVAC and the EV charger are only shed when battery actually crosses the 15% floor into red. The dehumidifier is shed at every level below white.

## Thermostat Ownership

Three controllers in this plugin want to change the same thermostats: load shedding, the thermal battery and
[windows-open mode](#windows-open-mode). None calls a thermostat service itself. Each asks the **thermostat
arbiter** (`thermostats.go`). The arbiter
is the only code in the plugin that calls a `climate` service or a thermostat hold switch, and it records
the plugin's policy claim for each zone.

```mermaid
flowchart LR
    subgraph Controllers["Controllers (decide)"]
        shed["Load shedding<br/>shedding.go"]
        tb["Thermal battery<br/>thermal_battery.go"]
        win["Windows-open mode<br/>windows.go"]
        heat["Gradual heat<br/>gradual_heat.go"]
    end

    subgraph Arbiter["Thermostat arbiter (writes)"]
        owner["Policy claim for each zone"]
        calls["Hold switches<br/>Setpoints"]
    end

    shed -->|restricted band, release| owner
    tb -->|shift, coast, revert| owner
    win -->|pause, paced recovery| owner
    shed -->|warmer band or schedule in a cold room| heat
    tb -->|cold room| heat
    heat -->|paced recovery| owner
    owner --> calls
    calls --> zones["Thermostat zones"]
    owner --> shadow["Shadow state<br/>thermostatOwners"]

    style owner fill:#3498db,color:#fff
```

| Claim | Policy condition | Intended device action |
|-------|------------------|------------------------|
| `windows_open` | The windows-open helper is on | Mode off |
| `windows_recovery` | The windows closed and the zone is on its way back | Hold on, targets paced to the restricted band (shedding engaged) or to the comfort target |
| `gradual_heat` | The plugin wants a heating target more than 2°F above the room | Hold on, target paced to the restricted band or outage band (shedding engaged) or to the comfort target |
| `load_shedding` | Load shedding is engaged (from red until green or white, and at yellow while the grid is down) | Hold on, restricted band or outage band |
| `preconditioning` | The thermal battery shifts the setpoints | Hold on, setpoints shifted in steps |
| `preconditioning_coast` | The thermal battery is in hysteresis after a green dip | Hold on; widen the band in `heat_cool`/`auto` or restore the saved target in `heat`/`cool` |
| `schedule` | No controller has a recorded claim | Hold off, the thermostat follows its own schedule |

The claims are listed from highest priority to lowest. Load shedding ends the thermal battery before it takes
the zones, and the thermal battery does not start while load shedding is engaged. A zone with a windows claim or a `gradual_heat` claim is
invisible to the other two controllers: their commands skip it, and windows-open mode applies their policy to it
(see [Priority](#priority-default-can-be-changed)).
`GET /api/shadow/loadshedding` exposes the last recorded policy claim keyed by climate entity ID in
`outputs.thermostatOwners`. Every claim is unconfirmed: the field is not device readback or a service
success indicator. For example, `schedule` is the initial claim and can be recorded when thermal-battery
cleanup fails to release a hold. Failed or partial writes can leave different device states under the same
claim, and read-only mode can record preconditioning without sending any commands. Check Home Assistant
for the actual holds and setpoints.

### Lock model

The plugin has one policy lock, `Manager.mu`. Every entry point takes it and holds it for the whole decision,
including the service calls: the energy and presence handlers, reset, stop, and each timer (thermal battery
steps, deferred activation, hysteresis expiry, the deferred load shedding action, the windows reconcile pass).
The handlers for the windows helper and the thermostat reports take no lock. They only wake the reconcile pass. So two decisions never
interleave their thermostat commands. A second lock, `forecastMu`, guards only the forecast cache. It can be
taken while `mu` is held, never the other way round.

A timer that has already fired cannot be stopped. The deferred load shedding action therefore checks, under
the lock, that it is still the pending action. If a newer energy level cancelled or replaced it while it
waited for the lock, it does nothing.

## Gradual Heat

A heating target far above the room can start auxiliary heat, which uses much more energy than the heat pump. This
matters most after an outage: the room can be near 55°F, and the schedule can want 70°F. So the plugin never asks for
that jump at once. When a heating target would be more than 2°F above the room, the plugin hands the zone to the paced
recovery of [windows-open mode](#windows-open-mode). The target moves at most 2°F ahead of the room until it reaches
the goal. If the room is below 53°F, the 55°F heating minimum takes priority over the 2°F limit.

| Situation | What the plugin does |
|-----------|----------------------|
| Load shedding ends | It keeps the hold and walks to the target from before shedding |
| Shedding moves to a warmer band, for example when the grid returns at red | It walks to that band and stays there |
| The plugin released a hold, and within 5 minutes the schedule reports a target far above the room | It takes the hold back and walks to that target. This covers a restart, and a schedule that moved on |
| Preconditioning would start while a room is far below its target | It walks to the normal target first, then evaluates preconditioning again |

- **A schedule target applies for a moment.** While a hold is on, the thermostat does not report the target of its
  schedule. So in the third case the full target applies from the release until the thermostat reports it and the
  plugin reacts. That is normally seconds. Auxiliary heat can start in that time. If the thermostat cannot be reached
  after the release, the full target stays.
- **Less heat is never delayed.** If a new outage starts during the walk, the outage target applies at once.
- **Other loads do not wait.** The EV charger is restored when shedding ends, not when the walk ends.
- **Not covered: changes that the plugin did not make.** A target that a person sets, or a step in the thermostat's own
  schedule, applies as usual. The exception is the 5 minutes after the plugin released a hold.
- **A mode change ends the walk.** If someone turns the zone off or picks another mode, the plugin gives the zone back.
- **Cooling is not covered.** It has no auxiliary heat. Recovery after open windows still paces it.
- **Preconditioning can add 1°F.** Its steps are 1°F, so its target can be 3°F above the room for a short time.
- **Needs the two helpers** of [windows-open mode](#setup), because the goal is stored there for a restart. Without them,
  or without a room temperature, targets apply in one move.

## Windows-Open Mode

Windows-open mode turns off each eligible running zone while the windows are open. After they close, it returns
each zone that it paused to its target in small steps. "Behavior" below says which zones are eligible. A heat pump that sees a large gap between the room and the target can
start its auxiliary heat strips. Small steps keep the gap small. The plugin does not control the auxiliary heat
or the defrost cycle directly. It only changes the mode and the targets.

### Setup

Create two helpers in Home Assistant. Without them the mode does nothing, and the plugin behaves as before.

| Helper | Type | Purpose |
|--------|------|---------|
| `input_boolean.hvac_windows_open` | Toggle | Turn on while the windows are open. Turn off when they are closed. A person, a dashboard button or an HA automation can do this. |
| `input_text.hvac_windows_comfort` | Text (set the maximum length to **255**, or `max: 255` in YAML) | Storage for the plugin. It holds the target of each paused zone, so a restart can finish the recovery. Do not edit it. |

The mode does nothing in read-only mode.

### Behavior

```mermaid
flowchart TD
    trigger["Helper changed, thermostat reported,<br/>energy level changed, or 2-minute timer"]
    trigger --> helper{"Windows helper"}

    helper -->|on| claimed{"Zone already<br/>claimed?"}
    claimed -->|yes| off["Mode off<br/>(one command, then wait for its report)"]
    claimed -->|no| eligible{"Running, in a mode that<br/>recovery supports?"}
    eligible -->|no| skipped["Leave the zone unclaimed<br/>under ordinary control"]
    eligible -->|yes| saved{"Comfort target saved<br/>in the helper?"}
    saved -->|no| skipped
    saved -->|yes| capture["Claim the zone, hold on"]
    capture --> off

    helper -->|off| owned{"Zone saved<br/>as paused?"}
    owned -->|no| nothing["Nothing to do"]
    owned -->|yes| goal{"Load shedding<br/>engaged?"}
    goal -->|yes| restricted["Goal = restricted band"]
    goal -->|no| comfort["Goal = saved comfort target"]
    restricted --> step
    comfort --> step["Pace to the goal within 2°F of the room,<br/>with a 55°F heating minimum"]
    step --> reached{"At goal and no<br/>pause report pending?"}
    reached -->|no| wait["Wait for the room,<br/>then the next step"]
    reached -->|yes, shedding engaged| stay["Stay held at the restricted band"]
    reached -->|yes, not engaged| release["Hold off, clear the saved target,<br/>evaluate preconditioning again"]

    style off fill:#e74c3c,color:#fff
    style step fill:#f39c12,color:#fff
    style release fill:#27ae60,color:#fff
```

- **Pause.** A running zone is paused only if it advertises a supported resume mode and its saved record fits
  within the helper's configured capacity. The record uses the live HVAC mode; cached targets are reused only
  if they fit that mode. A zone already off is left alone.
  A zone that the mode skips stays unclaimed, under ordinary control.
- **Recovery.** With a room reading, a target is at most 2°F beyond that reading in the direction that makes the
  equipment run. Heating targets never step below 55°F. Targets use whole degrees, rounded toward the room.
  They follow the room until they reach the goal. Heating and cooling are paced independently, so a room already between the two targets gets its
  comfort targets at once. To change the limit, change `windowsRecoveryMaxGap` in `windows.go`.
- **Mode change.** After the zone resumes, switching to a different setpoint mode kind, such as `heat` to `cool`,
  stops further paced target writes. Recovery releases the zone in the chosen mode once it settles, no pause is
  pending, and load shedding is off. `auto` and `heat_cool` count as the same kind: switching between them does
  not stop paced recovery, which can overwrite a manually selected target until it hands the zone back or a
  different setpoint mode kind is selected.
- **End.** At the goal the hold is released, and the thermostat follows its own schedule again.

### Priority (default, can be changed)

The issue that asked for this mode did not say how it ranks against the other controllers. The default is:

1. **Windows open: a claimed zone is off, at every energy level.** A skipped zone follows the rules below. Off uses less energy than the restricted band, so
   this also satisfies load shedding.
2. **Load shedding** decides the goal of the recovery. While it is engaged, recovery paces to the restricted band
   and the zone stays held there. When shedding ends, recovery continues in steps to the comfort target. Load
   shedding still sheds and restores the EV charger as before, also while the windows are open.
3. **Preconditioning** does not run while the windows are open or while a zone recovers. A running
   preconditioning ends when the windows open. When the last zone has recovered and the energy level is white,
   preconditioning is evaluated again.
4. **The thermostat's schedule** takes over when the recovery ends.

To change the order, change `recoveryGoal` and `windowsBlockReason` in `windows.go`.

### One pass, no sequence

The mode is not a sequence of steps that must each succeed. It is one reconcile pass that runs on every trigger in
the diagram. A pass reads the current inputs: the helper, whether load shedding is engaged, what the thermostat
reports, and the room temperature. Then it sends what is missing. So a late thermostat report, a missed event or a
failed command is corrected by a later pass.

- The only saved data is the comfort target of each owned zone, and a mark if gradual heat owns it. After a restart, everything else is computed
  again from the current inputs.
- Thermostats can report a command late. The pass remembers the last target it commanded, and
  sends it again if the thermostat does not report it. When the windows close, the pass always sends the mode, even if the thermostat still reports the
  mode from before the pause. It sends the mode and paced target together when supported; if separate commands
  are needed, it sends the paced target immediately after enabling the zone. If the zone still reports off
  after a timer interval, the pass retries the resume using the current room reading. A recovery cannot release
  the zone while the accepted pause still lacks an off report, even if the old mode and targets match the goal.
- The pass sends no second pause while an accepted one lacks its report. A pause that fails is sent again on the
  next pass. If no report arrives in 30 minutes, the pass treats the pause as lost: it sends a new one while the
  windows are open, and it can release the zone after they close.
- A zone that this mode owns is invisible to the other controllers. Their hold, band and release commands skip
  it, and the pass applies their policy to it instead.

### Known limits

- After a restart, load shedding is engaged only at red, or at yellow while the grid is down. If the app restarts at
  yellow with the grid up while shedding was engaged, a recovery goes to the comfort target and not to the restricted band.
- If the app restarted while load shedding was engaged, and the windows open during the same shedding period, the
  comfort target is not known. When shedding ends, the zone is turned on and released. If the schedule target is far
  above the room, [gradual heat](#gradual-heat) takes the zone back.
- If the windows open, or load shedding engages, within a few seconds after another controller changed the
  targets of a zone, the thermostat can still report the old targets. They are then saved as the comfort target,
  and the recovery paces to them. The schedule sets the right targets when the hold is released.
- The saved comfort target is the one from the start of the pause. If the thermostat's schedule has moved to a
  different target since then, the thermostat moves to it when the hold is released. Gradual heat takes the zone back if
  that target is far above the room. Cooling is not paced here.
- If the windows close and open again before the thermostat reports the first pause, no second pause is sent. If the
  resume cancelled the first one, the zone runs for up to 30 minutes until the pause is sent again.
- During a recovery the plugin turns a zone on again if someone turns it off. To keep heating and cooling off,
  turn the helper on.
- If Home Assistant or a thermostat cannot be reached, nothing changes until it can. The next pass then sends
  what is missing.

## Controlled Entities

| Entity | Type | Description |
|--------|------|-------------|
| `switch.most_of_house_thermostat_hold` | Thermostat | Main zone hold mode |
| `switch.primary_suite_thermostat_hold` | Thermostat | Primary suite hold mode |
| `climate.most_of_house_thermostat` | Thermostat | Main zone climate control |
| `climate.primary_suite_thermostat` | Thermostat | Primary suite climate control |
| `input_text.hvac_windows_comfort` (optional) | Helper | Storage for windows-open mode |
| `ev_charger.switch` (optional, from `configs/ev_charger_config.yaml`) | EV Charger | EV charger plug; step skipped when not configured |
| `switch.barn_dehumidifier_power_control` | Dehumidifier | Barn dehumidifier (Shelly Plug US Gen4, WiFi) |

## Temperature Range

| Mode | Low | High | Description |
|------|-----|------|-------------|
| Normal | (schedule) | (schedule) | Follow programmed schedule |
| Load Shedding | 65°F | 80°F | Wider range = less HVAC runtime |
| Load Shedding, grid down | 55°F | 80°F | Protect the pipes and make the battery last |

The 65-80°F range allows:
- Winter: Let home cool to 65°F before heating
- Summer: Let home warm to 80°F before cooling

## Rate Limiting

A 1-hour minimum interval between actions (except the start of the outage band) prevents:
- Rapid toggling from energy level fluctuations
- Excessive wear on HVAC equipment
- User frustration from constant changes

```mermaid
flowchart LR
    subgraph RateCheck["Rate Limit Check"]
        lastAction["Last action time"]
        now["Current time"]
        compare{"now - lastAction<br/>< 1 hour?"}
    end

    subgraph Result["Result"]
        blocked["Action blocked"]
        allowed["Action allowed"]
    end

    lastAction --> compare
    now --> compare
    compare -->|Yes| blocked
    compare -->|No| allowed

    style blocked fill:#e74c3c,color:#fff
    style allowed fill:#27ae60,color:#fff
```

## State Variables

### Inputs

| Variable | Type | Source | Description |
|----------|------|--------|-------------|
| `currentEnergyLevel` | string | Energy Plugin | Overall energy availability |
| `isAnyoneHome` | bool | State Tracking Plugin | Whether anyone is home (thermal battery guard) |
| `isEveryoneAsleep` | bool | State Tracking Plugin | Whether everyone is asleep (thermal battery guard) |
| `isFreeEnergyAvailable` | bool | Energy Plugin | Legacy metered-grid flag, retired (always false); gate logic effectively disabled |
| `remainingSolarGeneration` | number | Energy Plugin | Remaining solar kWh forecast; gate defers while above threshold |
| `input_boolean.hvac_windows_open` (HA entity, optional) | on/off | A person or an HA automation | Windows-open mode pauses the zones while on |
| `climate.*` thermostats (HA entities) | state | Thermostat integration | Reported mode, targets and room temperature; each report triggers a windows reconcile pass |

### Internal State

| Variable | Type | Description |
|----------|------|-------------|
| `loadSheddingOn` | bool | Current full load shedding state (HVAC + non-HVAC) |
| `nonHVACLoadsShed` | bool | Whether the EV charger is shed (red level) |
| `dehumidifierOff` | bool | Whether the dehumidifier may be off; starts `true` (plug state unknown after restart); cleared on a successful turn-on at white |
| `lastAction` | time | Timestamp of last action (rate limiting) |
| `thermalBatteryActive` | bool | Whether thermal battery is currently active |
| `thermalBatteryHysteresisActive` | bool | Whether thermal battery is in wide-band hysteresis after a green dip |
| `thermalBatteryHysteresisExpiresAt` | time | When the current hysteresis window expires |
| `savedSetpoints` | map | Original thermostat setpoints saved for restoration |
| `thermostats.owner` | map | Last recorded policy claim per zone (see [Thermostat Ownership](#thermostat-ownership)) |
| `windows` | map | The zones that windows-open mode owns, with the saved comfort target and the progress of the recovery |
| `preShedComfort` | map | The targets each zone had when load shedding engaged (memory only) |

## Related Documentation

- [ENERGY_MANAGEMENT.md](./ENERGY_MANAGEMENT.md) - Energy level calculation
- [DAY_PHASE_MODES.md](./DAY_PHASE_MODES.md) - Schedule configuration
- [PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md) - Plugin architecture
