# Agent Guide - Home Automation Project

This document provides guidance for AI agents and developers working on this home automation project.

## Project Overview

This repository contains a home automation system implemented in Golang. The system uses a plugin architecture where each plugin handles a specific domain (lighting, music, security, etc.).

**Important:** This is a public repository that contains the core automation framework and most plugins. Some plugins (e.g., `security-private`) live in a separate private downstream repository that extends this codebase. If you encounter log entries, state variables, or entity references that don't exist in this repo, they likely belong to a private downstream plugin — do NOT assume they are from a legacy system.

Home Assistant dashboard definitions also live in the private repo, under `homeassistant/dashboards/`. For example, the SPAN panel dashboard is `homeassistant/dashboards/usable-energy.yaml`. Their entity IDs carry room and circuit names, so they stay private.

## Public Text Describes Mechanisms, Not the Deployment

Everything in this repository is public: code, docs, config comments, commit messages, issues, PRs and
review comments. Describe what the code can do. Do not describe what the real house runs.

Keep these facts out of public text:

- **Production state.** Which plugin modes are `active` or `log_only`, which outputs a deployment writes,
  and how far a rollout has gone.
- **Device inventory.** Which sensors and cameras are installed, retired or replaced, their models, and
  which rooms they watch.
- **The private deployment data.** The house map, camera zones, room-presence areas and private config
  values.
- **Household patterns.** When people are home, asleep or away.

What to write instead:

- Write rollout and ownership guidance as general steps that hold for any deployment. For example: "Before
  you switch an output to `active`, check that no other integration writes the same helper." Not: "Production
  already runs the kitchen output in `active` mode."
- Keep example names in docs that say their names are made-up examples. Do not tie an example to the real
  house.
- You may refer to what public files already contain, such as `configs/hue_config.yaml`. Do not add
  deployment facts to them.

**An issue may contain deployment facts.** Do not copy them into the fix. If a fix seems to need a
deployment fact, write the general version. Say in the PR description that the deployment details stay
private.

Before you post or push, reread your text. Ask: "Does this sentence tell a stranger something about the
real house that the code does not?" If yes, rewrite it.

## Important: Test Commands and Pre-Push Hook

This repository uses test caching to avoid redundant test runs. Always use the Makefile targets:

```bash
make unit-tests        # ✅ PREFERRED - uses caching
make integration-tests # ✅ PREFERRED - uses caching
make test-go           # For debugging cache issues (no cache)
```

A pre-push git hook validates all changes before pushing. `.githooks/classify-changes.sh` sorts the changed
files into a tier. CI runs the same script, so the hook and CI agree.

| Tier | When | What runs |
|------|------|-----------|
| `docs` | Only docs changed | Diagram validation (under 30 s) |
| `scoped` | Only `pico`, `hue`, `music`, or `energy` config changed | yamllint, diagram validation, unit tests of the packages that read that config (about 15 s) |
| `full` | Anything else, or any doubt | Everything below |

The `full` tier runs:
- Config validation (yamllint on YAML config files)
- Diagram validation
- Code compilation
- Unit tests (2-5 minutes)
- Integration tests (2-5 minutes)
- Coverage check (≥65%)

A config file is `scoped` only if no integration test reads the real file from disk. `schedule_config.yaml` is
read by the scenario tests, so it stays `full`. To add a config to `scoped`, check with grep which tests read it,
then add a case to `.githooks/classify-changes.sh` and a row to `.githooks/test-classify-changes.sh`.
Run `make test-classify` to check the classifier.

**First-time contributors:** Your first push may take 15 minutes. Subsequent pushes with no code changes skip tests via caching.

**Important:** Never bypass hooks without understanding the failure. The pre-push hook prevents pushing broken code. If tests fail, fix them. Use `git push --no-verify` ONLY for emergencies (production outage, urgent hotfix) and open a follow-up PR to fix tests.

**Key commands:**
```bash
make unit-tests        # Run unit tests WITH CACHING (preferred)
make integration-tests # Run integration tests WITH CACHING (preferred)
make pre-push          # Run full validation (reuses unit/integration caches)
make pre-commit        # Fast checks only (formatting, linting, build)
make format-go         # Auto-format code
make lint-go           # Run linters
```

---

## Repository Structure

```
├── homeautomation-go/          # Golang implementation
│   ├── cmd/main.go             # Application entry point
│   ├── internal/ha/            # Home Assistant WebSocket client
│   ├── internal/state/         # State management layer
│   ├── internal/plugins/       # Plugin implementations
│   └── test/integration/       # Integration test suite
├── docs/
│   ├── architecture/ARCHITECTURE.md  # System design & migration status
│   ├── flows/                        # Automation flow diagrams (replaces Node-RED visuals)
│   │   └── DAY_PHASE_MODES.md        # Day phase, music mode, lighting relationships
│   ├── reference/SHADOW_STATE.md     # Shadow state pattern (READ BEFORE WRITING PLUGINS)
│   ├── reference/PLUGIN_SYSTEM.md    # Plugin interfaces
│   ├── reference/migration_mapping.md # State variable mapping
│   └── reference/CONCURRENCY_LESSONS.md # Concurrency patterns
├── docs/archive/flows.json     # Archived Node-RED flows (historical reference only)
└── configs/                    # YAML configuration files
```

## Key Documentation

| Document | Purpose |
|----------|---------|
| [CURRENT_BEHAVIOR.md](./docs/CURRENT_BEHAVIOR.md) | Current behavior hierarchy, integration authority boundaries, and diagnostic starting point |
| [ARCHITECTURE.md](./docs/architecture/ARCHITECTURE.md) | System design and implementation status |
| [SHADOW_STATE.md](./docs/reference/SHADOW_STATE.md) | **READ BEFORE WRITING PLUGINS** - Shadow state pattern |
| [PLUGIN_SYSTEM.md](./docs/reference/PLUGIN_SYSTEM.md) | Plugin interfaces and lifecycle |
| [migration_mapping.md](./docs/reference/migration_mapping.md) | State variable mapping reference |
| [CONCURRENCY_LESSONS.md](./docs/reference/CONCURRENCY_LESSONS.md) | Concurrency patterns and lessons |
| [DAY_PHASE_MODES.md](./docs/flows/DAY_PHASE_MODES.md) | Day phase, music mode, and lighting relationships |
| [HOUSE_MAP.md](./docs/architecture/HOUSE_MAP.md) | House map: rooms, doors, cameras; checks against room presence; `housemap-render` |

## Archived Node-RED Reference

The system was originally implemented in Node-RED and has been fully migrated to Go. Node-RED is no longer in use. The archived flows are retained only as a historical reference for understanding original design intent when the Go implementation's behavior is unclear.

**⚠️ WARNING:** `docs/archive/flows.json` is ~650KB. Do NOT read it all at once. Only consult it as a last resort when Go code and docs are insufficient. Use targeted searches:

```bash
# Search patterns
grep -A 5 '"label":"Music"' docs/archive/flows.json              # Find a flow
grep -A 20 '"name":"Pick Appropriate Music"' docs/archive/flows.json  # Find function node
grep -n "isNickHome" docs/archive/flows.json                     # Find state variable usage
```

## Development Standards

### Shadow State Pattern (Required for All Plugins)

**Every plugin MUST implement shadow state tracking.** See [SHADOW_STATE.md](./docs/reference/SHADOW_STATE.md).

Most plugins use `SubscriptionHelper`, which automatically captures shadow inputs before each handler. This is the recommended approach:

```go
// RECOMMENDED: SubscriptionHelper captures inputs automatically
m.subHelper.SubscribeToState("dayPhase", func(key string, oldValue, newValue interface{}) {
    // Shadow inputs already captured — just process and update outputs
    m.processChange(newValue)
    m.shadowTracker.UpdateSomeOutput(result)
})
m.subHelper.CaptureInitialInputs()
```

For periodic/timer-based plugins that don't use subscriptions (e.g., `dayphase`, `sleephygiene`), call `updateShadowInputs()` manually at the start of each handler.

**Checklist for new plugins:**
- [ ] Add `shadowTracker` field to Manager struct
- [ ] Add `subHelper` field (`*shadowstate.SubscriptionHelper`)
- [ ] Register subscriptions via `subHelper.SubscribeToState()` / `SubscribeToEntity()`
- [ ] Call `subHelper.CaptureInitialInputs()` after setup
- [ ] Test that `/api/shadow/{plugin}` shows populated inputs

### Go Code Standards

**Style:** Follow `gofmt`, use `staticcheck`, 120 char max line length, godoc comments on exports.

**Scope Discipline:** Solve what was asked, nothing more. Don't add helpers or abstractions for one-time operations. Don't refactor adjacent code. Three similar lines is better than a premature abstraction.

**Testing:** 65% minimum coverage, table-driven tests, always use `-race` flag.

**Error Handling:** Always check errors, wrap with context (`fmt.Errorf("context: %w", err)`), never panic.

**Concurrency:** Protect shared state with mutexes, use `sync.RWMutex` for read-heavy ops, **serialize WebSocket writes with `writeMu`**.

### Scenario Tests First

**Every code change that alters behavior starts with a failing scenario test.** This applies to bug fixes
and to features. It applies whether the change touches one plugin or several. The private downstream
repo follows the same rule.

Unit tests set up state all at once, so they miss timing windows between state changes. Scenario
tests check behavior from the household's point of view, over time.

**Workflow:**

1. **Write the story.** Example: "When my alarm goes off, I want gentle wake-up music."
2. **Name the invariants.** Example: "Sleep music must NOT restart while `isWakeSequenceActive=true`."
3. **Write a failing scenario test** in `homeautomation-go/test/integration/scenario_*_test.go`. Run it.
   Check that it fails for the reason you expect.
4. **Make the change.** The test now passes.
5. **Clean up** while all tests stay green.

A bug fix's scenario test reproduces the bug before the fix. This proves the test can catch it.
Unit tests still cover details inside one function, but they do not replace the scenario test.
The test replays the sequence that production logged, not the sequence the issue describes. See
"Check the Story Against Production Evidence" below.

### Check the Story Against Production Evidence

An issue, a PR description or a review comment tells a story about what happened. The story can be
wrong. The reporter may name the wrong moment, or miss the event that really caused the bug. Production
logs and history record what really happened. They come first.

**Before you fix or review a bug, rebuild the timeline from the evidence:**

1. Find the incident window from the issue. Query Loki for that window: the app's logs and the Home
   Assistant state changes. Query InfluxDB for any `sensor.*` values involved. See "Production Debugging"
   below for both tools.
2. List the events in order, using the `ts` inside each line. Find the first event that went wrong.
3. Compare that event with the issue's story. If they disagree, follow the evidence. Say in the PR
   description that the cause differs from the issue.
4. Find the code path that produced the first wrong event. Fix that path. Write the scenario test so it
   replays that sequence.

A reviewer runs the same check. Ask: "Does this fix explain the events that production logged?"
A review that checks the code only against the PR's own story can approve a fix to the wrong path.

If the logs are unreachable or have expired, say so in your output. Do not silently fall back to the story.

**Evidence stays private.** Use log lines to reason. Do not paste log lines, timestamps or entity values into
public text such as PRs, commits or comments. They show household patterns. Describe the mechanism instead,
as in "a join planned before the zone change ran after it." See "Public Text Describes Mechanisms" above.

**Config changes get no new test.** A change that only edits values in `configs/` needs no test. Examples
are a volume, a multiplier, a playlist, a speaker list or a threshold. Existing tests already check that each
config file loads and that the code reads it. A test that copies a config value into Go and asserts it back
proves only that someone typed the value twice. Every later edit must then change two files.

- Do not write a test that asserts a config value, such as `assert.InDelta(t, 0.9, option.VolumeMultiplier)`.
- Do not extend an existing test to pin values the change did not touch.
- If a config change needs new code, such as a new key or a new loader rule, it is a code change. Test the
  code with a small fixture config. Do not assert values from the real file.
- A test may read the real config to check a rule that spans entries, when no code check would catch a
  break. Example: "Soundbar never leads a zone." The test asserts the rule, never a particular value.

This rule holds even when an issue asks for test coverage of the new values. Say "config-only change, no
test" in the PR description.

**Other exceptions.** Skip the scenario test when a change has no runtime behavior: docs, comments,
CI and tooling, or a refactor that existing tests already cover. Say which exception applies in the
PR description.

**Test structure (GIVEN/WHEN/THEN):**

```go
func TestScenario_UserStory_WakeSequenceDoesNotRestartSleepMusic(t *testing.T) {
    // GIVEN: Master is asleep, playing sleep music, alarm time reached
    t.Log("GIVEN: Someone is asleep with sleep music playing")
    server.SetState("input_boolean.master_asleep", "on", nil)
    server.SetState("input_text.music_playback_type", "sleep", nil)

    // WHEN: Wake sequence begins
    t.Log("WHEN: Wake sequence starts (isWakeSequenceActive=true)")
    server.SetState("input_boolean.wake_sequence_active", "on", nil)

    // THEN: Music plugin must NOT restart sleep music
    t.Log("THEN: Sleep music is NOT restarted")
    // ... assertions validating the invariant holds
}
```

**Key patterns for user story tests:**
- **Timeline testing**: Simulate T+0, T+2min, T+5min states to catch timing bugs
- **Invariant assertions**: Document rules that should ALWAYS hold in comments
- **Intermediate state testing**: Don't just test end states—test what happens during transitions

**Reference:** See `homeautomation-go/test/integration/scenario_sleephygiene_test.go:154-197` for examples of regression tests with GIVEN/WHEN/THEN structure and timeline testing.

### API Change Protocol

When modifying function signatures:
1. **Search** for all call sites: `grep -r "FunctionName" .`
2. **Update** ALL call sites (code + tests + docs)
3. **Compile check**: `go build ./...`
4. **Run ALL tests**: `make unit-tests && make integration-tests` (uses caching)

### Sensor Monitoring Coverage

Many devices carry the Home Assistant label `monitoring_ignore`. It turns off battery, offline, lockup, and
water-leak monitoring for that device. **When code starts to read a sensor, run the `monitoring-coverage`
skill** (`.claude/skills/monitoring-coverage/SKILL.md`). It checks that the sensor's device is monitored.

**When someone pairs, renames or checks a Z-Wave sensor, run the `zwave-sensor-setup` skill**
(`.claude/skills/zwave-sensor-setup/SKILL.md`). It covers naming, the battery report threshold, the restart
and an end-to-end test.

### Documentation Maintenance

Update docs when making changes:
- New plugin → Update `docs/human/VISUAL_ARCHITECTURE.md`, `docs/architecture/ARCHITECTURE.md`, consider adding flow doc to `docs/flows/`
- New state variable → Update `docs/reference/migration_mapping.md`, `docs/human/VISUAL_ARCHITECTURE.md`
- Plugin logic change → Update relevant flow doc in `docs/flows/` (e.g., `DAY_PHASE_MODES.md`)
- Concurrency fix → Update `docs/reference/CONCURRENCY_LESSONS.md`

Validate Mermaid diagrams: `make validate-mermaid`

### Diagram Maintenance Protocol

**Mermaid diagrams in `docs/human/VISUAL_ARCHITECTURE.md` and `docs/flows/` must stay synchronized with code.**

A Claude Code hook (`.claude/hooks/check-diagrams.sh`) reminds you when plugin code changes or diagram files are edited. The hook is optimized to minimize context window usage:
- Shows full reminder only once per plugin per session
- Subsequent edits to the same plugin produce no output
- Reminds to run validation manually (doesn't auto-run `make validate-mermaid`)

**When to update diagrams:**

| Code Change | Diagram Section to Update |
|-------------|---------------------------|
| New plugin added | System Architecture, Plugin System Architecture |
| Plugin removed | System Architecture, Plugin System Architecture |
| New `Subscribe()` call | State Variable Dependency Graph |
| State variable added/removed | State Variable Dependency Graph |
| Plugin logic changed | Relevant logic flow diagram (Music, Lighting, Energy, etc.) or `docs/flows/` |
| Day phase/schedule changes | `docs/flows/DAY_PHASE_MODES.md` |

**Diagram update checklist:**
1. Identify affected diagrams using the table above
2. Update the Mermaid source in `docs/human/VISUAL_ARCHITECTURE.md` or relevant `docs/flows/*.md` file
3. Run `make validate-mermaid` to check syntax
4. Preview rendering (GitHub renders Mermaid natively, or use [Mermaid Live](https://mermaid.live/))
5. Commit diagram updates **in the same PR** as code changes

**Key diagram sections:**
- **System Architecture** - High-level component overview
- **Plugin System Architecture** - Plugin dependencies and data flow
- **State Variable Dependency Graph** - Which plugins read/write which variables
- **Individual Logic Flows** - Decision trees for Music, Lighting, Energy, etc.
- **Automation Flows** (`docs/flows/`) - Detailed behavior documentation with Mermaid diagrams

## Running Tests

**Use cached Makefile targets for tests** - they skip redundant runs when code hasn't changed:

```bash
# PREFERRED: Uses test caching (skips if code unchanged since last pass)
make unit-tests           # Unit tests with caching
make integration-tests    # Integration tests with caching

# No caching (runs every time)
make test-no-cache        # All tests with race detection (no cache)

# Cache management (see "Troubleshooting Test Cache" below for details)
make cache-status                # Check cache state
make cache-clear                 # Force re-run next time
make cache-clear-unit            # Clear unit test cache only
make cache-clear-integration     # Clear integration test cache only
```

**How caching works:** The `.githooks/test-cache.sh` script tracks a content-based hash of the codebase. If nothing changed since the last successful test run, tests are skipped entirely. This saves significant time during development.

**Troubleshooting Test Cache:**

```bash
# Check cache status
.githooks/test-cache.sh --status

# Clear cache if tests seem stale
.githooks/test-cache.sh --clear       # Clear all caches
.githooks/test-cache.sh --clear-one unit-tests  # Clear unit test cache only

# Debug cache misses
DEBUG_CACHE=1 make unit-tests
# Shows why cache missed (hash mismatch, file changes, etc.)
```

**When to clear cache:**
- After `git pull` (especially if others changed tests)
- When test fixtures or mock data change
- When debugging inconsistent test results
- Never needed for normal development (cache auto-invalidates on code changes)

**Direct commands (for one-off debugging):**
```bash
cd homeautomation-go
go test -race ./...                           # Run tests directly
go test -coverprofile=coverage.out ./...      # Coverage report
go test -v -race ./test/integration/...       # Integration only
```

**Test Status:** All 11 integration tests passing ✅

### Troubleshooting Test Cache

**Check cache status:**
```bash
make cache-status                # Show all cache hashes and current state
```

**Clear cache when tests seem stale:**
```bash
make cache-clear-unit            # Clear unit test cache only
make cache-clear-integration     # Clear integration test cache only
make cache-clear                 # Clear all test caches
```

**Debug cache misses:**
```bash
DEBUG_CACHE=1 make unit-tests
# Shows: current state hash, cached state hash, cache file path
# Useful for understanding why the cache missed (hash mismatch, missing cache file, etc.)
```

**When to clear cache:**
- After `git pull` (especially if others committed code)
- When test fixtures or mock data change outside the Go source tree
- When debugging inconsistent test results
- Never needed for normal development (cache auto-invalidates on code changes)

**How the cache works:** The cache computes a content-based hash of the entire working tree (using `git rev-parse HEAD^{tree}` for clean trees, or `git stash create` for dirty trees). If the hash matches the last successful test run, tests are skipped. Any code change automatically invalidates the cache.

## Building and Running

```bash
cd homeautomation-go
go build -o homeautomation ./cmd/main.go
./homeautomation
```

**Environment:** Create `.env` from `.env.example`:
```env
HA_URL=wss://your-homeassistant/api/websocket
HA_TOKEN=your_long_lived_access_token
READ_ONLY=true
```

The devcontainer installs this file for you from `~/.config/home-automation/.env`
(mode 600) via `.devcontainer/stage-ha-env.sh` and `.devcontainer/install-ha-env.sh`. It never
overwrites an existing `.env`.

## CI Runner (Self-Hosted GitHub Actions)

Self-hosted GitHub Actions runner on `dockergeneric` for home-automation CI. Two containers share a network namespace: Tailscale sidecar (`ci-runner-ts`) and the runner itself (`ci-runner`).

- **Network isolation:** `tag:ci-runner` ACL grants Internet-only access — no access to any internal Tailscale services
- **Docker:** Runner mounts the host Docker socket (`/var/run/docker.sock`) and bind-mounts `/tmp/runner-work` so CI workflow bind mounts resolve correctly
- **Image:** `myoung34/github-runner:2.332.0-ubuntu-jammy`
- **Config:** `/etc/container-configs/ci-runner/.env` on `dockergeneric` (contains GitHub PAT)
- **Deployment:** `make deploy-dockergeneric`
- **Details:** See `services/dockergeneric/ci-runner/README.md`

**Query CI runner logs in Loki:**
```bash
scripts/loki-query.sh '{service="ci-runner"}' 1h
```

## Production Debugging

**Dashboard (view current state):** https://home-automation.featherback-mermaid.ts.net/

**SoCo-CLI HTTP API (Sonos speaker control):** https://soco-cli.featherback-mermaid.ts.net/

**View logs via Loki:** https://loki.featherback-mermaid.ts.net/

**Sensor history via InfluxDB:** https://influxdb.featherback-mermaid.ts.net/ (see "Sensor History (InfluxDB)" below)

Logs are centralized in Loki. It needs tailnet access and no token. Use the helper, which prints lines oldest-first as `<UTC time> <line>`:

```bash
scripts/loki-query.sh '<LogQL>' [since] [limit]     # since defaults to 1h, limit to 500
```

**Log streams** (select with the `service` label):
| Selector | Description |
|----------|-------------|
| `{service="home-automation"}` | Home automation Go application logs (JSON) |
| `{service="home-assistant"}` | Home Assistant entity state changes (excludes `sensor.*` entities - too noisy) |
| `{service="soco-cli"}` | SoCo-CLI HTTP API server logs (Tidal playback via Sonos) |
| `{service="ci-runner"}` | Self-hosted GitHub Actions runner logs |

**Version Verification (first debugging step):**

When debugging production issues, first confirm the running code matches what you expect:

```bash
scripts/loki-query.sh '{service="home-automation"} |= "Home Automation starting"' 24h
```

Example output:
```json
{"level":"info","ts":"2026-03-09T00:30:56.858Z","msg":"Home Automation starting","commit":"2df98a08...","branch":"main","build_time":"2026-03-08T19:09:45Z","dirty":"false"}
```

- **`commit`**: Compare against `git log` in this repo to verify the deployed version
- **`branch`**: Should be `main` in production
- **`build_time`**: When the binary was compiled
- **`dirty`**: If `true`, the binary was built from a working tree with uncommitted changes — the `commit` hash alone won't fully represent what's running

**Example queries:**
```bash
scripts/loki-query.sh '{service="home-automation"}' 1h                              # app logs
scripts/loki-query.sh '{service="home-assistant"}' 5m                               # HA state changes
scripts/loki-query.sh '{service="soco-cli"}' 30m                                    # SoCo-CLI logs
scripts/loki-query.sh '{service=~"home-automation|home-assistant"} |= "Kitchen"' 2h # both sources
scripts/loki-query.sh '{service="home-automation"} | json | level="error"' 1h       # errors only
scripts/loki-query.sh '{service="home-automation"} | json | correlation_id="..."' 1h # one event chain
```

LogQL basics: `|=` contains, `!=` excludes, `|~` regex (`(?i)` for case-insensitive), `| json | field="value"` filters on a parsed JSON field. Add `| json | level=~"warn|error"` to see problems.

**Gotchas:**
- The leading time is when Loki ingested the line and can trail the app's `ts` by a few seconds. Order events by `ts` inside the line.
- If more than `limit` lines match, the helper keeps the newest `limit` and drops older ones. Raise `limit` or narrow `since` to see more.
- Retention is finite. Query soon after an incident.
- Under the hood this is `GET /loki/api/v1/query_range`; `LOKI_URL` overrides the server for the helper.
- CI agent jobs reach Loki and InfluxDB at the same default URLs as a developer. Leave `LOKI_URL` and `INFLUX_URL` unset there.

**Example output (home-automation):** Structured JSON logs from the Go application
```json
{"level":"info","ts":"2026-01-03T16:02:18.729Z","logger":"energy","msg":"Starting calibration cycle","device_count":3}
{"level":"info","ts":"2026-01-03T16:00:33.761Z","logger":"energy","msg":"Calibration cycle complete"}
{"level":"info","ts":"2026-01-03T15:59:15.675Z","logger":"energy","msg":"Determined battery energy level","percentage":83,"level":"green"}
```

**Example output (home-assistant):** Entity state changes from Home Assistant (excludes `sensor.*`)
```
2026-10-14T02:17:52Z light.kitchen: on -> off
2026-10-14T02:22:32Z light.kitchen_main_lights: off -> on
2026-10-14T03:02:50Z input_text.day_phase: winddown -> night
```

**Example output (soco-cli):** SoCo-CLI HTTP API server logs
```
2026-10-13T14:02:46Z SoCo-CLI: Starting SoCo-CLI HTTP API Server v0.4.82
2026-10-13T14:02:46Z SoCo-CLI: Macro: Attempting to (re)load macros from '/macros.txt'
```

### Sensor History (InfluxDB)

Loki's `home-assistant` stream leaves out `sensor.*` entities. InfluxDB keeps their history: temperature,
humidity, power, battery and similar numeric values. It needs tailnet access and no token, and it only
reads. Use the helper, which sends a Flux query and prints CSV:

```bash
scripts/influx-query.sh '<Flux>'
```

**Buckets:** `homeassistant` keeps full detail for 1 year. `homeassistant_longterm` keeps a downsampled
copy forever; use it for older data.

**Layout:** `entity_id` has no domain prefix (`example_humidity`, not `sensor.example_humidity`). `domain`
holds the domain (`sensor`, `binary_sensor`). `_measurement` is the unit (`%`, `°F`), not the sensor type.
`_field` is `value` for numbers.

**Example query:**
```bash
scripts/influx-query.sh 'from(bucket: "homeassistant")
  |> range(start: 2026-10-14T02:00:00Z, stop: 2026-10-14T03:00:00Z)
  |> filter(fn: (r) => r.entity_id == "example_humidity" and r._field == "value")'
```

**Gotchas:**
- Always give `range()` and a narrow `filter()`. The proxy stops a query after 60 seconds and returns 502.
  A `distinct()` over a whole bucket also returns 502; narrow it with `domain` or a short range first.
- `limit(n:)` counts per table. Add `|> group() |> limit(n: N)` to cap the whole result.
- Only numeric values are stored for sure. Check before you rely on text states.
- `INFLUX_URL` and `INFLUX_ORG` override the server and organization for the helper.

## Testing SoCo-CLI Changes

When modifying the SoCo-CLI integration (`homeautomation-go/internal/plugins/music/sococli.go` or `speaker_commands.go`), you can test against the live API at `https://soco-cli.featherback-mermaid.ts.net/`.

### API Overview

The SoCo-CLI HTTP API (v0.4.82) provides direct UPnP control of Sonos speakers. All endpoints are `GET` requests with path-based parameters. Swagger docs are available at `/docs`.

**Response format** (Go struct `SoCoResponse` in `sococli.go` captures all fields except `args`):
```json
{"speaker": "Pantry", "action": "volume", "args": [], "exit_code": 0, "result": "9", "error_msg": ""}
```

### Read-Only Test Commands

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

### Write Commands (Use With Care)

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

### Available Speakers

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

### Key Implementation Details

- **URL encoding:** Speaker names with spaces use `url.PathEscape()` (e.g., `Sitting%20Room`). The API handles this correctly.
- **Fallback:** If `SOCO_CLI_URL` env var is unset, all speaker commands fall back to Home Assistant WebSocket API (`speaker_commands.go` dual-path routing).
- **State reads:** With `SOCO_CLI_URL` set, volume and playback state also come from SoCo by speaker name. A speaker needs no `media_player` entity in Home Assistant. Startup reconciliation (`startup_reconciliation.go`) reads the lead speaker's state, track URI (`get_uri`), group (`groups`) and volumes from SoCo too.
- **One request at a time:** soco-cli loses a command's output when two requests overlap (the reply has `result: ""` with `exit_code` 0). `SoCoClient` sends one request at a time. All clients of the same `SOCO_CLI_URL` in the process share one lock, which is held for each HTTP attempt but not during retry delays. A hung speaker can therefore delay other speaker commands by up to 25s. `SOCO_CLI_SERIALIZE_REQUESTS=false` turns the lock off; use it only with a soco-cli that includes avantrec/soco-cli#90. Timeouts and retry rules stay the same either way.
- **Timeouts:** soco-cli waits up to 20s for a speaker and keeps running a command whose request was abandoned. So each attempt waits longer: standard operations 25s, `sharelink` and `add_uri_to_queue` 30s. A caller's context (best-effort unjoin) can stop a request only before it is sent.
- **Retries:** Up to 3 total attempts with 500ms delay, only when the request surely did not run: connection refused or DNS failure, and HTTP 502, 503 or 429 (soco-cli never ran the command; a proxy, if one is deployed, sends these). A client-side timeout is not retried, because the command may still be running in soco-cli. HTTP 500 and 504, other HTTP errors, application errors (`exit_code != 0`) and unreadable responses are not retried.
- **Read-only mode:** When `READ_ONLY=true`, all SoCo commands are logged but not executed.

## Testing Tesla Fleet API Changes

The Tesla plugin (`homeautomation-go/internal/plugins/tesla/`) and the Fleet API client (`homeautomation-go/internal/tesla/`) talk to Tesla directly. There is no Home Assistant involvement.

**Every Fleet API request costs money.** Tesla bills per request against a small monthly credit. Prefer the shadow state endpoint, which is free, over anything that reaches Tesla.

### Read-only checks (free)

The shadow state endpoint reports what the last poll found. It does not call Tesla.

```bash
curl -s https://home-automation.featherback-mermaid.ts.net/api/shadow/tesla | jq
```

Fields worth knowing:

| Field | Meaning |
|-------|---------|
| `configured` | Credentials were found in the environment |
| `authorized` | Someone completed the browser authorization |
| `vehicleState` | Tesla's own word: `online`, `asleep`, or `offline` |
| `requestCount` | Fleet API requests this process has spent |
| `commandCount` | Commands this process has attempted |
| `lastError` | Most recent failure, empty when healthy |

`configured: true` with `authorized: false` is the usual reason the integration looks dead. It means nobody has run the login flow since the token file was lost.

### Authorizing

Tesla rejects a redirect host that does not resolve in public DNS, so a tailnet hostname does not work. Reach the callback through an SSH tunnel:

```bash
ssh -L 8081:localhost:8081 dockergeneric
```

Then open `http://localhost:8081/api/tesla/login` in a browser and sign in. The callback writes the tokens to `TESLA_TOKEN_STORE` and answers with a plain-text confirmation.

Tesla rotates the refresh token on every refresh. If the token file is lost, this flow has to be repeated.

A token carries the scopes that were requested when it was issued, and those never change afterwards. A deployment authorized before Powerwall support was added holds a token without `energy_cmds`, so the reserve endpoint fails until this flow is run again.

### Powerwall

Setting the backup reserve is the one Powerwall operation with no local path. The gateway API on the house LAN only reads, so the command goes through Tesla's cloud.

**No endpoint changes the reserve.** `Manager.SetBackupReserve` is a capability, like the vehicle `Commander`, and nothing reaches it over HTTP. This system decides its own behavior, so the reserve is for an automation to set. `READ_ONLY=true` refuses the change and logs what it would have sent.

One endpoint exists, and it only reads. It costs a billed request, so call it when you need a site id, not on a timer.

```bash
curl -s http://localhost:8081/api/tesla/energy/sites | jq
```

A property can have several systems, so a caller of the reserve capability names one per call.

**Live status.** The plugin reads each site's power flows (`live_status`) on its own timer and publishes them to Home
Assistant through its REST API (`POST /api/states`). Home Assistant records them in its history and in InfluxDB like
any other sensor. The `tesla_fleet` prefix keeps them apart from entities a Powerwall integration would create:

| Entity | Unit | Sign |
|--------|------|------|
| `sensor.tesla_fleet_powerwall_solar_power` | W | |
| `sensor.tesla_fleet_powerwall_home_power` | W | |
| `sensor.tesla_fleet_powerwall_battery_power` | W | Positive while discharging |
| `sensor.tesla_fleet_powerwall_grid_power` | W | Positive while importing |
| `sensor.tesla_fleet_powerwall_charge` | % | |

- Each read is one billed request. `TESLA_ENERGY_POLL_MINUTES` sets the interval (default 15, `0` turns it off).
- The plugin looks the site up once at start. With several battery sites, or none, it reads nothing and looks again
  after 24 hours. `TESLA_ENERGY_SITE_ID` names a site and skips the lookup.
- A failed read publishes no number, so a zero never enters history. A reading that is missing a value, or that Tesla
  dated more than 30 minutes ago, counts as a failed read. After three failed reads in a row, including while the
  account is not authorized, the sensors become `unavailable`. They return at the next good read.
- Each value carries Tesla's own reading time in the `last_reading` attribute.
- Home Assistant does not keep these entities across its own restart. They come back at the next read.
- `READ_ONLY=true` publishes nothing. Shadow state still shows the values under `powerwall`.

### Checking the logs

```bash
scripts/loki-query.sh '{service="home-automation"} | json | logger="tesla"' 1h
```

### Local testing

The unit tests cover the whole client against a fake Tesla, so no credentials are needed:

```bash
cd homeautomation-go
go test -race ./internal/tesla/... ./internal/plugins/tesla/...
```

With `TESLA_CLIENT_ID` unset the plugin starts, records that it is unconfigured, and does nothing else. That is the normal state for a checkout without Tesla credentials.

### Key implementation details

- **Poll shape:** Each cycle reads the vehicle list first, which is one request and reports the sleep state. `vehicle_data` follows only when the car is already online. The plugin wakes a sleeping car (never an `offline` one) only for a stated reason: no online read since start, a plugged-in car that must charge, or a battery below 50% with no sighting plugged in at home. It wakes at most 3 times per 24 hours. See `docs/flows/TESLA_ENERGY_CHARGING.md`. Waking is billed separately.
- **Retries:** One retry, 500ms apart. On the Fleet API path only transport failures are retried, because a response Tesla already sent has already been billed. The token endpoint is not billed, so a 5xx there is retried too; a 4xx is not.
- **Token storage:** Written atomically at mode 0600 — temp file, chmod, rename. A process that dies mid-write leaves the previous tokens intact.
- **Command signing:** Cars built since 2021 reject unsigned commands. The EC key is loaded once and cached. The car must also have the virtual key paired, which is a one-time step in the Tesla phone app.
- **Energy-level charging:** The plugin starts, stops, and throttles charging to follow `currentEnergyLevel` while the car is plugged in at home. It is always on when the home location is configured. Its wakes (see "Poll shape") serve this behavior and are its only other autonomous action. A charge limit above 80%, or starting charging after the plugin stopped it, overrides it until the car is unplugged. Logic is in `internal/plugins/tesla/charging.go`; behavior is in `docs/flows/TESLA_ENERGY_CHARGING.md`. Check `energyCharging.decision` in shadow state to see why it did or did not act.
- **Otherwise read-only:** Apart from energy-level charging, the plugin issues no commands on its own. Its only
  writes to Home Assistant are the `sensor.tesla_fleet_powerwall_*` entities. `Commander` and the reserve capability are only reachable by callers acting on a person's request. `READ_ONLY=true` blocks every command, including energy-level charging, and logs what it would have sent.
- **Energy vs vehicle commands:** Energy commands need no signing and no virtual key. They are plain authenticated REST, and only need a token carrying `energy_cmds`.

## Testing UI Changes

The Go application includes a dashboard at `/dashboard` for viewing shadow state. To test UI changes without requiring a real Home Assistant instance, use **DEV_MODE**.

### Quick Start: Local UI Testing

```bash
# Start the app with mock Home Assistant data
make dev-ui

# Dashboard available at: http://localhost:8080/dashboard
# API endpoint at:        http://localhost:8080/api/shadow
```

DEV_MODE starts a mock Home Assistant WebSocket server with realistic sample data for all plugins. Changes to HTML/CSS in `homeautomation-go/internal/api/templates/` require restarting `make dev-ui`.

### Capturing Screenshots with Playwright

Use Playwright to capture screenshots for PR documentation or visual regression testing.

**Quick Method (using Playwright skill if installed):**
```bash
make dev-ui
# Ask Codex to capture a screenshot with Playwright
# (any AI CLI — Claude Code, Codex, etc. — can drive this)
```

**Manual Method (requires Node.js):**

**1. Start the dev server:**
```bash
make dev-ui
```

**2. Install Playwright:**
```bash
npm install -D @playwright/test playwright
```

**3. Capture a screenshot (laptop resolution example):**
```bash
cat > /tmp/capture-dashboard.js << 'EOF'
const { chromium } = require('playwright');

(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage();

  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('http://localhost:8080/dashboard', { waitUntil: 'networkidle' });

  await page.screenshot({
    path: 'docs/screenshots/dashboard.png',
    fullPage: true
  });

  console.log('Screenshot saved to docs/screenshots/dashboard.png');
  await browser.close();
})();
EOF

node /tmp/capture-dashboard.js
```

**4. Responsive testing (multiple viewports):**
```bash
cat > /tmp/capture-responsive.js << 'EOF'
const { chromium } = require('playwright');

const viewports = [
  { name: 'desktop', width: 1920, height: 1080 },
  { name: 'laptop', width: 1280, height: 800 },
  { name: 'tablet', width: 768, height: 1024 },
  { name: 'mobile', width: 375, height: 667 }
];

(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage();

  for (const vp of viewports) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto('http://localhost:8080/dashboard', { waitUntil: 'networkidle' });
    await page.waitForTimeout(300);

    await page.screenshot({
      path: `docs/screenshots/dashboard-${vp.name}.png`,
      fullPage: true
    });

    console.log(`Captured ${vp.name} (${vp.width}x${vp.height})`);
  }

  await browser.close();
})();
EOF

node /tmp/capture-responsive.js
```

### Dashboard UI Details

**Location:** `homeautomation-go/internal/api/templates/dashboard.html`

**Key features:**
- Responsive grid: 2 columns on laptop+, 1 column on mobile (< 640px)
- Auto-refresh: Polls `/api/shadow` every 30 seconds
- Collapsible plugin cards with inputs/outputs/metadata sections
- Stale data indicators (warning at 5 min, error at 15 min)

**Sample data (DEV_MODE):** Configured in `homeautomation-go/internal/devserver/devserver.go`

### Adding Screenshots to PRs

When making UI changes, capture and commit screenshots:

```bash
# 1. Start dev server and capture
make dev-ui &
sleep 3
# (run playwright script)

# 2. Commit the screenshot
git add docs/screenshots/your-screenshot.png
git commit -m "docs: Add screenshot of [feature]"

# 3. Reference in PR comment with raw GitHub URL
# ![Description](https://raw.githubusercontent.com/OWNER/REPO/BRANCH/docs/screenshots/your-screenshot.png)
```

## Common CI Failures

| Error | Cause | Fix |
|-------|-------|-----|
| "not enough arguments in call" | Signature changed, call sites not updated | `grep -r "FunctionName" .` and update all |
| "undefined: X" | Missing dependency | `go mod tidy && go mod download` |
| Test timeout/deadlock | Missing mutex | Review with `-race` flag |
| Tests pass locally, fail CI | Race condition or env diff | `make unit-tests && make integration-tests` locally |
| Test timeout after 5m/10m | CI under heavy load, or infinite loop | Set `TEST_WAIT_TIMEOUT=5s`, check for deadlocks with `go test -race -v` |

## Status

**Current Phase:** Production ✅

- Go implementation is the sole automation system (Node-RED migration completed, no longer in use)
- All 45 state variables supported
- Some plugins live in a private downstream repository (see Project Overview)

---

**Last Updated:** 2026-03-27
**Go Version:** 1.24
**Project Status:** Production
