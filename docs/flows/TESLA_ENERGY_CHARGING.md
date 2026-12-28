# Tesla Energy-Level Charging

The Tesla plugin can make the car's charging follow `currentEnergyLevel`. It acts only while the car is plugged in at home. It replaces Tesla's own "charge on solar" setting, which knows nothing about the house battery or the energy level.

This is always on when Tesla is configured and the home location is set. Turn off "charge on solar" in the Tesla app. If both are on, they fight over the charging speed.

## What Each Energy Level Does

Below 50%, the car charges at full speed regardless of energy level. At exactly 50%, green and white continue at full
speed until fresh telemetry proves the car has progressed beyond the minimum reserve; red and yellow stop. Above 50%,
the energy level controls charging:

| Energy level | Charging above 50% |
|--------------|--------------------|
| `red` | Stop |
| `yellow` | Stop |
| `green` | Charge slowly, at 8 A, when measured energy supports it |
| `white` | Charge in 8 A steps as fast as the measured surplus covers, up to full speed |
| unknown | Leave the car alone |

Above the vehicle reserve, green and white require a fresh aggregate Powerwall reading with enough solar surplus for
at least 8 A, or for the charger's maximum if that is lower. White then rounds the covered current down to a multiple
of 8 A, or uses the maximum when the surplus covers it. For example, a 5 kW surplus covers 20 A, so white charges at
16 A. White never charges slower than green on the same surplus. The policy budgets `240 W` per amp for a nominal 240 V home charger. While the vehicle is
charging, it estimates the draw from measured charger voltage and actual current and subtracts it from home load
before comparing the remaining load to solar production. If either reading is missing, it subtracts nothing. This lets
charging continue when its own draw consumes the surplus that started it. House-battery charge does not authorize or
block charging. A disabled, missing, or stale Powerwall reading holds charging above reserve. When the maximum current
is unknown, white charges at 8 A. When surplus first covers the slowest rate, a stopped vehicle last seen
plugged in at home can be rechecked even if the forecast stays the same.

White changes the current with the sun, within two limits:

- A lower surplus lowers the current, or stops charging, at the next poll. A higher surplus raises the current only
  15 minutes or more after the plugin last set the current or started charging. This limits billed commands when
  clouds pass. It also applies when green turns white.
- After a change, the plugin keeps the new current until a Powerwall reading at least 15 seconds newer than the change
  arrives. An older reading still contains the car's old draw, so it would give a wrong surplus.

The configured polling interval is preserved. If it is 30 minutes or longer, readings can expire between polls
and hold above-reserve charging until a fresh reading arrives.

The plugin never changes the charge limit. The car stops at whatever limit is set in the Tesla app.

## Manual Override

You can take charging back from the plugin in the Tesla app. Do one of these while the car is plugged in at home:

- Start charging after the plugin stopped it.
- Set the charge limit above the usual 80% policy limit.

The plugin then leaves charging alone until the car is unplugged or leaves home. It sends no stop, start, or speed
commands, and it does not wake the car. Shadow state shows `manualOverride: true` and the reason in `decision`.

Some actions do not count as an override:

- A car that still reports `Charging` just after a stop command. Tesla telemetry can lag, so a start counts only after a
  poll confirmed the car stopped.
- Charging that was running when the app restarted. The plugin cannot tell who started it, so it stops it once. Start
  it again, and the override holds. A limit above 80% survives a restart, because the plugin reads it on every poll.
- Charging after the battery has fallen at least five percentage points below the SOC where a prior hold was verified.
  That drop makes the plug/drive session ambiguous: a drive may have happened while the car could not be read. The old
  hold is discarded, normal reserve policy resumes, and shadow state records why. A transient offline or asleep response
  alone does not discard the hold, so a same-session start still remains a manual override.

A limit above 80% is still set when you plug in next time, so the override starts again. Set the limit back to 80%
to return control to the plugin.

The plugin polls at the normal interval during an override. It can take up to one interval to notice an unplug.

## Decision Flow

Each poll that finds the car online runs this check. A battery below 50% overrides the energy level and charges at full
speed. At exactly 50%, green and white continue at full speed so the minimum reserve cannot become a ceiling; red and
yellow stop charging. A change
in `currentEnergyLevel` triggers an immediate poll when the car was last seen plugged in at home. Until the first
online vehicle-data read succeeds, and whenever the car is not known to be plugged in at home, polls run at least
every five minutes. That covers an unknown car, an away car, and a car at home unplugged. This discovers an arrival or
a plug-in without requiring an energy-level change and retries transient `offline` responses.

```mermaid
flowchart TD
    Poll[Poll finds car online] --> Loc{Location<br/>reported?}
    Loc -->|No| Leave[Leave charging alone]
    Loc -->|Yes| Home{Within 250 m<br/>of home?}
    Home -->|No| Leave
    Home -->|Yes| Plug{Plugged in?}
    Plug -->|No| Leave
    Plug -->|Yes| Full{Charge<br/>complete?}
    Full -->|Yes| Leave
    Full -->|No| Session{Charging at least 5 points<br/>below verified hold SOC?}
    Session -->|Yes| Floor
    Session -->|No| Override{Limit above 80%, or<br/>started after a stop?}
    Override -->|Yes, until unplugged| Leave
    Override -->|No| Floor{Below 50%, or exactly<br/>50% with green/white?}
    Floor -->|Yes| Amps
    Floor -->|No| Plan{Plan from<br/>energy level}
    Plan -->|Hold| Stop[Stop if charging]
    Stop --> Verify[Poll after 15 s and verify stopped]
    Plan -->|Green or white| Measured{Fresh solar surplus covers minimum charging current<br/>after removing vehicle draw from load?}
    Measured -->|No| Stop
    Measured -->|Yes| Pick[Green: minimum charging current<br/>White: highest covered 8 A step or maximum if covered<br/>Raise at most every 15 min]
    Pick --> Amps[Set amps if different]
    Amps --> VerifyCharge[Poll after 15 s and verify current]
    VerifyCharge --> Start[Start if stopped]
    Start --> VerifyStart[Poll after 15 s and verify charging]
    Plan -->|Unknown level| Leave
```

## Waking a Sleeping Car

A car that is not charging falls asleep. A sleeping car answers no data requests. So the plugin decides from what it last saw.

The plugin wakes the car when all of these are true:

- The car is `asleep`. An `offline` car cannot be woken.
- No manual override is active.
- Fewer than 3 wakes happened in the last 24 hours.
- At least one of the three rules below holds.

| Rule | Condition | Reason |
|------|-----------|--------|
| 1. First look | The plugin has had no online read since the app started | The plugin knows nothing about the car, so it looks once. A restart erases what the plugin knew. |
| 2. Resume charging | The last online read saw the car plugged in at home, below its limit, and the same charging plan used for an online car says charge | The car must charge, but it sleeps. |
| 3. Possible arrival | The last known battery is below 50%, and the last read did not see the car plugged in at home | The car may have come home and been plugged in while the plugin was not looking. |

After a wake, the plugin polls again 45 seconds later. That poll starts charging when the car is plugged in at home.

**Why rule 1 and rule 3 exist.** On 2026-11-14, the car sat asleep and plugged in at home for about 20 hours after a
deploy restarted the app. It drained from 52% to 37% and missed a sunny day. The plugin woke only a car that it had
already seen plugged in since the start.

```mermaid
sequenceDiagram
    participant EM as Energy Plugin
    participant SM as State Manager
    participant T as Tesla Plugin
    participant Car as Tesla Fleet API

    Note over Car: Plugged in at home, charging held at red, car asleep (rule 2)
    Note over T,Car: Vehicle above reserve, fresh solar surplus covers maximum charging current
    EM->>SM: currentEnergyLevel = white
    SM->>T: level changed
    T->>Car: vehicle list (car is asleep)
    T->>Car: wake (counted against 3 per 24h)
    Note over T: wait 45 s
    T->>Car: vehicle list + vehicle_data
    T->>Car: set charging amps to max
    T->>Car: start charging
```

## Cost

Every command, wake, and poll is billed by Tesla. Commands go out only when the car's state differs from the plan. At white, 8 A steps and the 15-minute wait before a raise limit how often the current changes. After a charging command, the plugin polls after 15 seconds and treats the command as pending until fresh telemetry agrees. Contradictory telemetry causes the policy command to be retried and verified again.

The normal poll interval defaults to five minutes. While charging or waiting for command verification, the plugin polls every minute (or the configured interval when it is already shorter). An online poll normally spends two Fleet API requests, so continuous charging costs about 120 requests per hour instead of about 24. Startup reconciliation and any car not known to be plugged in at home (unknown, away, or at home unplugged) poll at least every five minutes so an arrival or a plug-in is detected. A verified hold while plugged in at home uses the configured interval.

Discovery polling costs up to about 288 vehicle-list requests a day while the car is not plugged in at home. Production already ran at this rate at home on 2026-11-14. Wakes stay capped at 3 per 24 hours per process. A restart resets the cap.

## Requirements

- The home latitude and longitude in the application config.
- A token with the `vehicle_location` scope. Without it, Tesla reports no location and the plugin leaves charging alone.
- The virtual key paired with the car, as for any signed command.

`READ_ONLY=true` logs each command the plugin would send and sends none.

## Shadow State

`/api/shadow/tesla` shows the result of the last check:

| Field | Meaning |
|-------|---------|
| `atHome` | The last reported location is within 250 m of home |
| `chargeAmps` / `chargeAmpsMax` | Charging speed now, and the most the charger allows |
| `energyCharging.enabled` | Energy-level charging is on |
| `energyCharging.energyLevel` | The level the last check used |
| `energyCharging.batteryPercent` | Battery percentage used for the decision |
| `energyCharging.decision` | What the last check decided, and why |
| `energyCharging.plannedAction` | Charge, hold, or leave unchanged |
| `energyCharging.lastAction` | The last command sent, or that would have been sent in read-only mode |
| `energyCharging.commandResult` | Whether Tesla accepted or rejected the command; acceptance is not verification |
| `energyCharging.reconciliationStatus` | Pending or verified result, distinguishing minimum-reserve charging from charging toward the configured limit |
| `energyCharging.lastVerifiedVehicleState` | Battery, charging state, current, and charger power from the latest Fleet API read |
| `energyCharging.wakesLast24h` | Wakes spent in the last 24 hours |
| `energyCharging.manualOverride` | A person took control in the Tesla app. The plugin leaves charging alone until unplug |

## Related Documentation

- [ENERGY_MANAGEMENT.md](./ENERGY_MANAGEMENT.md) - How `currentEnergyLevel` is calculated
- [LOAD_SHEDDING.md](./LOAD_SHEDDING.md) - The other consumer of `currentEnergyLevel`
