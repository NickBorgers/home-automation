# Testing SoCo-CLI Changes

Read this when you change SoCo-CLI integration (`music/sococli.go`, `speaker_commands.go`) or Sonos speaker control.


When modifying the SoCo-CLI integration (`homeautomation-go/internal/plugins/music/sococli.go` or `speaker_commands.go`), you can test against the live API at `https://soco-cli.featherback-mermaid.ts.net/`.

## API Overview

The SoCo-CLI HTTP API (v0.4.82) provides direct UPnP control of Sonos speakers. All endpoints are `GET` requests with path-based parameters. Swagger docs are available at `/docs`.

**Response format** (Go struct `SoCoResponse` in `sococli.go` captures all fields except `args`):
```json
{"speaker": "Pantry", "action": "volume", "args": [], "exit_code": 0, "result": "9", "error_msg": ""}
```

## Read-Only Test Commands

These commands query state without modifying anything:

```bash
# List all discovered speakers
curl -s https://soco-cli.featherback-mermaid.ts.net/speakers | jq

# Get current volume (read-only)
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/volume | jq
curl -s "https://soco-cli.featherback-mermaid.ts.net/Sitting%20Room/volume" | jq

# Check playback status
curl -s https://soco-cli.featherback-mermaid.ts.net/Bedroom/playback | jq

# View speaker groups
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/groups | jq

# Force speaker rediscovery
curl -s https://soco-cli.featherback-mermaid.ts.net/rediscover | jq
```

## Write Commands (Use With Care)

These commands change speaker state. Use only when actively testing:

```bash
# Set volume (0-100)
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/volume/10 | jq

# Mute / unmute
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/mute | jq
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/mute/off | jq

# Group / ungroup speakers
curl -s "https://soco-cli.featherback-mermaid.ts.net/Pantry/group/Lounge" | jq
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/ungroup | jq

# Playback control
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/play | jq
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/pause | jq

# Shuffle / repeat
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/shuffle/on | jq
curl -s https://soco-cli.featherback-mermaid.ts.net/Pantry/repeat/all | jq

# Tidal playback (the full sequence used by PlayShareLink)
curl -s "https://soco-cli.featherback-mermaid.ts.net/Sitting%20Room/clear_queue" | jq
curl -s "https://soco-cli.featherback-mermaid.ts.net/Sitting%20Room/sharelink/https%3A%2F%2Ftidal.com%2Fbrowse%2Fplaylist%2F..." | jq
curl -s "https://soco-cli.featherback-mermaid.ts.net/Sitting%20Room/play_from_queue" | jq
```

## Available Speakers

These speakers are discovered by SoCo and match the `player_name` values in `configs/music_config.yaml`:

| Speaker | In Music Config | Notes |
|---------|----------------|-------|
| Pantry | Yes | Group leader in morning, day, evening, winddown, and sleep-prep (strongest Wi-Fi link) |
| Lounge | Yes | Follower in all whole-house zones (absent from sleep, sex, and wakeup) |
| Utility | Yes | Laundry room. Plays in every zone with Pantry, one volume step quieter. Sonos One (2.4 GHz) |
| Kitchen | Yes | Muted while TV plays (`isTVPlaying`) |
| Kids Bathroom | Yes | |
| Primary Bed | Yes | 5 GHz capable. Excluded from some zones when master is asleep |
| Primary Bath | Yes | Follows Primary Bed in every household zone (morning through sleep, and wakeup) |
| Sitting | Yes | |
| Barn | No | Not used in music automation |
| Soundbar | Yes | All Kitchen-containing zones (morning, day, evening, winddown, sleep-prep). Never a leader: it switches to TV audio. While `isTVPlaying=true`, the music plugin sends it no command at all (enforced by `hands_off` rule). Not used for TTS notifications |

Primary Bath's Home Assistant entity is `media_player.primary_bath` (it used to be `media_player.bedroom`).
All TTS announcements play on `notification.default_speakers` in `configs/notification_config.yaml`.
Run `curl -s https://soco-cli.featherback-mermaid.ts.net/rediscover` before you trust the list. A stale cache can hide speakers.

## Key Implementation Details

- **URL encoding:** Speaker names with spaces use `url.PathEscape()` (e.g., `Sitting%20Room`). The API handles this correctly.
- **Fallback:** If `SOCO_CLI_URL` env var is unset, all speaker commands fall back to Home Assistant WebSocket API (`speaker_commands.go` dual-path routing).
- **State reads:** With `SOCO_CLI_URL` set, volume and playback state also come from SoCo by speaker name. A speaker needs no `media_player` entity in Home Assistant. Startup reconciliation (`startup_reconciliation.go`) reads the lead speaker's state, track URI (`get_uri`), group (`groups`) and volumes from SoCo too.
- **One request at a time:** soco-cli loses a command's output when two requests overlap (the reply has `result: ""` with `exit_code` 0). `SoCoClient` sends one request at a time. All clients of the same `SOCO_CLI_URL` in the process share one lock, which is held for each HTTP attempt but not during retry delays. A hung speaker can therefore delay other speaker commands by up to 25s. `SOCO_CLI_SERIALIZE_REQUESTS=false` turns the lock off; use it only with a soco-cli that includes avantrec/soco-cli#90. Timeouts and retry rules stay the same either way.
- **Timeouts:** soco-cli waits up to 20s for a speaker and keeps running a command whose request was abandoned. So each attempt waits longer: standard operations 25s, `sharelink` and `add_uri_to_queue` 30s. A caller's context (best-effort unjoin) can stop a request only before it is sent.
- **Retries:** Up to 3 total attempts with 500ms delay, only when the request surely did not run: connection refused or DNS failure, and HTTP 502, 503 or 429 (soco-cli never ran the command; a proxy, if one is deployed, sends these). A client-side timeout is not retried, because the command may still be running in soco-cli. HTTP 500 and 504, other HTTP errors, application errors (`exit_code != 0`) and unreadable responses are not retried.
- **Read-only mode:** When `READ_ONLY=true`, all SoCo commands are logged but not executed.

