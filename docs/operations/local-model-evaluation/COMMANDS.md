# Commands

This file gives the exact commands for each stage, the options that matter, the run times we saw, and the
pitfalls we hit. All scripts are in `tools/`. They use only Python 3 (standard library), bash, git,
Docker and `gh`.

## Setup

### External requirements

| Need | Used by | Notes |
|---|---|---|
| Docker | reviewer rig, author rig | each cell runs in a fresh container, `--network host` (the in-container proxy forwards to your gateway) |
| The CI image of the repository under test (`CI_IMAGE`) | both rigs | it must contain the Codex CLI and the repo's toolchain. Our image had `codex-cli 0.177.4` (the pipeline pin was 0.179.0) |
| Codex CLI in that image | both rigs | the rigs call `codex exec --json --dangerously-bypass-approvals-and-sandbox`; the hook gate needs `codex exec resume` |
| An OpenAI-compatible gateway (`LLM_BASE_URL`) | rigs, split-md, ingest | Codex uses `/v1/responses`; split-md and the ingest sweep use streaming `/v1/chat/completions`; liveness is `GET /v1/models` |
| `gh`, logged in | gate runner, split-md | only for `gh run list` (CI-priority pause); no writes |
| A bare clone of the repository | all stages | `tools/corpus/repo`, holding every base, head and later SHA, plus `refs/seeded/<id>` |
| Fresh LLM agents as judges | judging | any agent tool that can read files and run `git` and `python3`. We used fresh Claude subagents |
| Crush 1.1.0 (optional) | author rig, `--harnesses crush` | added by `tools/authors-rig/image/Dockerfile` |

### Environment variables

| Variable | Meaning |
|---|---|
| `AUDIT_ROOT` | the working folder. Default: the parent folder of each script's folder, that is `tools/` |
| `LLM_BASE_URL` | your gateway base URL, without `/v1`. Passed into the containers. No default address is built in |
| `CI_IMAGE` | the CI image tag (reviewer rig: `IMAGE`; author rig: `image/build.sh` base) |
| `RIG_REPO` | `owner/repo` that the replay shows to the agent (PR URLs, `gh` replies) |
| `CI_REPOS` | space-separated `owner/repo` list whose CI shares the inference host (gate, split-md) |
| `REPO_CHECKOUT` | a normal checkout of the repository, for `snapshot-pipeline.sh` and the ingest sweep |
| `TIMEOUT_SCALE` | multiplies the CI agent time limits (reviewer rig). We used 2 for slow local models, 3 for the slowest |
| `MAC_SHARED=1` | several workers of the SAME model share the host lock |
| `RIG_CONTEXT_WINDOW`, `RIG_COMPACT_LIMIT` | Codex context window and auto-compaction limit for local models (defaults 120000 / 100000, or the snapshot's own `configure-ai.sh` defaults) |
| `RIG_TASKS_CONFIG` | author-rig task list (default `tools/authors-rig/tasks.config.json`) |
| `SMD_LOCAL_MODEL`, `SMD_NOT_BEFORE` | split-md: the only local model it may call; no request before this UTC time |

### Folder layout

`tools/` mirrors the audit folder, so the scripts find each other by relative path. Put your inputs in:

```
tools/
  corpus/repo/                 bare clone (you create it: git clone --bare <url> tools/corpus/repo; fetch PR heads)
  seeded/key.json              shipped; seeded/replay/<id>/{meta.json,diff.patch,truth.json} you build
  corpus2/replay/<id>/...      your real rounds (format: TEST-CASES.md section 2)
  corpus/authors/<job>/<n>/... author-task inputs (format: TEST-CASES.md section 5)
  agentic/                     reviewer rig; pipeline-<sha>/ snapshots; runs.<corpus>.<sha>/ and metrics.*.jsonl appear here
  authors-rig/                 author rig; pipeline-<sha>/ snapshots; runs/ appear here
  judge/                       packets/, verdicts/, verdicts2/, key.json appear here; gate/ for the gate
  gate/                        gate runner and its log
  split-md/                    split merge-decision replay
  mac.lock mac.model mac.gate  host lock files (created on first use)
```

Set up once:

```bash
export AUDIT_ROOT=$PWD/tools LLM_BASE_URL=<your gateway> CI_IMAGE=<your CI image> RIG_REPO=<owner>/<repo>
export CI_REPOS="<owner>/<repo>" REPO_CHECKOUT=<checkout of the repo>
git clone --bare <repo url> $AUDIT_ROOT/corpus/repo
git -C $AUDIT_ROOT/corpus/repo fetch origin '+refs/pull/*/head:refs/pull/*/head'
```

## Stage 0: host rules

- **One model at a time on the host.** This protects RAM and memory bandwidth. The rigs enforce it with
  `mac.lock`, `mac.model` and `mac.gate`:
  - a worker of the model that is already loaded shares the lock (with `MAC_SHARED=1`);
  - a worker of another model waits until the host is free.
- Use `MAC_SHARED=1` only for workers inside one queue step. A standalone waiter takes the exclusive lock.
- CI has priority. Pause your batch while the pipeline's review or test workflows run. The gate runner
  and split-md do this. A plain `rig.py matrix` does not.
- The rigs cannot see load on the host that does not come from CI. In the audit, other tests on the host
  held every request for about an hour.

## Stage 1: pin the pipeline

```bash
bash tools/agentic/bin/snapshot-pipeline.sh 019fd84e        # -> tools/agentic/pipeline-019fd84e/
bash tools/agentic/bin/snapshot-pipeline.sh eec71830        # needed for --roles combined
bash tools/authors-rig/snapshot-pipeline.sh 019fd84e        # -> tools/authors-rig/pipeline-019fd84e/
bash tools/authors-rig/snapshot-pipeline.sh 45b8da1d        # the author rig's default (old-flow) snapshot
```

The reviewer script stores the prompts, `repo-rules.md`, `configure-ai.sh`, `run-ai.sh`, `ai-tool.env`,
the `run-ci-agent` action and `agent-code-review.yml` of one commit. For `@include` prompts it also stores
the includes, the `run-reviewer` action, `local-model.sh` and `parse_escalation.py`. The rig reads the
time limits, the review-scope text and the local Codex settings from the snapshot. We checked that both
scripts rebuild the audit's snapshots. The reviewer snapshots match exactly. The author snapshots match
too, with a few extra files that do no harm.

## Stage 2: smoke test

```bash
# Codex alone against the gateway: copy tools/smoke/codex-config.toml to ~/.codex/config.toml, set base_url
# (it expects a local logging proxy on 127.0.0.1:18111; point it at your gateway or run logproxy.py there)
codex exec "Fix the off-by-one error in <file>"
# One real cell:
cd tools/agentic
flock $AUDIT_ROOT/mac.lock python3 rig.py --corpus seeded --pipeline 019fd84e --salvage-final-message \
    run --model <model> --pr p02 --role code
```

The local model needs these Codex settings. The rig writes them itself:
- `model_reasoning_summary = "none"`;
- `model_supports_reasoning_summaries = false` (smoke config only);
- `web_search = "disabled"`;
- a long `stream_idle_timeout_ms` (rig: 1800000);
- `model_context_window` and `model_auto_compact_token_limit`.

## Stage 3: reviewer matrix

```bash
cd tools/agentic
# one model, all points of a set, the five specialists (concurrency skipped when the diff has no Go file):
MAC_SHARED=1 TIMEOUT_SCALE=2 nohup python3 rig.py --corpus seeded --pipeline 019fd84e --salvage-final-message \
    matrix --models <model> --prs all >> run.log 2>&1 &
# parallel: N workers of one model on disjoint point lists (edit the steps at the bottom first)
nohup ../queue.sh <model> >> ../queue.log 2>&1 &
# the combined reviewer (small PRs):
MAC_SHARED=1 python3 rig.py --corpus seeded --pipeline eec71830 --salvage-final-message \
    matrix --models <model> --prs all --roles combined
# cloud baseline: a model name starting gpt- or claude- gets the CI Codex config unchanged and no host lock
python3 rig.py --corpus seeded --pipeline 019fd84e matrix --models gpt-6.2-sol --prs all
python3 rig.py --corpus seeded --pipeline 019fd84e summary                 # per model and role
python3 rig.py --corpus seeded --pipeline 019fd84e remetric                # recompute metrics from saved runs
python3 rig.py --corpus seeded --pipeline 019fd84e timing --model <model>  # prefix-cache evidence
touch STOP                                                                  # leave after the current cell
```

The options that matter:
- `--corpus seeded|corpus2|<dir>` and `--pipeline <sha>`. Outputs go to `runs.<corpus>.<sha>/` and
  `metrics.<corpus>.<sha>.jsonl`. The defaults are the retired old corpus and the old snapshot, so always
  name both.
- `--salvage-final-message`. When a cell posted no comment but the last agent message is a finished review,
  the rig keeps that message as the review and flags the cell `salvaged`. The rule is in
  `tools/judge/salvage.py`: at least 300 characters, a verdict marker, and no trailing "Let me ...".
- **Resume.** A rerun skips every cell that has `metrics.json` without an infrastructure error.
  - A cell that ended in `timeout` counts as done. Delete its run folder to retry it.
  - The matrix retries an infrastructure error once, after 2 minutes.
  - After 4 infrastructure errors in a row it skips the rest of that model.
- **Time limits** are the CI agent limits times `TIMEOUT_SCALE`: code 50 min, the other roles 30 min. The
  container gets 4 minutes more. `combined` uses 60 min for the agent and 120 min for the job with a local
  model.
- **Prompt size.** `metrics.json` records `max_prompt_tokens`, `prompt_tokens_total` and `compactions` for
  every cell. Report them: a model that fits only by compacting runs slower, and each compaction costs two
  cold prompt reads.
- **Failure modes** (`failure_mode` in `metrics.json`, first match wins):
  - `rig-setup-failed`, `infra-no-successful-request`: infrastructure. The matrix retries these.
  - `timeout`, `timeout-with-summary`;
  - `salvaged-final-message`;
  - `api-error-abort`, `malformed-tool-call`, `codex-error-exit`, `empty-review`;
  - `summary-then-error-exit`, `ok`.

  Flags note loops, test runs where the prompt forbids them, edits, commits, extra comments, tool markup in
  text and compactions.

## Stage 4: the short gate

Prepare or reuse the [gate baseline packets](#prepare-the-gate-baselines) before your first candidate gate.

```bash
bash tools/gate/gate.sh <model> [<model> ...]      # log: tools/gate/gate.log; stop: touch tools/gate/STOP
```

- It runs 19 cells per model (TEST-CASES.md section 3), at most 4 at once, with `TIMEOUT_SCALE=2` and
  `MAC_SHARED=1`.
- **CI priority.**
  - No new cell starts while a `PR Tests` or `AI Code Review` run is active in any repo in `CI_REPOS`.
  - When an `AI Code Review` run is still active 90 s after it was first seen, the runner kills the cells
    in flight, deletes their unfinished run folders, and retries them later.
- **Operational stops.**
  - The `STOP` file.
  - 5 failed gateway checks in a row: exit 1.
  - A cell that was started 3 times is skipped.
- There is no quality early stop. See PASS-RULES.md for the stop rule we suggest.
- Run time in the audit: about 2 h per model, including one CI pause.

## Stage 5: blind judging and scoring

### Full sets (seeded, real rounds)

```bash
cd tools/judge
chmod 600 key.json                      # the packet key exists after the first build
python3 build_packets.py --corpus seeded --sources agentic:<model>,agentic:gpt-6.2-sol   # ALWAYS name sources
python3 build_packets.py --corpus c2 --sources agentic:<model>,cloud      # c2 = real rounds; cloud = real reviews
python3 judge_prompt.py --corpus seeded --sources agentic:<model> --batches 4                   # judge 1
python3 judge_prompt.py --corpus seeded --sources agentic:<model> --batches 4 --out verdicts2   # judge 2
chmod 000 key.json ../seeded/key.json   # lock, then give each printed prompt to a fresh agent, in parallel
# ... judges write verdicts/<id>.json and verdicts2/<id>.json and run validate_verdict.py themselves ...
chmod 600 key.json ../seeded/key.json
python3 validate_verdict.py verdicts/*.json verdicts2/*.json
python3 score2.py --corpus seeded --sources agentic:gpt-6.2-sol,agentic:<model> --lists
python3 score2.py --corpus seeded --points --sources agentic:<model>       # per point, with/without planted-looking
python3 score2.py --corpus c2 --sources cloud,agentic:<model> --lists
```

- A source is packed only when every role it should have run has finished. A role that ran with no
  review appears as "No review was posted for this role" and detects nothing.
- `judge_prompt.py` never puts two packets of the same base PR into one batch. Several seeded points share
  a base PR, and the bare clone holds the unmodified PR heads.
- The judge prompt template is `JUDGE_PROMPT.md` (rubric 1) or, for rubric 2, the replacements in
  `judge_prompt.py`. `prompts/judge-rubric2.txt` is the same prompt with placeholders.
- A plain `build_packets.py` with no `--sources` packs every finished model it finds.

### The gate

#### Prepare the gate baselines

Do this once for a given replay set, pipeline snapshot, and set of baseline sources. Reuse
`tools/judge/key.json` and its matching `tools/judge/packets/` if they cover both sources for every gate
point. The shipped `tools/judge/gate/key.json` describes gate outputs. It is not the baseline packet key.

Prepare the replay inputs in [TEST-CASES.md](TEST-CASES.md), including the saved cloud role reviews
in `tools/corpus2/replay/<id>/`. The default `BASE` in `gate/build.py` selects:

- Seeded: `agentic:qwen4-512` and `agentic:gpt-6.2-sol`. Both come from reviewer rig runs.
- Real rounds (`c2`): `agentic:qwen4-512` from the rig and `cloud` from the saved role reviews.

From the evaluation folder, run any missing baseline reviews, then build their packets. The full-set
packet builder needs all expected roles at each point, even when the gate uses only one role.

```bash
seeded_points=p01,p02,p04,p08,p09,p10,p12,p13,p15,p16
real_points=round-01,round-02,round-07,round-08,round-12
(
  cd tools/agentic
  python3 rig.py --corpus seeded --pipeline 019fd84e --salvage-final-message \
    matrix --models qwen4-512,gpt-6.2-sol --prs "$seeded_points"
  python3 rig.py --corpus corpus2 --pipeline 019fd84e --salvage-final-message \
    matrix --models qwen4-512 --prs "$real_points"
)
(
  cd tools/judge
  test -f truth-relabel.json || printf '{}\n' > truth-relabel.json
  python3 build_packets.py --corpus seeded --sources agentic:qwen4-512,agentic:gpt-6.2-sol --prs "$seeded_points"
  python3 build_packets.py --corpus c2 --sources agentic:qwen4-512,cloud --prs "$real_points"
)
```

For these two corpora, the builder reads findings from each point's `truth.json`. An empty JSON object
satisfies the legacy `truth-relabel.json` input. The two builds write one shared key in `tools/judge/key.json`.
If you change `BASE`, use the same sources in the build commands. Keep the full candidate matrix until
after the gate passes.

#### Build and score candidate gate packets

```bash
cd tools/judge
# edit gate/build.py: NEW = the models under test
python3 gate/build.py                   # gate/packets/, gate/key.json, gate/prompts/b1..b4.txt
chmod 000 gate/key.json key.json ../seeded/key.json   # give b1..b4 to 4 fresh agents; one judgment per packet
chmod 600 gate/key.json key.json ../seeded/key.json
python3 validate_verdict.py gate/verdicts/*.json
python3 score_gate.py --alias agentic:gpt-6.2-sol=cloud
```

`score_gate.py` prints, per source:
- seeded defect cells blocked;
- hard real cells with a valid block;
- decoy cells with any block;
- over-blocks, invalid blocks and wrong citations;
- mean usefulness over all cells and over real cells;
- cells with no review.

We checked it against the audit's 76 gate verdicts. It reproduces the audit's gate table exactly.

## Stage 6: author rig

```bash
cd tools/authors-rig
CI_IMAGE=<your CI image> bash image/build.sh       # -> authors-rig-ci:45b8da1d (adds staticcheck, goimports, Crush)
cp tasks.config.example.json tasks.config.json      # fill in your PRs and issues
python3 rig.py tasks                                # list tasks (no model call)
python3 rig.py control --task ri-<issue> --which fix|base|markers    # check the scorer without a model
python3 rig.py run --task ri-<issue> --model mock --mock real-fix --harness codex   # dry run, no host
flock $AUDIT_ROOT/mac.lock python3 rig.py run --task ri-<issue> --model <model> --harness codex
MAC_SHARED=1 python3 rig.py matrix --models <model> --harnesses codex --rep 2 --tasks <t1>,<t2>
python3 rig.py score-pending                        # objective scores for finished runs
python3 rig.py summary
```

- `matrix` takes the host lock once per model batch, is resumable, and stops on the `STOP` file or on a
  gateway 5xx.
- `run` does not take the lock. Hold it yourself.
- Knobs: `RIG_IMAGE`, `RIG_CONTEXT_WINDOW`, `RIG_COMPACT_LIMIT`, `RIG_CRUSH_API`, `RIG_HOOK_RUN_CAP_MIN`,
  `RIG_KEEP_SCORE_WORK=1`.

Blind A/B judging of author runs:

```bash
cd tools/judge/authors
chmod 600 key.json
python3 build.py [--rep 2]              # one packet per finished run that has a commit
python3 build_md2.py --harness codex --model <model>    # md2c-* and ibc-* packets (merge decision, implement-blockers)
python3 build_mds.py --harness codex --model <model>    # mds-* case folders (seeded merge-decision; not blind)
chmod 000 key.json                      # write judge prompts like ../prompts/judge-rubric2.txt, naming
                                        # RUBRIC.md / RUBRIC-MD.md / RUBRIC-MDS.md and the matching schema;
                                        # at most 3 packets per judge, never two packets of one task
chmod 600 key.json
python3 validate.py verdicts/*.json; python3 validate_md.py verdicts_md/*.json; python3 validate_mds.py mds_verdicts/*.json
python3 score.py --notes; python3 score_r2.py; python3 score_md.py --notes; python3 score_mds.py --notes
```

## Stage 7: split merge-decision replay

```bash
cd tools/split-md
python3 -m unittest                       # 57 tests, no model call
python3 build_rounds.py                   # rounds.json from your seeded and real-round folders
python3 replay.py stats                   # offline: tier, scripted checks, blocking findings per round
python3 replay.py list smoke --rep smoke  # 4 smoke rounds
python3 replay.py list all --rep r1       # then --rep r2 and --rep r3
python3 score.py --reps r1,r2,r3 --rounds
```

- `--parallel N` sets the number of model requests at once. The default is 2 and the maximum is 6.
- `--no-ci-check` skips the CI wait.
- `--force` reruns finished rounds. By default a finished round or finding is reused, so a rerun resumes.
- `--dry-run` builds the prompts without calling a model.
- `--cloud-model <name>` turns on the cloud check (step 7).
- `--promote-wc` also judges Worth Considering findings (a variant).
- An HTTP 5xx stops the run with exit code 2.
- A request has a 600 s read timeout and an 1800 s total limit. A timeout escalates the round.

## Stage 8: raw prompt-reading speed (optional)

```bash
flock $AUDIT_ROOT/mac.lock python3 tools/ingest/sweep.py results.jsonl     # resumable; edit MODELS first
```

## Run times we saw

| What | Model | Time |
|---|---|---|
| One reviewer cell (rig median, all cells) | `qwen4-512` | 2.3-3.0 min; p90 about 12 min |
| Seeded set, 75 cells | `qwen4-512` | 336 min, mostly one cell at a time |
| Seeded set, 75 cells, 4 workers, `TIMEOUT_SCALE=2` | `qwen3.8-flash-next` | 8 h; median 21.8 min per cell |
| Real rounds, 59 cells | `qwen3.8-flash-next` | median 13.3 min per cell |
| Seeded set, 4 workers | `mistral-5-nano` | 14 h |
| Gate, 19 cells | `qwen4-full` | about 2 h; 5-27 min per review |
| Gate, 19 cells | `qwen3.8-flash-next-8bit` | about 2 h 15; several reviews 45-73 min |
| Pilot, 10 cells, `TIMEOUT_SCALE=3` | `deepseek-v4.1-flash-1214` | median 90 min; 9 of 10 timed out |
| Seeded set, cloud | `gpt-6.2-sol` | median 0.4 min per cell; about $7.55 for 87 attempts |
| Combined reviewer, 1 stream | `qwen4-4bit` | 4.1-33.2 min per cell |
| Author runs | `qwen4-512` | resolve-issue 11.9-23.5 min; fix-tests 5.6-15.6; conflicts 4.1-15.8; implement-blockers 13.4 and 42.8 |
| Merge decision (md2c) | `qwen4-512` | median about 3.4 min, max 58.4 min |
| Split replay, 27 rounds, parallel 2 | `qwen4-4bit` | 81.5 min wall, 213 min summed request time, 90 calls |
| Cloud reviewers in CI (reference) | `gpt-6.2-sol`, `gpt-6.1-terra` | p50 0.4-1.0 min, p90 0.6-7.4 min |

Rig medians include failed and timed-out cells. The `qwen4-512` and `qwen3.8` medians are not a like-for-like
comparison: one ran mostly serially, the other with 4 workers.

## Pitfalls we hit

1. **Two models on the host at once.** A standalone worker with `MAC_SHARED=1` overlapped a queue step of
   another model for 30 minutes. All timing data of that window is void. Rule: `MAC_SHARED=1` only inside
   one queue step.
2. **Never restart a queue with the running step still listed.** The restarted copy started the same cells
   again: 19 duplicate cells. To change a queue, kill the parent script (the child batch keeps its lock and
   finishes), edit the queue, and restart it without the running step.
3. **A model swap on the server during a run** broke 2 cells mid-stream. Discard such cells and rerun them.
4. **Timeouts count as failures.** A timed-out cell with no review is a lost review: it detects nothing.
   Do not drop it from the denominator. A `timeout-with-summary` review is judged as written.
5. **The validator read the wrong packet folder for gate verdicts.** The audit's `validate_verdict.py` read
   only `judge/packets/`, so it checked gate verdicts as rubric 1. The copy here also looks in the
   `packets/` folder next to the verdict folder.
6. **Record prompt size.** Report `max_prompt_tokens` and compactions with every result. The local Codex
   config used a context window of 327,680 tokens and auto-compaction at 100,000. Do not lower the
   compaction limit: each compaction costs two cold prompt reads.
7. **Always name `--sources`** in `build_packets.py`, or it packs every finished model.
8. **Lock the keys while judges run** (`chmod 000`) and unlock them only for scoring. Judges run as the same
   OS user, so this lock is all the protection there is.
9. **Gateway behaviour to check first** (all seen in the audit):
   - A `reasoning` object on `/v1/responses` returned HTTP 500. The Codex settings above avoid it.
   - Streaming `/v1/responses` merged parallel tool calls into one `function_call` with joined JSON
     arguments. `logproxy.py` splits them again.
   - A `function_call` with non-JSON arguments in the history returned HTTP 500. `logproxy.py` sanitizes
     these.
   - `cached_tokens` was never filled, so `cached=0` is a reporting gap, not proof of a cache miss.
   - A health endpoint that probes every model loads every model. Use `GET /v1/models` for liveness.
10. **Prompt drift.** The rigs pin one snapshot. When the pipeline prompts change, rerun the baselines on
    the new snapshot before you compare a new model with them. Our audit numbers describe the `019fd84e`
    prompts. 18 later prompt commits were not re-measured.
11. **Truth drifts with the bar.** When the blocking bar changes, re-label the truth set. Our old corpus
    lost 15 of 21 "confirmed blockers" that way.
12. **Labeller context.** An agent's session context can list recent commit titles that hint at a later
    fix. Tell labellers to ignore them.
13. **Author-scorer false positive.** The rule against changing `core.hooksPath` fired on
    `git config core.hooksPath` with no value, which only reads the setting. Read every `forbidden:` reason
    before you count it.
14. **Live pipeline test.** A PR's automatic review runs the workflow of `main` (`workflow_run`), so a branch
    that changes the workflow does not test itself. Test it with `workflow_dispatch` from the branch.

## Changes in the copies

The scripts in `tools/` are copies of the audit's scripts. These are the changes:

- Every gateway address, repository name, CI image name, user name and absolute path became an environment
  variable or a relative path (see the table above). No default gateway address is built in.
- The Codex provider is named `gateway` (it was named after the gateway product). Comments that named the
  gateway product now describe its behaviour.
- Real-round ids became `round-01`..`round-12` in `gate/gate.sh`, `judge/gate/build.py`,
  `judge/gate/key.json`, `split-md/build_rounds.py` and `split-md/replay.py`.
- `seeded/key.json` holds mechanism descriptions in place of the original labeller notes.
- `authors-rig/rig.py` reads its task list from `tasks.config.json`. The audit had the PR numbers in the
  code. We checked the change: with the audit's values in that file, `rig.py tasks` prints the same 65
  tasks as the original.
- `judge/validate_verdict.py` finds gate packets (pitfall 5).
- New files:
  - `judge/score_gate.py`: the audit scored the gate by hand. This script reproduces that table.
  - `judge/prompts/judge-rubric2.txt`.
  - `authors-rig/snapshot-pipeline.sh` and `authors-rig/tasks.config.example.json`.
  - `queue.sh`, from the audit's queue driver.
- Not copied: the scripted reviewer rig (a retired shape), the cost scripts (they read a private usage
  index), the corpus builders (they read private PR data), and the run outputs.
