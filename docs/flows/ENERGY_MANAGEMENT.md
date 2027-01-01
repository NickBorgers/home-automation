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
        proxy -->|"Separate reads"| detail["Powerwall detail<br/>(Home Assistant history)"]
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

### Grid Availability

`isGridAvailable` does not change the energy level. It changes what load shedding does at yellow and red (see
[LOAD_SHEDDING.md](./LOAD_SHEDDING.md#grid-outage--freeze-protection-band)).

The Tesla plugin sets it from the grid state of each Powerwall system, on every live-status read. One system without the
grid is an outage. The grid is up only when every system was read and reports it up. In every other case the value
stays as it is. So when one system cannot be read, another can still report an outage, but nothing can report that the
grid is back. With local proxies a read runs every 60 seconds
by default and needs no internet. On the Fleet path it runs every 15 minutes by default and needs the internet, so an
outage can be seen late or not at all. The value is also written to `input_boolean.grid_available`, in read-only
mode too, like the energy levels. Without
Powerwall live status, someone or something else must set that helper.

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
Above 50%, red and yellow hold. Green permits 8 A. White permits the highest 8 A step that the surplus covers, up to
full speed. Both require fresh measured solar surplus after removing the car's draw from home load. See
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
core power or charge values. After three consecutive failed core polls those sensors become
`unavailable`. The [Tesla agent guide](../agents/TESLA.md#simulator) shows how to run the simulator and
exercise these failures locally.

Local detail is for history and diagnosis. It does not feed the energy level or control charging.
The Tesla plugin reads power quality and leader solar strings separately for each proxy.
The fast interval defaults to 10 seconds. A short voltage sag can occur between reads and leave no trace.
The slower path publishes grid status, alerts, temperatures and cumulative energy.
A detail read failure does not stop the charge sensor or the energy calculation.
See the [local detail sensors](../agents/TESLA.md#local-powerwall-detail) for units and limits.

### Low solar production alert

The environmental plugin alerts when the sun is strong but the panels make almost no power. Snow, ice or a
fault can cause this. The alert is off until `SOLAR_WATCH_IRRADIANCE_ENTITY` names an irradiance sensor in W/m².

```mermaid
flowchart TD
    tick[Every minute] --> usable{Sun up, both readings usable,<br/>no possible curtailment?}
    usable -->|No| hold[Add nothing and keep the incident state]
    usable -->|Yes| add[Add the pair to the 4-hour window]
    add --> full{Window full and<br/>at least 90% usable?}
    full -->|No| hold
    full -->|Yes| light{Mean irradiance<br/>at least 200 W/m²?}
    light -->|No| hold
    light -->|Yes| ratio{Mean solar W /<br/>mean irradiance}
    ratio -->|Below 4| alert[Alert, then repeat after 24 hours]
    ratio -->|Above 7, during an incident| recover[One recovery message]
    ratio -->|Otherwise| hold
```

A minute is not usable in these cases:

- `sun.sun` is not `above_horizon`.
- Irradiance is not a number, or its value has not changed for 30 minutes. Real daylight moves every few
  minutes, so a value that holds still means a stuck sensor.
- `sensor.tesla_fleet_powerwall_solar_power` is not a number, or is more than 30 minutes old. Poll the
  Powerwalls at least every 15 minutes (`TESLA_ENERGY_POLL_MINUTES` or `POWERWALL_PROXY_POLL_SECONDS`).
  With polls 30 minutes or more apart, the alert cannot work. The log then warns with status `solar_unusable`.
- The solar sensor's attribute `solar_may_be_curtailed` is not `false`. The Tesla plugin sets it to `true` when
  any site is off grid with a charge of 90% or more, because full batteries make the system hold solar back. An
  outage with room in the batteries does not stop the alert.

A fresh reading of 0 W is usable.

| Setting | Default | Meaning |
|---|---:|---|
| `SOLAR_WATCH_IRRADIANCE_ENTITY` | unset | Irradiance sensor. Unset turns the alert off |
| `SOLAR_WATCH_MIN_IRRADIANCE` | 200 | Lowest mean irradiance, in W/m², that allows a decision |
| `SOLAR_WATCH_ALERT_RATIO` | 4 | Alert below this many watts per W/m² |
| `SOLAR_WATCH_RECOVERY_RATIO` | 7 | Recover above this ratio |
| `SOLAR_WATCH_EXPECTED_RATIO` | 14 | Normal ratio. The message uses it for the expected power |

The right ratios depend on the size of the arrays and the place of the sensor. Each number must be finite and
above zero, and alert < recovery <= expected must hold. Otherwise the alert is off and the log has an error.

Messages go to push and to speech. Speech follows the shared rule for messages that can wait. Below 40°F on
`sensor.weather_station_temperature` the message names snow or ice as the likely cause, and otherwise a fault.

See `outputs.solarWatch` in `/api/shadow/environmental` for the last decision. The window and the incident are in
memory only. After a restart, the next decision needs four hours of daylight, and a shortfall that still lasts
alerts again.
