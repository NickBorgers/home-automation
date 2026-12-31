# Lux-Target Lighting (Design)

**Status:** Rollout steps 1 to 3 and 5 are built. Step 4 is done for the Kitchen, the Pantry and the two chandeliers. The Living, Kitchen, Pantry, Mud, Entryway and Sitting Chandelier ship in `active` mode. The Living, Kitchen, Entryway and Sitting Chandelier `daylight_factor` and `calibration` were measured on 2026-10-31 and 2026-11-01 with a handheld lux meter. The Pantry and Mud were measured with the meter on 2026-11-02 and 2026-11-05. The Mud was split out of the Pantry on 2026-11-05. `lux_scale` is still a guess. See "Implementation notes" at the end.

## Summary

The ceiling cans stop recalling a Hue scene for each day phase. Instead, each room follows a curve of target brightness (lux) and color temperature (kelvin) that changes smoothly through the day. Every minute, the lighting plugin estimates how much daylight is in the room. The cans supply only the difference. On a sunny day they dim or switch off. On a cloudy day they brighten.

Accent lights keep their per-phase scenes. The Kitchen and Pantry under-cabinet task strips no longer use scenes. They follow their room's cans as "follower lights" (see "Which lights are controlled").

A manual change to a room's lights now holds until that room goes off and on again, until everyone is asleep, or until reset runs. Day phase changes no longer undo it. This fixes the evening problem, where someone turns the lights up and the system turns them back down at `dusk`, `winddown` and `night`.

## Goals

- Hold a target indoor lux in each controlled room, using daylight first.
- Follow a smooth curve through the day, not steps at phase changes.
- Follow circadian guidance: bright and cool by day, dim and warm in the evening, dark during sleep.
- Accept manual changes and keep them.

## Not in scope

- Indoor lux sensors. The Apollo MSR-2 sensors have been offline since 2026-10-14. The design uses an outdoor estimate only. The control loop has one input for daylight, so an indoor sensor can replace the estimate later without a redesign.
- Presence-based evening transitions. Interior presence tracking comes later. The curve will then be able to move with behavior (for example, "people left the kitchen after dinner") and not only with the clock. This design keeps the curve position as one input, so presence can drive it later.
- Changes to the primary suite. The `sleephygiene` plugin owns those lights during sleep and wake.

## Which lights are controlled

Each room splits its lights into three roles.

| Role | Controlled by | Examples |
|------|---------------|----------|
| Cans (ambient) | Lux target. White light only, brightness and kelvin. | `light.living_cans`, `light.kitchen_cans`, `light.pantry`, `light.mud`, `light.entryway_chandelier`, `light.sitting_chandelier` (brightness only) |
| Accent | Per-phase Hue scene, as today | `light.living_accent` (TV, window wall) |
| Task (follower) | Follows the cans: `floor_pct + gain * cans %`, brightness only unless `send_kelvin` | `light.kitchen_main_lights` (Kitchen Under Cabinet), `light.pantry_under_cabinet` |
| Task (scene) | Companion scene, as today. No room uses it now. | none |

Controlled rooms: **Living** (`light.living_cans`), **Kitchen** (`light.kitchen_cans`, 7 cans) and **Pantry** (`light.pantry`, 6 cans) and **Mud** (`light.mud`, 2 cans). **Entryway** (`light.entryway_chandelier`) and **Sitting Chandelier** (`light.sitting_chandelier`) are Lutron Diva dimmers: brightness only, no color temperature. Next: Sitting, N Office.

The Pantry has no occupancy sensor and no Hue scene group. It is its own room entry with the Kitchen's `conditions` copied, so it turns on when the Kitchen is occupied and off when nobody is home and awake. The Mud is the same: its own room entry, the same `conditions`, no strip. Before 2026-11-05 the Mud cans were part of the Pantry's 8-can entity `light.pantry_cans`. They are now a separate room, so each turns off through its own room entry.

The two chandeliers also have no scene group and no area. They are on whenever someone is home and awake (`isAnyoneHomeAndAwake`), with no occupancy sensor. Their room entries set `color_temp: false`, so the plugin sends only `brightness_pct` and `transition`, never `color_temp_kelvin`. It records no kelvin in shadow state (`targetKelvin` is 0) and compares only brightness when it looks for manual changes.

The room's existing `conditions` (presence, TV, sleep, wake sequence) still decide `on`, `off` or `skip`. The lux target only decides *how bright and how warm* the cans are when the room is `on`.

## Target curve

The curve is a list of points. Each point is tied to a sun event or a schedule time from `schedule_config.yaml`. After noon, every point is a schedule time. A sun point after noon can land after `dusk` in summer, which would make the curve dip and then climb. Between two points, the target slides smoothly. Lux slides on a log scale, because the eye sees brightness roughly logarithmically. Kelvin slides in mired (one million divided by kelvin), because equal mired steps look like equal color steps.

| Point | Anchor | Target lux | Kelvin |
|-------|--------|-----------:|-------:|
| Dawn | sun `dawn` | 300 | 4000 |
| Noon | sun `noon` | 300 | 4000 |
| Dusk (after dinner) | schedule `dusk` | 100 | 3000 |
| Wind-down | schedule `winddown` | 30 | 3000 |
| Night, awake | schedule `night` | 5 | 3000 |
| Asleep | `isEveryoneAsleep` | 0 (off) | — |

The kelvin range is 3000 K to 4000 K on purpose. The cans are fully tunable, but the other lights in these rooms are fixed at 3000 K, and the under-cabinet strips fade between 3000 K and 4000 K. Matching that range keeps the room one color. At night, the dimming does the circadian work: color temperature has a smaller effect than brightness.

The 100 → 30 slide from `dusk` to `winddown` is a compromise. It keeps the room comfortable after dinner. It reaches the circadian limit (about 30 lux at warm color) before bed.

Each room can scale the whole curve. For example, a hallway might use `lux_scale: 0.5`.

```mermaid
xychart-beta
    title "Target lux through the day (example: dawn 06:30)"
    x-axis ["06:30", "12:00", "19:30", "22:15", "23:00"]
    y-axis "Lux" 0 --> 320
    line [300, 300, 100, 30, 5]
```

## Manually switched fixed-white mix

An optional `color_mix` in `hue_config.yaml` puts two fixed-white dimmers on the house curve. People
switch the room; the plugin picks the level. A qualifying `off` → `on` report from either light can start
the mix, whether triggered by a person or an automation. The configured Pico's on press also starts it.

- **Color.** The curve's Kelvin sets the balance at full output. The warm light is full. The cool light
  goes linearly from off at `warm_kelvin` to full at `cool_kelvin`, clamped outside those endpoints. This
  approximates the house color; it does not send color-temperature commands.
- **Brightness.** With calibration tables, both lights then dim by the same share of their lux until
  together they give the curve's lux times `lux_scale`. The warm light stays at 1% or more. Without
  tables, the mix follows only Kelvin and the warm light stays full. Daylight is not subtracted, so
  this suits a room that gets little of it.
- **Task light.** With `task_light` set, a Pico on press while the lights are on switches to that level.
  The next press returns to the curve. Task light stays until a press, a change by hand, or off. When the
  curve is already at least as bright, the press goes to the curve instead.

Pico commands request a zero-second transition instead of the dimmers' default fade. Curve updates and
activation from a light's state report still use the default fade.

```yaml
# Made-up example; set entity and device IDs only in deployment configuration.
color_mix:
  warm_light: light.example_warm
  cool_light: light.example_cool
  warm_kelvin: 3000
  cool_kelvin: 4000
  pico_device_id: example-pico  # Optional; task_light needs it
  # Optional from here on. Set both tables or neither. Each must end at 100%.
  lux_scale: 1.0
  warm_calibration: [{brightness_pct: 50, lux: 40}, {brightness_pct: 100, lux: 120}]
  cool_calibration: [{brightness_pct: 50, lux: 60}, {brightness_pct: 100, lux: 180}]
  task_light: {warm_pct: 60, cool_pct: 0}
```

```mermaid
flowchart TD
    On[Qualifying light turn-on] --> Mix[Apply the curve]
    PicoOn[Pico on] --> IsOn{Room already on?}
    IsOn -->|No| Mix
    IsOn -->|"Yes, at task light"| Mix
    IsOn -->|"Yes, not at task light"| Brighter{Task light set and<br/>brighter than the curve?}
    Brighter -->|No| Mix
    Brighter -->|Yes| Task[Apply task light]
    Tick[House curve tick] --> Following{Both lights still match the last command?}
    Following -->|"Yes, on the curve"| Adjust[Update the lights that changed]
    Following -->|"Yes, at task light"| Leave[Leave both lights alone]
    Following -->|No, or not following| Leave
    Off[Pico off] --> Stop[Stop following and turn both lights off]
```

An off room never comes on from a curve tick. A curve tick stops tracking if reported brightness or
power differs from the last command; a change restored before a tick may go undetected. Once tracking
stops, turn both lights off and start a new session to resume, or press Pico on. If that press gives task
light, press once more for the curve. An automation meant to turn the whole room off should target both
lights, not just one.
Before enabling the mix, make sure the Pico is not also bound in `pico_config.yaml` or another
automation. Do not put the pair under separate automatic scene or lux control.

## Control loop

Every 60 seconds, for each controlled room that is `on`:

```mermaid
flowchart TD
    Tick[60 s tick] --> Cond{Room condition<br/>= on?}
    Cond -->|off / skip| Stop[Do nothing<br/>existing logic handles it]
    Cond -->|on| Ovr{Manual override<br/>held?}
    Ovr -->|Yes| Hold[Leave lights alone]
    Hold -.-> Nudge[Sample target and cans when due]
    Ovr -->|No| Xmas{Room's Christmas scene<br/>applies?}
    Xmas -->|Yes| Recalled{Recalled for<br/>this phase?}
    Recalled -->|Yes| Scene[Leave cans and followers<br/>to the scene]
    Recalled -->|First attempt or retry due| Recall[Evaluate the room:<br/>recall the scene]
    Recall -->|Recalled| Scene
    Recall -->|Rejected| Accent[Recall the accent scene]
    Accent --> Target
    Recalled -->|Waiting to retry| Target
    Xmas -->|No| Target[Target lux + kelvin<br/>from curve]
    Target --> Day[Daylight estimate =<br/>outdoor lux, smoothed<br/>× room daylight factor]
    Day --> Need[Needed = target − daylight]
    Need --> Off{Needed below<br/>off threshold?}
    Off -->|Yes| CansOff[Cans off]
    Off -->|No| Bri[Brightness % from<br/>room calibration]
    Bri --> Delta{Change large<br/>enough?}
    Delta -->|No| Skip[No command]
    Delta -->|Yes| Send[light.turn_on<br/>brightness_pct, color_temp_kelvin,<br/>transition 30 s up, 60 s down]
    Send -.-> Confirm[Check late reports against fade history<br/>and reported member starts]
    Reset[Lighting Reset] -.->|Keep unexpired fades| Confirm
```

### Daylight estimate

`sensor.weather_station_illuminance` reports outdoor lux. Each room has a `daylight_factor`, the share of outdoor light that reaches the room's working height. Typical homes fall between 0.5% and 5%.

The plugin smooths the outdoor reading over about 5 minutes. A passing cloud then does not make the cans pump up and down.

Known limits of an outdoor estimate:
- Blinds and curtains are invisible to it. Closed blinds make the room darker than the estimate, so the cans stay too dim. A person can override.
- Low sun shining straight in a window makes the room brighter than the estimate.
- A sensor fault or an unavailable reading must not leave the room dark. If the reading is missing or stale, the plugin treats daylight as 0 and lights the room to the full target.

### From lux to brightness

Each room has a short calibration table: the lux the cans give at a few brightness levels, measured at night with no daylight. Hue dimming is not linear, so three points (for example 25%, 50%, 100%) are better than one. The plugin interpolates between them. Below the first point it interpolates from 0% = 0 lux, and above the last point it gives 100%. A table needs no 100% point.

### Avoiding flicker and churn

- **Off threshold with hysteresis.** The cans turn off when the needed lux falls below the lux at 1% brightness. They turn back on only when it rises 50% above that level.
- **Minimum change.** For an unchanged on/off target, the plugin sends a command when brightness moves by at least 3 percentage points or color temperature by at least 100 K. See **Restart and reset fade** for the exception when reset restores an off group member.
- **Long transitions.** Changes are not visible as steps. A command that raises brightness by at least the minimum step uses a 30-second transition (`luxTransitionUp`), so a room brightens quickly when its target rises. A command that lowers brightness, turns the room off, or changes only color temperature uses a 60-second transition (`luxTransition`), so a room dims gently when its target falls. A follower strip uses the transition of the cans command it follows. A light that was dark keeps the short profile below. The decision text and shadow state report the transition actually sent.
- **Slew limit.** A lit room never moves more than 25 percentage points or 400 K from the last command in one tick (`maxBrightnessStep`, `maxKelvinStep`). A bigger gap closes over several ticks. The minimum-change rule applies after the limit. The 25-point step was judged invisible over a 60-second fade; fades up are twice as fast, so the same step is a little steeper there; the 400 K step is a conservative, untested guess. Turning on from dark (the fast 5-second profile, kept quick for room entry) and turning off are not limited. A presence override that raises brightness is not limited either: a person who walks in expects the room to respond in one 30-second fade, not over several minutes. The drop after the room empties is limited. Follower strips follow the limited cans value.
- **Restart and reset fade.** The plugin forgets its last command on restart and on reset. If the cans are already on, it starts from their reported brightness and color temperature, so the room fades with the normal transition for its direction (30 s up, 60 s down) and the slew limit instead of jumping to the target. A room that is really off, or whose cans report no brightness, still turns on with the short transition. A follower strip that is already on also uses the cans' transition. When reset resumes active lux control with an on target, a known off group member makes the plugin send the normal group command even if the group already reports the target. The command uses the usual slew limits and fade. If member information is missing, the aggregate report still determines whether to send a command.
- **Presence arrivals.** When a room turns on because someone arrived, the first command uses the existing short transition (`maxReturnHomeTransition`). Long transitions on lights that are off can fail on the Hue bridge.

## Manual override

### What counts as a manual change

A manual change is any change to a controlled light that this plugin did not command. Examples: the Hue app, a Hue dimmer switch, the Home Assistant UI, or a voice assistant.

The plugin remembers the current and immediately preceding commands: where each fade starts, where it ends, and how long it takes. It checks every report the moment it arrives. A report that arrives during the 1 s bridge-lag window may match either fade, so back-to-back transitions do not mistake a delayed report from the preceding fade for a manual change. After that window, a report off the path stops the plugin at once: it sends nothing until the confirmation read below decides.

The plugin records each command, for the cans and for each follower light, before it sends it. Some lights report their new level while the service call is still in flight. That report must be compared with the new command. Compared with the one before it, it looks like a manual change. If the send fails, the plugin puts the earlier record back.

- A report counts as the plugin's own change when it is on the fade's path. The path runs from where the fade was 1 s ago (reports can arrive late) to the commanded value.
- A color-temperature-controlled light reporting active `xy` or `hs` mode with a valid matching color
  attribute is outside a Kelvin fade. The confirmation read and group-member checks use the same rule, so
  a Hue color scene holds the room even when its brightness stays near the target. A mode without valid
  color data is treated as unavailable, and stale XY/HS attributes are ignored when `color_mode` says
  `color_temp`. Other color modes are not interpreted because their reports cannot be distinguished
  reliably from integration-specific transitional data.
- A report more than 1.5% brightness or 50 K behind that path is manual. A fade never moves backward, so a move against its direction is a person. Example: during a fade down, any turn up.
- A report more than about 5% brightness or 150 K past the commanded value is manual.
- Lighting Reset starts a fresh fade from the reported level. Earlier fades still count during hold
  confirmation until their own late-report windows expire: resetting does not stop reports already in flight.
- A brightness or color report off the path is confirmed before the room is held. The rule: a reading that the plugin's own fade could explain is never evidence of a person. A bridge can deliver a light's reports minutes late and out of order, during a fade and after it, so a late report can show any level the fade passed through. Its arrival time does not tell how old its level is: a report that arrives two minutes after the fade can show the level from the first second of the fade. So the plugin reads the light again 5 s later and decides:
  - Back on the path: no hold.
  - Off the path in a way the fade cannot explain: a person, so the room is held. That is a light that reads off, a level or color outside the range the fades pass through (from each fade's start to its target, give or take 5% or 150 K), or a report that arrived more than 3 min after the fade ended (the late-report window). A big jump during a fade and any change made after the window hold on the first read. The range covers every fade whose own late-report window is still open, not just the latest. A slew-limited dimming sends a new fade each tick, so a late report can show a level from any earlier step.
  - Off the path but within the fade's range, reported within the window: the plugin cannot tell yet. It reads again every 5 s until the window ends. A newer report on the path clears the check. When the light is still off the path at the end of the window, the plugin cannot tell a late report from a person. It sends its command once more, with a short transition from the light's reported level, instead of holding. If a target-affecting input changed while the check was pending, it evaluates current inputs instead of re-sending the obsolete command; normal transition and slew limits still apply. The bridge then reports the lights again. The re-sent command is sent once: an off-path reading after it is held the same way (once its own window ends, if it is within that fade's range). If the plugin may not write to the lights at that moment (the room left active mode, or read-only), it clears the check without holding.
  - When a fade started from off, its starting color temperature is unknown, so any color is within its range.
  - The loop sends no command while the check runs, so a person's change is not overwritten while the plugin waits. If an evaluation was skipped during the check (a tick, a presence or condition change) and the check clears, the room is evaluated at once instead of at the next tick. If the read fails, the first report decides.
  - Cost: a person who sets a level within the fade's range, within 3 min of the fade ending, sees the plugin's level come back once, when the window ends. Setting it again holds the room. A change outside the range, or after the window, holds within seconds.
- A light group that lists its member lights (the `entity_id` attribute, as on a Hue room or zone group) is judged per member, with each member's own report time (`last_updated`). Home Assistant computes the group's brightness and color as the average of the members' last reports, and the bridge can report the members one at a time, minutes apart. So the group's level can mix levels from different moments. A member on the fade path, or at the commanded values within the normal tolerances, agrees, however old its report is: a bulb that reached its target sends no new report. When a group turns on from off, a member may also retain a level from the preceding off transition; during the late-report window, that level is verified with the normal wait-and-resend path instead of creating a hold. For each relevant fade, the controller includes that member's reported level before the command in the range check. Confirmed reports attributed to a Home Assistant user use the modeled range. The modeled group start can differ from those reports, for example when the bridge retained levels from a preceding transition. A member outside both the modeled and observed range is still off-path. A member whose last report is from before the command is not evidence either way, so it counts as explained. The room is held when any member off the path cannot be explained. When the cans list no members (a single light), or a member cannot be read, the group's own report decides. The hold log records the member count, the members off the path, and how many of them the fade could not explain. Off-path member diagnostics record the difference, report time, state, brightness, color mode and Kelvin. They use the member's index in the group listing and log unexplained reports at info level.
- Why this rule: earlier versions told a late report from a person by its arrival time (a 1 s report lag, a 5 s settle margin, "fresh" meaning it arrived after the fade ended, per-member report times). Each one held a room when a report arrived later than assumed. The last case: every member of a 7-bulb group reported the target 6 s after a turn-on, then each member reported a level from the first second of the fade, one at a time, 20 s to 2 min later, and Home Assistant kept that level. The lights were at the target the whole time. Only the range a reading lies in, and a fresh write to the bridge, can tell these apart.
- After a restart, the plugin may start a fade from the reported level without knowing about an earlier fade.
  A member that reports it is on during that first fade can still be reporting the earlier fade.
  If neither the group nor the member report names a user, the plugin uses the same wait-and-resend check.
  A user-attributed adjustment still uses the modeled fade range.
- A turn-on or turn-off against the command is not confirmed; it holds at once unless the Home Assistant
  state context has a parent, which identifies a known automation. Automation-originated reports do not
  create a manual hold. Reports with a user context and reports whose origin Home Assistant cannot identify
  remain eligible to hold. Correlation logs record the entity, report source and time, command time and
  transition window, and the reason the report was accepted or ignored.
- A contrary turn-on after a commanded off is manual. The plugin repeats it without a transition and keeps the reported brightness and color, so the stale off transition cannot win.
- Limits: when the cans were off, their starting color temperature is unknown, so color is not compared until the 5 s turn-on fade ends. Brightness is always compared.
- A change made through Home Assistant by another user also counts. The state's `context.user_id` names who made it. The plugin's own calls carry the plugin's user ID.

Other plugins that drive lights (`sleephygiene`, the music light show) are excluded by their user ID or because the room is in `skip`.

### What a manual change does

The room enters **held** state. While held:
- The lux loop does not touch the cans.
- Day phase and sun event changes do not re-fire the room's accent scene either. The person set the room the way they want it, and that covers the whole room.
- The existing `off` conditions still apply. If everyone leaves, the room still turns off.

### What clears the hold

| Event | Why |
|-------|-----|
| The room turns off and then on again, by any cause | A new "session" in the room. |
| `isEveryoneAsleep` becomes true | The day is over. |
| `isAnyoneHome` becomes false | The house is empty. |
| `reset` runs | The next command starts from the cans' reported state and fades to fresh values. Recent fades are retained only to check delayed reports. |
| Someone turns the room's hold helper off in Home Assistant | A person released the hold by hand. |

A day phase change does **not** clear the hold. This replaces today's behavior, where every phase change re-fires every room.

### The hold survives a restart

Each room in `active` mode stores its hold in a Home Assistant helper, `input_boolean.lux_hold_<room>`. The room name is lowercased, and every other character becomes `_`. For example, the Kitchen uses `input_boolean.lux_hold_kitchen` and the Sitting Chandelier uses `input_boolean.lux_hold_sitting_chandelier`.

- The plugin turns the helper on when the room becomes held. It turns the helper off when the hold clears.
- At startup, the plugin reads the helper. If the helper is on and the room's conditions still turn the room on, the hold comes back and the lights get no command. If the room's conditions say anything else, an event that ends a hold happened while the app was down, so the plugin turns the helper off.
- The plugin subscribes to and reads every active room’s hold helper before its startup darkness sample. It processes helper changes that arrive after the startup snapshot. That sample can change `isDarkOutside` and re-evaluate rooms, and a held room must already be held then, so it gets no scene and no lux command. The check against the room's conditions runs after the sample, so a condition on `isDarkOutside` sees the fresh value.
- Turning the helper off in Home Assistant releases the hold, and the next command follows the curve. Turning it on holds the room.
- A missing helper only logs a warning. The hold still works in memory, but a restart forgets it.
- In `READ_ONLY` mode the plugin reads the helper but never writes it.

### Note on existing documentation

`LIGHTING_CONTROL.md` documents the same per-room hold behavior. Rooms in `active` mode use it. Before lux-target
lighting, the code (`manager.go`) had no override detection.

### Nudge events

The plugin logs when a lux hold starts and ends, with periodic samples while the room is on
and the cans reading is valid. After a Home Assistant connection loss, sampling waits for a
fresh cans observation. The events capture the cans level and the curve's target for later comparison. See the [nudge event schema and restart rules](../reference/NUDGE_EVENTS.md).

## Interaction with existing behavior

| Existing feature | Behavior with lux targets |
|------------------|---------------------------|
| Room `conditions` | Unchanged. They decide on, off or skip. |
| TV playing (`skip`) | Unchanged. Hue Sync owns the lights. The room marked `tv_room` still publishes its target as `tvRoomTargetLux`, and the TV plugin sets the TV and sync box brightness from it ([TV_BRIGHTNESS.md](TV_BRIGHTNESS.md)). |
| Primary suite, `sleephygiene` | Not converted. Sleep and wake stay as they are. |
| `increase_brightness_if_true: isHaveGuests` | Multiplies the target lux by a factor (proposed 1.5). |
| Presence target override | A configured presence variable multiplies the curve's cans brightness in selected phases. It never bypasses a manual hold and never recalls a scene. Only the Kitchen and the Pantry use presence overrides. Each uses its own variable — `isKitchenOccupied` for the Kitchen, `isPantryOccupied` for the Pantry — both logical outputs of Frigate camera room presence. The Living room and the Mud room do not. |
| `READ_ONLY=true` | Logs what it would send and records the decision in shadow state. |

## Configuration sketch

```yaml
lux_curve:
  points:
    - { anchor: sun.dawn,          lux: 300, kelvin: 4000 }
    - { anchor: sun.noon,          lux: 300, kelvin: 4000 }
    - { anchor: sun.goldenHour,    lux: 150, kelvin: 3000 }
    - { anchor: schedule.dusk,     lux: 100, kelvin: 3000 }
    - { anchor: schedule.winddown, lux: 30,  kelvin: 3000 }
    - { anchor: schedule.night,    lux: 5,   kelvin: 3000 }
  outdoor_sensor: sensor.weather_station_illuminance
  smoothing_minutes: 5
  tick_seconds: 60
  dark_below_lux: 30
  light_above_lux: 80

rooms:
  - hue_group: Living
    # ... existing conditions unchanged ...
    lux_control:
      mode: log_only            # log_only | active
      cans: light.living_cans
      accent_scene_group: Living Accent
      daylight_factor: 0.02     # measured during calibration
      lux_scale: 1.0
      calibration:              # lux at working height, cans only, at night
        # WARNING: Leaving these at zero makes the cans ignore daylight and never dim in sunlight.
        - { brightness_pct: 25,  lux: 0 } # TODO: fill in from calibration
        - { brightness_pct: 50,  lux: 0 } # TODO: fill in from calibration
        - { brightness_pct: 100, lux: 0 } # TODO: fill in from calibration
```

## Shadow state

The lighting plugin publishes `isDarkOutside` to `input_boolean.dark_outside`. It turns on below
`dark_below_lux` and off above `light_above_lux`; values inside that band retain the previous state.
The same smoothed outdoor reading used by lux control drives this state. When the sensor is missing
or non-numeric, dusk, winddown, and night are dark and the other day phases are light.

`/api/shadow/lighting` exposes the shared decision in `darkOutside` and a per-room `luxControl` block:

| Field | Meaning |
|-------|---------|
| `curvePoint` | The two points the curve is between, and the position |
| `targetLux`, `targetKelvin` | Target from the curve |
| `outdoorLux`, `daylightEstimate` | Smoothed outdoor reading, and the room estimate |
| `neededLux`, `brightnessPct`, `goalBrightnessPct` | What the cans must supply, the brightness last commanded (after the slew limit), and the brightness the target asks for |
| `held`, `heldSince`, `heldReason` | Manual override state |
| `followers` | Per follower light: `pct` (last commanded percent, 0 = off). Also `cansPct` (cans brightness the strip was computed from). For a follower with `send_kelvin`: `kelvin` (the commanded Kelvin). For a strip with a `cct_curve`: `targetKelvin` (the cans' commanded Kelvin), `cctFloorPct` (lowest brightness that reaches it), `cctCeilingPct` (highest brightness not cooler than it) and `estimatedKelvin` (the strip's Kelvin at `pct`, from the curve) |
| `decision` | Why the last tick did or did not send a command |

## Calibration (once per room)

Aim for ±20% to ±30%, not more. The eye reads brightness on a log scale, so a small error is hard to see.

**Tools.** A handheld lux meter (about $15 to $30) is the most reliable. An Android phone app is good enough, because Android gives apps the light sensor. iPhone apps estimate from the camera and are rougher.

**Instrument used.** The four main rooms were measured with a handheld lux meter on 2026-10-31 and 2026-11-01, read at hand height, flat and facing up. The meter reads about 81% of `sensor.weather_station_illuminance` outdoors. A factor is the meter's indoor reading divided by the station value, and the code multiplies the station value by it again. So the 81% cancels and the daylight estimate is in the meter's units, the same units as the calibration tables. The raw readings are in [LUX_CALIBRATION_2026-10-31.md](../reference/LUX_CALIBRATION_2026-10-31.md).

**1. Calibration table (at night, no daylight)**

1. Turn off every other light, including accents and the TV. Close the blinds.
2. Set the cans to 4000 K at 25%, 50% and 100% brightness.
3. Hold the sensor flat and facing up, at table or sofa-seat height.
4. Read three or four spots where people sit. Average them. Record one lux value for each brightness.

**2. `daylight_factor` (bright overcast day, cans off)**

1. Read the indoor lux where people sit. At the same moment, read `sensor.weather_station_illuminance` in Home Assistant.
2. Divide indoor by outdoor.
3. Repeat three or four times and average. Typical values are 0.005 to 0.05.

Without a meter, tune `daylight_factor` by eye. In `log_only`, shadow state shows when the cans would switch off. Adjust the number until that matches when the room feels bright enough on a sunny day.

**3. Put the values in the room's config**, then set `calibrated: true`.

**Check that the cans can reach the target.** If 100% gives far less than the 300 lux target, the cans sit at 100% all day and the curve has no effect. Set `lux_scale` below 1 so the curve fits what the cans can do.

The values that ship in `hue_config.yaml` are rough guesses. Replace them with measurements.

Indoor sensors, when they come back, read light at the ceiling or wall, not at the working height. They would need the same comparison against a hand-held meter.

## Hue setup

**Follower lights (under-cabinet strips).** A room's `lux_control` may list `follower_lights`. Each tick, when the loop commands the cans, it also sends each follower `brightness_pct = clamp(floor_pct + gain * cans_pct, 1, 100)`, with no color temperature and the same transition as the cans command (a strip that was dark gets the short return transition). Normally, the loop turns followers off when the cans turn off. During the `night` phase, it skips followers listed in [`all_night_lights`](./LIGHTING_CONTROL.md#all-night-lights), so turning off the cans does not turn those followers off. The minimum-step rule uses the strip's own last-sent value. `floor_pct` and `gain` are per-strip, user-chosen starting guesses. Tune them later.

| Strip | `floor_pct` / `gain` | Cans 100% | Cans 50% | Cans 10% |
|-------|---------------------|----------:|---------:|---------:|
| Kitchen Under Cabinet (`light.kitchen_main_lights`), dim-to-warm | 20 / 0.8 | 100% | 60% | 28% |
| Pantry under cabinet (`light.pantry_under_cabinet`), fixed 3000 K | 20 / 0.8 | 100% | 60% | 28% |

The Kitchen strip is dim-to-warm: its color temperature falls as it dims. Its `cct_curve` records how.

**Follower color temperature (`send_kelvin`).** A follower with adjustable white, such as a white-ambiance
bulb in a lamp, may set `send_kelvin: true`. It then gets `color_temp_kelvin` with every brightness:

- With cans that take color temperature, it gets the cans' commanded Kelvin (after the slew limit).
- With brightness-only cans (`color_temp: false`), it gets the curve's Kelvin, which the cans never get.
  In Bright mode it gets the Bright scenes' Kelvin (2700 K), the same as color cans would.
- A follower without it stays brightness-only. Such a bulb keeps whatever color temperature a scene or a
  person last left it at, so set `send_kelvin` on every follower that can take a Kelvin.
- The minimum-step rule covers Kelvin too: a change of at least the cans' minimum Kelvin step re-sends the
  follower, even when its brightness has not moved.
- `send_kelvin` and `cct_curve` cannot both be set. A `cct_curve` strip is brightness-only and gets its
  color from its brightness.
- Manual-change detection compares the follower's color temperature, as for color cans (see below).

Example (made-up names): a room whose ceiling light is a brightness-only dimmer, with two lamps that follow it
at the same percent.

```yaml
lux_control:
  cans: light.example_chandelier
  color_temp: false
  follower_lights:
    - entity: light.example_lamp_left
      floor_pct: 0
      gain: 1.0
      send_kelvin: true
    - entity: light.example_lamp_right
      floor_pct: 0
      gain: 1.0
      send_kelvin: true
```

**Strip color-temperature curve (`cct_curve`).** A follower may list `cct_curve`: points of brightness and the Kelvin the strip shows there. The plugin treats the cans' commanded Kelvin as the strip's target. It computes the lowest strip brightness that reaches that Kelvin (`cctFloorPct`) and the highest brightness that is not cooler than it (`cctCeilingPct`), by linear interpolation. The strip gets the `floor_pct + gain * cans_pct` value, held between those two. So the strip is never dimmer than its color needs, and never brighter, because a brighter dim-to-warm strip is a cooler one. Between the warmest and coolest points the floor and the ceiling are the same, so the color decides the strip's brightness. At or below the warmest point the brightness curve decides, up to that point's brightness.

- The strip is brightness-only. The plugin never sends it a Kelvin.
- A target at or warmer than the warmest point (3000 K for the Kitchen) gives no floor and a ceiling at that point's brightness (49%). A target cooler than the coolest point gives that point's brightness.
- Shadow state and the `Lux control sending follower command` log line carry `cans_pct`, `target_kelvin`, `cct_floor_pct`, `cct_ceiling_pct` and `estimated_kelvin`.
- A manual strip change holds the whole room (see below).

Kitchen strip curve, measured by eye on 2026-11-08 (issue #1263). Method: the plugin set the cans to each Kelvin at 50% brightness, Nick set the Lutron dimmer until the strip looked the same, and the strip brightness was read back from Home Assistant. Rounds ran in the order 3000, 4000, 3500, 3250, 3750 K. One run per point, with no instrument. Expect about 5 percentage points of error.

| Cans Kelvin | Strip brightness (HA, of 255) | Strip % |
|------------:|------------------------------:|--------:|
| 3000 | 124 | 49 |
| 3250 | 193 | 76 |
| 3500 | 226 | 89 |
| 3750 | 242 | 95 |
| 4000 | 255 | 100 |

Limits: 4000 K was reached only at 100%, so a true 4000 K may need more. Nothing below 3000 K was measured. No repeat run, no increasing-versus-decreasing check (hysteresis), and no check along the strip. A first 3750 K reading (224) was replaced by 242 when Nick judged it closer. The 3500 K point was not rechecked. This curve replaces the earlier estimate of about 3200 K at 60%: the curve gives about 3100 K at 60%. The Pantry strip has a fixed color, so the warmth reason does not apply to it. It copies the Kitchen mapping by user choice, because the user said it is roughly as bright as the Kitchen strip. It was not measured.

<a name="follower-manual-holds"></a>

Normally, a manual change to a strip holds its whole room, the same as a manual change to the cans. During the `night` phase, reports from followers listed in [`all_night_lights`](./LIGHTING_CONTROL.md#all-night-lights) are ignored and do not start a hold. A strip is part of its room: the Kitchen under-cabinet strip follows the Kitchen. The cans and the strip are both left alone until the hold clears. The strip's rule for what counts as manual matches brightness-only lights: kelvin is ignored. A follower with `send_kelvin` is the exception: the plugin sends it a Kelvin, so its rule matches color cans. A report whose color temperature is off the commanded fade path holds the room, and a report of the plugin's own Kelvin does not. While a follower turns on from dark, its starting color temperature is unknown, so color is not compared until that fade ends. During a running fade, a report on the fade path or within the brightness range (and, for `send_kelvin`, the Kelvin range) of overlapping fades is the plugin's own change, not a manual change.

The cans stay in their Hue rooms. A Hue light belongs to one room but can sit in many zones, so the plugin drives cans and accents through separate zones.

| Room | Hue groups | Hue work |
|------|------------|----------|
| Living | Room = 4 cans + TV. Zones `Living Cans` and `Living Accent` (couch, floor gradient, kids hall, TV). | Create six scenes on the `Living Accent` zone: `morning`, `day`, `sunset`, `dusk`, `winddown`, `night`. This gives `scene.living_accent_<phase>`. |
| Kitchen | Room = 7 cans only. Under-cabinet is a separate Home Assistant light. | None. The plugin stops recalling `scene.kitchen_<phase>` and no longer recalls `scene.kitchen_under_cabinet_<phase>`. The six under-cabinet scenes stay in Home Assistant, unused. The strip follows the cans. |
| Pantry | 6 cans (`light.pantry`). No scenes are used. The under-cabinet strip follows the cans. | None. The room entry has no `accent_scene_group` and no `hass_area_id`. Turn-off targets `light.pantry` (and the strip) directly. |
| Mud | 2 cans (`light.mud`). No scenes, no strip. | None. Same as the Pantry. Turn-off targets `light.mud` directly. |
| Entryway, Sitting Chandelier | One Lutron Diva chandelier each. Brightness only. No scenes are used. | None. No `accent_scene_group`, `color_temp: false`. The Sitting Chandelier has no `hass_area_id`, so turn-off targets the chandelier entity directly. The Entryway uses `hass_area_id: entryway`, so turn-off also covers the Entryway wall light. |
| Sitting | Lamps. No cans. | None. They stay on scenes. |
| Main Living Space (zone) | Kitchen cans, living cans and accents together | None. Its scenes reset the cans, so avoid recalling them by hand. |

Keep the old `scene.living_<phase>` scenes until the Living runs in `active` mode. In `log_only` mode the plugin still recalls them, and they allow a rollback.

Turn off any Hue-bridge automation on a controlled room: the "Natural light" schedule, timers, routines, and buttons set to "time-based light". Home Assistant cannot see these, and they would fight the lux loop. Plain button presses are fine; they count as manual changes.

## Rollout

1. Build the curve, the loop, the hold logic and shadow state. Living runs in `log_only`.
2. Calibrate the Living. Watch shadow state for a few days, sunny and cloudy.
3. Switch the Living to `active`.
4. Add the Kitchen, Pantry and Sitting one at a time. The Kitchen, the Pantry, the Entryway and the Sitting Chandelier are done (phone-app calibration, `active`). Sitting remains. The Kitchen and Pantry under-cabinet strips now follow the cans instead of using scenes (step 4 follow-up).
5. Turn on the manual hold for every room, including rooms still on scenes. This fixes the evening problem everywhere, even before every room has lux control.

Step 5 does not depend on the lux loop. It could ship first.

## Implementation notes

What the code does, where it differs from the text above, and what is left.

- **Code:** `luxcurve.go` (curve and math), `luxcontrol.go` (loop, hold, shadow state), `luxanchors.go` (sun and schedule times), all in `internal/plugins/lighting/`.
- **Sun times are for the local calendar day.** The sun calculator asks suncalc for local noon of the local date, and the anchors reload when the local date changes. suncalc's own day rolls over at solar midnight (about 01:30 local here), so asking with "now" returned yesterday's sun times from 00:00 to about 01:30 and lifted the target to about 150 lux (fixed 2026-10-31). The target must never rise between 22:00 and sunrise.
- **Living, Kitchen, Entryway and Sitting Chandelier use handheld-meter calibration.** Measured 2026-10-31 (daylight factors, 13:10 to 13:30 local) and 2026-11-01 (dark tables, about 19:59 to 20:40 local). The meter reads about 81% of `sensor.weather_station_illuminance` outdoors, which cancels out in `daylight_factor`. Every reading is kept in [LUX_CALIBRATION_2026-10-31.md](../reference/LUX_CALIBRATION_2026-10-31.md). `calibrated: true` only lets the config load, because the loader refuses `mode: active` without it. `lux_scale` is still a guess (cans 0.5, chandeliers 0.2) and is the next decision.
- **The Pantry and Mud use meter calibration.** The Pantry cans table was measured on 2026-11-02 (dark, ambient 0 lux, cans only) while the Mud cans were in the same group; a wall separates the rooms, so the table is unaffected. The Pantry `daylight_factor` 0.00082 was measured on 2026-11-05 (50.0 lux indoors, cans off / station 61,311 lux). The Mud `daylight_factor` 0.00013 is a single reading (8.3 lux, cans off / station 61,615 lux). The Mud table was taken in daylight by subtracting the 8.3 lux ambient, so its low steps are noisy (meter resolution 0.1 lux). A dark re-check is welcome. The Mud `lux_scale` 0.5 is a guess, the same as the Pantry.

  | Room | Source | `daylight_factor` | Calibration (brightness % = lux) |
  |------|--------|------------------:|----------------------------------|
  | Living | meter, dark, 4000 K | 0.0011 (39.45 lux) | 5 = 0.7, 10 = 1.65, 15 = 3.0, 25 = 7.9, 50 = 30.1, 100 = 119.0 |
  | Kitchen (island) | meter, dark, 4000 K | 0.0012 (39.35 lux; workspace 0.0010) | 5 = 1.3, 10 = 3.1, 15 = 5.9, 25 = 15.8, 50 = 61.1, 100 = 237 |
  | Entryway | meter, dark, brightness only | 0.0061 (212 lux) | 5 = 2, 10 = 4.4, 25 = 12.9, 50 = 48, 100 = 111 |
  | Sitting Chandelier | meter, dark, night-use spot | 0.027 (874.5 lux, daytime spot; upper bound) | 5 = 0.8, 10 = 3.9, 25 = 23, 50 = 99, 100 = 155 |
  | Pantry | meter, dark, cans only (2026-11-02); factor 2026-11-05 | 0.00082 (50.0 / 61,311) | 5 = 1, 10 = 3, 15 = 6, 25 = 16, 50 = 64, 100 = 263 |
  | Mud | meter, daylight minus 8.3 lux ambient (2026-11-05) | 0.00013 (8.3 / 61,615, one reading) | 5 = 0.8, 10 = 1.8, 15 = 3.1, 25 = 8.5, 50 = 33.7, 100 = 131.4 |

  Each `daylight_factor` comes from a single sky condition (sun and thin cloud, station 24,000 to 39,000 lux). Re-measure under overcast and low sun. The Sitting Chandelier table was taken at the night-use spot, but its factor at the daytime spot, so 0.027 is an upper bound for the night spot (a window farther south in the room gave 0.019).
- **Kitchen is two lighting domains.** The island (the cans) is calibrated, and the table above is for it. The workspace under the cabinet (the strip, `light.kitchen_main_lights`) is task light and is kept bright on purpose. The strip follows the cans by `follower_lights` (`floor_pct: 20`, `gain: 0.8`, strip % = clamp(floor_pct + gain x cans %, 1, 100)). No config change was made for the strip. Its dark readings at the workspace spot, for the record:

  | Strip brightness | 5% | 10% | 15% | 30% | 60% | 100% |
  |------------------|---:|----:|----:|----:|----:|-----:|
  | Lux at the workspace | 2 | 5.6 | 11.3 | 36.8 | 127.5 | 500 |

  The strip warms as it dims. By eye it is near 3000 K at 60%. Strip lux is very sensitive to meter position.
- **Low end of the tables.** The lowest measured point is 5%. Below it the code interpolates from 0% = 0 lux, so the 1% point (used for the off threshold) is one fifth of the 5% lux: 0.14 lux in Living, 0.26 in the Kitchen, 0.4 in the Entryway, 0.16 in the Sitting Chandelier. The real cans give less at 1% (the cans follow roughly lux = k x pct^2, Living k about 0.012, Kitchen about 0.024), so the threshold is a little high. It does not matter: the lowest need the curve ever asks for is 1 lux (night 5 x 0.2 for the chandeliers) or 2.5 lux (night 5 x 0.5 for the cans), both inside the tables. No extrapolated 1% point was added. For the chandeliers it would be unsound: a straight line through their 5% and 10% points gives a negative lux at 1% for the Sitting Chandelier, and they do not follow a square law.
- **Expect dimmer evenings.** The phone-app tables were 3 to 4 times too low, so the same target now asks for a lower brightness. For example 40 lux in Living is now about 58%, not 100%. The lights will look dimmer in the evening than before. The chandeliers also change at night: the 1 lux night need is now above their 1% threshold, so they sit on at a few percent (about 2.5% in the Entryway, 5% in the Sitting Chandelier) where they used to be off or borderline.
- **Chandeliers are `active` and brightness only.** Entryway (`light.entryway_chandelier`) and Sitting Chandelier (`light.sitting_chandelier`) are Lutron Diva dimmers in windowed entryways. The config key `color_temp: false` (default true) makes the plugin skip `color_temp_kelvin`, record no kelvin, and ignore kelvin when it checks for a manual change. Their tables now reach 100%.
- **Christmas accent scenes.** While `isChristmasMode` is on, the accent scene and companion scenes use `scene.<snake(accent_scene_group)>_<phase>_christmas` when that entity exists and is not `unavailable`, and the normal scene otherwise. The existence of the `_christmas` scene is the opt-in for that room and phase; it is checked at each activation, so deleting it needs no restart. With only an accent variant, the cans still follow the lux curve. If the room itself has `scene.<snake(hue_group)>_<phase>_christmas`, the plugin recalls that scene for the whole room and then the accent scene, and sends the cans and follower lights nothing. The scene's existence opts the room in, but the curve hands over only when the recall for the current phase succeeds; until then the curve drives the cans and followers and the accent scene is recalled as usual. A tick that finds the scene applying but not yet recalled (after a restart, or when the scene comes back after an outage) asks for a room evaluation, which recalls it. A rejected recall falls back to the accent scene and the curve. Ticks retry after ten minutes if the scene still applies. Just before the recall, the plugin cancels the room's lux writes that wait in a service retry (`beginChristmasHandoff`), and `luxCommandContext` refuses new cans and follower writes during the recall and while the scene owns the room. Lights that neither scene contains, such as a non-Hue dimmer or a follower strip, stay at their last level. A manual change does not hold the room meanwhile. When the scene no longer applies, the cans return to the curve, also from a color at the same brightness. Holds, skips and Bright mode win over the scene. See [DAY_PHASE_MODES.md](DAY_PHASE_MODES.md#christmas-scene-variants).
- **Bright mode.** While `isBrightMode` is on, the cans go to 100% (at 2700 K when they take a color temperature) and the accent group recalls `scene.<snake(accent_scene_group)>_bright` when it exists. The shadow state records `targetSource: bright_mode`. Entering and leaving the mode is not slew limited. Holds, skips and room conditions still apply. See [DAY_PHASE_MODES.md](DAY_PHASE_MODES.md#bright-mode).
- **Dark but awake.** Opted-in rooms pause lux commands and follower updates while the toggle is on.
  The TV room continues publishing its targets for the TV and Hue Sync. The lux shadow state records
  the suppression. See [DAY_PHASE_MODES.md](DAY_PHASE_MODES.md#dark-but-awake).
- **`accent_scene_group` is optional.** A room with only cans (Kitchen, Pantry, Mud) leaves it empty. The plugin then recalls no Hue scene for the room. It recalls its companion scenes, if any; no room lists one now.
- **Presence overrides are config-driven.** `lux_control.presence_override` names the occupancy variable, eligible day phases, and `brightness_multiplier_pct`. `isKitchenOccupied` is a logical state variable emitted by the room-presence plugin from Frigate camera events; its name does not imply that a radar sensor is installed or authoritative. While the variable is true, the cans brightness the curve asks for is multiplied by that percentage, up to 100%. Daylight does not reduce the boosted level: the cans give all of it, so the boost looks the same on a sunny afternoon as after dark. Shadow state still records `daylightEstimate`. Config validation rejects a phase name that is not a day phase. Example:

  ```yaml
  presence_override:
    variable: isKitchenOccupied
    phases: [day, sunset, dusk, winddown, night]
    brightness_multiplier_pct: 200
  ```

  A signal change runs only the lux controller. Shadow state reports `targetSource` as `presence_override` or `lux_curve`; a held room still reports that source while its decision says the lights were left alone.
- **The Pantry is a room entry, not a second entity under the Kitchen.** A room holds one `lux_control` block, and the Pantry needs its own calibration and `daylight_factor`. Turn-off targeting follows three-path priority: if `turn_off_entity_id` is set, it targets that entity directly (highest priority); otherwise if `hass_area_id` is set, it targets the area; otherwise (lux-managed rooms like the Pantry with no area), it targets the lux-control cans entity. The Pantry uses the third path: its entry has no `hass_area_id`, so turn-off calls `light.turn_off` on the cans entity directly, without depending on which Home Assistant area the pantry cans sit in.
- **Follower lights are in `luxcontrol.go`** (`luxDriveFollowers`, `handleFollowerChange`). A manual strip change normally sets the room hold, except for `all_night_lights` followers [during `night`](#follower-manual-holds).
- **Hold applies in `active` mode only.** In `log_only` the plugin sends no commands, so it has nothing to compare against. Rooms without `lux_control` (step 5 for rooms still on scenes) have no light entity to watch and are not covered yet.
- **Manual changes are found by comparing values and context.** A parent context identifies a Home Assistant
  automation and suppresses a hold. A user ID alone cannot identify the plugin's own calls because the Home
  Assistant token belongs to a person, so values still provide the command correlation. A report with no
  parent and no user is logged with an unknown source rather than described as a hand change.
- **TV handoff resolves manual choices before writing.** While a room's conditions say `skip`, reports
  with an automation parent remain ordinary external-control activity. Lighting also ignores a report
  within 3 minutes after the last successful cans write's fade ends when the report carries that
  write's Home Assistant context ID and shows the commanded state. Lighting keeps that write context
  when the room enters `skip` and the fade is forgotten. Group and bridge updates can lose the
  service context or report rounded aggregate values, so some late reports still go through the
  handoff check. Other user-attributed reports establish a hold. A recent origin-less report gets a
  confirmation read before lighting recalls a scene or resumes lux control. A stable choice is held,
  while a different restored state lets normal control resume. Existing holds survive the `skip` to
  `on` transition. Turning the room off for a new session, everyone leaving, or everyone sleeping
  still clears holds through the normal lifecycle.
- **Before the first dawn point of the day, and after `schedule.night`, the target holds the night values.** The curve jumps to the dawn values at dawn. Open question 3 covers whether it should wait for someone to wake.
- **A missing outdoor reading counts as zero daylight.** The smoother also forgets its old samples, so the room is lit to the full target.
- **Not built:** Hue zones, calibration, other rooms, a dashboard hint for held rooms.

## Open questions

1. Should the manual hold ship first, on its own, since it fixes today's evening problem without the lux work?
2. Is a 1.5× guest boost right, or should guests hold the daytime curve longer in the evening?
3. Morning: should the dawn point wait for someone to be awake (as music does), or follow the sun?
4. Should a held room show a hint anywhere (dashboard, a Hue indicator), so people know the automation has stepped back?

## Research basis

A research pass looked for professional and medical guidance. Only Brown et al. 2022 was read as a primary source. The residential lux ranges came from secondary summaries, because the IES, CIBSE, EN 12464-1 and WELL texts were not reachable.

- **Brown et al. 2022**, "Recommendations for daytime, evening, and nighttime indoor light exposure", *PLOS Biology* ([link](https://journals.plos.org/plosbiology/article?id=10.1371/journal.pbio.3001571)). Daytime: at least 250 lux melanopic EDI at the eye. From 3 hours before bed: at most 10. During sleep: at most 1. Melanopic EDI weights light by how strongly it acts on the body clock. Warm light at 2700 K counts for roughly a third to a half of its normal lux, so 10 melanopic is about 20–30 normal lux.
- **Residential lux ranges** (secondary, citing CIBSE): living room 100–300, kitchen general 150–300, bedroom about 150, hallway 100–150.
- **Dawn ramps:** studies used 30–60 minute ramps to about 200–300 lux. No study was found on sunset dimming speed.
- **Limit of ceiling cans:** cans at 300 lux and 4000 K do not reach 250 melanopic lux at the eye. Daytime circadian light depends on daylight. That supports using daylight first.
