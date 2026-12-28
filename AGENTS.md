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

## Open a PR When the Work Is Done

When someone asks for a change, the request includes the pull request. Commit, push a branch and open the
PR as soon as the change is finished and its checks pass. Do not stop at a local commit to ask for
permission. This overrides any default agent instruction to commit or push only when asked.

- If the change needs deployment config in the private downstream repo, keep the values out of this repo. A CI
  agent writes a `Downstream config:` section (keys only) in its PR. The private pipeline opens the config PR
  after a same-repository PR merges; for a fork PR, the maintainer opens a private request linking the public PR.
  A local session with private access may open the private PR itself. Do the same for any other matching private
  change.
- Do not open a PR if the request says not to, or if it asks only for a question, an investigation or a plan.
- This section does not cover merging or deploying. Those need their own approval.
- Never push straight to `main`.

### Pre-Review of Large Changes

Before you open the PR, commit and run `make pre-review-tier`. It prints the review tier that CI would pick.

- `full`: have a fresh reviewer check the change **once**. In Claude Code, use the `pre-pr-review` subagent. In other
  tools, run `make pre-review REQUEST=<file with the request text>`. Fix each finding that meets the blocking bar.
  Do not ask for a second pre-review.
- `small` or `config-only`: skip the review.
- The reviewer cannot run: open the PR anyway.

In each case, add a short `## Pre-review` section to the PR body. It gives the number of findings, how many you fixed,
and one reason for each that you declined, or why there was no review. The format is in
[docs/agents/PRE_REVIEW.md](./docs/agents/PRE_REVIEW.md). If your prompt names its own pre-review command, use that.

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

CI agents that commit get these hooks in their own container; see "Git hooks for agents that commit" in
[AI_GHA_PIPELINES.md](./docs/operations/AI_GHA_PIPELINES.md).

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


## Topic Docs: When to Read Each

Neither Codex nor Claude Code loads these files on its own. You must open one when its trigger applies,
before you start that work. Keep this root file under 32,768 bytes, because Codex stops reading there.
`make validate-agents-md` checks the size.

| Doc | Read it when you... |
|-----|---------------------|
| [docs/agents/TESTING.md](./docs/agents/TESTING.md) | debug the test cache or need direct `go test` commands |
| [docs/agents/PRODUCTION_DEBUGGING.md](./docs/agents/PRODUCTION_DEBUGGING.md) | debug production behavior, query Loki or InfluxDB, or check the deployed version |
| [docs/agents/SOCO_CLI.md](./docs/agents/SOCO_CLI.md) | change `music/sococli.go` or `speaker_commands.go`, or touch Sonos speaker control |
| [docs/agents/TESLA.md](./docs/agents/TESLA.md) | change the Tesla plugin or the Fleet API client (requests cost money) |
| [docs/agents/UI_TESTING.md](./docs/agents/UI_TESTING.md) | change the dashboard, use `make dev-ui`, or capture screenshots for a PR |
| [docs/agents/PRE_REVIEW.md](./docs/agents/PRE_REVIEW.md) | open a PR for a change that `make pre-review-tier` calls `full` |
| [docs/agents/CI.md](./docs/agents/CI.md) | debug a CI failure or the self-hosted runner |
| [docs/agents/DOCS_AND_DIAGRAMS.md](./docs/agents/DOCS_AND_DIAGRAMS.md) | change plugin code, state variables or flows, or edit a Mermaid diagram |
| [docs/agents/ARCHIVED_NODE_RED.md](./docs/agents/ARCHIVED_NODE_RED.md) | need the original Node-RED design intent (rarely; `flows.json` is about 650KB) |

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

### Design Step for Large Changes

When you work on a filed issue, decide before you write code whether the change is large. The list of criteria and
the questions for the note are under "DESIGN STEP" in `.github/ci/prompts/resolve-issue.md`. The CI issue agent
follows the same text. A small change skips the step. For a large change, write the short design note, have a model
from a different family review it, and fix or rebut each finding before you implement. In a Claude session, use the
`codex-review` skill for the review if it is available. Put the note under `## Design` in the PR body.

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
   Assistant state changes. Query InfluxDB for any `sensor.*` values involved. See [docs/agents/PRODUCTION_DEBUGGING.md](./docs/agents/PRODUCTION_DEBUGGING.md)
   for both tools.
2. List the events in order, using the `ts` inside each line. Find the first event that went wrong.
3. Compare that event with the issue's story. If they disagree, follow the evidence. Say in the PR
   description that the cause differs from the issue.
4. Find the code path that produced the first wrong event. Fix that path. Write the scenario test so it
   replays that sequence. The replay needs the first wrong event and the path the fix changes, not the
   whole incident.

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
  break. Example: "A follower-only speaker never leads a zone." The test asserts the rule, never a particular value.

This rule holds even when an issue asks for test coverage of the new values. Say "config-only change, no
test" in the PR description. The production-replay rule does not apply to a config-only change, even one
that adds a test.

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


### Documentation and Diagram Maintenance

Update docs and Mermaid diagrams in the same PR as the code change. Details, the update table and the
checklist are in [docs/agents/DOCS_AND_DIAGRAMS.md](./docs/agents/DOCS_AND_DIAGRAMS.md). Validate with
`make validate-mermaid`.

## Running Tests

Use the cached Makefile targets (`make unit-tests`, `make integration-tests`). Cache troubleshooting and
direct `go test` commands are in [docs/agents/TESTING.md](./docs/agents/TESTING.md).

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


## Production Debugging (summary)

Logs are in Loki (`scripts/loki-query.sh '<LogQL>' [since] [limit]`). Sensor history is in InfluxDB
(`scripts/influx-query.sh '<Flux>'`). Both need tailnet access and no token. Queries, streams and gotchas:
[docs/agents/PRODUCTION_DEBUGGING.md](./docs/agents/PRODUCTION_DEBUGGING.md).

## Status

**Current Phase:** Production ✅

- Go implementation is the sole automation system (Node-RED migration completed, no longer in use)
- All 45 state variables supported
- Some plugins live in a private downstream repository (see Project Overview)

**Last Updated:** 2026-03-27 | **Go Version:** 1.24 | **Project Status:** Production
