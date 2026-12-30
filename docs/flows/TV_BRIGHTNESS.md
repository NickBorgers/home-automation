# TV and Hue Sync Brightness

**Status:** Built 2026-11-15; Hue Sync percentage mapping corrected 2026-11-16.

## Summary

The TV picture brightness and the Hue Sync box brightness follow the Living room's calibrated curve ([LUX_LIGHTING.md](LUX_LIGHTING.md)). In the day both are bright. Through the evening both dim with the room, using distinct mappings for their different light output.

This replaces the Node-RED flow, which set the TV to one of three fixed levels at day phase changes.

## How it works

```mermaid
flowchart LR
    Curve[Lux curve<br/>Living room] -->|target lux| Lux[tvRoomTargetLux]
    Curve -->|calibration after ambient light| Pct[tvRoomBrightnessPct]
    Lux --> TVPlugin[TV plugin]
    Pct --> TVPlugin
    Reconnect[Successful HA reconnect state sync] -->|reconcile power and input| TVPlugin
    TVPlugin -->|TV on?| Map[Separate device mappings]
    Map -->|calibrated Bravia target| Boost[Use the TV maximum for boosted inputs]
    Input[Hue Sync HDMI input] --> Boost
    Game[Apple TV input: PCM audio for 1 minute<br/>without reported playback] --> Boost
    Game --> SyncBoost
    Boost --> Recovery[Defer writes on a writable mismatch<br/>for up to two minutes]
    Recovery -->|REST| TV[Bravia picture<br/>brightness 0-50]
    Map -->|room percentage| SyncBoost[Add 30 points for boosted inputs, up to 80%]
    Input --> SyncBoost
    SyncBoost --> SyncReport[Wait if Home Assistant still shows the pre-write report]
    SyncReport -->|only while syncing; number.set_value| Sync[Hue Sync output<br/>brightness 1-100]
```

1. The lighting plugin computes the Living target lux every minute. This includes `lux_scale` and the guest boost. It publishes the value as the local-only variable `tvRoomTargetLux`. It does this even while the room is in `skip` because Hue Sync owns the lights.
2. The TV plugin maps the calibrated Hue Sync output to a separate Bravia share. Hue Sync 24% or below pairs with Bravia 0; Hue Sync 100% pairs with the Bravia maximum. Between those endpoints it interpolates logarithmically, because equal numeric percentages do not represent equal emitted light.
3. The TV gets `min + share × (max − min)`, using the range the TV reports. On the A80K that is 0 at the dark endpoint and 50 at the bright endpoint. The A80K picture is still easy to see at 0.
4. The lighting plugin converts needed lux (target minus estimated daylight) through the Living cans' calibration curve. It publishes that 0–100 output as `tvRoomBrightnessPct` even while Hue Sync causes the room to be skipped.
5. While `switch.sync_box_light_sync` is on, the sync box gets the same percentage, plus any input boost described below. The result is rounded to the nearest integer and clamped to its 1–100 range. Lighting owns the room percentage; the TV plugin owns the boost.

The Nintendo Switch, Kaleidescape, and Blu-ray inputs (including the label `Blu Ray`) are boosted. The plugin compares the label that the Hue Sync Box reports. A game stream on the Apple TV input gets the same boost (see below). While a boost applies:

- The Bravia target is the TV's reported maximum, however dim the room is.
- The Hue Sync target is 30 percentage points above the room percentage, up to 80%. If the room percentage is already above 80%, the light behind the TV follows the room. The boost applies only while light sync is on, and never turns it on.

Selecting any unboosted input returns both calculated targets to their room-based values. It does not clear an active Hue Sync manual hold.

### Apple TV game streams

A game streamed to the Apple TV, such as with Steam Link, does not make the media player report playback. The app name is not reliable either. The soundbar does receive PCM audio. So the plugin treats that combination as a game:

- The Hue Sync input is the Apple TV.
- The soundbar format contains `PCM` and does not end in `no audio`.
- The media player does not report playback.
- All of this lasts for 1 minute. Home Assistant updates the soundbar format with a delay, so a paused show looks the same for a short time.

This does not identify the app. Any app that sends PCM without reporting playback gets the boost.

A short silence keeps the boost. The boost ends when the player reports playback, another audio format plays, the input changes, or `isTVPlaying` becomes false. After a session stops, the [quiet hold](TV_AUDIO_OUTPUT.md#apple-tv-activity) can keep the boost for up to 4.5 minutes.

Each input change applies twice: at once, and again after 10 seconds. The TV can load a different picture preset when its source changes, a little before or after Home Assistant reports the input. Both applies forget the TV's remembered value and end its recovery hold, so a preset is not mistaken for a manual choice. A sync box dropout (`unavailable`) is not an input change.

After Home Assistant reconnects and state sync succeeds, the plugin reconciles any change in observed TV power. A recovered power-on waits for the normal startup delay, and an already-on TV recalculates brightness from the current input.

The TV and sync box mappings intentionally differ. Before any input boost, Hue Sync follows the active room curve percentage directly. Bravia uses paired visual endpoints and logarithmic interpolation; for example, Hue Sync 50% maps to about 26 on a Bravia range of 0–50, while 24% maps to 0. The 24% endpoint is the visual dark-end criterion: the Hue backlight remains visible and Bravia 0 is the intended match. It is not a claim that Hue Sync percentage is a lux measurement: Home Assistant exposes the Sync Box control value, not a separate behind-TV lamp or measured lamp output.

The plugin acts only while the TV is on (`media_player.sony_xr_65a80k`). It changes Hue Sync brightness only while light sync is active and never toggles light sync as part of a brightness update. It reads each device first and sends only changed values. The TV changes in steps of 1. The sync box changes in steps of at least 2.

## Turning on

When the TV turns off or enters standby, the plugin immediately ends the brightness session and clears both devices' independent holds and remembered values. When the TV turns on, one per-session readiness gate waits 10 seconds. The Bravia API answers "not power-on" while the panel starts. Target changes and Hue Sync activation during that window do not bypass the gate or queue separate writes. When the gate opens, one apply uses the latest target for both devices. Power-off and a newer on-session invalidate older delayed work.

The first apply after readiness establishes the controller's baseline, so a startup-transition value (including zero) is not treated as a manual choice. An initial Home Assistant `on` snapshot may be stale; the shadow marks a session verified only after the process observes an off-to-on edge. This flag is diagnostic and does not gate recovery holds.

## Display off while Home Assistant says the TV is on

The Bravia entity in Home Assistant can be stale. The plugin then tries the TV while its display is off. The TV answers error 40005: "not power-on" to a read, or "Display Is Turned off" to a write. Both mean the same thing. The plugin records the decision `TV screen not ready`, forgets the prior-session reading, and logs nothing above debug level. EOF and other read failures also do not create a hold. The next target change tries again.

## Manual changes

A person can change the TV brightness with the remote, or the sync box brightness in the Hue app. The sync box keeps that choice until the TV turns off and on again. Because Bravia does not expose who changed a picture setting, the TV uses the bounded policy below.

- Before each change, the plugin reads the device. For the TV, an unexpected value is checked with a same-value picture-setting write. This no-op establishes only whether the display accepts picture writes; it does not establish who or what changed the value. If the display accepts it, the plugin starts a two-minute recovery hold, even if it started while the TV was already on. It keeps reading and recalculating the live goal during that hold. A matching observation or an input change cancels the hold; a persistent mismatch is preserved until the bound expires, then the next update resumes calculated control at the latest target. If Bravia rejects it as display-off, the plugin waits without creating a hold.
- After writing Hue Sync brightness, the plugin may still see the report from before the write. It waits without starting a hold or sending another write. A later brightness change can start a hold if it differs from the last write by more than one point.
- The TV and the sync box are held separately.
- A picture mode change can also change the TV brightness. For example, Dolby Vision content uses its own picture mode. The recovery hold does not claim whether a mismatch came from a person, picture mode, source transition, delayed state, or another actor.
- After the readiness apply succeeds, Bravia exposes no authorship for later setting changes. The bounded policy therefore trades permanent preservation of a genuine remote choice for reliable recovery from ambiguous automatic changes. A genuine choice is preserved for the grace period and then calculated control resumes. Turning the TV off still ends the hold immediately and invalidates delayed session work.

## Setup

The TV brightness needs the TV's pre-shared key. Home Assistant's `braviatv` integration does not expose picture settings. So the app calls the TV's REST API directly: `POST http://<BRAVIA_IP>/sony/video` with `getPictureQualitySettings` and `setPictureQualitySettings`. These are the same calls as pybravia's `get_picture_setting` and `set_picture_setting`. The integration watchdog can use the same credentials to call `getPowerStatus` on `/sony/system`; it requires consecutive fresh responses before acting.

1. On the TV, set Settings > Network > Home Network Setup > IP Control > Pre-Shared Key.
2. Give the TV a fixed LAN address.
3. Set `BRAVIA_IP` and `BRAVIA_PSK` in the app's environment. See `homeautomation-go/.env.example` for quoting a key with special characters.
4. At startup, check the log line `TV brightness control enabled`. Its `psk_length` must match your key's length.

These variables are only required for picture brightness control. Without them, Hue Sync still follows the room with the input-dependent boost while syncing.

Only one lux room may set `tv_room: true` in `hue_config.yaml`. The Living room sets it.

## Tuning

The constants are in `homeautomation-go/internal/plugins/tv/brightness.go`:

| Constant | Value | Meaning |
|----------|------:|---------|
| `BraviaDarkHueSyncPct` | 24 | Visually matched dark endpoint: Hue Sync output at or below 24% pairs with Bravia 0 |
| `syncBoxInputBoost` | 30 | Percentage points added to the Hue Sync target for boosted inputs |
| `syncBoxInputBoostCeiling` | 80 | The boost does not raise the Hue Sync target above this percentage |

Hue Sync uses the Living calibration curve as its baseline. Bravia clamps below the dark endpoint and above 100%, then uses logarithmic interpolation between those paired endpoints. Future lamp-output or lux measurements can replace these visual criteria without assuming percentage equivalence.

## Shadow state

`/api/shadow/tv` shows the last decision in `outputs.brightness`:

| Field | Meaning |
|-------|---------|
| `trigger` | `target_lux`, `sync_active`, `hdmi_input`, `ha_reconnect`, `tv_power_on`, or `tv_power_off` |
| `sessionGeneration`, `powerState`, `powerSessionVerified`, `startupReady` | Brightness-session identity, raw TV power state, verification, and readiness-gate state |
| `targetLux`, `fraction` | The target and its share on the log scale |
| `decision` | `applied`, `TV off` or `no target lux yet` |
| `tv`, `syncBox` | Per device: `goal`, `current`, `observed`, `observedAt`, `observationAgeSeconds`, `held`, `heldReason`, `decision`, `readSource`, and `holdEvidence`. During TV recovery, `current` and `goal` remain live rather than retaining the values that triggered the hold. A failed read retains the prior observation and exposes its age. |

## Debugging

```bash
scripts/loki-query.sh '{service="home-automation"} | json | logger="tv" |~ "(?i)brightness"' 6h
```
