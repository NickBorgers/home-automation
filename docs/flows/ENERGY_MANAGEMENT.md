# Energy Management Flow

This document describes the energy management automation flow, which monitors battery and solar levels to optimize home energy usage and provide visual indicators.

## Overview

The energy plugin manages home energy by:
1. Monitoring battery percentage and solar production
2. Calculating overall energy availability levels
3. Displaying energy state on indicator lights throughout the home
4. Triggering load shedding when battery is low

## Energy Level Calculation

The system combines battery level and solar production to determine overall energy availability:

```mermaid
flowchart TD
    subgraph Inputs["Sensor Inputs"]
        proxy["Local Powerwall proxies"]
        fleet["Tesla Fleet API"]
        battery["Battery %<br/>(Powerwall)"]
        proxy -->|"Proxy URLs configured"| battery
        fleet -->|"Proxy URLs unset"| battery
        thisHourSolar["This Hour Solar<br/>(kW)"]
        remainingSolar["Remaining Solar<br/>(kWh today)"]
    end

    subgraph Intermediate["Intermediate Levels"]
        batteryLevel["Battery Energy Level"]
        solarLevel["Solar Production Level"]
    end

    subgraph Output["Overall Energy Level"]
        overallLevel["currentEnergyLevel"]
    end

    battery -->|Missing or unavailable uses the 0% tier| batteryLevel
    thisHourSolar --> solarLevel
    remainingSolar --> solarLevel

    batteryLevel --> overallLevel
    solarLevel --> overallLevel

    style overallLevel fill:#27ae60,color:#fff
```

### Energy State Hierarchy

Energy states are ordered from lowest to highest availability:

| State | Color | Battery Min | Solar Min | Meaning |
|-------|-------|-------------|-----------|---------|
| `red` | Red | 0% | 0 kW | Critical - load shed (HVAC band + non-HVAC off) |
| `yellow` | Yellow | 15% | 0.1 kW | Hysteresis band covering normal arbitrage operation |
| `green` | Green | 60% | 1.0 kW / 5 kWh remaining | Good - energy available |
| `white` | White | 80% | 4.0 kW / 20 kWh remaining | Abundant solar / stored energy |

### Overall Level Algorithm

```mermaid
flowchart TD
    subgraph Inputs["Inputs"]
        battLevel["Get batteryEnergyLevel"]
        solarLevel["Get solarProductionLevel"]
    end

    subgraph Calculate["Level Calculation"]
        compare["Compare battery and solar levels"]
        weaker["Find weaker input"]
        stronger["Find stronger input"]
        cap["Cap output at<br/>weaker + 1 level"]
    end

    subgraph Result["Final Level"]
        calculated["Final output level"]
    end

    battLevel --> compare
    solarLevel --> compare
    compare --> weaker
    compare --> stronger
    weaker --> cap
    stronger --> cap
    cap --> calculated

    style calculated fill:#27ae60,color:#fff
```

The overall level follows the stronger of battery and solar, but is capped at one level above the weaker input. This prevents a high battery from showing `white` when solar production is weak or absent, while still allowing strong solar to boost a lower battery level.

- Output starts as the stronger of battery and solar
- Maximum output is the weaker input + 1 level

Examples:
- Battery: white (80%+), Solar: yellow (weak production) → Result: green (not white)
- Battery: green (60%), Solar: red (0 kW) → Result: yellow (capped by weak solar)
- Battery: yellow (15-59%), Solar: green (1+ kW, 5+ kWh) → Result: green (boosted by 1)
- Battery: red (<15%), Solar: green (1+ kW, 5+ kWh) → Result: yellow (boosted by 1, not green)

## Free Energy Detection

Scheduled free metered grid energy is no longer used. The `white` energy level now comes from the configured battery and solar thresholds, so abundant solar production can still enable unrestricted-energy behavior.

## Indicator Light Updates

Energy state is displayed on RGB indicator lights (Apollo MTR-2 sensors):

```mermaid
flowchart TD
    subgraph Discovery["Light Discovery"]
        findLights["Find lights matching<br/>entity_id pattern"]
        findLux["Find associated<br/>lux sensors"]
    end

    subgraph Update["Light Update"]
        getLevel["Get currentEnergyLevel"]
        getColor["Get RGB color for level"]
        adaptive{"Adaptive<br/>brightness?"}
        staticBright["Use static brightness"]
        adaptiveBright["Calculate per-device<br/>brightness from lux"]
    end

    subgraph Apply["Apply Settings"]
        callHA["Call light.turn_on<br/>with RGB + brightness"]
    end

    findLights --> findLux
    findLux --> getLevel
    getLevel --> getColor
    getColor --> adaptive
    adaptive -->|No| staticBright
    adaptive -->|Yes| adaptiveBright
    staticBright --> callHA
    adaptiveBright --> callHA

    style callHA fill:#3498db,color:#fff
```

### Adaptive Brightness

When enabled, indicator lights adjust brightness based on ambient light:

```mermaid
flowchart LR
    subgraph Calibration["Baseline Calibration"]
        dim["Dim LED to 5%"]
        wait["Wait 65 seconds"]
        read["Read lux sensor<br/>(true ambient)"]
        restore["Restore LED"]
    end

    subgraph Brightness["Brightness Calculation"]
        baseline["Use baseline lux<br/>(not current)"]
        curve["Apply brightness curve"]
        hysteresis["Apply hysteresis<br/>(prevent oscillation)"]
    end

    dim --> wait
    wait --> read
    read --> restore
    read --> baseline
    baseline --> curve
    curve --> hysteresis

    style baseline fill:#f39c12,color:#fff
```

**Why calibration?** The lux sensor is on the same device as the LED, so the LED's light "contaminates" the reading. By periodically dimming the LED, we get a true ambient reading.

**Brightness Curve:**

| Ambient Lux | Brightness |
|-------------|------------|
| < 10 (very dark) | 20% |
| 10-100 (dim) | 40% |
| > 100 (bright) | 50% (capped) |

## Load Shedding Integration

When energy is low, the load shedding plugin restricts HVAC:

```mermaid
sequenceDiagram
    participant Battery as Battery Sensor
    participant EM as Energy Manager
    participant SM as State Manager
    participant LS as Load Shedding

    Battery->>EM: Battery at 15%
    EM->>EM: Calculate batteryEnergyLevel = red
    EM->>SM: Set batteryEnergyLevel = red
    EM->>EM: Calculate overall level = red
    EM->>SM: Set currentEnergyLevel = red

    SM->>LS: currentEnergyLevel changed to red
    LS->>LS: Enable thermostat hold mode
    LS->>LS: Set wider temp range (65-80°F)

    Note over LS: HVAC restricted until<br/>energy level improves
```

When energy is abundant (white level), the load shedding plugin activates **thermal battery** mode, gradually shifting HVAC setpoints ±2°F (in 1°F steps) to pre-condition the house and store thermal energy in the building mass. The gradual stepping avoids triggering auxiliary heat strips.

See [LOAD_SHEDDING.md](./LOAD_SHEDDING.md) for thermostat control and thermal battery details.

The sequence above shows zones that follow their schedule. The same plugin has an optional
[windows-open mode](./LOAD_SHEDDING.md#windows-open-mode). While its helper is on, each zone that the mode
claimed is off at every energy level, and red does not change it. A zone that the mode skipped still follows the
sequence above. After the windows close, each claimed zone returns in small steps: to the
restricted band while load shedding is engaged, else to its comfort target. Thermal battery mode does not run
while the windows are open or while a zone recovers.

The Tesla plugin also reads `currentEnergyLevel`. Below 50%, it charges at full speed. At 50%, green and white
also charge at full speed, while red and yellow hold.
Above 50%, red and yellow hold. Green permits 8 A and white permits full speed, but both require fresh measured solar
surplus covering the selected rate after removing the car's draw from home load. See
[TESLA_ENERGY_CHARGING.md](./TESLA_ENERGY_CHARGING.md).

## State Variables

### Inputs (from Home Assistant)

| Variable | Source Entity | Description |
|----------|---------------|-------------|
| Battery % | `sensor.tesla_fleet_powerwall_charge` | Whole-house Powerwall charge, published by the Tesla plugin from local Powerwall proxies or the Fleet API, weighted by battery size across sites when capacity data is complete |
| This Hour Solar | `sensor.energy_next_hour` | Current solar production (kW) |
| Remaining Solar | `sensor.energy_production_today_remaining` | Solar remaining today (kWh) |

### Outputs (to State Manager)

| Variable | Type | Description |
|----------|------|-------------|
| `batteryEnergyLevel` | string | Battery-based level (red/yellow/green/white) |
| `solarProductionEnergyLevel` | string | Solar-based level |
| `isFreeEnergyAvailable` | bool | Legacy metered-grid flag, retired (always false) |
| `currentEnergyLevel` | string | Overall combined level |
| `thisHourSolarGeneration` | number | Current solar kW |
| `remainingSolarGeneration` | number | Remaining solar kWh |

## Related Documentation

- [LOAD_SHEDDING.md](./LOAD_SHEDDING.md) - Thermostat control based on energy level
- [DAY_PHASE_MODES.md](./DAY_PHASE_MODES.md) - Schedule configuration
- [PLUGIN_SYSTEM.md](../reference/PLUGIN_SYSTEM.md) - Plugin architecture

### Powerwall live status

Set `POWERWALL_PROXY_URLS` to read live status from local pypowerwall systems. The default interval is
60 seconds, configurable with `POWERWALL_PROXY_POLL_SECONDS` (minimum 10 seconds). With the URLs unset,
live status uses the Fleet API and `TESLA_ENERGY_POLL_MINUTES`. The Fleet API still handles vehicle data,
reserve site lookup and reserve changes.

Both sources publish the same five aggregate entity IDs. Per-site IDs carry over when both sources
resolve to the same site slugs. Fleet configurations with multiple explicit `TESLA_ENERGY_SITE_ID` values
use `site_<id>` slugs. Switching those sites to proxies uses name-derived slugs, so existing dashboards
keep referencing the old IDs and new per-site readings start separate histories.

Local charge uses the scaled state of energy and each site's full pack capacity. Every system must
report a complete reading within the 30-minute freshness window before the plugin publishes any
values. After three consecutive failed polls the sensors become
`unavailable`. The [Tesla agent guide](../agents/TESLA.md#simulator) shows how to run the simulator and
exercise these failures locally.

### Solar underproduction watch

The environmental plugin can alert when total solar production is much lower than the available
sunlight suggests. Set `SOLAR_WATCH_IRRADIANCE_ENTITY` to a regularly updated sensor in W/m²;
without it the watch is off. Confirm the sensor's device is not labeled `monitoring_ignore` before
enabling the watch. `SOLAR_WATCH_TEMPERATURE_ENTITY` can override the default outdoor temperature
source (`sensor.weather_station_temperature`); the temperature is used only to suggest a cause.

```mermaid
flowchart TD
    inputs[Sun, irradiance and Powerwall solar] --> eligible{Daylight, fresh inputs and no possible curtailment?}
    eligible -->|No| reset[Discard window and hold incident]
    eligible -->|Yes| window{Four hours of paired samples?}
    window -->|Yes| light{Mean irradiance meets minimum?}
    light -->|No| hold[Hold incident]
    light -->|Yes| ratio[Divide mean solar watts by mean irradiance]
    ratio -->|Below alert ratio| alert[Alert or repeat after 24 hours]
    ratio -->|Above recovery ratio| recover[Recover once if active]
    ratio -->|Otherwise| hold
```

The watch samples once a minute. It drops its rolling window at night, on gaps or invalid readings,
or when curtailment cannot be excluded. Irradiance older than 10 minutes and solar older than 30
minutes are stale; the watch also checks the Powerwall source timestamp when supplied. Fresh zero
watts is valid. An outage does not by itself block the watch. The Tesla plugin attaches
`solar_curtailment` to aggregate solar power using the same poll: any off-grid site at 95% charge or
higher is treated as possibly curtailing. Missing or unrecognized grid status also suppresses the watch.

| Environment setting | Default | Meaning |
|---|---:|---|
| `SOLAR_WATCH_MIN_IRRADIANCE` | 200 | Minimum mean irradiance in W/m² |
| `SOLAR_WATCH_ALERT_RATIO` | 4 | Alert below this ratio |
| `SOLAR_WATCH_RECOVERY_RATIO` | 7 | Recover above this ratio |
| `SOLAR_WATCH_EXPECTED_RATIO` | 14 | Multiply by mean irradiance to estimate expected watts in messages |

Ratios depend on array size and sensor placement; calibrate them with local readings in normal
operation. Alerts include the measured and expected production. They suggest snow or ice in freezing
weather, or a possible equipment problem, without diagnosing the cause. Clear panels only if it can
be done safely from the ground. Inspect the inputs and `outputs.solarWatch` in
`/api/shadow/environmental` for the window status, averages, and active incident. The rolling window
and incident are not persisted across restarts.

### Daily solar loss watch

The environmental plugin can also detect smaller losses that last for days. Set
`SOLAR_DAILY_LEFT_ENTITY` and `SOLAR_DAILY_RIGHT_ENTITY` to solar power sensors in watts that
together cover the whole array. It reads the same aggregate Powerwall curtailment signal and
reuses `SOLAR_WATCH_IRRADIANCE_ENTITY` (W/m²). Confirm the source devices are not labeled
`monitoring_ignore` before enabling the watch.

```mermaid
flowchart TD
    Day[Integrate daylight samples once a minute] --> Sunset{Sunset with valid power and no possible curtailment?}
    Sunset -->|No| Skip[Skip day without changing streaks or baseline]
    Sunset -->|Yes| Side[Compare sides if either meets minimum daily energy]
    Sunset -->|Yes| Sunlight{Valid irradiation meets daily minimum?}
    Sunlight -->|Yes| Yield[Compare 3 qualifying days with preceding 60 calendar days]
    Yield --> Freeze[Freeze baseline while yield incident is active]
    Side --> Notice[Send incident notices unless near-zero watch is active]
    Freeze --> Notice
```

At sunset, the side check alerts after two qualifying days in the same direction outside the
alert thresholds. The notice estimates the low side's lost energy for that day using the other
side and the expected ratio. Two qualifying days within the recovery band clear the incident.
Skipped days don't count toward either streak. Fresh zero output is valid.

The yield check divides the sum of both sides' daily energy by daily irradiation. It compares
the median of the latest three qualifying days with the median in the 60 calendar days before
the oldest of those three (at least 15 qualifying days). The comparison tracks seasonal changes
but does not detect slow losses like gradual soiling. An irradiation outage skips only this check.
Missing or stale power, incomplete daylight coverage, or possible curtailment skips both checks.
Irradiance older than 10 minutes and power older than 30 minutes are stale; a Powerwall source
timestamp is also checked when present.

Each check sends an opening alert, repeats at most weekly if still below its alert threshold,
and sends one recovery for a notified incident. The daily checks keep evaluating but do not
notify while the near-zero watch is active.

Set `SOLAR_DAILY_STATE_FILE` to a path in an existing, writable, persistent directory and mount
that directory when running in a container. The watch stores qualifying daily yields, incidents,
and the last sunset evaluation there. It learns from new qualifying days (no history backfill).
A mid-day restart can skip that day's evaluation without losing completed days. Use a fresh state
file if changing the array or irradiance sensors. Inspect the inputs and `outputs.dailySolar`
in `/api/shadow/environmental` for the last evaluation and active incidents.

| Environment setting | Default | Meaning |
|---|---:|---|
| `SOLAR_DAILY_MIN_SIDE_KWH` | 5 | Minimum energy on the larger side |
| `SOLAR_DAILY_EXPECTED_SIDE_RATIO` | 0.925 | Expected left/right ratio for estimating loss |
| `SOLAR_DAILY_LEFT_ALERT_RATIO` | 0.80 | Alert for the left side below this ratio |
| `SOLAR_DAILY_RIGHT_ALERT_RATIO` | 1.10 | Alert for the right side above this ratio |
| `SOLAR_DAILY_SIDE_RECOVERY_LOW` | 0.85 | Lower bound of the side recovery band |
| `SOLAR_DAILY_SIDE_RECOVERY_HIGH` | 1.05 | Upper bound of the side recovery band |
| `SOLAR_DAILY_MIN_IRRADIATION` | 2 | Minimum daily irradiation in kWh/m² |
| `SOLAR_DAILY_SYSTEM_ALERT_RATIO` | 0.88 | Alert below this fraction of the baseline yield |
| `SOLAR_DAILY_SYSTEM_RECOVERY_RATIO` | 0.93 | Recover above this fraction of the baseline yield |
