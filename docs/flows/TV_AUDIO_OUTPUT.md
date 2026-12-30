# TV Audio Output

The TV plugin selects the Bravia audio system once when playback first begins in
each TV-use session. It calls Home Assistant's `remote.send_command` service for
`remote.sony_xr_65a80k` with `AudioOutput_AudioSystem`, then repeats the command
after five seconds because the TV may not accept the first command while its
audio path is still becoming ready.

Pause/play changes do not repeat the pair. Turning the TV panel off resets the
session gate. Startup state initialization also does not manufacture a panel
power transition; a later real playback transition can select the audio system.
Failures are logged independently and do not change the computed TV power or
playback states.

The command is sent only after `isTVPlaying` becomes true. At that point the
music plugin's Soundbar `hands_off` rule prevents grouping, volume, mute, or
playback commands from competing with TV ownership.

## Apple TV activity

The Apple TV input counts as playing if its media player reports playback or
the soundbar reports a live TV audio format. This protects audio from apps that
leave the media player idle. It does not identify apps. PCM audio without
reported playback also counts as a game stream for the
[brightness boost](TV_BRIGHTNESS.md#apple-tv-game-streams). `unknown` and `unavailable` do not replace the last valid format.
A value ending in `no audio`, `No input`, or `No input connected` counts as quiet;
an unrecognized audio format still counts as audio.

```mermaid
flowchart TD
    Power{TV and sync box allow playback?} -->|No| Released[TV not playing]
    Power -->|Yes| Source{Apple TV input?}
    Source -->|No| Protected[TV playing]
    Source -->|Yes| Active{Player playing or live audio format?}
    Active -->|Yes| Cached{Only pre-switch audio during switch grace?}
    Cached -->|Yes| Grace
    Cached -->|No| Protected
    Active -->|No| Quiet{Already playing and last valid format is quiet?}
    Quiet -->|No| Released
    Quiet -->|Yes| Grace[Start or continue quiet hold]
    Grace -->|Before deadline| Protected
    Grace -->|Deadline reached while quiet| Released
    Grace -->|Deadline reached with live format still cached| Protected
```

The quiet hold has two deadlines, chosen when the hold starts:

- **4.5 minutes** for quiet after playback on the Apple TV input.
- **6 minutes** when an already active TV switches to the Apple TV input from
  another source. A live format left over from the previous source does not
  prevent the grace from starting, and the first quiet report does not shorten
  it. Playback reported by the player or a fresh live format ends the grace.

TV and sync-box power-off rules still apply immediately. During playback, light
sync stays enabled, room lighting defers to it where configured, and music
follows its hands-off and speaker-mute rules. The soundbar becomes eligible at
the next music zone start after TV playback ends.

## Deployment verification

After deployment, begin a new TV playback session and verify:

1. The TV plugin logs two successful audio-system selections about five seconds
   apart, with no additional pair during pause/resume changes.
2. Home Assistant's Bravia remote entity remains available and the TV reports
   or audibly uses its external audio system.
3. Music orchestration sends no ordinary Sonos command to the Soundbar while
   `isTVPlaying` is true.
