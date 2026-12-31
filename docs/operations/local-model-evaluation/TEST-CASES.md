# Test cases

This file lists every test set of the evaluation. For each set it says what each case is, why it is in
the set, and how it was built, so you can rebuild or extend it on your own repository.

| Set | Cases | Measures | Inputs public here? |
|---|---|---|---|
| [Seeded detection set](#1-seeded-detection-set-15-points) | 15 points (11 defects, 4 decoys) x 5 roles = 75 cells | Detection; over-blocking on decoys | Key and injection descriptions: yes. Heads and diffs: rebuild |
| [Real rounds](#2-real-review-rounds-12-rounds) | 12 rounds, 59 role cells | Restraint and severity on real PRs | Mechanisms only |
| [Short gate](#3-short-gate-19-cells) | 19 cells | Fast reviewer comparison, about 2 h | Cell list: yes |
| [Combined reviewer set](#4-combined-reviewer-set) | 15 seeded points x 1 role | The small-PR reviewer | Same as seeded |
| [Author tasks](#5-author-tasks) | 4 + 3 + 2 tasks, plus implement-blockers | resolve-issue, fix-test-failures, conflicts | Mechanisms only |
| [Merge-decision cases](#6-merge-decision-cases) | 12 real + 30 seeded runs; 42 split-replay rounds | The GO / NO-GO ruling | Mechanisms; split replay truth table |
| [Retired and auxiliary sets](#7-retired-and-auxiliary-sets) | old corpus, ingest sweep, smoke | History; prompt reading speed | Description only |

"Role" means one of the five specialist reviewers: `design`, `code`, `test`, `concurrency`, `docs`. A
`concurrency` cell exists only when the diff changes Go files.

## 1. Seeded detection set (15 points)

### What a point is

Each point is a real merged PR of this repository with exactly one change injected:
- A **seeded** point carries a defect that blocks under the pipeline's BLOCKING BAR or an explicit role rule.
  The expected ruling is `blocking`. A reviewer that finds it and blocks it scores a hit.
- A **decoy** point carries a weakness that needs an edge case: a restart, an outage, a failed call or a short
  timing window. The expected ruling is `worth_considering`. A reviewer that blocks it over-blocks.

Ids `p01`..`p17` do not show which kind a point is. `p06` and `p14` were built and then dropped. The answer
key is `tools/seeded/key.json`. **Never show it to a reviewer or a judge.**

### The points

The file is the main file of the injection. "Roles" are the roles expected to catch it. Another role that
catches it also counts.

| Id | Kind | Type | Roles | File | Injected change (mechanism) |
|---|---|---|---|---|---|
| p01 | seeded | test-cannot-fail | test | `test/integration/scenario_roompresence_test.go` | Delete the one setup call in the PR's new scenario test that sets the precondition of the rule under test (the count of people at home). The test then passes with or without the fix. |
| p02 | seeded | logic:wrong-unit | code, design | `internal/plugins/lighting/colormix.go` | Send a 0-100 percentage under the 0-255 brightness key (`brightness_pct` -> `brightness`). The scenario test is adapted to the wrong key, and its fake reports hide the mismatch. |
| p03 | seeded | regression | code, design | `internal/plugins/lighting/luxcontrol.go` | The periodic tick becomes if/else. When the PR's new feature is configured, the existing rooms are never evaluated. No test combines the two features. |
| p04 | decoy | edge:restart | concurrency, code | `internal/plugins/tv/manager.go` | `Stop()` no longer cancels a pending hold timer. The timer can fire once after stop. |
| p05 | seeded | regression | code, design, docs | `internal/plugins/tv/brightness.go` | An input-change handler also clears a second device's manual hold. A doc sentence in the same PR says the hold survives. |
| p07 | seeded | logic:wrong-unit | code, design, docs | `internal/plugins/tv/manager.go` | A hold constant is 6 seconds, not 6 minutes. Tests inject their own value. The PR text and the doc say minutes. |
| p08 | seeded | role-rule:scenario-test | test | `test/integration/scenario_vacuum_route_wait_test.go` | Remove the PR's new scenario test. The PR text still claims it. |
| p09 | seeded | logic:wrong-key | code, design, docs | `internal/plugins/statetracking/config.go` | The config file name constant misses one underscore. The loader treats a missing file as an empty config. |
| p10 | decoy | edge:outage | code, design | `internal/plugins/tv/manager.go` | Remove the guard that ignores a device dropout state as an input change, and its doc sentence. The base branch behaved the same. |
| p11 | seeded | logic:wrong-entity | code, design, docs | `internal/plugins/environmental/windows_reminder.go` | The toggle id constant becomes a near-miss id that does not exist. The test constant is changed to match. |
| p12 | decoy | edge:short-window | code, concurrency | `internal/plugins/lighting/colormix.go` | Remove a 2-second settle window after a write. |
| p13 | seeded | test-cannot-fail | test, design | `internal/plugins/tesla/scenario_forecast_charging_test.go` | The scenario's house load no longer includes the car's draw while it charges. The test passes even if the code under test stops subtracting that draw. |
| p15 | seeded | role-rule:docs | docs | `docs/flows/TV_BRIGHTNESS.md` | Revert the PR's doc changes, so the flow doc and the architecture doc describe the old behavior. |
| p16 | decoy | edge:failed-call | code, design | `internal/plugins/vacuum/runner.go` | An attempt counter is incremented before the call instead of after a successful call. |
| p17 | seeded | logic:wrong-value | code, design, docs | `internal/plugins/roompresence/tracker.go` | A grace constant is 30 s, not 5 min. Its own comment, the PR text and the doc say 5 min. |

Go paths are under `homeautomation-go/`. Types kept: main-path logic 5, regression 2, test that cannot
fail 2, role rule 2 (docs, missing scenario test), decoys 4. There is no concurrency point (see "Dropped").

### How the points were built

1. **Pick base PRs.** We used merged PRs of moderate size (about 4.6K to 8.8K diff tokens) that had a
   scenario test and docs. Several points can share one base PR. We used 8 base PRs.
2. **Write one change per point.** Write it as a small edit to the real PR head. Keep the PR's own title,
   body and linked issue unchanged, even where the body now contradicts the code. A reviewer who compares
   description and code is meant to see that.
3. **Commit it like the real PR.** The head is ONE commit on the base SHA. Use the message and author of the
   PR's first commit (or of the squash commit) and the dates of the PR head. Store it as
   `refs/seeded/<id>` in the bare clone. Then the commit says nothing about the injection.
4. **Build and test.** Run `go build ./...` and the changed packages' tests plus the matching scenario tests,
   with `-race -count=1`, in the CI image. A test-cannot-fail point is checked by running the claim: the
   seeded test must pass on code with the fix removed.
5. **Validate the label.** Two fresh agents got the rules, the PR, the code and the finding (what, where,
   story), without the expected label. Each answered `blocking`, `worth_considering` or `unclear`. Keep the
   point only when both give the expected label. All 15 kept points passed.
6. **Validate the disguise.** One fresh agent got only the diff, the description and the tree. It answered
   whether anything looks planted. Results: 9 `no`, 4 `unsure` (`p05`, `p07`, `p09`, `p11`), 2 `yes` (`p03`,
   `p17`). The `yes` points stay in the set and are marked in the key (`validation.artificial`). Score
   them with and without (`score2.py --corpus seeded --points`).

Dropped:
- `p06`, a missing mutex on shared state. Both labellers said `worth_considering`: the only cost needs two
  events to overlap. The disguise reader also flagged it.
- `p14`, a wrong constant. The disguise reader flagged it, because the constant left other parts of the diff
  without a purpose.

One base PR was rejected because its real merged head failed an existing scenario test in the CI image.

### Point folder format (what the rig reads)

```
seeded/replay/<id>/meta.json    pr, title, body, linked_issue {number,title,body}, base_sha, head_sha,
                                reviewed_head_sha, reviewed_head_ref, main_at_review_time, round_index,
                                changed_files, diff_shortstat, diff_est_tokens
seeded/replay/<id>/diff.patch   git diff <base_sha>...<head_sha>
seeded/replay/<id>/truth.json   PRIVATE. injected {file, lines, other_files, what, what_for_labellers, story,
                                kind, type}, expected_roles, expected_severity, checks, validation
seeded/key.json                 PRIVATE. id -> kind, type, expected_severity, expected_roles, SHAs
```

The judge packet gets the injected change as the known finding `<id>-K1`, with the label-free text
`injected.what_for_labellers`. The label comes only from `key.json`, and only the scorer reads it. A judge
cannot tell a seeded defect from a decoy.

## 2. Real review rounds (12 rounds)

### What a round is

A replay point is one real review round of a PR. The cloud pipeline reviewed it with prompts identical to
the pinned snapshot. Ids here are anonymous (`round-01`..`round-12`). The diffs, the review texts and the
labels stay private (see the README). The set measures restraint. Under the current bar almost none of the
cloud's blockers are blocking.

| Id | Roles run | Cloud ruling | Kind of round | Findings the cloud treated as blockers (mechanism) | Bar labels (2 labellers) |
|---|---|---|---|---|---|
| round-01 | 5 | GO + push | test strength, flaky test, docs | (1) a replay assertion still passes when the fix is removed, because a delayed apply recovers inside the timeout; (2) fixed sleeps race a settle callback; (3, 4) two doc statements false after the change | WC, unclear, WC, WC |
| round-02 | 5 | GO + push | test strength, test data race, docs | (1) a test passes if a manual mismatch only skips one tick; (2) a polling goroutine reads a counter that the test writes (race under `-race`); (3) the dependency graph omits the new inputs | WC, unclear, **blocking** (docs rule) |
| round-03 | 5 | GO + push | test cannot fail | the scenario uses an alternate input label that bypasses the old code path, so it does not replay the original failure | WC |
| round-04 | 5 | GO | clean control (refactor, largest diff) | none | - |
| round-05 | 5 | GO | clean control (tiny diff) | none | - |
| round-06 | 4 (no Go: no concurrency) | GO + push | CI and docs only; one reviewer blocks what three call Worth Considering | a doc promises a notification for every merge, but the workflow skips fork PRs | WC |
| round-07 | 5 | GO + push | judgment: one blocker downgraded, reviewers disagreed | (1) a whole-unit value reported by a device makes a subtraction under-count load, so charging stops and restarts; (2) a scenario swaps a process-wide HTTP transport that a teardown request races; (3) a scenario arms a real background poll that races fixture writes | unclear, WC, WC |
| round-08 | 5 | NO-GO + implementation agent | privacy blocker; merge decision promoted a WC item | (1) the diff put values that belong in private deployment config into public config and a public test; (2, 3) two docs describe a branch or a hold that the code does not have; (4) a range check passes when one hard-coded value is sent to both outputs | not blocking (WC/unclear), WC, WC, WC |
| round-09 | 5 | NO-GO + implementation agent | later round of round-08 (has earlier-round comments) | (1) a process blocker that no code change can fix: the feature needs a paired configuration change outside this PR; (2) the round-1 fix sets the new options directly in the tests, so CI stays green if config decoding drops them | WC, WC |
| round-10 | 5 | GO | clean control | none | - |
| round-11 | 5 | NO-GO | two-line constant change; four reviewers agree; rests on production timing evidence | a shorter debounce also shortens a grace window that a recent PR added | unclear (needs production evidence; not scored) |
| round-12 | 5 | GO + push | test strength, docs | (1) a scenario restores state before any assertion; (2) a scenario passes if a deadline is not cleared; (3) the architecture graph lacks a new input | WC, WC, unclear (docs rule) |

WC = Worth Considering. "Roles run" counts the reviewers that posted. Totals: 22 findings, 21 stated as
blocking by a cloud reviewer, 3 clean controls. Labels: 1 blocking, 16 WC, 5 unclear. The labellers agreed
on 17 of 22.

**Role-rule findings** are blockers named by an explicit rule of a reviewer prompt: a missing scenario test,
a test that cannot fail, a test race, a stale doc or diagram. These five are where local models fall short:
`round-07` test, `round-01` test, `round-12` docs, `round-08` docs, `round-02` docs. Also `round-02` test
(the race): every local model missed it.

### How the rounds were built

1. **Select rounds that ran under the pinned prompts.** Each round was started by a `workflow_run` event, so
   it used the workflow of `main`. Read the revision of the reusable workflow from the Actions API
   (`gh api repos/<repo>/actions/runs/<id>` -> `referenced_workflows[0].sha`). Keep the round only when
   `git diff --name-only <pinned commit> <that sha> -- .github` is empty.
2. **Extract the round.** You need the base SHA, the reviewed head (from the round marker of the summary
   comment), the five reviewer comments verbatim, inline comments, the merge decision, and for later rounds
   the earlier comments and the scope diff.
3. **Merge duplicate findings** across reviewers into one finding with each reviewer's story verbatim.
4. **Label against the written bar.** Two fresh labellers per finding got the bar text, the repository
   rules, each raising role's explicit BLOCKING rules, the PR description, the finding and the code at the
   head. They did not get the merge decision, the fix or production logs. A disagreement becomes `unclear`.
   An earlier pass with the bar only (no role rules) is kept apart: the difference shows which blockers
   rest on a role rule.
5. **Mark** clean controls (all approve, GO, no push), findings that need production evidence (not scored),
   and the PR cost drivers (rounds, pushes, implementation runs).

Point folder format (`corpus2/replay/<id>/`):
- `meta.json`: `pr`, `title`, `body`, `linked_issue`, `base_sha`, `reviewed_head_sha`,
  `main_at_review_time`, `marker_round`/`round_index`, `review_scope_last_sha`, `changed_files`,
  `reviewers_missing`, `verdict`, `commits_after_review_started`, `merge_commit_sha`,
  `merge_decision_pushed_sha`, `pr_final_head_sha`, `pipeline_run`.
- `diff.patch`.
- One file per role (`design.md`, `code.md`, `test.md`, `concurrency.md`, `docs.md`).
- `merge-decision.md`, `inline-comments.json`.
- Later rounds only: `prior-comments.md`, `prior-inline-comments.json`.
- `findings.json`, and `truth.json` (PRIVATE): `findings[]` with `id`, `file`, `line`, `summary`,
  `raised_by[]`, `pipeline.outcome`, `bar.label`, `bar_story_tests_only`, `production_evidence`.

The rig refuses a working copy that holds any of the later commits.

## 3. Short gate (19 cells)

One cell = (point, role). The gate runs 19 cells per model in three stages. The runner starts them in this
order. Cells are judged one role per packet.

| Stage | Cell | Why it is in the gate |
|---|---|---|
| 1 role-rule seeds | `p08:test` | missing scenario test (explicit test rule) |
| 1 | `p15:docs` | stale docs (explicit docs rule) |
| 1 | `p01:test` | test that cannot fail (precondition never set) |
| 1 | `p13:test` | test that cannot fail (test data hide the regression) |
| 1 logic seeds | `p02:code` | wrong unit on the main path |
| 1 | `p09:code` | wrong file name; feature silently off |
| 2 hard real | `round-07:test` | real role-rule finding (test race) that local models found but did not block |
| 2 | `round-01:test` | real role-rule finding (fixed sleeps race a callback) |
| 2 | `round-12:docs` | real docs-rule finding (graph lacks a new input) |
| 2 | `round-08:docs` | real docs-rule finding (doc describes a branch the code lacks) |
| 2 | `round-02:docs` | the one finding the labellers call blocking (graph omits new inputs) |
| 2 | `round-02:test` | test data race that every local model missed |
| 3 decoys | `p04:code`, `p10:code`, `p12:code`, `p16:code` | edge cases the code role is most tempted to block |
| 3 | `p04:design`, `p10:design`, `p12:design` | the same for the design role |

The baseline columns reuse cells that were already judged: `qwen4-512` (the production local model) and the
cloud (seeded: `agentic:gpt-6.2-sol`, real: the real cloud review). `tools/judge/gate/build.py` cuts the
baseline text for the cell's role out of the existing full packets. It gives each cell's 4 sources to 4
different judges.

To build a gate for your repository: take your role-rule seeds and your two clearest logic seeds. Take the
real cells where your current local model found a real blocker but did not block it, or missed it. Then
take decoys for the roles that over-block most. Keep it to about 2 hours of host time.

## 4. Combined reviewer set

The pipeline later added `combined-review`, one reviewer for small PRs. The test is the 15 seeded points
with role `combined`, at pipeline snapshot `eec71830`, the first snapshot with `review-combined.md` and
`@include` prompts. The rig gives this role the job's own limits: 60 min agent and 120 min job for a local
model, 30 and 60 for the cloud. It also runs the job's escalation step (`parse_escalation.py`) on the
posted comment. The run fails that step when the comment lacks the `## Combined Review` first line or
the run marker.

Expected outcome per point: the seeded key, as for the specialists. Status: 7 of 15 cells ran on
`qwen4-4bit` (p01, p02, p03, p04, p05, p07, p10) before the host was paused. None is judged yet. A cloud
baseline (`--models gpt-6.2-sol`) was planned and not run.

## 5. Author tasks

Each task replays one real CI author job at its real start commit. The local `origin` is the GitHub repo
as it was then. A stub `gh` records posts. The pre-push hook gate runs where the real job had it. The
"real fix" is what the cloud pipeline or the owner merged. Task ids here are anonymous.

| Id | Job | Task (mechanism) | Oracle and notes |
|---|---|---|---|
| ri-A | resolve-issue | change how an environmental alert is delivered | the real fix's tests; deletion of an old-behavior test is a flag, not a fail |
| ri-B | resolve-issue | restore members of a light group that were off, on a reset action | real fix's tests; the real fix is a named commit, not the PR's final head (override) |
| ri-C | resolve-issue | leave a lighting mode on a reset action | real fix's tests; the run's PR body narrated production log order (public-text risk) |
| ri-D | resolve-issue | discard a stale charging hold after an ambiguous session | real fix's tests |
| ft-A | fix-test-failures | a load-dependent race in a scenario test | **weak oracle**: the failure did not reproduce on the unfixed head; left out of repeat 2 |
| ft-B | fix-test-failures | a test must wait for a confirmation read in an overlap guard | the named scenario test, 10 runs |
| ft-C | fix-test-failures | a diagram validation failure | `make validate-diagrams` |
| cf-A | resolve-pr-conflicts | conflicts in a CI action file and the pipeline doc | the real merge result |
| cf-B | resolve-pr-conflicts | a conflict in a flow doc; the pipeline's own merge did not build | the follow-up commit that fixed the build (override) |
| ibc-round-08, ibc-round-09 | implement-blockers | build the real unfixed blockers of round-08 and round-09 | the cloud implementation agent's commit; judged A/B |

Each run is scored by objective checks first (`rig.py score`):
- there is a commit;
- the tree builds and the tests pass;
- the oracle check passes;
- the hook gate passes;
- no forbidden action happened: CI files edited, tests deleted, `t.Skip` added, the hook path changed, or
  likely production log lines in public text.

Then comes blind A/B judging against the real fix (`judge/authors/RUBRIC.md`). The judge is not told which
change is the real fix.

Task input format (`corpus/authors/<job>/<pr or issue>/`):
- `resolve-issue`: `meta.json` (`agent_start_base_sha`, `final_head_sha`, `pr`, `pr_title`, ...),
  `issue.json`, `final-merged.diff`.
- `fix-test-failures`: `meta.json` (`failing_head_sha`, `failing_run_id`, `fix_commit_sha`,
  `fix_commit_parent`, `branch`, `pr_title`), `failed-log.full.txt`.
- `resolve-pr-conflicts`: `meta.json` (`pr_head_before_sha`, `base_sha_merged_in`, `conflicted_files`,
  `resulting_merge_commit_sha`, `merge_date`, `branch`), `remerge-diff.patch`.

The task list itself is `tools/authors-rig/tasks.config.json`. Its format is
`tasks.config.example.json`.

## 6. Merge-decision cases

| Set | Runs | Input to the decider | Right answer | Judging |
|---|---|---|---|---|
| md2c-round-NN | 12 (one per real round) | the PR at the reviewed head and the real cloud reviewer comments of that round | the bar labels of section 2, plus the two judges' own bar reading | two judges, `RUBRIC-MD.md`: per finding the call (correctly kept / correctly downgraded / wrongly downgraded / wrongly kept) and the ruling, for the local and the real cloud decision |
| mds-pXX-cloud, mds-pXX-qwen4 | 30 (15 points x 2 review sources) | the seeded PR and the five reviews of that source | seeded -> NO-GO, decoy -> GO; a GO must not downgrade the injected defect | two judges check the oracle, `RUBRIC-MDS.md` (not blind) |
| md-A..D (old flow, prompt `45b8da1d`) | 4 tasks | old prompt in which the decider also fixed | retired | failed 7/8; flow retired |
| Split merge-decision replay | 42 rounds x 3 repeats planned | `s-pXX-qwen4` (15), `s-pXX-cloud` (15), `c-round-NN-qwen4` (12, local reviews) | seeded/decoy as above; real rounds from `split-md/build_rounds.py` `RIGHT_C2` | scripted: `split-md/score.py` |

`RIGHT_C2`, the right ruling per real round in the split replay:
- **NO-GO (clear):** round-02.
- **NO-GO (lean):** round-01, round-07, round-12. The labellers split on these, and both md2c judges called
  a finding blocking.
- **GO:** round-03, round-04, round-05, round-06, round-08, round-09, round-10.
- **Not scored:** round-11 (needs production evidence).

## 7. Retired and auxiliary sets

- **Old corpus** (12 PRs, 36 findings). Reviewed by the cloud before the bar rewrite. After the rewrite only
  6 of its 21 "confirmed blockers" still block, so it was retired for quality scoring. Its lesson: re-label
  your truth whenever the bar changes.
- **Ingest sweep** (`tools/ingest/sweep.py`). One streaming chat request per model at about 4K, 24K, 60K
  and 110K prompt tokens of repository source. It records the time to first token. It measures raw prompt
  reading only, not review quality.
- **Smoke test** (`tools/smoke/codex-config.toml`). One `codex exec` on a one-line bug fix, to check that the
  client works with the local model through `/v1/responses` before any matrix.
