# Room Presence from Frigate Cameras

**Status:** Built, 2026-11-07, in `internal/plugins/roompresence/`.

## Summary

A new `roompresence` plugin decides which areas of the house have people in them. It reads Frigate's person
events from MQTT and moves anonymous "person tokens" between areas on a map of the house.

- **Seen areas** have a camera that looks at their floor. A token is there when a camera tracks a person there.
- **Unseen areas** have no camera. A token goes in when a person walks into a doorway zone and disappears. It
  comes out when a person reappears at that doorway.
- **Lighting and other plugins read one boolean per area**, for example `isKitchenOccupied`. They do not read
  Frigate.

The configured mode controls ownership of the output variables. In `log_only` mode the plugin computes state
and shows it in shadow state but writes nothing to Home Assistant. In `active` mode it writes its configured
outputs.

**This repository holds only the mechanism.** The map of a real house, its camera zones and its configuration
are private deployment data. They are not stored here. Every area name in this document is a made-up example.

## Why tokens, not counts

Frigate only reports a person while it can track them. A walking person's event ends a few seconds after they
enter a camera's view. So "Frigate sees a person in the kitchen right now" is not "someone is in the kitchen".

A token is a placeholder for one person. It stays in its last known area until evidence moves it. Think of a
board game: the piece stays on its square until someone moves it, even when nobody is looking at the board.

Tokens are anonymous, because Frigate's `sub_label` is null without face recognition. Named tracking can come
later from face recognition, phones or bed sensors. The token model has a slot for a name, so it does not need
to change.

## What Frigate gives us

Measured on a live install with Frigate at 5 fps. Higher frame rates shrink some timings.

| Fact | Value | Consequence |
|------|-------|-------------|
| Zone count topic | `frigate/<zone>/person`, summed over cameras | Use events, not counts |
| Event topic | `frigate/events`, `type` new / update / end | Main input |
| Zone a person is in | Bottom-center of the box (the feet) | Draw zones on the floor |
| `current_zones` on `new` | Empty; filled 0.2–0.5 s later | Wait for the first `update` |
| Event `end` after the person stops moving | 1.5–3 s | Ending is not leaving |
| Event `end` | Sometimes never sent: the track just goes silent | End silent tracks: see [When a track ends](#when-a-track-ends) |
| `update` for a person standing still | At least every 10 s or so | A silent track is not a still person |
| Camera-to-camera hand-off gap | 0.4 s or less | Hand-off window can be short |
| Gap before a returning person is re-tracked | 1.6–3.6 s | Often after the doorway: see rule 4 |
| Direction of travel | Not given; `velocity_angle` is always 0 | Use `entered_zones` order |
| Heartbeat | `frigate/<camera>/status/detect` every 10 s | Detect a dead camera |
| False people | Can repeat at one fixed spot, scores up to 0.9, `stationary=false` | Plausibility check needed |

The Home Assistant Frigate integration is not needed. The plugin reads raw MQTT.

## The map

The geometry of the house, with its rooms, doors and cameras, is in the house map. See
[HOUSE_MAP.md](./HOUSE_MAP.md). Tests check that the two agree.

### Areas

An **area** is the unit of state. It is one room, or several rooms the cameras cannot tell apart. An unseen
area holds every room behind its doorway.

Example house used in the rest of this document:

```mermaid
flowchart LR
    subgraph open["Open space: two cameras"]
        lounge["lounge"]
        kitchen["kitchen"]
    end
    hall["hall<br/>one camera"]
    study(["study"])
    bedroom(["bedroom"])
    porch(["porch"])
    outside{{"outside"}}

    lounge --- kitchen
    kitchen ---|"kitchen_to_hall"| hall
    lounge ---|"lounge_to_study"| study
    hall ---|"hall_to_bedroom"| bedroom
    hall ---|"hall_to_porch"| porch
    porch -.- outside
```

Square boxes are seen areas. Rounded boxes are unseen areas. Labels on lines are boundary zones.

### Zone naming convention

The plugin reads meaning from Frigate zone names, so a zone change in Frigate needs no code change.

- **Room zone:** the area name, for example `kitchen`. Several cameras may share it when they see the same floor.
- **Boundary zone:** `<area the camera is in>_to_<area beyond the doorway>`, for example `lounge_to_study`.
  It covers the floor just in front of the doorway, on the camera's side.
- **Anything else** is ignored. A zone can be mapped by hand in the config.

A zone name that matches no area is reported in shadow state under `unknownZones`. That makes a typo in Frigate
visible at once.

## How tokens move

The plugin keeps one **track** per Frigate event id. It only acts on a few moments in a track's life.

### When a track starts

A track's first zone is known at its first `update`, not at `new`.

Robot location does not change these rules. A person and the robot vacuum can occupy the same area; robot-only
detections must be rejected by a specific upstream signal. See [The robot vacuum](#false-people).

1. **It starts in a boundary zone** such as `lounge_to_study`. A person came out of the unseen area. Move a token
   from `study` to `lounge`. If `study` has no token, still create one in `lounge`. The plugin may have been
   wrong about where that person was.
2. **It starts where another track just ended or another camera is tracking**, in a neighboring area within
   the hand-off window. This is the same person moving on. Move that token. A track that starts just before
   the old one ends is matched [when the old one ends](#when-a-track-ends). A track's first message can list
   several zones, and Frigate's order is not always the order the person walked in, so every room and doorway
   zone in that message counts as "where it starts". When overlapping tracks share a token, its current area
   is authoritative for the hand-off selection: one camera may have moved it after the remaining track last
   updated its own area.
3. **It starts in an area that holds a token no track is following.** A person who sat still until Frigate
   lost them has moved again. The track takes over that token.
4. **It starts next to a doorway to an unseen area that holds a token.** A returning person is often
   re-tracked only after they have crossed the boundary zone, so this rule catches those exits. Move a token
   out of that area. "Next to" comes from the config: the unseen area lists the seen area outside its doorway
   under `neighbors`. The rule has no time limit, because nothing Frigate reports marks the moment the
   person came back through the doorway.
5. **None of the above.** The person "appeared from nowhere". Mark the track **unconfirmed**. See
   [False people](#false-people). When it confirms, it first takes over a lost token nearby, if one is there.

Rule 2 is tried first: a hand-off is the most precise evidence of identity. When rules 3 and 4 both match,
the person who disappeared most recently is the one who reappeared: the idle token's last sighting is
compared with the time the other token went through the doorway.

**Straight back through a doorway.** Frigate ends a track 3–5 s after the person leaves view. A person who
steps into an unseen room and comes straight back starts a new track in the same doorway before the old one
has ended. When a new track's first message has a doorway zone to an unseen area, and an active track was
last seen in that doorway (from either side) and has sent nothing for 2 s, the new track takes that track's
token. The old track's end then leaves no token behind in the unseen room. Doorways between two seen areas
are left to rule 2: a person standing near such a doorway would be mistaken for the one walking through.

### While a track runs

A track that enters a room zone of another area moves its token there. Inside an open space this is how a person
goes from `lounge` to `kitchen`. Two cameras that see the same person share one token, because the second track
starts inside the hand-off window.

### When a track ends

The zone the person was last in decides what happened. Frigate often ends a track with no `current_zones`,
and `entered_zones` lists each zone once, in first-entry order. So the plugin uses the current zones, else
the last non-empty current zones, else the last entered zone. A boundary zone wins over the room zone it is
drawn on.

```mermaid
flowchart TD
    endEv["Track ends"] --> last{"Last zone entered"}
    last -->|"Boundary to an unseen area"| into["Token moves into<br/>the unseen area"]
    last -->|"Boundary to a seen area"| handoff{"Picked up by<br/>another camera<br/>within the window?"}
    handoff -->|"Yes"| moved["Token follows<br/>the new track"]
    handoff -->|"No"| covered{"An online camera<br/>sees the target?"}
    covered -->|"Yes"| stayDoor["Token stays.<br/>The person turned back,<br/>or stood near the doorway"]
    covered -->|"No"| gap["Token moves to<br/>the target area"]
    last -->|"A room zone"| stay["Token stays.<br/>The person is probably<br/>still there, out of view"]
```

"Token stays" covers a person who sits behind a counter, or who stops moving long enough for Frigate to lose
them, so it is the default.

**A new track that starts before the old one ends.** Frigate ends a track a few seconds after it loses the
person. It can find the same person again, and start a new track, before that. The new track finds the token
still held, so no start rule matches and it stays unconfirmed. So when a track ends in a room zone and frees its
token, the plugin looks for an unconfirmed track on the same camera that started within the hand-off window of
the old track's last message, in the token's area or next to it. That track takes the token and is confirmed.
Without this, a person who then stands still never confirms, their updates do not count as sightings, and an
output with `output_clear_after` turns off while a camera still sees them. A track that has run beside the old
one for longer than the window is not a successor: it is someone else, or a false person.

**Silent tracks.** Frigate sometimes stops sending messages for a track and never sends `end`. An active
track holds its token, so the token could not expire, and a new track of the same person could not take it
back. When a track sends nothing for `track_silence_timeout` (default 60 s), the plugin ends it as if
Frigate had sent `end` with the track's last zones. The rules above apply, and the outcome starts with
"no update from Frigate for 1m0s". The track counts as ended at its last message, so the
hand-off window is already over: a pending move to a seen area happens at once. Frigate keeps sending
updates for a person who stands still, so their track does not end. The timeout must be longer than
`handoff_window`, because the straight-back rule looks for tracks that have gone quiet within that window.

### How a token goes away

Without a rule, a token left behind by a missed exit would keep a room lit forever. Areas may have an **idle
limit** in the config. A token in a seen area expires when no track holding that token reports for the limit.
Another person seen in the same area does not count: their track holds their own token. A person whose track
ended and who is seen again gets the token back through the resume rule. A token in an unseen area expires after
that area's own limit. An area that leads outside should have a short
limit. A bedroom may have no `idle_limit` (field absent, parsed as nil `*time.Duration`), cleared instead by
sleep and wake state.

Other evidence also moves tokens:

- **Nobody home** (`isAnyoneHome` false for `nobody_home_delay`, default 5 min): remove every token. While
  `isAnyoneHome` stays false and `isHaveGuests` is off, also remove each later token once it is
  `nobody_home_delay` old. See "Nobody home" below.
- **A bed presence sensor** listed in the area's `bed_sensors` turns on: make sure the area holds at least
  one token. The area gets one token however many of its beds are occupied. Each occupied bed still counts as
  a person for the people count. See "False people".
- **A presence sensor** listed in the area's `presence_sensors` is on: make sure the area holds at least one
  token, for as long as the sensor stays on. See "Secondary signals".
- **A door sensor** listed in the area's `door_sensors` opens or closes: make sure the area holds at least one
  token. See "Secondary signals".
- **An exit sensor** listed in the area's `exit_sensors` turns on: the person who just reached the outside
  door went out. See below.
- **A home flag turns off** (`isNickHome`, `isCarolineHome` or `isAssistantHere`, with `departure_window` set):
  one person left, so one token at an outside door goes. See "Departures".
- **An arrival**: an approach sensor, then an exit sensor, then an entry sensor. Someone walked up to the
  door and came in, so the area gets a token. See "Coming in".
- **An outside door** listed in the area's `outside_doors` moves while the area holds no token: someone came
  in, so the area gets a token. See "Outside doors".

#### Nobody home

`isAnyoneHome` counts the owners and the assistant, not guests. When it has been false for `nobody_home_delay`,
the first sweep removes every token, guests or not. A false detection while nobody is home can make a token
after that sweep. Without more, that token would stay until its area's idle limit, and in an area with no idle
limit for ever. So, while `isAnyoneHome` stays false:

- Each tick (once a second) removes every token that is at least `nobody_home_delay` old. The reason is
  "nobody home", as for the first sweep. A token made while nobody is home lives at most `nobody_home_delay`
  plus one tick. With `output_off_delay`, its outputs turn off that much later.
- Age counts from when the token was made. Moving to another area or being seen again does not reset it, so a
  false detection that keeps firing cannot keep its token. A restored token counts from its first arrival, but
  after a restart the first sweep still waits `nobody_home_delay` from the first people update.
- While `isHaveGuests` is on, only the first sweep runs. Guests are not in `isAnyoneHome`, and a guest walking
  about keeps their token until its idle limit. When the flag turns off, a token that is already old enough
  goes at the next tick.
- Bed, presence and door sensors can still make a token in an empty house. It goes the same way.
- When `isAnyoneHome` turns true before a token is `nobody_home_delay` old, the token stays, as before.
- A token that an outside door made while nobody was home is a visitor who came in. Neither sweep removes it.
  With `outside_doors_complete`, a camera cannot make a token in an empty house at all. See "Outside doors".

#### Secondary signals

No camera sees a person in an unseen area, such as a bedroom. Its token depends on the cameras seeing every
move through the doorway. A false person in the doorway can move the only token out, and nothing brings it
back. Other sensors in the house can show that someone is still in there. List them on the area:

- `presence_sensors` are binary sensors or helpers whose `on` means someone is in the area. An example is a
  do-not-disturb helper that people turn on from inside. While one is on, the area always holds a token. If a
  camera moves that token out, the next tick adds a new one. Turning the sensor off removes nothing. A sensor
  that is on in an empty house (`isAnyoneHome` false) adds no token at the tick. A sensor that is already on at
  startup counts.
- `door_sensors` are contact sensors on the area's doors. A door that opens or closes means someone is in
  the area, so the area gets a token if it has none. One case is the exception: the door moves within
  `exit_window` after a token left the area. That is the person who left, closing the door behind them. Only a
  change between `on` and `off` counts. A sensor that comes back from `unavailable`, and the door's state at
  startup, do not count.

Neither kind removes a token. The usual rules do that: a person seen walking out, the idle limit, and nobody
home.

#### Leaving the house

No camera watches an unseen area such as a porch, so a person who walks into it and out of the house would
leave a token there until the idle limit. An outdoor camera's person sensor outside that door closes the
gap. List it in the area's `exit_sensors`. Only an unseen area with `leads_outside` may have them: in a seen
area a person who stands still also holds an unheld token, and would be removed.

When an exit sensor turns on (from any state but `on`), it removes one token from the area: the most recent
arrival that no track holds, which arrived at most `exit_window` (default 30 s) before the sensor turned on,
or at most `handoff_window` after it. Frigate ends a track a few seconds after the person leaves view, so
the outdoor camera often sees the person before the token reaches the porch. The tracker keeps the turn-on
for that long and checks again each tick.

The sensor must turn on after the person reaches the door. A visitor already outside when someone walks to
the door to answer it does not remove that person's token. A wrong removal heals itself: a person who comes
back in through the doorway gets a token again under rule 1. A missed exit costs the idle limit, as before.

Sensors that pulse while a person moves, such as a garage door opener's motion sensor, turn on again and
again. Each pulse can remove one more token, so someone who walks into the mudroom to meet a person arriving
in the garage can lose their token until they come back through the doorway.

#### Coming in

Direction comes from where outside a person shows up first. At the door, then farther out: leaving.
Farther out, then at the door: arriving. An area's `exit_sensors` see close to the door. Its
`approach_sensors` see the way up to it, farther out. Its `entry_sensors` are on the door itself: a lock's
unlock helper or a contact sensor.

The order the sensors turn on does not show direction alone. A camera farther out often also sees the door,
so a person leaving turns on the approach sensor and the exit sensor together, within a second or so. So:

1. An approach sensor turns on.
2. An exit sensor turns on at least `approach_lead` (default 3 s) and at most `arrival_window` (default 60 s)
   later. This is someone walking up. That exit sensor turn-on does not remove a token.
3. An entry sensor turns on at most `arrival_window` after that. The person opened or unlocked the door, so
   the area gets a token, and the area counts as entered. The camera inside then moves that token in under
   rule 1.

A visitor who walks up and stays outside never turns on an entry sensor, so gets no token. Someone inside
unlocking the door to leave turns the entry sensor on before the exit sensor, so it does nothing. An exit
sensor with no recent approach, or one that turned on with it, is handled as under "Leaving the house".

A person leaving while someone else was farther out a few seconds earlier looks like an arrival, so that
exit is missed until the idle limit. `approach_sensors` and `entry_sensors` go together, and only with
`exit_sensors`. An approach sensor cannot also be an exit or entry sensor of the same area.

The number of people home never removes a token. Guests are not counted, and when the count is wrong the
token removed can be the wrong person's. A token left by a missed exit expires under its area's idle limit,
unless a home flag turning off counts that person out. See "Departures".

#### Departures

A person who drives away from inside a garage passes no exit sensor: the outdoor camera never sees a person
on foot. Their token stays in the area with the garage door until its idle limit. A door contact or a garage's
car sensor cannot say how many people left. A person's home flag can: when it turns from `on` to `off`, exactly
one person left.

With `departure_window` set (default 0s = off), each of `isNickHome`, `isCarolineHome` and `isAssistantHere`
that turns from `on` to `off` removes at most one token. The candidates are tokens that:

- are in an area with `leads_outside`,
- no track holds, so nobody is seen standing there,
- arrived in that area at most `departure_window` before the flag turned off. A phone geofence reports a
  departure minutes after the person went out of the door, so the window is minutes long, such as 10m.
- in an area with `outside_doors`: one of those doors moved after the token arrived, or at most `exit_window`
  before. The person who left went through a door. A door that is open, `unavailable` or has not reported
  counts as moved, as for an exit sensor. A token in an area whose doors stayed shut since it arrived is
  someone still inside.

Of the candidates, the token that arrived first goes, with the reason "went outside: <flag> turned off". The
person who walks to the door first is the first to leave. Tokens are anonymous, so which of two people at the
door goes does not matter, only that one does.

- No candidate removes nothing. When the last person leaves, the nobody-home sweep empties the house.
- Two people who leave together turn off two flags, and each removes one token. A second flag that finds no
  candidate removes nothing.
- Only a change from `on` to `off` counts. A flag that goes `unavailable` or `unknown`, or comes back from either,
  is the integration losing contact. The plugin reads the flags' entities for this, since the state variables
  read `unavailable` as false.
- Guests have no flag. Their tokens still go the usual ways. The rule still runs while `isHaveGuests` is on: a
  household member who leaves is still one person.
- An exit sensor and a home flag can count the same person. If an exit sensor removed that person's token and
  another candidate is still there when the flag turns off, that token goes too. A person who is still inside
  gets a token back when a camera next sees them come out of the area.

#### Outside doors

A contact sensor on a door to the outside shows that someone went through it, but not which way. The tokens
in the door's area tell. List the sensors (`on` = open) in the area's `outside_doors`. The area must have
`leads_outside`. Only a change between `on` and `off` is the door moving. A sensor that comes back from
`unavailable`, and the door's state at startup, do not count.

- **Someone comes in.** The door moves and the area holds no token: someone came in from outside, so the
  area gets a token, and the area counts as entered. The camera inside then moves that token in under rule 1
  or rule 3. One exception: the door closes within `exit_window` after a token left the area. That is the
  person who left, closing the door behind them. A door that opens just after someone left is someone coming
  back.
- **Someone at the door from inside.** The door moves and the area holds a token: that is the person at the
  door. Nothing changes until an exit sensor turns on.
- **The leaver's token arrives late.** Frigate ends a track a few seconds after the person leaves view, so a
  person on the way out often opens the door before their token reaches the area. The door then makes a
  token, as for someone coming in. When another token arrives in the area within `exit_window`, and the
  door's token has not moved and no track holds it, the door was the arriving person's: the door's token goes.
- **Going out.** In an area with `outside_doors`, an exit sensor removes a token only if one of the doors is
  open, or moved at most `exit_window` before or `handoff_window` after the exit sensor turned on. An outdoor
  camera that sees someone while the door stays shut is a passer-by or a false detection. The token may have
  arrived long before, if the person waited and then opened the door: the time they reached the door is the
  last door move after the token arrived and before the exit sensor turned on. A door that moves only after
  the exit sensor turned on does not count, so a person who opens the door to a courier already outside
  keeps their token. While a door sensor is `unavailable`, or has not reported, the exit sensor counts alone.
- **An approach, then an exit sensor, then the door** is one person. The door's token finishes that arrival,
  and a later entry sensor does not add a second token.

`outside_doors_complete: true` says that every door to the outside is listed under some area's
`outside_doors`. Then nobody can come in without a door moving, so an empty house stays empty. While
`isAnyoneHome` is false, `isHaveGuests` is off, the house holds no token, every outside door reports `off`,
and none moved within `arrival_window`, a camera track cannot make a token. The track runs on, with outcome
"dropped: nobody home and no outside door moved". If a door moves while it runs, the usual rules can confirm
it. Bed, presence and door sensors still make tokens. A visitor who came in keeps the house open: their token
is spared by the nobody-home sweeps, and the cameras follow them as usual.

Limits:

- A person who reaches the door's area unseen and opens the door looks like someone coming in.
- A door that stays open while people pass moves once. Later people are counted by the cameras only.
- While nobody is home, a visitor whose token is lost (for example by an idle limit) gets one again only
  after a door moves. A visitor's token in an area with no idle limit stays until someone comes home and
  leaves again, as any token there does while someone is home.

### False people

Frigate can report a person at a fixed spot where nobody is, with a high score. Nothing in the event marks it as
false.

The map catches it. A real person cannot appear in the middle of a seen room without walking in. So a track that
starts by rule 5 is **unconfirmed**. It turns into a token only when one of these happens:

- It reaches a boundary zone or another area. Real people go somewhere.
- It has entered at least two distinct zones within the track. Real false positives are stationary.
- The house accounts for fewer people than are home, for example right after the plugin starts. Each token
  accounts for one person. So does each occupied bed in an area that holds fewer tokens than occupied beds:
  two people asleep in one bedroom with two bed sensors on hold one token, but count as two. A bed sensor
  counts while it is on and for 5 minutes after it turns `off`. `unavailable` and `unknown` do not end its
  `on`. Some bed sensors are polled from a cloud service and all drop to `off` or `unavailable` together for
  a polling period or two while people stay in bed. Without this, the house looks short of tokens all night,
  and every short false track confirms.

  The bed count can count one person twice for a short time. A person gets up, and a camera moves the bedroom
  token out with them. Their bed still counts until the sensor reports `off`, then for the 5-minute grace. That
  person's token now stands somewhere else, so the bed's extra count is too many. During this time the people
  count does not confirm a track. A real person still confirms by reaching a doorway or another area, or by
  entering two zones. The tracker does not know which bed a token came from, so it cannot tell this case apart.
  A phantom token every few minutes all night does more harm than this short wait.

  A bed sensor that goes from `on` to `unavailable` and never comes back keeps counting until it reports `off`
  or the plugin restarts. Then the people count does not confirm tracks, which is the safe way to fail.

An unconfirmed track does not turn on lights. A real entry almost always comes with a hand-off, so this adds no
delay to normal room entry.

**A confirmed track first looks for a lost token nearby.** Many unconfirmed tracks are not new people. Frigate
often loses a person who stops moving, and finds them again a step away, in the next area of an open space,
after the hand-off window. No start rule matches: their token is in the area next door, and the resume rule
looks only in the area where the track starts. So when an unconfirmed track confirms, it takes over a token that
no track holds, in a seen area that is the track's area or next to it. If several qualify, it takes the one seen
most recently, and the track's rule becomes resume. Only when there is no such token does it make a new one.
Without this, each re-detection made a new token, and the old one stayed until its idle limit, so the count grew
by one each time.

Two cases still make a new token. A token in an unseen area is a person behind a door, so it is never taken. When
the house accounts for fewer people than are home, the track is a person who has no token yet, so it gets its
own.

An object mask in Frigate is still the right fix for a known false spot. This rule catches the ones nobody has
found yet.

**Pets.** Frigate can call a cat or a dog a person. A pet walks, so the rules above can confirm it. A pet near
the camera can fill the same box as a person at the far end of the room, so one minimum size for the whole view
does not work. `min_person_size` gives a camera a curve instead: the lower the feet are in the view, the closer
the person is, and the larger the box must be. A smaller box is ignored. Once a track has had a box as large as
the largest minimum on the curve, every later box of that track counts, because furniture or the edge of the view
can hide most of a person. A box that is too small does not refresh the token, but it is still a message: the
track does not go silent, and it keeps its token until it ends. Shadow state gives the outcome `too small for a person at this distance`. The rule finds
adults. A small child can fall under the curve.

**The robot vacuum.** Frigate can take the robot vacuum for a person. A moving robot reaches doorways, so the
rules above can confirm it. Robot location alone never rejects a track, because a person can be in the same room.
`vacuum_min_score` raises the bar instead. While the robot is in or next to an area, and for a minute after, a new
track there counts only once its top score reaches this value. Until then it moves, makes and refreshes no token,
and shadow state gives the outcome `score too low for a person near the robot vacuum`. The rule does not touch:

- a track that is confirmed already;
- a track in an area that holds the token of a person whose last track ended;
- a track in or next to an area where a camera saw a person within `handoff_window`, so normal hand-off still works.

A real person who comes from a room that no camera sees, and whom the camera sees badly, counts late or not at all
until the robot has gone. The same goes for a person whom the camera in the last room lost longer than
`handoff_window` ago: their token stays in that room until the score is high enough. "Next to" means `neighbors`, or
the two sides of the doorway the track is in. When Frigate still follows the robot a minute after it docked, that track
counts then. Choose the value from scores of your own cameras: compare tracks near the robot while
everybody is in bed with tracks while people are up. With the default of 0 the rule is off.

When Frigate marks an object `false_positive`, the tracker drops it before any start or takeover rule. Shadow
state records the outcome as `dropped: Frigate marked it a false positive`, which distinguishes explicit robot
exclusion from an unconfirmed person track. Deployments should use a detector rule or mask backed by captured
events to produce that specific signal. If upstream detection cannot distinguish a robot-only track, the
outcome depends on where it starts. A track that starts in a plain room stays unconfirmed and acquires no
token; unconfirmed tracks do not drive occupancy outputs. A track that starts in a boundary zone is confirmed
immediately by rule 1 and moves a token from the adjacent area, the same as any person exiting that area —
the robot and an exiting person look identical there, so location alone cannot guard that path. For
boundary-zone robot tracks, use upstream false-positive rejection or `vacuum_min_score`. A
false-positive track cannot take a sleeper's or another person's token.

### Camera failure

When a camera's heartbeat stops for 30 s, its areas are marked **unknown**. Tokens in them freeze and do not
expire. Lighting then sees the last state, not a sudden "empty room". Shadow state reports which camera is down.
A camera that is down sends no track messages either, so its open tracks end as silent tracks. Their tokens
stay in the frozen areas.

When the heartbeat returns, affected areas leave the unknown state. Frozen tokens resume expiry from where they
paused — their last-seen clock does not reset. A token that was 50 minutes through a 1-hour idle limit when the
camera failed expires 10 minutes after recovery, not 1 hour later.

### Restart

A restart, such as an image update, starts the tracker with no tokens. Cameras find people in seen areas
again. Nothing finds a person in an unseen area, such as a bedroom, until they walk out. So the plugin can keep
the tokens in unseen areas in an `input_text` helper, set by `token_store`:

- It writes the helper when the unseen tokens change, and once more when the plugin stops. A token counts
  only after it has stayed 10 s in its area. Frigate often loses a person in a doorway zone and finds them a
  second later, which moves a token through the doorway and back. Those moves do not write the helper.
- While any unseen token is kept, it also writes every third of `token_store_max_age` (every 5 min by
  default). This keeps the save time fresh when nothing changes for hours, such as people asleep.
- It writes in `log_only` mode too, because nothing but the plugin reads the helper. It never writes in
  read-only mode.
- At startup, before it reads any camera, it loads the tokens back with their first arrival time. So idle limits
  still count from the first arrival, and a bed or presence sensor that is on adds no extra token.
- It loads nothing when the copy is older than `token_store_max_age` (default 15 min). After a restart,
  clean or killed, the copy is at most 5 min old. Only a long outage leaves an older copy, and then the
  plugin starts empty, as without a store. A token that arrived in the last 10 s before a kill is not in
  the copy (see the settle rule above).
- The value is `{"t":<saved, Unix s>,"k":[["<area>",<since, Unix s>],...]}`. An `input_text` holds at most 255
  characters, about 9 tokens. When more do not fit, the newest are left out.

Create the helper with max length 255. Shadow state calls a restored token's reason "restored after restart".

## Outputs

The config maps output variables to areas. A variable is true when any of its areas holds a token. In the
production deployment, the room-presence plugin owns `isKitchenOccupied` and derives it from Frigate camera
person events. The name is a logical state variable, not evidence that a particular occupancy sensor is
installed or authoritative. A retired Home Assistant automation once populated the same compatibility helper
from an mmWave radar; that is historical only and is not part of the current kitchen occupancy path.

### What other plugins read

Other plugins in the same process read every area through the occupancy hub (`pkg/occupancy`), in every
mode. For each area the hub carries:

| Field | Meaning |
|---|---|
| `Occupied` | The area holds a token. |
| `Unknown` | Every camera that sees the area is offline. |
| `Seen` | A camera looks at the area's floor (`seen: true` in the config). A token in an area that is not seen is a person who went in through a doorway and was not seen to come out. |
| `LastSeen` | The last time a camera saw a confirmed person in a seen area. It is the same value as `lastPersonAt` in shadow state. It stays after the area empties. |
| `SeenSince` | When the unbroken sighting began that `LastSeen` ends. It is the same value as `personSince` in shadow state. |

A reader can use `Seen` and `LastSeen` to grade a token. A token in a seen area with a recent `LastSeen` is a
person a camera sees now. A token with an old `LastSeen` is a person who sits still, or a token that is no
longer true.

`LastSeen` minus `SeenSince` is how long a camera saw a person in the area without a break. One Frigate track
is one unbroken sighting, from its first message, also while it sends nothing and when the person walks into
another area. A sighting goes on across tracks when a track is still in the area, or when the next track
begins no later than 2 seconds after the last message from the area. Otherwise a new sighting begins.
So many short sightings with breaks between them stay short: a reader can tell a person who stays from a
detection that flickers.

Hub subscribers run when an area becomes occupied, empty or unknown. They do not run when only `LastSeen` or
`SeenSince` changes, because that happens on every camera frame. A reader that needs the time reads it when it needs it.

### Off delay

One person who stands on the border of two areas can make two cameras, or two overlapping zones of one
camera, disagree. The token then moves back and forth between the areas. An output that covers only one of
them turns on and off many times a minute. `output_off_delay` stops that:

- An output that changes from true to false stays true until the computed value has stayed false for
  `output_off_delay`.
- If the value becomes true again in that time, the pending off is cancelled and the output stays true.
- True is reported and written at once, as without the delay.
- The pending off ends on the first tick (once a second) at or after its deadline, with or without a Frigate
  event. So the output turns false at most 1 s after the delay is over.
- Only outputs are delayed. Area occupancy in shadow state, the occupancy other plugins read, entry signals
  and tokens change at once.
- The delay works the same in `log_only` and `active` mode: the logs and shadow state show the delayed value.
- After a restart in `active` mode, an output that Home Assistant shows true starts with a pending off. If a
  camera finds the person again within the delay, the output stays true. In `log_only` mode, and with the
  delay off, a restart starts from the tokens alone.

For example, with `outputs: {isAOccupied: [a]}` and `output_off_delay: 30s`, a token that goes from `a` to `b`
and back 10 s later leaves `isAOccupied` true. A token that goes to `b` and stays turns it false 30 s later.
In a replay of real logs, a delay of this size removed most output changes.

### Clear after

A token stays until its area's idle limit, so a missed exit keeps an output on for that long. In a room where
lights that stay on matter more than a person who stands still and is not seen, the idle limit is too long.
A shorter idle limit would shorten the output, but it would also remove the token: other plugins read the token
as a person, and the next sighting would make a new one. `output_clear_after` shortens only the output:

- It maps an output to a time. The output is true while a person was seen in one of its areas within that time.
  It turns false once no person has been seen in any of its areas for that long, even while a token stays.
- Each token counts from its last evidence: the last update of a track holding it, or its arrival in the area.
  A track that Frigate stops updating stays open until `track_silence_timeout`, but that wait is not a sighting:
  the clear still counts from its last update. Frigate updates a person who sits still now and then, so each
  update keeps the output on. Set the clear time longer than the expected gap between stationary updates,
  with margin for delivery delays, to avoid cycling the output off and back on. As with the idle limit, a
  token in an area whose cameras are all offline counts as seen now.
- The time counts from the last sighting in any of the output's areas. A person who walks from one of its areas
  to another keeps it on. A person who walks out of all of them turns it off that long after they were last seen
  in one, so the output does not follow each move across a border.
- `output_off_delay` does not apply to such an output. The time is the whole wait from the last sighting to
  off, so the two do not add up. Other outputs keep `output_off_delay`.
- True is reported and written at once. A person seen again before the time is over cancels the clear.
- Tokens, area occupancy, the occupancy hub, entry signals and the idle limit do not change.
- After a restart in `active` mode, an output that Home Assistant shows true counts the startup as its last
  sighting.
- Every area of the output must be seen, and must have no `bed_sensors` or `presence_sensors`. Those keep a
  person whom no camera sees, and the clear would override them.

For example, with `outputs: {isAOccupied: [a, b]}` and `output_clear_after: {isAOccupied: 2m}`, a person who
stands still in `a` until Frigate loses them turns `isAOccupied` false 2 minutes after the last sighting. Their
token stays in `a` until the idle limit.

The plugin also reports, in shadow state only (query in real time with `curl /api/shadow/roompresence`):

- Tokens: area, when last seen, which camera, confirmed or not, and why each one last moved.
- Recent tracks with their zone order.
- Camera health.
- Zones that match no area.
- `pendingOff`: for each output that `output_off_delay` or `output_clear_after` holds true, when it turns false
  if nothing turns it true before then.
- `outputLastEvidence`: for each output in `output_clear_after`, the last time a person was seen in one of its
  areas.
- `bedOn`: map of bed sensor entity ID → bool; true while the sensor reports on.
- `bedOff`: map of bed sensor entity ID → last-off time; populated once the sensor has reported off at least once.

A short **entry signal** goes with each occupied change: "a token just arrived from outside the area". The lux
controller can use it for a fast fade-in on room entry. A token that only expired, or the plugin starting up,
gives the slow fade. The entry signal is a callback, not a state variable: `manager.go` calls a registered
`OnEntry(area string)` function. The lux plugin registers this callback at startup, alongside its other
subscriptions.

Each active output must have one writer. For the production kitchen output that writer is this plugin; no
lighting path reads a radar or other physical occupancy sensor directly.

## Implementation

### Reading MQTT through Home Assistant

The plugin subscribes with the Home Assistant WebSocket command `mqtt/subscribe` on the existing connection. It
needs an admin token, which the app already has. It needs no broker credentials and no MQTT library.

**Prerequisite:** The Home Assistant MQTT integration must be installed and connected to the broker. Without it,
`mqtt/subscribe` returns an error and the plugin falls back to unconfigured mode (logs the reason, writes
nothing).

The HA client needs one new method, `SubscribeMQTT(topic string, handler MQTTHandler)`. It follows
`SubscribeEvents` in `internal/ha/events.go`: it registers before connect, subscribes again after every
reconnect, and dispatches in order on one queue. One difference: MQTT messages arrive as events tagged by
subscription id, not by `event_type`. `handleEvent` therefore needs a lookup from subscription id to topic.

After a reconnect the plugin does not trust its open tracks. It ends them as if Frigate had ended them, so the
normal "token stays" rule applies.

### Plugin shape

A standard plugin in `internal/plugins/roompresence/`, following [SHADOW_STATE.md](../reference/SHADOW_STATE.md):

- `config.go`: loads the room presence config.
- `tracker.go`: tracks, tokens and the rules above. Pure logic, with a fake clock and no I/O, so tests can replay
  MQTT logs.
- `manager.go`: MQTT subscription, timers, state writes and shadow state.

With no config file, the plugin starts, records that it is unconfigured, and does nothing else. That is the
normal state for a public checkout.

### Configuration

The real config is private deployment data. The public repo ships only an example, for the example house above:

The example is `internal/plugins/roompresence/testdata/example_config.yaml`:

```yaml
room_presence:
  mode: log_only              # log_only | active
  handoff_window: 5s
  camera_heartbeat_timeout: 30s
  track_silence_timeout: 60s  # optional
  nobody_home_delay: 5m
  exit_window: 30s
  arrival_window: 60s         # optional
  approach_lead: 3s           # optional
  areas:
    lounge:  { seen: true,  idle_limit: 20m, neighbors: [kitchen] }
    kitchen: { seen: true,  idle_limit: 20m }
    hall:    { seen: true,  idle_limit: 5m }
    study:   { seen: false, idle_limit: 3h, neighbors: [lounge] }
    bedroom: { seen: false, neighbors: [hall], bed_sensors: [binary_sensor.example_bed_presence],
               presence_sensors: [input_boolean.example_do_not_disturb],
               door_sensors: [binary_sensor.example_bedroom_door] }
    porch:   { seen: false, idle_limit: 10m, leads_outside: true, neighbors: [hall],
               exit_sensors: [binary_sensor.example_yard_person],
               approach_sensors: [binary_sensor.example_street_person],
               entry_sensors: [input_boolean.example_porch_door_unlocked] }
  outputs:                    # only written in active mode
    isKitchenOccupied: [kitchen]
  output_off_delay: 0s        # optional; 0s = off
  output_clear_after: {}      # optional; output -> time after the last sighting
  departure_window: 0s        # optional; 0s = off
  min_person_size: {}         # optional; camera -> list of { y, min_area }, in detect pixels
  vacuum_min_score: 0         # optional; score a new track needs near the robot vacuum. 0 = off
  zone_overrides:             # zone name -> area, <area>_to_<area>, or ignore
    hall_doormat: hall
```

- `neighbors` (symmetric) are areas a person walks between without a boundary zone: parts of one open space,
  and the seen area outside an unseen area's doorway. Hand-offs and rule 4 use it.
- `presence_sensors` and `door_sensors` are other signals that someone is in an area. See "Secondary signals".
- `exit_sensors` are binary sensors outside an unseen area's outside door. See "Leaving the house".
- `outside_doors` are contact sensors on an area's doors to the outside, and `outside_doors_complete` says
  every such door is listed. See "Outside doors".
- `approach_sensors` see the way up to that door, farther out, and `entry_sensors` are on the door. See
  "Coming in".
- `track_silence_timeout` (default 60s) is how long a track may send nothing before the plugin ends it. It
  must be longer than `handoff_window`. See "Silent tracks" under [When a track ends](#when-a-track-ends).
- `output_off_delay` (optional, default 0s = off) is how long an output must stay false before it turns from
  true to false. It must not be negative. See [Off delay](#off-delay).
- `output_clear_after` (optional) maps an output to how long after the last sighting in its areas it turns
  false, even while a token stays. The time must be positive. See [Clear after](#clear-after).
- `departure_window` (optional, default 0s = off) is how long before a home flag turns off a token may have
  reached an outside door and still be the person who left. It must not be negative. See "Departures" under
  [How a token goes away](#how-a-token-goes-away).
- `min_person_size` (optional) maps a camera to a list of points. `y` is where the bottom edge of a box is, and
  `min_area` is the smallest box (width times height) that counts there. The minimum is interpolated between
  points, and the end points hold beyond them. Both are in pixels of Frigate's detect frame, `y` grows downward,
  and the points must be in order of `y`. Measure them from boxes of people who stand, crouch and sit partly
  hidden at several distances. See "Pets" under [False people](#false-people).
- `vacuum_min_score` (default 0, off) is the top score, below 1, that a new track needs near the robot vacuum. See
  "The robot vacuum" under [False people](#false-people).
- An area with no `idle_limit` never expires. Nobody-home and the people count still remove its tokens.
- `nobody_home_delay` (default 5m) is how long `isAnyoneHome` must stay false before every token is removed.
  After that, while nobody is home and no guests are flagged, a token is removed once it is this old. See
  "Nobody home" under [How a token goes away](#how-a-token-goes-away).
- `cameras` (optional) maps a camera to the areas it sees. The plugin also learns this from the zones each
  camera reports. It decides which areas freeze when a camera stops.
- `token_store` (optional) is an `input_text` helper that keeps unseen tokens across a restart, and
  `token_store_max_age` (default 15m) is how old its copy may be. See "Restart".
- A missing file leaves the plugin unconfigured. An invalid file does too, and shadow state gives the error.

Adding a Frigate zone that follows the convention needs no config change. Adding an area needs one line.

## Deployment ownership

The production deployment already runs `isKitchenOccupied` in `active` mode. Frigate events enter through the
room-presence plugin, which writes the logical Home Assistant helper; lighting consumes that helper only as a
lux target override. Operators should diagnose the Frigate MQTT feed, camera health and room-presence shadow
state rather than looking for a kitchen radar sensor.

For a new output, first observe it in `log_only` mode and tune its windows and idle limits. Before making it
active, verify that no other integration writes the same helper. This is a general single-writer check, not a
kitchen radar migration step.

## Logs

Production keeps Info and above, so the plugin logs every real change at Info. Tune from these lines later.
One line per change. A token whose `lastSeen` only moves logs nothing.

- `Room presence token created`: `token`, `area`, `reason`, `camera`.
- `Room presence token moved`: `token`, `from_area`, `to_area`, `reason`, `camera`.
- `Room presence token removed`: `token`, `area`, `reason` (the removal reason).
- `Room presence output changed`: `key`, `value`, `previous` (absent on the first value), `mode`, and
  `written`. `written` is true only in `active` mode without read-only. In `log_only` it shows what the
  output would have been. The first value of an output is logged only when it is true. With
  `output_off_delay` or `output_clear_after`, the line gives the delayed value, so an off that is cancelled
  logs nothing.
- `Room presence output`: an output was written to Home Assistant (active mode).
- `Person entered area` stays at Debug. It is the entry signal for lux control, not a state change.

## Testing

- **Replay tests.** Each test replays a log of Frigate MQTT messages through the tracker with a fake clock. It
  asserts where each token is after each leg of a known walk. The public tests use a synthetic log for the
  example house. Captures from a real house stay with the private config: a deployment puts
  `room_presence_config.yaml` and `room_presence_fixtures/<name>.jsonl` with `<name>.expect.yaml` in the
  workspace-root `configs/` directory, and `TestDeploymentConfig` and `TestDeploymentReplays` check them. A log
  has one `{"t": <unix seconds>, "topic": ..., "payload": ...}` object per line. Expectations list
  checkpoints (`after` seconds, `occupied`, `empty`) and optionally `unknown_zones`. A log can also hold
  Home Assistant state changes of bed, presence, door, exit, approach, entry and outside door sensors, and of the
  home flags behind `isNickHome`, `isCarolineHome` and `isAssistantHere`, with topic `ha/state` and payload
  `{"entity_id": ..., "from": ..., "to": ...}`.
- **Rule tests.** Table-driven tests for each start, end and expiry rule.
- **User stories**, in `test/integration/scenario_roompresence_test.go`, in the GIVEN/WHEN/THEN form. For
  example:
  - "When I sit still behind the counter for 10 minutes, the kitchen lights stay on."
  - "When I walk into the study, the lounge does not go dark while someone else is on the couch."
  - "A false person in the kitchen does not turn the kitchen lights on."
  - "When a camera goes offline, its rooms' lights do not turn off."
