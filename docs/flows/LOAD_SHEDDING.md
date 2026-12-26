# Load Shedding Flow

This document describes the load shedding automation flow, which manages HVAC thermostat control and EV charger based on energy availability.

## Overview

The load shedding plugin controls thermostats, the EV charger, and the dehumidifier based on energy levels to:
1. Restrict HVAC, disable EV charger, and disable dehumidifier when battery is low (red, <15%)
2. Return HVAC and the EV charger to their existing policy when energy is available (green/white)
3. **Thermal battery**: Pre-condition the house by shifting HVAC setpoints when energy is abundant (white)
4. Run the dehumidifier only at white, independently of both EV charging policies

The EV charger is optional. Its switch comes from the `ev_charger` block in `configs/ev_charger_config.yaml`, which the `evcharger` safety plugin reads too. With no EV charger configured, load shedding skips the EV charger step and runs every other step. This plugin controls no other EV. Tesla charging is controlled separately through the Tesla Fleet API: it stops at red/yellow, charges slowly at green, and charges at full speed at white. The dehumidifier policy does not change either charger policy.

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
        maintain["Maintain current state<br/>(hysteresis)"]
    end

    currentLevel --> checkLevel
    checkLevel -->|red| enableLS
    checkLevel -->|green| greenAction["Turn off dehumidifier<br/>Disable load shedding<br/>+ Thermal battery: enter hysteresis if active"]
    checkLevel -->|white| thermalBattery["Restore dehumidifier<br/>Disable load shedding<br/>+ Activate thermal battery if ventilation and recovery are idle"]
    checkLevel -->|yellow| maintain["Turn off dehumidifier<br/>Maintain HVAC and EV charger state<br/>(hysteresis carry)<br/>Deactivate thermal battery"]

    style enableLS fill:#e74c3c,color:#fff
    style greenAction fill:#27ae60,color:#fff
    style thermalBattery fill:#3498db,color:#fff
    style shedPartial fill:#f39c12,color:#fff
```

## Thermostat Control

### Enable Load Shedding (Low Energy)

```mermaid
flowchart TD
    subgraph Check["Pre-Action Checks"]
        alreadyOn{"Load shedding<br/>already enabled?"}
        rateLimit{"Rate limit<br/>(< 1 hour)?"}
    end

    subgraph Skip["Skip Actions"]
        skipOn["Skip<br/>(already enabled)"]
        skipRate["Skip<br/>(rate limited)"]
    end

    subgraph Actions["Enable Actions"]
        saveComfort["Save comfort targets for windows-open recovery<br/>when configured"]
        turnOnHold["Turn on thermostat hold<br/>(both zones)"]
        setTemp["Set 65°F - 80°F for zones<br/>without saved recovery targets"]
        turnOffEV["Turn off EV charger<br/>(if configured)"]
    end

    alreadyOn -->|Yes| skipOn
    alreadyOn -->|No| rateLimit
    rateLimit -->|Yes| skipRate
    rateLimit -->|No| saveComfort
    saveComfort --> turnOnHold
    turnOnHold --> setTemp
    setTemp --> turnOffEV

    style skipOn fill:#95a5a6,color:#fff
    style skipRate fill:#f39c12,color:#fff
    style setTemp fill:#e74c3c,color:#fff
    style turnOffEV fill:#e74c3c,color:#fff
```

### Disable Load Shedding (Energy Restored)

```mermaid
flowchart TD
    subgraph Check["Pre-Action Checks"]
        alreadyOff{"Load shedding<br/>already disabled?"}
        rateLimit{"Rate limit<br/>(< 1 hour)?"}
    end

    subgraph Skip["Skip Actions"]
        skipOff["Skip<br/>(already disabled)"]
        skipRate["Skip<br/>(rate limited)"]
    end

    subgraph Actions["Disable Actions"]
        turnOffHold["Turn off holds for zones<br/>without saved recovery targets"]
        turnOnEV["Turn on EV charger<br/>(if configured)"]
    end

    alreadyOff -->|Yes| skipOff
    alreadyOff -->|No| rateLimit
    rateLimit -->|Yes| skipRate
    rateLimit -->|No| turnOffHold
    turnOffHold --> turnOnEV

    style skipOff fill:#95a5a6,color:#fff
    style skipRate fill:#f39c12,color:#fff
    style turnOffHold fill:#27ae60,color:#fff
    style turnOnEV fill:#27ae60,color:#fff
```

## Thermal Battery (Energy Level White)

When energy is abundant (white level), the plugin pre-conditions the house by shifting HVAC setpoints, storing thermal energy in the building mass. This reduces HVAC demand later if energy levels drop.

### Activation Guards

```mermaid
flowchart TD
    whiteLevel["Energy level = white"]
    checkLS{"Load shedding<br/>active?"}
    checkStaleHolds{"Stale holds<br/>from previous<br/>session?"}
    revertHolds["Revert holds to<br/>get schedule setpoints"]
    checkHome{"Anyone<br/>home?"}
    checkSleep{"Everyone<br/>asleep?"}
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

    windowsGuard{"Windows open or<br/>recovery pending?"}
    whiteLevel --> windowsGuard
    windowsGuard -->|Yes| skip
    windowsGuard -->|No| checkLS
    checkLS -->|Yes| skip
    checkLS -->|No| checkStaleHolds
    checkStaleHolds -->|Yes| revertHolds
    checkStaleHolds -->|No| checkHome
    revertHolds --> checkHome
    checkHome -->|No| skip
    checkHome -->|Yes| checkSleep
    checkSleep -->|Yes| skip
    checkSleep -->|No| checkHVAC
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
   - **Stress found, remaining solar > 28 kWh** → defer activation; re-check every 15 min until solar tail is reached.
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
- Ventilation pauses the zones, or recovery starts after a close before the zones report off

Opening the windows stops stepping and hysteresis. During deactivation, zones with saved
recovery targets keep their targets and holds under windows recovery control.

**Green dip → Hysteresis (not deactivation)**

When energy dips white→green while the thermal battery is active, the plugin enters a 4-hour hysteresis window instead of reverting setpoints. During hysteresis:
- `heat_cool`/`auto` thermostats: band is widened (saved low + shifted high, or shifted low + saved high) so neither heating nor cooling engages
- `heat`/`cool` thermostats: setpoint reverts to saved value to stop the equipment
- Thermostat holds **remain enabled**
- If energy returns to white during the window, preheat resumes (saved setpoints and step counter are still valid)
- If energy drops to yellow/red, hard deactivation runs immediately (hysteresis timer cancelled, setpoints reverted)
- If the window expires without recovery, holds are released and the climate schedule resumes (no explicit setpoint revert — the schedule is more correct than a stale saved value)

Any in-progress stepping goroutine and any deferred-activation recheck timer are cancelled on deactivation.

## Yellow State — Hysteresis Carry

The yellow (15-59%) energy state is the wide hysteresis band that covers normal nightly arbitrage operation. It does **not** shed HVAC or the EV charger — it carries whatever state red (engage) or green (release) last set. The dehumidifier runs only at white and remains off at yellow.

**Yellow actions:**
- Deactivate thermal battery (energy is declining, stop pre-conditioning)
- Turn off the dehumidifier (`switch.barn_dehumidifier_power_control`)
- No change to HVAC holds or the EV charger (red's holds stay engaged; green's restored state stays)

**Dehumidifier policy:** Green, yellow, and red turn the dehumidifier off immediately, outside the HVAC/EV rate limit. White turns it on when it may be off. After a restart the plug state is unknown, so the first white level turns it on. A white level that follows an already-restored dehumidifier sends no command, so a manual "off" is not repeatedly overridden. Deferred HVAC/EV actions never restore the dehumidifier.

The thermostat actions in this sequence apply to zones without a ventilation recovery journal.
Journaled zones follow the [windows-open recovery flow](#windows-open-mode).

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

## Controlled Entities

| Entity | Type | Description |
|--------|------|-------------|
| `switch.most_of_house_thermostat_hold` | Thermostat | Main zone hold mode |
| `switch.primary_suite_thermostat_hold` | Thermostat | Primary suite hold mode |
| `climate.most_of_house_thermostat` | Thermostat | Main zone climate control |
| `climate.primary_suite_thermostat` | Thermostat | Primary suite climate control |
| `ev_charger.switch` (optional, from `configs/ev_charger_config.yaml`) | EV Charger | EV charger plug; step skipped when not configured |
| `switch.barn_dehumidifier_power_control` | Dehumidifier | Barn dehumidifier (Shelly Plug US Gen4, WiFi) |

## Temperature Range

| Mode | Low | High | Description |
|------|-----|------|-------------|
| Normal | (schedule) | (schedule) | Follow programmed schedule |
| Load Shedding | 65°F | 80°F | Wider range = less HVAC runtime |

The 65-80°F range allows:
- Winter: Let home cool to 65°F before heating
- Summer: Let home warm to 80°F before cooling

## Rate Limiting

A 1-hour minimum interval between actions prevents:
- Rapid toggling from energy level fluctuations
- Excessive wear on HVAC equipment
- User frustration from constant changes

Deferred HVAC and charger actions remain cancelable until they acquire the HVAC lock. They
recheck the effective policy before writing: yellow carries the last applicable policy and does
not revive an action superseded by red, green, or white.

```mermaid
flowchart LR
    subgraph RateCheck["Rate Limit Check"]
        lastAction["Last action time"]
        now["Current time"]
        compare{"now - lastAction<br/>< 1 hour?"}
    end

    subgraph Result["Result"]
        blocked["Wait until the rate limit expires"]
        lock["Acquire the HVAC lock"]
        policy{"Action still matches effective policy?"}
        allowed["Apply HVAC and charger policy"]
    end

    lastAction --> compare
    now --> compare
    compare -->|Yes| blocked
    compare -->|No| lock
    blocked --> lock
    lock --> policy
    policy -->|Yes| allowed
    policy -->|No| cancel["Discard superseded action"]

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

## Related Documentation

- [ENERGY_MANAGEMENT.md](./ENERGY_MANAGEMENT.md) - Energy level calculation
- [DAY_PHASE_MODES.md](./DAY_PHASE_MODES.md) - Schedule configuration
- [PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md) - Plugin architecture

## Windows-Open Mode

Create an [input boolean helper](https://www.home-assistant.io/integrations/input_boolean/) named
`input_boolean.hvac_windows_open`. Turn it on for ventilation and off once the windows close.
A Home Assistant automation can drive the helper from window contacts. Create a dedicated
[input text helper](https://www.home-assistant.io/integrations/input_text/) named
`input_text.hvac_windows_targets` with a maximum length of 255, an empty or `[]` starting
value, and no configured initial value so Home Assistant restores it after a restart.
Create `input_text.hvac_shedding_targets` with the same settings to retain comfort targets
from before load shedding widens the band.
Each climate entity must report a numeric `current_temperature` while off so recovery can
calculate the first target.

Known limits:

- If a Home Assistant write fails while shedding starts or ends and the application then restarts,
  the leftover pre-shedding snapshot can skip shedding at the next red or send ventilation recovery
  to the earlier comfort targets. The next return to green or white clears it.
- If energy recovers while the windows are open and a thermostat or the recovery helper is
  unavailable, that zone recovers only to the restricted targets, and its schedule then resumes.

The load shedding plugin saves each running thermostat's mode and targets before turning it off.
With the windows closed, it restores heating, cooling or an automatic band with an initial demand
of up to 1°F from room temperature. Each zone can advance towards its saved target by up to
1°F per two-minute check as its room temperature comes within 0.5°F of the previous step.
Temporary holds protect the intermediate targets from the thermostat schedule. A thermostat
that was already off stays off. If the windows close after a pause was accepted but before the
thermostat reports `off`, recovery waits for that report before resuming. Thermal battery
preconditioning waits during ventilation and recovery. Once ventilation releases HVAC ownership,
the plugin checks normal preconditioning eligibility once if energy is still white. Auxiliary heat
and defrost remain under the thermostat and equipment's control.

During load shedding, recovery uses the restricted targets and retains the saved targets and
holds. If shedding began first, ventilation uses the pre-shedding comfort targets, which survive
an application restart. Shedding engagement is saved even if ventilation already owns every comfort
target, so a restart at yellow still carries the restricted policy. Once shedding ends, recovery
confirms the comfort targets before releasing holds. If the application restarts while the
pre-shedding helper write is unavailable, ventilation can use the thermostat's currently reported
targets for that session.

The thermostat integration must support `off` and accept `hvac_mode` with `climate.set_temperature`
when resuming. Check that schedules and other climate automations respect the ventilation helper
and allow the recovery targets to take effect.

```mermaid
flowchart TD
    Open["Windows-open helper turns on"] --> Save["Save each thermostat's mode and comfort targets<br/>Use pre-shedding targets when available"]
    Save --> Pause["Set HVAC modes to off"]
    Pause --> Close["Windows-open helper turns off"]
    Close --> Confirm["Wait for off report if a pause is outstanding"]
    Confirm --> Effective{"Red or load shedding engaged?"}
    Effective -->|Yes| Restricted["Resume or step toward restricted targets near room temperature<br/>Retain holds and journal"]
    Effective -->|No| Advance["Resume or step toward saved targets near room temperature"]
    Restricted --> Step
    Advance -->|More recovery needed| Step
    Advance -->|Saved targets confirmed| Done["Release holds and clear saved recovery targets"]
    Done --> Eligibility["When all zones finish, recheck preconditioning if energy is white"]
    Step["Check each zone every two minutes"] --> Effective
    Step -->|Windows reopen| Pause
```
