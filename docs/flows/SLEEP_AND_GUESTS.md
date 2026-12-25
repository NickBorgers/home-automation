# Sleep and Guests

This page says when the house counts as asleep, and what the house does around sleep when a guest
stays over. It collects behavior from several plugins in one place. For details, follow the links to
[EARLY_WAKE.md](./EARLY_WAKE.md), [PICO_BUTTONS.md](./PICO_BUTTONS.md),
[MUSIC_PLAYBACK.md](./MUSIC_PLAYBACK.md) and [STATE_TRACKING.md](./STATE_TRACKING.md).

## The sleep rule

The house sleeps only when everyone is asleep. "Everyone" means the primary bedroom, plus the guest if
there is one.

| Have guests | Guest asleep | Primary bedroom asleep | House |
|-------------|--------------|------------------------|-------|
| No | - | No | Awake |
| No | - | Yes | Asleep |
| Yes | Yes | No | Awake |
| Yes | No | Yes | Awake |
| Yes | Yes | Yes | Asleep |

"The house is awake" is `isAnyoneHomeAndAwake`:

```text
isAnyoneHomeAndAwake = (isAnyoneHome AND NOT isEveryoneAsleep) OR isAssistantHere OR wakeSequenceLatch
isEveryoneAsleep     = isMasterAsleep AND (isGuestAsleep OR NOT isHaveGuests)
isAnyoneAsleep       = isMasterAsleep OR isGuestAsleep
```

Most lighting rooms turn off when `isAnyoneHomeAndAwake` is false, and turn on by their awake rules
when it is true. `isAnyoneAsleep` is a separate signal. It means "someone is asleep somewhere". Early
wake, some music zones and the wake latch use it (see below).

## The inputs

| Variable | Helper | Set by |
|----------|--------|--------|
| `isHaveGuests` | `input_boolean.have_guests` | By hand, when guests arrive and leave |
| `isGuestAsleep` | `input_boolean.guest_asleep` | By hand (HomeKit or the dashboard), automatically when the guest bedroom door closes, or automatically when the common areas stay empty |
| `isMasterAsleep` | `input_boolean.master_asleep` | `statetracking` (see [STATE_TRACKING.md](./STATE_TRACKING.md)) |

Rules for the guest flag:

- `isGuestAsleep` is always false while `isHaveGuests` is false. Turning `have_guests` off clears it,
  and a manual toggle without guests is undone.
- The automatic path marks the guest asleep when `input_boolean.guest_bedroom_door_open` goes from on to
  off. That needs someone home, guests present and the guest not already asleep. If nothing writes that
  helper in a deployment, set `guest_asleep` by hand.
- The empty-rooms path is optional (`guest_asleep_when_empty` in `state_tracking_config.yaml`). While
  guests are present and the primary bedroom is asleep, it marks the guest asleep once every listed room
  presence area has been empty for the configured time. A person in a listed area starts the wait again.
  An area that room presence does not know never counts as empty. See "Guest Asleep Inference" in
  [STATE_TRACKING.md](./STATE_TRACKING.md).
- Nothing clears `guest_asleep` in the morning. It stays on until someone turns it off, or until
  `have_guests` turns off.

Two things to watch:

- If a guest is still up when the primary bedroom goes to sleep, and nobody marks the guest asleep, the
  house stays awake all night. The optional empty-rooms path can put the house to sleep once every
  watched area reports known vacancy for the full configured wait.
- A guest whom the empty-rooms path marked asleep may still be awake in their own room. The common areas
  sleep anyway. The guest's Pico and early wake still work for them.
- If `have_guests` stays on after the guests leave, the house never sleeps while someone is home.

## Night walk: the guest's Pico

The Pico by the guest door ("Hallway Between Bedrooms") selects its target on each press from
the current awake state. It also has `path_lights`.

| House | Up press | Down press to off |
|-------|----------|-------------------|
| Awake | Downward light (`back hall`) on at 30% | Downward light off |
| Asleep | Upward light (`back hall night`) on at 30%, plus each path light that is off | Upward light off, plus the path lights this plugin turned on |

- The path lights are the two north living cans and the guest's bathroom light. They come on at 5%.
  The cans get 2200 K. The bathroom light is a brightness-only dimmer, so it gets no color temperature.
- The path lights turn off by themselves after 15 minutes if nobody presses down. The back hall light
  has no timer.
- The guest's Pico never starts early wake.
- The other back hall Pico for the hall light ("Hallway Hall Light Switch by Living") always drives
  the `back hall` target, without path lights.
- The lighting plugin turns the Back Hall and Kids Bathroom groups off when the house goes to sleep.
  While the house stays asleep, it turns them off again only when the day phase, the sun event or
  presence changes. A Pico press does not make it act.

## Early wake: someone gets up first

Someone gets up while a bedroom still sleeps. That can be a host while a guest sleeps in, or a guest
while the primary bedroom sleeps. Early wake (`isEarlyWakeActive`) wakes the common areas and leaves the
bedroom asleep. See [EARLY_WAKE.md](./EARLY_WAKE.md).

**What starts it** (only while someone is asleep, `isAnyoneAsleep`):

- A person turns on a wake light that was off. The wake lights are listed in
  `configs/early_wake_config.yaml`: the living, sitting, kitchen and breakfast nook lights. A wall
  switch, the Hue app, HomeKit and the dashboard count. Commands from this app and Home Assistant
  automations do not count.
- An up press that turns on the `kitchen` or `living` Pico target from off. "Hallway Living Switch" in
  the back hall drives the `living` target, so it counts.
- Turning on `input_boolean.early_wake_active` by hand.

**What does not start it:** a light that is already on, the pantry Picos, and both back hall light
Picos.

**What it does:**

- `isAnyoneHomeAndAwake` turns true through the wake latch, so the common-area lights wake.
- The morning music zone starts on the common speakers, whatever the day phase.
- The primary bedroom keeps sleeping while `isMasterAsleep` is true. Primary Bed stays in the sleep
  zone, and announcements that can wait skip the bedroom speakers.

**What clears it:** a normal wake (`isAnyoneAsleep` goes from true to false), or bedtime
(`isMasterAsleep` goes from false to true).

When the primary bedroom wakes while a guest still sleeps, the sleep rule already makes the house
awake. Early wake is not needed for that case.

## Music and the sleeping guest

- The Soundbar is the speaker nearest the guest room. In every zone that includes it, its rule is
  `leave_muted_if: isGuestAsleep = true`. It stays muted during early wake and during morning music, and
  it unmutes when `guest_asleep` turns off.
- While the TV plays, the music plugin sends the Soundbar no command at all (`hands_off`).
- The day, evening and winddown zones need `isAnyoneAsleep = false`. So while a guest is marked asleep,
  those zones do not start, even though the house is awake. At night, sleep-prep can play while the
  primary bedroom is awake, with the Soundbar muted if a guest is asleep. When the primary bedroom sleeps,
  sleep-prep continues in common areas while guests are present and awake. Morning music still plays through its wake-latch
  and early-wake triggers.
- The sleep zone follows `isMasterAsleep` only. A guest asleep alone does not start rain sounds in the
  primary bedroom.

## Tests

| Behavior | Test |
|----------|------|
| The sleep rule table | `TestScenario_GuestStay_HouseSleepsOnlyWhenEveryoneIsAsleep` |
| The primary bedroom waking wakes the house while the guest sleeps in | `TestScenario_GuestStay_HostsWakingWakesTheHouse` |
| Night walk with everyone asleep (synthetic sleep target) | `TestScenario_GuestNightWalk_PicoLightsTheWay` |
| The guest's Pico while the house is awake | `TestScenario_GuestNightWalk_HostsUpPicoLightsOnlyTheBackHall` |
| A guest up first starts early wake from a kitchen wall switch | `TestScenario_EarlyWake_GuestUpFirstKitchenSwitchWakesHouse` |
| The Soundbar stays muted for a sleeping guest (shipped `music_config.yaml`) | `TestScenario_EarlyWake_GuestAsleepKeepsSoundbarMuted` |
| The guest flag follows `have_guests` and the guest bedroom door | `scenario_guest_asleep_test.go` |
| Empty common areas mark the guest asleep while the primary bedroom sleeps | `scenario_guest_asleep_inferred_test.go` |

All of these tests are in `homeautomation-go/test/integration/`.
