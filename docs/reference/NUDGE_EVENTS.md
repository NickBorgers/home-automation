# Nudge events

Each manual hold of a lux-controlled room reserves one `started` event and one `ended`
event while the process runs. The events follow the existing hold and release decisions.
Cans and follower reports that create no hold produce no events. Telemetry sends no light
commands and emits no events in `READ_ONLY` mode.

Nudges are observations for tuning. Compare repeated corrections under similar, valid
conditions before drawing conclusions about `lux_curve`, `lux_scale`, or `daylight_factor`.

## Common fields

Every event is an INFO JSON log with `msg` set to `nudge`. Times are ISO 8601 strings.
Unknown fields are omitted.

| Field | Type and meaning |
|---|---|
| `nudge_schema` | Integer schema version, currently 1 |
| `nudge_phase` | String, one of `started`, `sample`, or `ended` |
| `nudge_id` | Random opaque string identifying a hold within the process |
| `seq` | Integer reserved in order within the nudge, starting at 0 |
| `domain` | String, currently `lighting` |
| `subject` | String, the room's `HueGroup` |
| `measurement_entity` | String, the room's cans entity |
| `started_at` | Time the hold began, taken from the helper's `LastChanged` for a partial event |

## Started

`hold_reason` is the existing hold reason. `state` is an object containing the current
boolean, number and string state variables. JSON-type variables are omitted. When a cans
command is available, `commanded_on` is a boolean and `commanded_pct` is a number.
`commanded_kelvin` is present only when the command has a color temperature.
For a detected cans change these describe the compared
command, including when a contrary turn-on prompts a separate stabilizing command.

| `trigger_kind` | Additional fields and observation source |
|---|---|
| `cans` | `trigger_entity` is the cans entity. `report_source` describes the report origin. Group checks that evaluate members include integer `members`, `off_path_members`, and `unexplained_members`. The measurement is the report that led to the hold, or the reading accepted by confirmation. |
| `follower` | `trigger_entity` is the follower entity. `trigger_commanded_pct` and `trigger_actual_pct` are the follower's own command and reported brightness when available. The measurement is a separate read of the cans. |
| `helper` | The hold helper was turned on. The measurement is a read of the cans. |
| `restored` | `partial` is true. The measurement is a read of the cans when the hold survives startup. The previous process's command is unavailable. |

The event includes the latest target snapshot when available. Cans measurement fields
are `actual_state` and `color_mode` (strings), `actual_pct` (numeric brightness
percentage with the cans on), `actual_kelvin` (numeric, only in `color_temp` mode), and
`actual_lux` (numeric, estimated from the calibrated cans brightness when available).
Follower brightness has no corresponding lux field.

## Sample

While the room's condition is `on`, a successful held evaluation can reserve a
`sample` at least 15 minutes after the last event reservation. It requires a latest
cans observation with the cans on, a brightness attribute, and room conditions that
were `on` when observed. The event includes that observation, its own evaluation's
target snapshot, `day_phase` (string), and `is_bright_mode` (boolean). Rooms in
`off` or `skip` produce no samples. When a hold starts from a saved `skip` report, that
report describes the trigger only. After a Home Assistant connection loss,
sampling waits for a fresh cans observation.

## Ended

`end_reason` is the existing release reason and `duration_seconds` is the elapsed
time since `started_at`, including downtime. Normal releases include the latest
target snapshot when available. They also include integer `changes_while_held`.
This counts changes between consecutive valid, whole-percent brightness readings
since the process started. Kelvin-only changes do not increment it.

The last valid on observation supplies `settled_pct` and `settled_at`, plus
`settled_kelvin` and `settled_lux` when available. The settled level survives
an off period. A room turning off alone leaves the hold active. If the hold had
no valid observations, all settled fields are omitted.

If the helper is on at startup but room conditions are off or skipped, the app
clears the stored hold and records only an `ended` with a new ID, `seq` 0,
`partial: true`, `ended_while_down: true`, and `end_reason` set to
`room not on at startup`. This event has no target, change count or settled level.
If clearing the helper fails, a subsequent startup can emit another partial end.

## Target snapshot

| Fields | Meaning |
|---|---|
| `target_at` | When the control evaluation computed the snapshot |
| `curve_lux`, `curve_point` | Unscaled curve lux and a string describing the interpolation |
| `lux_scale`, `guest_boost` | Effective room scale and whether a guest factor was applied |
| `target_source`, `target_lux` | Source (`lux_curve` or `presence_override`) and target after room factors |
| `outdoor_lux`, `outdoor_valid` | Smoothed outdoor lux and validity. Invalid input contributes zero daylight. |
| `daylight_factor`, `daylight_estimate_lux`, `daylight_applied` | Room factor, estimated daylight, and whether daylight was subtracted. A presence override makes the cans supply the whole target. |
| `needed_lux`, `curve_estimate_pct` | Lux needed from the cans and the calibration table's brightness estimate, before minimum levels, rounding, slew limits, on/off hysteresis and Bright mode |
| `target_kelvin` | Curve color temperature before Bright mode. Omitted for brightness-only cans. |

## Reading across restarts

Group by `nudge_id` and order by `seq`. Logging happens after reservation so line
arrival order can differ from event order. A missing `ended` means the hold may
still be active or the process restarted. A restored hold starts a new nudge ID.

For a `started` or `ended` with `partial: true`, look for the latest previous
nudge in the same room with no `ended`. Link it when the two `started_at` values
are close. This is a heuristic. A much later `started_at` suggests the helper was
cycled while the process was down and indicates a different hold.

For example, query the last two days:

```sh
scripts/loki-query.sh '{service="home-automation"} | json | msg="nudge"' 48h 1000
```

Log retention depends on the deployment.
