# Vacuum

The vacuum plugin (`homeautomation-go/internal/plugins/vacuum/`) does two things:

1. **Error announcer.** It speaks the robot's errors and repeats them until they clear. Errors play on
   `notification.default_speakers` (`configs/notification_config.yaml`), and so does the "You have satisfied
   Casper" confirmation. See
   [ARCHITECTURE.md](../architecture/ARCHITECTURE.md#15-vacuum-plugin-).
2. **Dirty-room scheduler.** It cleans rooms when they are dirty, available under room access constraints, and fit
   in the battery. A run is small: the room that has waited longest, and up to two dirty rooms next to it.

This page covers the scheduler. It is off unless `vacuum_config.yaml` sets `scheduler.mode`.

## Verified error recovery

The error sensor's no-error value is a recovery candidate, not proof that the actionable condition is gone.
After an observed error transitions to the no-error value, the announcer promptly says that the sensor's error
has cleared and that verification is continuing. This provisional, deferable acknowledgment uses the shared
default speakers only when someone is home. Sleep suppression, absence, or notification failure does not queue
it for later, and repeated nominal updates do not repeat it.

The announcer keeps the prior error in shadow state and sets `recoveryPending` while it verifies the candidate.
It sends the distinct "You have satisfied Casper" recovery announcement only when the sensor remains nominal for
`clear_announcement.confirmation_delay` and every configured `resolution_conditions` entity has its resolved
value.

A renewed or different error cancels the candidate. Unknown, unavailable, missing, or mismatched condition
states never count as recovery. When a condition later resolves while the sensor is nominal, the stability
window starts again. Repeated nominal updates produce at most one recovery announcement. On restart, an
active error is announced as active; a nominal initial state does not invent a recovery for an error the
process did not observe.

Resolution conditions express durable scheduler or integration state without claiming that an override
caused the sensor transition. A deployment can, for example, require its vacuum-only safeguard to be off
before an empty-water alert is considered resolved. Future conditions use the same entity/value contract.

## Rules

Every rule must hold.

1. The robot never drives through a room where a person is. A room whose area room presence cannot see
   (cameras offline, or not published) counts as occupied. A sleeper's room counts as occupied too, whatever
   room presence says. Rooms joined by open passages (house map doors of kind `opening`) count as one room:
   when any room of such an open-plan region is occupied or unknown, the robot neither enters nor cleans any
   room of the region. The block spreads from opening to opening, so it covers the whole region. Doors do not
   spread it, and neither do exterior openings.
2. The robot never cleans a sleeper's room or a room one door away from it. It may drive through a room next
   to a sleeper.

   Some rooms are close enough to wake a sleeper but are more than one door away, for example a room across
   a hall. A sleeper lists those rooms in `near`. The robot does not clean them while the sleeper is asleep,
   but it may drive through them. The skip reason reads "near sleeper room guest_room". A `near` room that
   is not in the house map stops the scheduler with a config error.

   The robot also never cleans a room while an area within its earshot is occupied or unknown. A room lists those
   areas in `quiet_for`, by house-map area name, for example a pantry behind a door from the living area. The
   robot may drive through such a room, so rooms beyond it are still cleaned. The skip reason reads
   "within earshot of area living, which is occupied or unknown". An area name that is not in the house map
   stops the scheduler with a config error.
3. A run starts only at or above `battery.start_min` (70 % in the example), and only when battery minus
   `battery.floor` (30 %) is at least `battery.cost_margin` (2) times trip plus room costs. Costs are learned
   from real runs.

## Inputs and outputs

| Input | Source |
|-------|--------|
| Area occupancy | Room presence, through the occupancy hub (`pkg/occupancy`) |
| Sleepers | Boolean state variables named in `scheduler.sleepers` (for example `isMasterAsleep`) |
| Holds | Boolean state variables named in `scheduler.hold_while` (for example `isTVPlaying`) |
| Household state and listeners, for the proximity model | Boolean state variables named in `scheduler.household` (defaults `isAnyoneHome`, `isEveryoneAsleep`) and `scheduler.listeners` |
| Rooms, doors, frame | `house_map.yaml` (`internal/housemap`) |
| Battery, status, presets, position | Valetudo REST API (`internal/valetudo`) |
| Taints, last clean, costs | Home Assistant helpers, one set per room and treatment |

| Output | Where |
|--------|-------|
| Presets, segment clean, pause, return home, virtual walls | Valetudo REST API, `active` mode only |
| Taints, last clean, learned costs | Home Assistant helpers, `log_only` and `active` |
| Items, plan, skip reasons, run, robot room | `GET /api/shadow`, under `plugins.vacuum.outputs.scheduler` |
| The robot's area while it is out of the dock | Occupancy hub, in every mode. Room presence records the area as diagnostic context; it does not suppress person tracks based on it. |

## Helpers

Each configured room has these helpers. A room with a `vacuum` interval has a second set with a `_vacuum`
suffix. A missing taint or last-clean helper is reported in shadow state and its item is skipped. A missing
cost helper is reported too, but the room is still cleaned with the floor-area guess: the cost helper only
stores what was learned.

| Helper | Meaning |
|--------|---------|
| `input_boolean.vacuum_dirty_<room>` | The room needs a full clean. Turn it on by hand to ask for one. |
| `input_datetime.vacuum_cleaned_<room>` | Last full clean. It survives restarts. |
| `input_number.vacuum_cost_<room>` | Learned battery percent for a full clean. |
| `input_number.vacuum_cost_trip` | Learned battery percent to drive out and back. A missing trip helper uses the default. |

One more helper keeps the owner's virtual walls and zones while the scheduler's walls are up (see
[Fencing](#fencing)). Create it as a text helper with maximum length 255. Without it, the scheduler warns and runs
without walls.

| Helper | Meaning |
|--------|---------|
| `input_text.vacuum_fence_saved` | The owner's virtual restrictions while scheduler walls are on the robot. Empty otherwise. Do not edit it. |

The scheduler also stores compact in-progress run accounting in `input_text.vacuum_run_state`. Create it
as a text helper with maximum length 255. Without it, a run found at startup is still adopted, but its prior
ownership and evidence are unknown.

| Helper | Meaning |
|--------|---------|
| `input_text.vacuum_run_state` | Origin, targets, and observed evidence for the active run. Empty between runs. Do not edit it. |

Another helper records that the mop dock is out of clean water (see [Out of water](#out-of-water)). Create it
as a toggle helper. Without it, the scheduler keeps the state in memory only, and a restart forgets it.

| Helper | Meaning |
|--------|---------|
| `input_boolean.vacuum_water_empty` | On while the clean water tank counts as empty. Runs are vacuum only. Turn it off by hand after a refill. |

## Taints

```mermaid
stateDiagram-v2
    [*] --> Clean
    Clean --> Dirty: interval passed since last clean
    Clean --> Dirty: owner turns the taint on (manual)
    Dirty --> Clean: inferred room and segment run complete
    Dirty --> Clean: run interrupted after the robot finished and left the room
    Dirty --> Clean: owner turns the taint off (counts as cleaned now)
```

- A **full** clean vacuums and mops. It clears the full taint and the vacuum taint.
- A **vacuum** clean only vacuums. It clears the vacuum taint.
- Turning the full taint off by hand counts as a full clean, so it also clears the vacuum taint. Turning
  off only the vacuum taint clears only the vacuum taint.
- An item's score is time since clean divided by its interval. A manual taint scores at least 10. A room
  that was never cleaned scores 5.

## Planning

The planner (`planner.go`, `BuildPlan`) is a pure function. It runs every `replan_interval` and whenever an
input changes. A plan is one **batch**: a seed room and the dirty rooms next to it.

```mermaid
flowchart TD
    A[Dirty items] --> H{A hold_while<br/>condition holds?}
    H -- yes --> X
    H -- no --> B{Battery at or above start_min<br/>and robot docked?}
    B -- no --> X[No run, reason recorded]
    B -- yes --> C{Dock room clear?}
    C -- no --> X
    C -- yes --> D[no_enter: rooms in occupied or unknown areas + rooms open to them + sleeper rooms<br/>no_clean: no_enter + sleeper neighbours + sleeper near rooms<br/>+ rooms whose quiet_for area is occupied or unknown]
    D --> E[Drop items in no_clean]
    E --> F[Drop items whose shortest way from the dock enters no_enter]
    F --> F2[Drop items whose room waits in a backoff]
    F2 --> G[Seed: best score that fits the battery alone<br/>tie: farther from the dock<br/>the seed sets the treatment]
    G --> G2[Batch: add items of the same treatment, by score,<br/>that are next to the batch]
    G2 --> G3{max_rooms reached,<br/>or nothing more fits<br/>max_cost and the battery?}
    G3 -- no --> G2
    G3 -- yes --> I[Order as nearest-neighbour tour from the dock]
    I --> J{Every leg clear?<br/>dock to rooms to dock}
    J -- no --> K[Drop the room of the bad leg]
    K --> I
    J -- yes --> L[Plan: treatment, rooms, segment ids]
```

- **Seed.** The seed is the eligible dirty item with the highest score. The score is the time since the last
  clean divided by the item's interval, so the seed is the room that has waited longest for its interval. When
  two scores are equal, the room farther from the dock wins. The seed sets the run's treatment. A full run
  also clears the vacuum taint of its rooms.
- **Batch.** Other eligible dirty items of the same treatment join the seed in score order. A room may join
  when it is in the seed's open region or room presence area, or when it is one door or opening from a room
  already in the batch. So the batch grows outward from the seed, one neighbour at a time.
- **Caps.** The batch stops at `batch.max_rooms` rooms (default 3), the seed included. A room that would take
  the rooms' cost past `batch.max_cost` (default 10 battery percent, without the trip) is left out, and so is
  a room that would not fit the battery. The planner then tries the next room. A seed that costs more than
  `batch.max_cost` on its own still runs, alone.
- **Battery.** `battery.cost_margin` (default 2) times trip plus rooms must be at most battery minus
  `battery.floor`. The margin is there because learned costs are rough. A seed that does not fit the battery
  now gives way to the next best room.
- **Why small runs.** A run of the whole house takes hours, and one person in the way ends it. A batch takes
  about 20 minutes, the rooms are close together, and an interruption costs one room. The room that waited
  longest goes first, so no room is starved by rooms that are easier to reach.
- Paths use the room graph from the house map: rooms joined by interior doors and openings, measured
  between door midpoints. A room that is not in `scheduler.rooms`, such as an open-plan link, can be driven
  through but is never cleaned.
- The robot plans its own route. So a leg is available only when its **shortest** way is clear. A longer available
  way does not count.
- Every dirty item left out gets a reason in `plan.skipped`, such as `not next to this run's rooms (seed
  porch)`, `this run is full: 3 rooms (batch.max_rooms)` or `backoff until ...`. It is planned again after
  the run.

## Start gate

The same plan must hold for `stable_for` (10 minutes) before it starts. Any change restarts the wait. The
plan's `startsAt` in shadow state shows when it will start.

The gate is the same after every run, also after a run that was interrupted. There is no shorter gate for a
retry. After a run, the [run cooldown](#run-cooldown) must be over too.

With `control: proximity` there is no wait for the whole plan. Each room waits for `settle` by itself. See
[Starts with control: proximity](#starts-with-control-proximity).

### Room backoff

A room waits after a run that ended without credit for it. The wait is per room. Other rooms are planned as
usual.

```mermaid
flowchart TD
    A[A run the scheduler started ends] --> B[Every credited room: backoff reset]
    B --> C{Outcome}
    C -- no_water --> Z[No backoff:<br/>the next run is vacuum only]
    C -- completed --> D[Every target without credit backs off]
    C -- aborted, stalled,<br/>error, stopped --> E{Did the run credit a room?}
    E -- yes --> F[The room in progress backs off]
    E -- no --> G[The room in progress and the<br/>rooms not reached back off]
    D --> H[Wait: retry_backoff, doubled per run<br/>without credit, up to retry_backoff_max]
    F --> H
    G --> H
    H --> I{Owner turns the room's<br/>taint on by hand?}
    I -- yes --> J[Backoff reset: the room is planned at once]
    I -- no --> K[After the wait the room is planned again]
```

- The first wait is `retry_backoff` (default 15 minutes). Every further run without credit for the room
  doubles it, up to `retry_backoff_max` (default 4 hours). With the defaults the waits are 15 minutes,
  30 minutes, 1 hour, 2 hours, then 4 hours each time.
- An interrupted run backs off the room in progress. That is the room the robot was cleaning, or the first room
  of the tour when it had not reached one.
- The rooms the run did not reach back off too, but only when the run credited no room. Such a run does not
  say which room was the problem. Its rooms are next to each other, so the cause most likely holds for all of
  them. A run that finished a room first made progress, so only the room it was in waits.
- A run that completed but left a target without evidence of cleaning backs that target off. The same run
  would end the same way.
- Credit for a room ends its backoff and forgets its count, whichever run cleaned it.
- A run the scheduler did not start puts no room in a backoff. Neither does a run ended by the water error.
- **Manual override.** When the owner turns a room's taint (`input_boolean.vacuum_dirty_<room>`) on, the
  room's backoff ends at once. A room in a backoff is dirty, so its taint is already on: turn it off and on
  again. The scheduler's own writes to the taint do not count.
- While a room waits, its `skipped` reason starts with `backoff until`. The room stays dirty.
- The waits are kept in memory. A restart forgets them.

Shadow state lists the waiting rooms in `backoff`: `room`, `attempts`, `backoffUntil` and `reason`.

### Run cooldown

After a run the scheduler started has ended, the scheduler starts no run until `run_cooldown` (default
15 minutes) has passed. Without it the next plan starts `stable_for` or `settle` after the robot docks, so the
robot runs with hardly a break for as long as rooms are dirty.

```mermaid
flowchart TD
    A[A run the scheduler started ends,<br/>with any outcome] --> B[Cooldown until: end of the run + run_cooldown]
    B --> C[The scheduler plans as usual.<br/>stable_for and settle are counted]
    C --> D{A plan would start}
    D --> E{A taint in the plan was<br/>turned on by hand?}
    E -- yes --> S[Start]
    E -- no --> F{Cooldown over?}
    F -- yes --> S
    F -- no --> G[The plan waits. Its reason:<br/>cooldown until ... after the last run]
    G --> H[A timer wakes the scheduler<br/>when the cooldown is over]
    H --> D
```

- Every outcome starts the cooldown: `completed`, `aborted`, `shortened`, `stopped`, `stalled`, `error` and
  `no_water`. A run that ends as `shortened` backs off no room, so the cooldown is the only wait after it.
- It is a start gate, not a room rule. The plan keeps its rooms and stays pending. `stable_for` and `settle`
  are counted while the cooldown runs, and are not added to it: when the cooldown is over, a plan that has
  waited long enough starts at once.
- The plan's `reason` is `cooldown until <time> after the last run`, and its `startsAt` is not before that
  time. Shadow state has the time in `cooldownUntil`.
- **Manual override.** A plan with a room whose taint the owner turned on by hand does not wait. To clean a
  room now, turn its taint (`input_boolean.vacuum_dirty_<room>`) on. A room that is due is already on: turn it
  off and on again. The run that follows starts a cooldown like any other.
- A run the scheduler did not start, such as one started in the robot's app, starts no cooldown and is not
  held by one.
- The cooldown and the [room backoff](#room-backoff) are separate. A room in a backoff waits for both.
- `run_cooldown: "0"` turns the cooldown off.
- The time is kept in memory. A restart forgets it, so the first run after a restart does not wait.
- In `log_only` no run starts, so there is no cooldown.

### Hold while

`scheduler.hold_while` lists conditions on boolean state variables, in the same shape as the music and lighting
configs: `{variable: isTVPlaying, value: true}`. While any condition holds, no new run starts. The cleaning is
loud, so a deployment can hold runs while the TV plays.

- The plan has no rooms. Its reason, and every skipped item, says which variable holds, such as
  `held: isTVPlaying is true`.
- It is a start gate only. A run that is going goes on when a condition starts to hold.
- A change of a listed variable wakes the scheduler, so the plan updates at once. When the hold ends, the plan
  must hold for `stable_for` again before it starts.
- A variable that cannot be read, such as a name that is not a state variable or not a boolean, does not hold.
  `warnings` shows it.
- It works the same in `log_only`: the plan shows the hold, and no `wouldStartAt`.
- Without `hold_while`, nothing holds.

On start, the scheduler sets the treatment's presets (operation mode, fan speed, water grade) and then sends
one segment clean with `customOrder: true`. If a preset fails, nothing starts and the wait begins again. With
quiet travel on, the fan is set to `travel_fan_speed` instead (see [Quiet travel](#quiet-travel)).

In `log_only` mode, or when the app is read-only, it logs the run it would start and sends nothing. The plan
then shows `wouldStartAt` in shadow state until the plan changes.

## Fencing

The robot plans its own route. It may leave the planner's way, for example to get around a dog lying in a
doorway, and drive into a room a person is in. A Valetudo virtual wall is the one thing its path planner obeys.
So before a run starts, the scheduler puts a virtual wall across every door from a room the robot can reach into a
`no_enter` room. Fencing is on by default (`fence_no_enter: true`). Set `fence_no_enter: false` to turn it off.

With `control: proximity` the walls go across the doors into the off-limits rooms instead: the household
state's `off_limits` rooms and the rooms of a sleeper who is asleep. A room a person is in gets no wall while
`presence.transit_through_occupied` is true, because the robot may drive through it. With `false` it gets one.

```mermaid
sequenceDiagram
    participant S as Scheduler
    participant H as Home Assistant
    participant R as Robot
    S->>R: read virtual restrictions
    S->>H: save the owner's set to input_text.vacuum_fence_saved
    S->>R: write the owner's set plus the scheduler's walls
    S->>R: read back until it matches
    S->>R: presets, then segment clean
    Note over S,R: the run
    S->>R: write the owner's set back, read back
    S->>H: clear input_text.vacuum_fence_saved
```

- A wall goes across a house-map door or opening that joins a reachable room to a `no_enter` room. A room is
  reachable when a way from the dock gets to it without entering a `no_enter` room. Each wall reaches
  `fence_margin_m` (0.25 m) past both jambs. House metres become Valetudo centimetres with the inverse of the
  house map's `valetudo` frame.
- A door into a `no_enter` room with no span in the house map cannot be walled. It is shown in shadow
  warnings.
- The plan's way never enters a `no_enter` room, so walls around those rooms never cut it. The scheduler still
  checks: if a wall would cross a door on the way to any target or back, or fence in the dock room, the run does
  not start.
- If any step fails, the run does not start: the robot map does not fit the frame, the restrictions cannot be
  read, the owner's set does not fit in the helper, the helper cannot be written, the write fails, or the read
  back does not match. The owner's set is put back if walls went up. `warnings` shows why, and the start gate
  waits again.
- When nothing needs a wall, nothing is read or written.
- Right after Home Assistant starts, the helper can read `unknown` or `unavailable` before Home Assistant puts
  its saved value back, and a saved set read as empty could leave scheduler walls on the robot. So until the
  scheduler has read the helper once, no run starts. A text helper that was just created and never set stays
  `unknown` for good, so `unknown` only waits `fence_helper_grace` (default 2m). If it is still `unknown` after
  that, the scheduler treats it as empty: it takes away any wall that matches a scheduler door wall by geometry,
  keeps everything else, logs a warning, and writes an empty value to the helper so Home Assistant shows a real
  one. A failed write is logged and does not block. `unavailable` means Home Assistant or the integration is
  down, so it keeps blocking with no grace. While blocked, the plan's `reason` says why, for example
  `input_text.vacuum_fence_saved is unknown; waiting 1m20s more before treating it as empty`. Only an active,
  writable scheduler does this.
- When the run ends, for any reason, the owner's set goes back exactly and the helper is cleared. The robot's
  set is written only when it differs.
- A failed restore is tried again on every poll. No run starts while scheduler walls may still be on the robot.
  `fenceRestorePending` shows it.
- Walls are set only before a run. Valetudo itself lets restrictions change at any time: its Dreame code sends
  the firmware a `map_edit` action, and only the firmware's answer decides. What the firmware does with a change
  in the middle of a job is not known, so the scheduler never changes them then. People who move during the run
  are handled by [Live occupancy-aware routing](#live-occupancy-aware-routing).
- Valetudo answers a read from the map it polled last, and polls again after a change. So a change can show a
  few seconds late. The scheduler reads back up to ten times, one second apart.

### Restarts

- The saved set survives a restart in the helper. At startup, once no run is tracked, a saved set is put back.
  If the robot is on a job, such as the run from before the restart, its walls stay until that job ends.
- If the helper is empty at startup, every wall that matches a wall the scheduler would draw across a house-map
  door, to the centimetre, is taken away. Every other wall and every zone stays. So a lost save still leaves no
  scheduler wall behind. An owner's wall drawn exactly on a scheduler wall would be taken away too.
- A helper that is `unavailable` at startup is asked again on the next poll. Nothing starts until it was read.
  Later, an `unavailable` helper only stops a run that needs walls. `warnings` shows it.
- If the app stops during a run, the walls stay on the robot for the rest of that job.

## Tracking

Every `track_interval` (30 seconds) during a run, the scheduler reads the robot's position from the Valetudo
map. It turns the pixel into house metres with the house map's `valetudo` frame, then finds the room.

```mermaid
sequenceDiagram
    participant R as Robot
    participant S as Scheduler
    participant H as Home Assistant
    S->>R: start segments [study, kitchen]
    R-->>S: position in study
    R-->>S: position in lounge (driving through)
    R-->>S: position in kitchen (next target)
    R-->>S: still in kitchen after next_room_dwell
    S->>S: study cleaning inferred, helper stays dirty
    R-->>S: status returning
    R-->>S: status docked
    S->>H: inferred rooms confirmed, taints off, cost samples
    S->>H: trip cost sample
```

### Interrupted runs

A run that ends any other way than `completed` still credits the rooms the robot finished and left.

```mermaid
sequenceDiagram
    participant R as Robot
    participant S as Scheduler
    participant H as Home Assistant
    S->>R: start segments [kitchen, hall, porch]
    R-->>S: position in kitchen
    R-->>S: in hall for next_room_dwell
    S->>S: kitchen cleaning inferred, hall in progress
    Note over S: porch becomes unavailable
    S->>R: home
    R-->>S: status docked
    S->>H: kitchen: taint off, last clean time, cost sample
    Note over S,H: hall and porch stay dirty, no trip cost sample
    Note over S: hall backs off, porch does not
```

- A room is credited when its cleaning was `inferred`: the robot was then seen cleaning in a later target for
  the dwell time. The scheduler writes its last clean time, turns its taint off and learns its cost sample.
  The robot spent that room's whole battery drop before it moved on, so the sample is as good as one from a
  completed run.
- The room in progress, a `pending` room and the rooms not reached stay dirty. `lastRun` lists them as
  `uncertain`.
- No trip cost is learned. The run was cut short, so its drop outside the rooms is not one whole trip.
- This holds for every outcome: `aborted`, `stalled`, `error`, `stopped` and `no_water`.
- A run without targets, such as a zone clean found in progress, still credits nothing.
- The next plan holds only rooms that are still dirty, so the robot does not clean a finished room again. The
  room in progress waits for its [backoff](#room-backoff) first.

- `targets` are planned rooms. `visited` means the robot reported cleaning while its mapped position was in a
  target; it may only have traversed that room. `inferred` means the ordered dwell heuristic observed likely
  cleaning. Neither clears a dirty helper during the run. `done` means an inferred room was credited when the
  run ended: by the overall segment run completing, or by an interruption after the robot had left the room
  (see [Interrupted runs](#interrupted-runs)). An interrupted run exposes its unfinished targets as `uncertain`
  and leaves them dirty.
- The automation cannot verify coverage or guarantee that a floor is debris-free. `done` is evidence that the
  robot left the room for a later target, or completed its segment job, after room-level cleaning was inferred.
  It is not a cleanliness measurement.
- The first room of the tour counts at once. The next room after it counts once the robot has been in it for
  `next_room_dwell` (1 minute) without cleaning in the current room again. Near an open boundary, such as two
  rooms joined by an opening, the robot's position can fall into the next room for a poll or two while
  it still cleans the current room. Such a blip does not end the current room.
  - Going back to the current room while cleaning restarts the wait. Driving through it while not cleaning,
    such as on the way to a mop wash, does not.
  - Polls in no room or in a room that is not a target do not restart the wait.
  - Time not cleaning, such as a mop wash, does not count. The wait starts over when the robot cleans in the
    next room again.
  - If the run completes while the robot was cleaning in the next room, cleaning is inferred for that room too,
    even if the wait was not over. A small last room needs this.
- A short out-of-order target visit is recorded only as visited. If it lasts for `min_dwell`, it becomes
  inferred progress, and the room is credited when the run ends.
- The battery drop between two polls goes to the room the robot was in at the first poll. Battery used at
  the dock — during a mid-job mop wash, a recharge or the final return — is left out, and so is battery used
  while the robot is stopped in `error`, `idle` or `paused`. A confirmed room's drop is its cost sample. The rest of the run's drop is the trip sample. Samples move the learned cost by
  `learning_rate` (0.3).
- Before any sample, a room's cost is its floor area times `default_cost_per_m2`.
- If the position cannot be trusted, the run is tracked without it. The position is not trusted when the
  house map has no `valetudo` frame, the pixel size differs, or the dock seems to have moved more than 0.5 m
  (the robot made a new map). A completed run without room-position evidence leaves every target uncertain;
  it does not clear helpers or learn room and trip costs.

### Dock visits in the middle of a job

A robot with a washing dock goes back to the dock during a job to wash its mop, and any robot may go back to
recharge. Valetudo keeps the status flag `resumable` while a job is in progress, whether the robot is docked,
returning, paused or idle. Its mop dock reports `DockStatusStateAttribute`, `cleaning` while it washes.

- A dock visit with the flag `resumable`, or while the dock is washing, is part of the run.
- The run ends when the robot is docked or idle with neither, for two polls in a row, or when it makes no
  progress for `stall_timeout` (see below).
- Only a cleaning robot moves through the tour. Time at the dock does not count as dwelling in the dock room.

### Stalled runs

A run that makes no progress for `stall_timeout` (30 minutes) ends. This covers a robot that stops with an
error, such as a full dust bag, and stays in it for hours. Without it, the next job would be folded into the
old run.

```mermaid
flowchart TD
    A[Poll] --> B{No progress?<br/>see the rule below}
    B -- no --> R[Stall clock reset]
    B -- yes --> C{Stopped for<br/>stall_timeout?}
    C -- no --> W[Run goes on]
    C -- yes --> D{Error seen<br/>in the stall?}
    D -- yes --> E[Run ends: error]
    D -- no --> F[Run ends: stalled]
```

What counts as no progress:

- Status `error` always counts.
- Status `idle` or `paused` counts, even with the flag `resumable`. It does not count while the dock washes
  the mop, or after the live occupancy-routing rules paused the robot, while it waits for its return path to clear. A Dreame
  reports `idle`, not `paused`, after a pause, with the flag `resumable` or none. Both count as that pause.
- Status `docked` does not count, even with the flag `resumable`. A robot that goes back to recharge in the
  middle of a job stays docked with `resumable` until it has enough charge to go on, which can take hours. A
  docked robot with neither `resumable` nor a washing dock ends the run by the usual rule above. The one
  exception: once a stall began with an error, a docked robot keeps the clock running.
- `cleaning`, `returning` and `moving` are progress and reset the clock.

When a stalled run ends:

- Rooms the robot finished and left before the stall are credited, with their cost samples (see
  [Interrupted runs](#interrupted-runs)). The room in progress and the rooms not reached stay dirty.
- No trip cost is learned from the interrupted run.
- The next `cleaning` is tracked as a run found in progress (see
  [Runs found in progress](#runs-found-in-progress)).
- `lastRun` shows the outcome, `error` or `stalled`, and `endReason`, such as
  `robot in error for 30m: status error, flag none`. The "Vacuum run ended" log line has the same `reason`.
- If it was the scheduler's own run, the scheduler plans again. A plan needs a docked robot, so nothing
  starts while the robot is still in error. The one exception is the water error (see [Out of water](#out-of-water)). The room in progress stays
  dirty and waits for its [backoff](#room-backoff). The "Vacuum room backs off" log line has the room, the
  reason and the time of the next attempt.

### Out of water

When the mop dock's clean water tank runs dry, the robot reports an error and cannot mop. The scheduler reads
the error sensor of the `vacuum:` section. When the error text contains `scheduler.water_empty_error`
(default `Clean Water Tank empty`, case ignored):

- A run that is not vacuum only ends at once as `no_water`. It does not wait for `stall_timeout`. Its current
  room stays dirty, and no room backs off. Rooms it finished and left before are credited.
- `input_boolean.vacuum_water_empty` turns on, and every plan is vacuum only. A plan may start while the robot
  still reports the water error, because that error does not stop a vacuum-only run.
- A room due for a full clean gets one vacuum pass per `full` interval. The pass clears nothing: the room
  stays dirty for its full clean, and its last full clean time does not change. The skip reason shows when the
  next pass is due. A room with its own `vacuum` interval gets no extra pass: its vacuum taint covers it.

An optional `scheduler.freshwater_component_entity` supplies supporting recovery evidence. It is not a
water-level measurement. When it stays at `freshwater_component_ok` (default `ok`) for
`freshwater_stable_for` (default 10 minutes), the helper turns off once the robot is docked, idle or paused.
A restart starts the confirmation interval again. Other robot errors do not affect this confirmation.

The helper also turns off when:

- someone comes home (`isAnyoneHome` turns true),
- the water error changes to the no-error value while someone is home and no scheduler run is going, or
- someone turns it off by hand.

If the tank is still empty, the next full run hits the error again, ends at once, and the helper turns back on.

```mermaid
flowchart TD
    E[Error sensor reports<br/>clean water tank empty] --> R{Full run going?}
    R -- yes --> X[Run ends: no_water]
    R -- no --> H
    X --> H[vacuum_water_empty on]
    H --> P[Plans are vacuum only<br/>one pass per room per full interval]
    P --> C{Recovery confirmed?}
    C -- "component stable, then robot stationary; arrival;<br/>error cleared while home; or by hand" --> F[Helper off: full runs again]
    C -- no --> P
    F -. tank still empty .-> E
```

### Manual runs and runs found in progress

When the robot starts cleaning while the service has already observed it idle, the run has origin `external`.
At startup, a matching durable record restores its `scheduler`, `external`, or `adopted` origin and its prior
evidence. Without a matching record, ownership is `adopted` and accounting stays uncertain. All origins use
the same stall detection, water, accounting and end-of-run rules.

**A run started by hand is not stopped for people.** An `external` run is one the owner started in the
robot's own UI: a zone job or a whole-room job. The owner decided to clean now. So no rule about people
applies to it, with `control: legacy` and with `control: proximity`:

- No person, listener, sleeper or off-limits room pauses it, shortens it or sends it home. The scheduler
  drops no room of it and does not wait for a way to clear.
- The scheduler sets no virtual wall and no fan speed for it. It never did: walls and quiet travel belong to
  runs the scheduler starts.
- The battery floor still sends it home. Stall and error handling, the water rule, tracking and the
  end-of-run rules stay as they are.
- Credit follows the usual rules. A whole-room job that completes credits its rooms, also when a person was in
  one of them. A zone job has no targets: its accounting stays `uncertain` and it credits no room.
- The scheduler starts no run of its own while it is going.
- The run logs "Vacuum run was started by hand; occupancy rules do not apply to it" once, and shadow state
  shows `run.occupancyExempt: true`.

The exemption follows the origin. A restart that finds the matching durable record restores `external`, so
the run stays exempt. An `adopted` run is not exempt: nobody knows who started it, so it follows the
occupancy rules like the scheduler's own runs.

**A job that goes on after its run was closed is not a manual run.** A run can be closed while its job is
still alive on the robot: it ended as `stalled` or `error` after `stall_timeout`, or as `stopped` because the
robot did not leave the dock within the 3 minute start grace. When the robot is freed, or leaves late, it
cleans again and a new run is tracked. That run is `adopted`, not `external`, when all of these hold:

- the closed run was not `external`;
- it was closed less than 2 hours ago;
- the segments marked active are rooms of the closed run, and hold every room it did not finish.

So the occupancy rules still apply to it. As for every `adopted` run with segment evidence, a job that
completes credits its rooms, and it learns no trip cost and backs no room off. A zone job, or a job of other
rooms, started in that time is `external` and exempt.

```mermaid
flowchart TD
    A[Poll or input change,<br/>run tracked] --> B{Origin?}
    B -- external --> C{Battery at floor?}
    C -- yes --> D[Return to dock]
    C -- no --> E[Carry on: no rule<br/>about people applies]
    B -- scheduler or adopted --> F{control?}
    F -- legacy --> G[Live occupancy-aware routing]
    F -- proximity --> H[In-run rules with<br/>control: proximity]
```

```mermaid
flowchart TD
    A[Robot cleaning,<br/>no run tracked] --> B[Read the robot map]
    B --> C{Segments marked active?}
    C -- yes --> D[Targets: their rooms,<br/>a tour from the robot's room]
    C -- no --> E[No targets:<br/>accounting uncertain,<br/>visits diagnostic only]
    D --> M{Robot seen idle before, and not the job<br/>of a run closed in the last 2 hours?}
    E --> M
    M -- yes --> N[Origin external]
    M -- no --> O[Origin adopted]
    N --> J{Durable targets match?}
    O --> J
    J -- yes --> K[Restore origin and prior evidence]
    J -- no, record present --> L[Origin adopted;<br/>do not restore evidence]
    J -- no record --> F
    K --> F{Robot in a target?}
    L --> F
    F -- yes --> H[That room counts at once]
    F -- no --> G[Track the run]
    H --> G
```

- **Targets.** Valetudo's map marks the segments of the job in progress `active`. The targets are the
  configured rooms of those segments, ordered as a nearest-neighbour tour from the robot's room. A room the
  scheduler inferred before the restart may still be marked active. Durable evidence is restored only when
  its target set and treatment agree with the current robot evidence; a conflict is adopted as uncertain.
- **The room being cleaned.** When the robot is in a target, that room is the first of the tour and counts at
  once as visited/current. It is confirmed only if the segment run later completes.
- **Treatment.** The robot's operation mode decides what the run clears: `vacuum_and_mop` clears both
  taints, `vacuum` clears the vacuum taint, and `mop` clears nothing.
- **Costs.** No cost sample is learned for the room the robot was in when the run was found, and no trip
  sample is learned: the scheduler saw only part of their battery drop. A target the robot enters later
  gives a sample as usual.
- **No targets.** If the map cannot be read or marks no segment active, position observations remain diagnostic;
  no room helper is cleared.
- Quiet travel stays off for the rest of the run. Walls from before the restart stay on the robot until the
  run ends (see [Restarts](#restarts)).

## Quiet travel

The robot is loud when it drives between rooms at the cleaning fan speed. With `scheduler.travel_fan_speed`
set, such as `low`, the fan stays at that level while the robot travels. It goes up to the treatment's
`fan_speed` only while the robot is in the room it is cleaning now. The robot applies a fan change at once, in
the middle of a segment clean.

```mermaid
stateDiagram-v2
    [*] --> Travel: run starts (fan = travel_fan_speed)
    Travel --> Cleaning: robot in the room it cleans now, or the next room
    Cleaning --> Travel: robot leaves it
    Travel --> [*]: run ends (no fan restored)
    Cleaning --> Travel: sent home, paused, mop wash or trip home
    Cleaning --> Fallback: raise failed twice
    Travel --> Fallback: raise failed twice
    Fallback --> [*]: fan stays at the treatment level
```

- It applies only to runs this process starts in `active` mode. A run found in progress is not touched. In
  `log_only` mode, or when the app is read-only, the "would start a run" log line names both fan speeds.
- The room being cleaned now is the run's current room. The fan is at the treatment's level in the current
  room and in the next room of the tour. In the next room, the robot is about to clean it, or is cleaning near
  its boundary with the current room, before `next_room_dwell` confirms the move. So a blip over the boundary
  does not change the fan, and a robot back in the current room keeps cleaning at the treatment's level. A
  later room of the tour, or any other room, keeps the fan low while the robot drives through. A room the
  robot stays in for `min_dwell` counts as being cleaned, as in tracking, so its fan goes up too.
- The fan is low while the robot is not cleaning: leaving the dock, a mop wash, after the live occupancy-routing rules
  sent it home or paused it, and the trip home at the end. After the run, no other fan level is restored. The
  next run sets its own.
- A fan command is sent only when the wanted level changes.
- While the robot travels, the robot is polled every `travel_track_interval` (5 seconds) so the fan goes up
  soon after it arrives. Otherwise `track_interval` applies. Every command still times out after 5 seconds.
- If the position cannot be trusted while the robot cleans, the fan goes to the treatment's level. A room is
  never cleaned at the travel level on purpose. Without a `valetudo` frame in the house map, quiet travel is
  off.
- If raising the fan fails, it is tried again on the next poll. If that fails too, the scheduler warns, stops
  switching for the rest of the run, and keeps setting the treatment's level until the robot takes it.
- If lowering the fan fails, the scheduler warns and the robot travels at the treatment's level. Cleaning goes
  on. Lowering is tried again on the next leg. If setting the travel level fails at the start, the run starts
  at the treatment's level.
- At startup, `travel_fan_speed` is checked against the robot's fan presets
  (`FanSpeedControlCapability/presets`; a Dreame L40 Ultra lists `low`, `medium`, `high`, `max`). A name the
  robot does not list turns quiet travel off with a warning. If the robot cannot be asked, it is asked again
  before the next run.
- A treatment without `fan_speed`, or with the same one as `travel_fan_speed`, does not switch.
- An empty `travel_fan_speed` turns quiet travel off. The run keeps the treatment's fan speed throughout.

## Live occupancy-aware routing

On every poll and on every occupancy or sleep change, the scheduler re-checks its own run. A run found at
startup with no matching durable record (`adopted`) is checked the same way. A run the owner started by hand
(`external`) is not: only the battery floor sends it home. See
[Manual runs and runs found in progress](#manual-runs-and-runs-found-in-progress).

```mermaid
flowchart TD
    A[Poll or input change] --> B{Battery at floor, a room still to do<br/>now in no_clean, or a leg still to drive<br/>enters no_enter?}
    B -- no --> Z[Carry on]
    B -- yes --> C{Shortest way home clear?}
    C -- yes --> D[Return to dock]
    C -- no --> E[Pause in place]
    E --> W{Only occupied areas<br/>block the route?}
    W -- no --> F[Abort: go home when the way is clear]
    W -- yes --> G[Wait, re-check on each poll]
    G --> H{Route available again?}
    H -- yes --> R[Resume: start]
    H -- no, normal wait over --> F
    H -- no, within wait --> G
    F --> Q{Way home clear or<br/>blocked_return_after reached?}
    Q -- yes --> C
    Q -- no --> F
    D --> I[Aborted run ends: finished rooms<br/>credited, unfinished rooms dirty]
    I --> J[Room in progress backs off]
    J --> K[Other dirty rooms: next plan,<br/>normal start gate]
```

- The check covers the rest of the route only: the room in progress, the rooms still to do, the legs between
  them from where the robot is, and the way home. A room the robot finished and left, and a leg it already
  drove, do not count. A person who walks into a finished room does not end the run, unless that room is on a
  leg still to drive or makes another room unavailable.
- When the way home is clear, an unavailable route aborts the run at once and sends the robot home. An HTTP
  acknowledgement is recorded separately from an observed `returning` or `docked` state. If the robot keeps
  cleaning, the scheduler makes one timed retry and then pauses it; shadow state exposes the attempt count and
  whether the command was `acknowledged`, `observed`, or `failed`.
- When the way home is blocked too, the robot pauses and the run waits. The cause must be an occupied area
  only: a sleeper's room or the battery floor aborts at once. A room kept from cleaning because an area in its
  `quiet_for` is occupied counts as an occupied area, so the run waits for it too. A person who crosses the way
  for a few seconds costs a short pause, not the run.
  - If the whole route is available again within `route_blocked_wait` (default 5 minutes), the scheduler
    sends `start`. Valetudo resumes the job it paused and cleans the rooms that are left. The run goes on as
    one run and is not aborted.
  - If the route stays blocked past `route_blocked_wait`, the run aborts with the reason it had. A paused
    robot goes home when its way clears. If occupancy remains blocked or unknown until `blocked_return_after`
    (default 10 minutes from the pause), it makes a best-effort home attempt anyway. A failed command is retried;
    an acknowledged command is not repeated once return is observed. Battery-floor and other non-occupancy
    constraints are not overridden.
    The unfinished rooms stay dirty.
  - After the aborted run ends, the room in progress waits for its [backoff](#room-backoff). The other dirty
    rooms are planned again and pass the normal start gate.
  - A failed `start` is tried again on each poll until the wait is over. Then the run aborts.
- A robot already aborted or returning can encounter a newly blocked way home. The scheduler pauses it and starts
  the same occupancy return bound at that point. It goes home once the way clears or the bound expires and does not
  resume the run. Shadow state exposes the deadline, reason, and `waiting`, `cleared`, `failed`, or `sent` outcome.
- A room still to do enters `no_clean` when a sleeper falls asleep next door or lists it in `near`, or when an
  area in its `quiet_for` fills. Either one makes the route unavailable, even while the robot is cleaning that room.
- A robot the scheduler paused is waiting for its way home, whether it reports `paused` or `idle`. That run never
  ends by stall, and an `idle` robot does not end it either. Only `error` still ends it after `stall_timeout`.
- A robot in a `no_enter` room has no available onward route at once, whether it went off the planned way or
  someone walked in.
- Every room change during a tracked run is logged ("Vacuum moved to another room"), with `on_route` for our own
  runs. A room that is neither on the planned way nor a target logs "Vacuum is off its planned route".
- From the dock to the first target, the robot is polled every `travel_track_interval` (5 seconds), so a robot
  that leaves the planned way is seen soon. A map read is about 75 KB.

### Stranded robot

With no run tracked, a robot that stands `idle` or `paused` away from the dock for `stranded_after` (5 minutes)
is sent home, if its shortest way home enters no `no_enter` room. Its room comes from the map, else from the last
run. A robot whose room is not known stays where it is, with a warning. If it still stands there
`stranded_after` later, it is sent home again. `error`, `docked`, `returning` and a washing dock are left alone.
Only `active` mode sends anything. This covers a run that ended while the robot was stopped, and a job someone
stopped by hand.
- Unfinished rooms stay dirty.
- Without a trusted position, the robot is assumed to be in the last room seen, or at the dock.

## In-run rules with `control: proximity`

With `scheduler.control: proximity`, the section [Live occupancy-aware routing](#live-occupancy-aware-routing)
does not apply. A run that is going follows the rules below (`interrupt.go`). They use the listeners of the
[proximity model](#proximity-model). With `control: legacy`, the default, nothing in this section
applies. The rules cover the scheduler's own runs and `adopted` runs, as the legacy check does. A run the
owner started by hand (`external`) follows none of them, except the battery floor: see
[Manual runs and runs found in progress](#manual-runs-and-runs-found-in-progress). Its `run.phase` is still
shown.

The idea: **only people close to the robot stop it.** A person far away changes nothing. A person who comes
into the room the robot cleans may only be passing, or the robot may be in their way. So the robot goes quiet
and waits a few minutes. If they stay, it gives up and goes home. If they leave, it carries on.

A run is in one of five phases. Shadow state shows the phase as `run.phase`.

| Phase | When |
|---|---|
| `dock` | The robot is on the dock: before it leaves, during a mop wash or a recharge, and at the end |
| `travelling` | The robot drives, but not in the room it cleans now or next |
| `cleaning` | The robot cleans in the room in progress, or in the next room of the tour before `next_room_dwell` has confirmed it |
| `paused` | The scheduler paused the robot for a person |
| `returning` | The robot is on its way home |

```mermaid
stateDiagram-v2
    [*] --> dock
    dock --> travelling: job starts
    travelling --> cleaning: robot is in its room
    cleaning --> travelling: robot leaves for the next room
    cleaning --> paused: a person is in the room's space
    paused --> cleaning: space clear for clear_after, start
    paused --> returning: pause_wait over, home
    cleaning --> returning: third pause, sleeper, off limits, battery floor, or rest of the run dropped
    travelling --> returning: sleeper, off limits or battery floor
    cleaning --> returning: job done
    returning --> dock
    dock --> [*]
```

The **space** of a room is the room and every room joined to it by openings. A room behind doors is its own
space.

**A person in the space of the room being cleaned pauses the robot.** The person must be sure enough:

- a listener a camera sees must be `confirmed` and `fresh`. A person who walks through in less than
  `presence.confirm_span` never pauses the robot. The camera of that space has the robot in view, so the
  sighting must also pass the robot-in-view rule below;
- a `presumed` listener, in a space no camera sees, counts when the token came after the robot began the room
  and has stayed for `confirm_span`. A token that was there before says nothing new. A token that a camera
  sighting at the doorway sent in must also pass the robot-in-view rule below.

The scheduler sends `pause`. With quiet travel on, it also lowers the fan to `travel_fan_speed`. Then:

- When the space has had no such listener for `interrupt.clear_after` (default 20 seconds), the scheduler
  sends `start`. Valetudo resumes the job it paused. A listener a camera sees stops being fresh `fresh_for`
  after the last sighting, so the robot resumes about a minute after the person left. A `start` that fails
  is tried again on each poll.
- When `interrupt.pause_wait` (default 3 minutes) is over, the scheduler sends `home`.
- A run pauses at most `interrupt.max_pauses` times (default 2). The next time, the robot goes home at once.
- After the run ends, the rooms the robot finished and left keep their credit (see
  [Interrupted runs](#interrupted-runs)). Only the room in progress waits for its
  [backoff](#room-backoff). The rooms the robot did not reach do not back off.

**A camera that has the robot in view can report a person who is not there.** In the dark, the robot's
lights make motion in a still scene, and the camera's detector can then find a "person" for a few seconds.
Such sightings are short and come in bursts. While a run is tracked, a camera sighting in the robot's own
space counts only when one of these is true (`robotViewHold` in `interrupt.go`):

- The sighting has gone on **without a break** for `interrupt.robot_view_confirm` (default 20 seconds). Room
  presence says when the unbroken sighting began (see [Listeners](#listeners)). Short sightings with breaks
  between them do not add up, however many there are.
- A camera also saw a person in an area **outside** that space, after the robot came into the space and no
  longer than `presence.fresh_for` ago. A person who walks in from another room was seen on the way. Room
  presence does not say which person a sighting belongs to, so any such sighting counts.

The robot's space is the room it was last seen in and the rooms joined to it by openings. A door ends it. The
rule is narrow on purpose: a person one door from the robot counts as before.

**A camera in the next room can have the robot in view too**, through the doorway of a room no camera sees.
Room presence reads a sighting that ends at that doorway as a person who went in, and puts a token in the
robot's room. No camera can see that token again. So time alone must not make it count: a short false
sighting would then pause the robot `confirm_span` later, and end the run after `pause_wait`, with nobody
there. While a run is tracked, a `presumed` listener in the robot's space counts only when one of these is
true:

- The sighting that sent the token in went on **without a break** for `robot_view_confirm`. Room presence
  keeps that sighting with the area (see
  [ROOM_PRESENCE.md](../architecture/ROOM_PRESENCE.md#what-other-plugins-read)). It does not grow while the
  token stays.
- A camera saw a person in an area **outside** the robot's space, after the robot came into the space,
  before that sighting ended and no longer than `presence.fresh_for` before. A person who walks in from
  another room was seen on the way. The camera at the doorway is outside the robot's space too, but its own
  sighting does not pass: it is not older than itself. The sighting elsewhere ages and the token cannot be
  seen again, so a listener that passed this way goes on counting while the token stays.
- Something other than a camera sighting stands behind the token: a door or another sensor made it, or a
  bed or presence sensor of the area is on. Room presence then gives no sighting, and the rule does not
  apply.

```mermaid
flowchart TD
    A[Token in the robot's space,<br/>in a room no camera sees] --> B{Did a camera sighting<br/>at the doorway send it in?}
    B -- no, or not known --> C[Counts, as before]
    B -- yes --> D{Did that sighting go on for<br/>robot_view_confirm without a break?}
    D -- yes --> C
    D -- no --> E{Did a camera see a person outside the<br/>robot's space, up to fresh_for before?}
    E -- yes --> F[Counts, and goes on counting<br/>while the token stays]
    E -- no --> G[Held back: held true, with a note.<br/>Time does not change it]
```

A sighting that is held back does not count: it does not pause the robot, does not shorten the run and is not
a listener for any room. Shadow state shows it with `held: true` and a `note`. The scheduler logs "Vacuum
holds back a camera sighting while the robot is in view" each time a hold begins, so the logs show how often
the rule fires. The robot is polled every `travel_track_interval` while a sighting in its room's space is
held back.

- A sleeper and a `listeners` variable are not changed. A sighting in another space is not changed. A token
  no camera sees that is not in the robot's space is not changed.
- With no run, the rule does not apply: a start is judged as before. A token that was held back during a run
  counts again when the run has ended. Rooms it is in earshot of then wait until room presence removes it.
- A token that is held back is not polled for: time does not change it.
- `robot_view_confirm: 0` turns the rule off.
- `interrupt.robot_view_only_when: {variable: <name>, value: <bool>}` limits the rule to the time a boolean
  state variable has that value, for example `{variable: isDarkOutside, value: true}`. Without it, the rule
  always applies. A variable that cannot be read turns the rule off, with a warning.
- With the rule on, a person who comes into the robot's space and was not seen elsewhere first pauses the
  robot after `robot_view_confirm` of unbroken sighting, when that is longer than `presence.confirm_span`.

**A person who hears the room, but is not in its space, does not stop the robot.** This is a fresh listener
one door away, or a `listeners` variable such as a TV that turns on. The robot finishes the room in progress.
The rooms after it are dropped: when `next_room_dwell` has confirmed that the robot left the room, the
scheduler sends `home`. The run ends with the outcome `shortened`. The finished rooms are credited and no room
backs off, because nothing failed. `run.restDropped` says who was heard. If the room in progress is the last
one, nothing changes. If a person is also in the space of the next room when the robot gets there, it goes
home at once.

**A trusted change sends the robot home at once**, without a pause:

- a sleeper turns on who hears the room in progress, or the room the robot is on its way to;
- that room, or the room the robot is in, becomes off limits;
- the battery reaches its floor.

For a sleeper or an off-limits room, only the room in progress backs off.

More rules:

- **No pause in transit.** A robot that drives through a room is not paused for the people in it.
- **Going home is never held back.** A person on the way home, or in the dock room, does not pause the
  robot. The `home` command is checked as under the legacy rules: an acknowledged command that does not
  lead to `returning` or `docked` within 30 seconds is sent once more. If that does not help, the robot is
  paused, so that it is quiet.
- A robot on its way home at the end of its job is left alone.
- An `unknown` area, a `sighted` listener and a listener who does not count in the household state never
  change a run. A `listeners` variable does not count while the household is away.
- While a `sighted` listener is in the room's space, and while the robot is paused, the robot is polled every
  `travel_track_interval`. The pause and the resume then come soon after the listener changes.
- The water rule and the stall rule are the same as under the legacy rules.
- If the proximity keys do not fit the house map (`proximity.problem`), the model is off. No new run starts
  (see [Starts with control: proximity](#starts-with-control-proximity)). An `adopted` run that is already
  going is watched by the legacy check, so that it is not left without any rule.

`run.pause` shows a pause that is going: `since`, `room`, `listener`, `count`, `deadline`, and `clearSince`
once the space is clear. `run.pauseCount` counts the pauses of the run.

## Proximity model

The rules above ask where people are and keep the robot out of every room on its way. The proximity model
asks a different question about each room: **would a person hear the robot there?** A person at the other
end of the house then no longer stops a far room from being cleaned.

`scheduler.control` says which rules decide:

| `control` | Which rooms a run may start for | A run that is going | What shadow state shows |
|---|---|---|---|
| `legacy` (default) | The legacy rules 1 and 2 above. The model decides nothing | [Live occupancy-aware routing](#live-occupancy-aware-routing) | The model's view under `proximity`, next to what the legacy rules allow |
| `proximity` | The model. See [Starts with control: proximity](#starts-with-control-proximity) | The model. See [In-run rules with `control: proximity`](#in-run-rules-with-control-proximity) | The same view. `plan.noEnter`, `plan.noClean` and the skip reasons come from the model. `run.phase` and `run.pause` show the run |

Every tick the model works out who would hear the robot and which rooms it would allow, with either value.
Compare the two lists in shadow state for a while before you set `control: proximity`. To go back, set
`control: legacy`.

The room and area names in this section are made-up examples.

### Earshot

A person hears a room when one of these is true (`earshot.go`):

- The person is in the room.
- The room is one open space with a room the person is in. Rooms joined by openings are one room to a
  person, and a person in any of them may be in all of them.
- The room is one door away from that space.
- The room's `quiet_for` names an area of that space. Use it for a room that is farther than one door away
  but still too close, such as a laundry room across a hall from the lounge.

`rooms.<room>.ignore_for` lists areas whose people do **not** hear the room, although the map puts it one
door away. Use it for a thick wall or a door that is always shut. It does not undo `quiet_for` or a sleeper's
`near`. A room must not list its own area, and an area must not be in both lists. For a sleeper, `ignore_for`
waits while the household falls asleep: see [Household states](#household-states).

### Listeners

A listener is a person, or a possible person, who would hear the robot (`listeners.go`).

| Source | Where the listener is | Confidence |
|---|---|---|
| A sleeper whose state variable is on (and `require`, if set) | The sleeper's `rooms`. They also hear the `near` rooms | `trusted` |
| A `listeners` entry whose variable has the configured value, for example `isTVPlaying` | The rooms of the entry's `areas`. The listener stays for `off_delay` after the variable changes | `trusted` |
| A token in an area a camera sees | The area's rooms and their open space | `sighted` or `confirmed` |
| A token in an area no camera sees | The area's rooms | `presumed` |
| An area room presence does not know (cameras offline, or never published) | The area's rooms | `unknown` |

Room presence shares, for each area, whether a camera sees it and when a camera last saw a person there
(see [ROOM_PRESENCE.md](../architecture/ROOM_PRESENCE.md#what-other-plugins-read)). The scheduler remembers
when each open space became occupied. The time between that moment and the last sighting is the **span**.
Room presence also shares when the unbroken sighting began that the last sighting ends. The span grows over
many short sightings while the token stays. The unbroken sighting does not. Only the
[robot-in-view rule](#in-run-rules-with-control-proximity) reads it. For a `presumed` listener, room presence
shares the sighting at the doorway that sent the token in, if a sighting did. `lastSeen` shows when it ended.

- `sighted`: the span is shorter than `presence.confirm_span` (15 s). This can be a person who walks
  through, or a false detection. It counts for `presence.single_sighting_ttl` (60 s) after the last sighting.
  After that it is ignored, although the token is still there, until a camera sees a person again.
- `confirmed`: the span reached `confirm_span`. It counts until the space is empty. A space that is already
  occupied when the scheduler starts counts as confirmed.
- `fresh`: a confirmed listener that a camera saw within `presence.fresh_for` (45 s). Only a fresh listener
  interrupts a run that is going. See
  [In-run rules with `control: proximity`](#in-run-rules-with-control-proximity).

A sleeper variable that cannot be read counts as asleep. A `listeners` variable that cannot be read does not
count, like `hold_while`. `warnings` shows both.

A `listeners` entry does not count while the household state is `away`. The variable says that a device is
on, not that a person is there, and a TV left on must not block cleaning in an empty house. The listener is
still listed, with a `note`. A sleeper counts in every household state.

### Household states

The household is in one of three states (`household.go`). They are checked in this order.

| State | When | Default `camera_trust` |
|---|---|---|
| `away` | `isAnyoneHome` is false | `none` |
| `asleep` | `isEveryoneAsleep` is true | `strict` |
| `awake` | Every other time | `normal` |

One person asleep while others are up is the `awake` state. The sleeper is a trusted listener.

`camera_trust` says how much room presence counts:

- `normal`: every `confirmed` and `presumed` listener counts, a `sighted` one counts for
  `single_sighting_ttl`, and an `unknown` area counts.
- `strict`: a listener a camera sees counts only when the span is `presence.strict_span` (30 s) or more and
  the last sighting is no older than `presence.strict_fresh_for` (90 s). A short blip in a doorway does not
  count. A `presumed` listener still counts. An `unknown` area counts as empty.
- `none`: nothing from room presence counts. Sleepers still do.

Each state can list `off_limits` rooms. The robot must not clean them or drive through them in that state.
The rooms of a sleeper who is asleep are off limits too.

A household variable that cannot be read counts as "not away" and "not asleep".

**A person who is falling asleep hears more than a person who sleeps.** For
`household.asleep.near_sleeper_delay` (default 30 minutes) after the household state became `asleep`, a room's
`ignore_for` takes nothing away from a sleeper. Every sleeper then hears each room the house map puts in
earshot, and such a room does not start. Its reason is
`within earshot of sleeper:<variable>: ignore_for waits for near_sleeper_delay`. A room no sleeper hears by the
house map starts as before. When the delay is over, `ignore_for` works again and the room is eligible. Other
listeners are not changed, and the other household states are not changed. `0` turns the delay off.

- A run that cleans such a room when the household falls asleep goes home at once, like every run in a room
  a sleeper begins to hear.
- The scheduler takes the start of the delay from the moment it sees the state become `asleep`. It keeps that
  moment in memory. After a restart while the household is asleep, the delay starts again.
- `proximity.nearSleeperDelayUntil` shows when the delay ends.

### When the model allows a room

A room is `eligible` when all of these are true (`EvaluateRooms` in `household.go`):

1. The room is not off limits.
2. No listener who counts hears it.
3. No listener who counts is in the dock room. Every run starts and ends there.
4. The shortest way from the dock enters no off-limits room.

With `presence.transit_through_occupied: true` (default), the way may cross a room a person is in. The robot
would drive through at its travel fan speed and clean somewhere else. With `false`, the way must not enter a
room a listener who counts is in.

The verdict leaves out holds, battery, water, room backoff and `settle`. Those stay with the scheduler.

```mermaid
flowchart TD
    A[Room] --> B{Off limits?}
    B -- yes --> X[Not eligible, reason recorded]
    B -- no --> C{A listener who counts hears it?}
    C -- yes --> X
    C -- no --> D{A listener who counts is in the dock room?}
    D -- yes --> X
    D -- no --> E{Shortest way from the dock enters an off-limits room?}
    E -- yes --> X
    E -- no --> F{transit_through_occupied?}
    F -- yes --> G[Eligible]
    F -- no --> H{Way enters a room a listener who counts is in?}
    H -- yes --> X
    H -- no --> G
```

### Starts with control: proximity

With `control: proximity` the planner takes its room rules from the model (`proximity_start.go`):

- A room may be in a run only when the model says it is eligible, and has said so for `settle` (default
  2 minutes) without a break. Until then its skip reason is `eligible for ...; a room starts after settle 2m`.
- `settle` is counted for each room. A change that makes one room wait does not make the others wait again.
  A room that has not settled is left out like any other room that may not be cleaned, so the seed and every
  room of the batch have settled.
- There is no wait for the whole plan. `stable_for` is not used. A plan starts on the tick that finds it.
  After a start the robot refused, the scheduler waits `settle` before it asks again.
- The way between the rooms of a run, and back to the dock, must not enter an off-limits room. With
  `presence.transit_through_occupied: false` it must not enter a room a listener who counts is in either.
- Seed and batch, room backoff, the [run cooldown](#run-cooldown), the battery rule, the water rule and
  `hold_while` work as before. If a
  variable is in `listeners`, take it out of `hold_while`, or it still holds every run.
- Virtual walls go across the doors into the off-limits rooms. See [Fencing](#fencing).
- If the proximity keys do not fit the house map (`proximity.problem`), no run starts. The legacy rules do
  not take over.

Some changes come with time and not with an input: a single sighting expires, a listener's `off_delay` ends,
a strict listener is no longer fresh, `near_sleeper_delay` ends, or a room has been eligible for `settle`. The scheduler works out the
next such moment on every tick and plans again when it comes. It does not wait for `replan_interval` or for
the next poll.

```mermaid
flowchart TD
    A[Tick: input change, poll,<br/>or a moment the model waited for] --> B[Model: listeners, off-limits rooms,<br/>verdict for each room]
    B --> C{Room eligible?}
    C -- no --> X[Skipped, with the model's reason]
    C -- yes --> D{Eligible for settle?}
    D -- no --> Y[Skipped: waits for settle.<br/>The scheduler plans again when it is over]
    D -- yes --> E[Candidate for seed and batch]
    E --> F{hold_while, backoff,<br/>battery and water allow a run?}
    F -- no --> Z[No run, reason in the plan]
    F -- yes --> H{Run cooldown over, or a room<br/>of the plan asked for by hand?}
    H -- no --> W[The plan waits: cooldown until ...]
    H -- yes --> G[Walls across the doors into<br/>off-limits rooms, then start at once]
```

#### A run that is going

A run that is going follows the model too, by its own rules: only a person close to the robot stops it. See
[In-run rules with `control: proximity`](#in-run-rules-with-control-proximity). The legacy route check does
not run.

The virtual walls and the [stranded-robot](#stranded-robot) check still ask which rooms the robot must not
enter. With `control: proximity` these are the off-limits rooms, and with `transit_through_occupied: false`
the rooms a listener who counts is in.

### Shadow fields

`outputs.scheduler.proximity`:

| Field | Meaning |
|---|---|
| `control` | The configured `scheduler.control` |
| `problem` | Why the proximity keys do not fit the house map, for example an `off_limits` room that is not in the map. The model is then off. With `control: legacy` the scheduler goes on. With `control: proximity` no run starts |
| `householdState`, `cameraTrust` | The state now and its trust in room presence |
| `nearSleeperDelayUntil` | When `household.asleep.near_sleeper_delay` ends. Until then `ignore_for` takes nothing away from a sleeper. Not there when the household is not asleep or the delay is over |
| `offLimits` | Rooms the robot must not clean or drive through now |
| `listeners` | Each listener: `source`, `areas`, `rooms`, the rooms it `hears`, `confidence`, `since`, `lastSeen`, whether it `counts` (with a `note` when it does not), `fresh`, and `held` while `interrupt.robot_view_confirm` holds the sighting back |
| `rooms` | Each configured room: `eligible`, the `reason` when not, `heardBy`, and `eligibleSince`. With `control: proximity` the room may start `settle` after `eligibleSince` |
| `proximityWouldAllow` | The rooms the model allows now, before `settle` |
| `legacyWouldAllow` | The rooms the legacy rules 1 and 2 allow now: not `noClean`, and the shortest way from the dock enters no `noEnter` room |
| `earshot` | For each area, the rooms a person there hears. Use it to check `quiet_for` and `ignore_for` |

Each time one of the two lists changes, the scheduler logs "Vacuum proximity shadow changed" with both lists
and their differences. Compare them for a while before you let the model decide.

### Example

A house has a lounge and a kitchen that are one open space, a hall behind a door from the kitchen, and a
bedroom behind a door from the hall. The dock is in a study behind a door from the lounge. A person stands in
the kitchen and the camera keeps seeing them.

- The listener is in the lounge and the kitchen. It hears those two, the hall and the study.
- The model allows the bedroom. The way there goes through the open space, past the person.
- The legacy rules allow only the study. Every other way crosses the occupied open space.
- With `control: proximity` and a dirty bedroom, the run starts. With `control: legacy` it does not.

## Modes

| Mode | Plans | Tracks and learns | Writes helpers | Commands the robot |
|------|-------|-------------------|----------------|--------------------|
| `off` | no | no | no | no |
| `log_only` | yes | yes | yes | no |
| `active` | yes | yes | yes | yes, virtual walls included |

`READ_ONLY=true` blocks every write, helpers included, in every mode. The scheduler still plans and tracks in
memory, so shadow state shows what it would do.

In `log_only` mode, the "would start a run" log is followed by one "Vacuum would fence a no-enter room" line per
wall, with the door and the wall in Valetudo centimetres. Like a real start, it reads the robot map for its
pixel size and to check the frame. It never reads or writes the restrictions.

## Shadow state

`GET /api/shadow` → `plugins.vacuum.outputs.scheduler`. The vacuum plugin has no endpoint of its own under
`/api/shadow/`:

| Field | Meaning |
|-------|---------|
| `configured`, `reason` | Whether the scheduler runs, and why not |
| `robot` | Status, battery, room, last poll, last error |
| `items` | Every room and treatment: dirty, manual, last clean, score, cost, missing helpers |
| `plan` | Latest plan, `noEnter`, `noClean`, `skipped` reasons, `pendingSince`, `startsAt`, `wouldStartAt` |
| `plan.batch` | How the run's rooms were picked: `seed`, `rooms`, `cost` (rooms without the trip), `maxCost`, `maxRooms`, `margin`, and `needed` (margin times trip plus rooms, which must fit `plan.budget`) |
| `run`, `lastRun` | Origin; planned `targets`; `visited`, position-based `inferred`, confirmed `done`, and interrupted `uncertain` rooms; current and pending room; evidence timing; abort reason; outcome; fan and fence state; `occupancyExempt` for a run started by hand. With `control: proximity` also `phase`, `pause`, `pauseCount` and `restDropped`: see [In-run rules](#in-run-rules-with-control-proximity) |
| `fenceRestorePending` | Scheduler walls may still be on the robot. No run starts until the owner's set is back |
| `waterEmpty` | The clean water counts as empty. Plans are vacuum only |
| `backoff` | Rooms that wait after a run ended without credit for them: `room`, `attempts`, `backoffUntil`, `reason`. See [Room backoff](#room-backoff) |
| `cooldownUntil` | When the wait after the last scheduler run ends. Not set when no wait is on. See [Run cooldown](#run-cooldown) |
| `tripCost` | Learned trip cost |
| `proximity` | What the [proximity model](#proximity-model) decides. With `control: legacy` it is a report only |
| `warnings` | Missing helpers, untrusted position, unreadable sleepers, fan presets that failed or are not valid, fencing problems, a stranded robot that cannot go home |

## Configuration

See the `scheduler:` section of `configs/vacuum_config.yaml`. A problem in that section is reported in
shadow state. It never stops the error announcer.

## Known limits

- The room graph is an approximation of the robot's own path planner. Two routes of almost equal length may
  be chosen differently by the robot.
- The end-of-run rule relies on Valetudo's `resumable` flag and the dock status, as Valetudo's Dreame code
  sets them. A robot that goes to the dock in the middle of a job without either, and stays there for two
  polls, can end the run early and confirm inferred rooms. Validate those signals before enabling writes.
- A robot in `error` for less than `stall_timeout` keeps its run open, so a stuck robot that is freed and
  resumes soon is still the same run. One freed later is a new run, tracked as a run found in progress.
- A run found in progress learns where it is from the map's `active` segments. Valetudo's Dreame code sets
  them; a robot that does not falls back to `min_dwell` for every room. The order the robot cleans them in is
  not known, so the scheduler assumes a nearest-neighbour tour from the robot's room.
- A run counts as started by hand when the robot starts cleaning after the service saw it idle, and the
  scheduler did not send the job. The service cannot tell who pressed the button. A job that goes on after
  its run was closed is told apart by its rooms and by time only. A robot freed more than 2 hours after its
  run was closed is tracked as `external` and is not stopped for people. A job the owner starts by hand for
  exactly the rooms a closed run left, within 2 hours, is tracked as `adopted` and follows the occupancy rules.
  The closed run is kept in memory only. After a restart, a job that goes on once the service has seen the
  robot stopped is tracked as `external`.
- The times of vacuum passes made while out of water are kept in memory. After a restart, each room due for a
  full clean gets one more vacuum pass.
- Credit for a room of an interrupted run rests on position and dwell: the robot was seen cleaning in a later
  target. A robot that leaves a room early and never comes back to it gets that room credited.
- A sticky room presence token can block rooms for hours. The skip reasons show it.
- With `control: legacy`, every batch waits for `stable_for` before it starts, so a house with many dirty
  rooms is cleaned in several short runs with a wait between them.
- With `control: proximity`, a room that becomes eligible is not waited for. A run starts for the rooms that
  have settled, and a room that settles a moment later waits for the next run.
- With `control: proximity`, a pause is kept in memory. After a restart, a robot that was paused for a person
  has no run. It is sent home as a [stranded robot](#stranded-robot).
- With `control: proximity`, "the room is finished" still needs `next_room_dwell` in the next room. When the
  rest of a run is dropped, the robot cleans in the next room for that long before it is sent home.
- With `control: proximity`, the robot-in-view rule knows areas, not people. A sighting in another space lets
  a sighting in the robot's space count at once, also when the two are not the same person. A false sighting
  that goes on for longer than `robot_view_confirm` counts like a person.
- With `control: proximity`, a person who goes into the room the robot cleans, where no camera sees, does not
  pause the robot when the camera at the doorway saw them for less than `robot_view_confirm` and no camera saw
  a person elsewhere shortly before. The scheduler cannot tell that person from a false sighting of the robot
  at the doorway. A false sighting at the doorway still leaves a token in the room. After the run it counts
  again, and the rooms in its earshot wait until room presence removes it, for example by the area's
  `idle_limit`.
- The battery margin is one number. The scheduler does not count cost samples, so it cannot lower the margin
  for rooms whose cost is well known.
- The run cooldown is kept in memory. A restart forgets it, so a run may start sooner after a restart.
- A backoff is per room, not per treatment. A room that waits after a full run also waits for its vacuum run.
- Walls are only as good as the house map's door spans and the `valetudo` frame. A frame off by more than
  `fence_margin_m` can leave a gap at a jamb.
- Walls are set from the occupancy at the start. A room that becomes `no_enter` during the run has no wall. If
  the robot ends up inside a walled room anyway, the walls keep it from leaving, so it cannot obey `home`. The run
  then ends by stall after `stall_timeout`, the walls come off, and the robot is sent home as a stranded robot.
