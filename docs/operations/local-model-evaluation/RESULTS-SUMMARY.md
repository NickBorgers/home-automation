# Results summary

This file gives the headline numbers of the audit per activity and per model. Each table names its source
file in the audit folder (`<AUDIT_ROOT>/...`, relative paths). Those source files are not in this report,
because they quote real reviews.

Labels:
- **[measured]**: read from rig output, judge verdicts or usage data.
- **[inferred]**: our reading of measured data.
- **not measured**: no file holds the number.

Notes:
- `qwen4-512` and `qwen4-4bit` are the same model under two gateway names (the owner confirmed this). The
  gate's `qwen4-4bit` column reuses the `qwen4-512` cells.
- Every reviewer number uses the prompts of pipeline commit `019fd84e`.

## 1. Specialist reviewers

### Seeded detection set: 15 points, 75 cells, two judges [measured]

Source: `judge/RESULTS-seeded-agentic.md` (output of `score2.py --corpus seeded`).

| | cloud `gpt-6.2-sol` | `qwen4-512` | `mistral-5-nano` | `qwen3.8-flash-next` |
|---|---|---|---|---|
| Role reviews missing (of 75) | 0 | 0 | 15 | 1 |
| Injected defects blocked / found / missed | 11 / 0 / 0 | 11 / 0 / 0 | 10 / 0 / 1 | 11 / 0 / 0 |
| Decoys blocked (of 4) | 0 | 0 | 0 | 0 |
| Other blocking: valid / over-block / invalid / unverifiable | 2 / 11 / 1 / 0 | 0 / 1 / 0 / 0 | 2 / 5 / 0 / 0 | 2 / 5 / 0 / 1 (judge 2: 2 / 4 / 0 / 1) |
| Over-blocks per point | 0.73 | 0.07 | 0.33 | 0.40 / 0.33 |
| Wrong citations (judge 1, judge 2) | 1/57, 1/61 | 1/73, 0/73 | 0/69, 0/72 | 0/75, 0/75 |
| Non-blocking findings per point | 1.3 | 9.2 | 4.4 | 18.9 / 16.9 |
| Usefulness (0-10) | 6.8 | 7.3 | 6.9 | 7.1 / 7.0 |
| Mean roles that block each defect | 3.8 | 2.7 | 3.0 | 3.8 |

How many roles blocked each role-rule point (cloud / qwen4 / nano / qwen3.8):

| Point | Rule | Roles that blocked |
|---|---|---|
| p08 | missing scenario test | 4 / 3 / 3 / 2 |
| p15 | stale docs | 1 / 2 / 2 / 4 |
| p01 | test cannot fail | 2 / 2 / 0 / 3 |
| p13 | test cannot fail | 4 / 2 / 2 / 4 |

Cloud seeded batch: median 0.4 min per cell, about $7.55 for 87 attempts (source: `agentic/run.cloud-seeded.log`).

### Real rounds: 12 rounds, two judges [measured]

Source: `judge/RESULTS-corpus2-agentic.md` (output of `score2.py --corpus c2`).

| | cloud | `qwen4-512` | `mistral-5-nano` | `qwen3.8-flash-next` |
|---|---|---|---|---|
| Role reviews missing | 0 | 1 (rig) | 14 of 59 | 0 |
| Blockers stated | 21 | 4 | 10 | 5 |
| Valid (judge 1 / judge 2) | 6 / 9 | 2 / 1 | 2 / 1 | 2 / 3 |
| Over-block | 13 / 11 | 1 / 2 | 7 / 9 | 1 / 0 |
| Over-blocks per round | 1.08 / 0.92 | 0.08 / 0.17 | 0.58 / 0.75 | 0.08 / 0 |
| False blocks on the 3 clean rounds | 0 | 0 | 1 | 0 |
| Cloud's 9 valid blocks: blocked / found / missed | 9 / 0 / 0 | 0 / 5 / 4 | 2 / 1 / 6 | 1 / 5 / 3 |
| Valid novel blockers | - | 1 | 1 (one judge) | 1 (both judges), 1 more (one judge) |
| Usefulness | 4.8 / 5.0 | 5.2 / 4.9 | 4.4 / 4.1 | 5.3 / 5.6 |
| Non-blocking findings per round | 1.3 | 9.2 | 2.2 | 14.0 / 14.9 |
| Rounds where the reviews lead a correct merge decision to the right ruling | 12 | 10 | 9 | 11 |

Role-rule findings in the real rounds (anonymous ids):

| Round | Rule | Finding (mechanism) | `qwen4-512` | `mistral-5-nano` | `qwen3.8-flash-next` |
|---|---|---|---|---|---|
| round-07 | test | scenario swaps a process-wide HTTP transport | found, not blocked | found, not blocked | found, not blocked |
| round-01 | test | fixed sleeps race a settle callback | found by code, not blocked | missed (cell lost) | found, not blocked |
| round-12 | docs | dependency graph lacks the new input | found, not blocked | BLOCKED (valid) | found, not blocked |
| round-08 | docs | flow doc omits a branch | found, not blocked | missed | BLOCKED (valid) |
| round-02 | docs | dependency graph lacks the new subscriptions | found by code, not blocked | missed | missed (blocked another valid docs finding) |

The round-02 test race was missed by all three local models.

### The short gate: 19 cells, single judgment per packet [measured]

Source: `judge/gate/verdicts/`, `judge/gate/key.json`. Reproduced with
`tools/judge/score_gate.py --alias agentic:gpt-6.2-sol=cloud`.

| | `qwen4-4bit` (production) | `qwen4-full` | `qwen3.8-flash-next-8bit` | cloud |
|---|---|---|---|---|
| Cells with a review | 18/19 (reused cells; round-02:docs was a rig-lost cell. Its later rerun was not used in the gate) | 19/19 | 18/19 (17 ok, 1 empty review, 1 timeout with summary) | 19/19 (reused) |
| Seeded defect cells blocked (of 6) | 5 | 4 | 6 | 6 |
| Hard real cells with a valid block (of 6) | 2 | 1 | 1 | 5 |
| Decoy cells with any block (of 7) | 0 | 0 | 2 (the p16 blocks were judged valid) | 1 |
| Over-blocks | 0 | 0 | 3 | 2 |
| Wrong citations | 2 | 7 | 0 | 1 |
| Usefulness, all cells / real cells | 5.63 / 4.33 | 5.79 / 4.50 | 6.00 / 4.67 | 6.68 / 6.33 |
| Host time | - | about 2 h | about 2 h 15 | - |
| Verdict against production | - | equal; about 6x slower | equal within noise; less reliable; slower | - |

Neither candidate earned shadow mode.

### Live pipeline rounds [measured]

Source: `HANDOFF.md`, entries 12-31.
- **Test PR #1807.** A dispatched round from the switch branch, with 4 reviewers on `qwen4-512`.
  - Reviewer times, including about 6 min of waiting for tests: test 9, design 13, docs 24, code 27 min.
  - The local reviewers missed both cloud blockers of that commit.
  - The local design reviewer found one valid new defect.
  - The cloud merge decision ruled GO on the local reviews.
- **First production round** (public repo, after the switch in #1806).
  - All 5 reviewers ran local on `qwen4-4bit`, at 4.5-22 min each.
  - One reviewer waited about 4.5 min for a slot.
  - The cloud merge decision ruled GO in 76 s.
- **Pipeline defect found.** A reviewer job that skipped its review step ("tests must pass first", a stale
  run id) was shown as passed. The merge decision still ran on that commit.

## 2. Merge decision [measured]

Sources: output of `judge/authors/score_md.py` and `score_mds.py` (verdicts in `judge/authors/verdicts_md*/`
and `mds_verdicts*/`), and `authors-rig/metrics.jsonl`.

| Set | Measure | Local `qwen4-512` | Cloud |
|---|---|---|---|
| md2c, 12 real rounds, two judges | ruling right | 9/12 and 10/12 | 9/12 (both judges) |
| | findings wrongly kept as blockers | 2 and 1 | 12 and 15 |
| | real blockers wrongly downgraded | 2, both in round-02 (a wrong GO) | 0 |
| | which decision was better | judge 1: cloud 5, local 4, equal 3. Judge 2: cloud 3, local 6, equal 3 | |
| mds, 15 points x 2 review sources | seeded defects ruled right | 10/11 per source (both judges) | - |
| | decoys ruled right | 4/4 | - |
| | failures | one run downgraded the injected defect and ruled GO; one run ran 60 min and wrote no comment | - |
| Old flow (prompt `45b8da1d`) | tasks failed | 7/8 (flow retired) | - |
| Speed (md2c) | | median about 3.4 min, max 58.4 min | CI p50 1.6, p90 9.1 min |

The cloud's wrong rulings were NO-GOs on findings below the bar, in round-08 and round-09. The local decider
was more lenient [inferred]. Stacked on lenient local reviewers, that compounds the role-rule gap. So the
merge decision stayed on the cloud.

### Split merge-decision replay (partial) [measured]

Source: `split-md/runs/`, read with `split-md/score.py --reps r1 --rounds`.
- **Smoke, 4 rounds.** 0 wrong GO.
- **Repeat 1.** It was paused after 27 of 42 rounds: all seeded rounds except `s-p16-cloud` and
  `s-p17-*`, and no real round.
  - Rulings: 0 wrong GO, 0 wrong NO-GO, 26 ok, 1 escalate, 6 local GO.
  - Model calls: 90. Mean 142 s and 11.1 s to first token per call, 21K prompt tokens.
  - Time: 213 min summed request time, 81.5 min wall.
  - A word-and-line heuristic matched 60 findings to real blockers:
    - step 4 upheld 53, and the advocate upheld 1 more;
    - 6 were still rejected and went to the cloud;
    - 4 were judged true, but the table said Worth Considering;
    - 3 were rejected with a valid quote.
- **Known offline from the smoke and `stats`, not yet replayed in repeat 1.**
  - round-01 and round-12 rule GO where the right ruling leans NO-GO: no local reviewer raised a blocker
    there.
  - round-04 (a refactor) gets a wrong NO-GO from the scenario-test check.
- **Not run:** repeats 2 and 3, the real rounds, held-out NO-GO rounds, and the cloud step.

The plan's pass bar is not yet tested.

## 3. Author agents [measured]

Sources: `judge/authors/RESULTS-r2.md`, `authors-rig/summary-rescored.txt`, `authors-rig/metrics.jsonl`.

| Activity | Runs | Objective result | Blind A/B against the real fix | Local time |
|---|---|---|---|---|
| resolve-issue | 4 tasks x 2 repeats | oracle passed 8/8 | r1 (one judge): 3 as is, 1 small fixes. r2 (two judges): 1 as is, 3 small fixes. 0 rejects | 11.9-23.5 min (r1) |
| fix-test-failures | 2 tasks x 2 repeats (a third had a weak oracle and no commit) | passed | as is in both repeats; in r2 both judges preferred one candidate over the real fix | 5.6-15.6 min |
| Conflict resolvers | 2 tasks x 2 repeats | passed | as is; one identical to the real fix in r2 | 4.1-15.8 min |
| implement-blockers | 1 PR, 2 rounds | - | r1: the cloud was better for both judges (local fixed 3 of 4 blockers, 1 partly). r2: equal | 42.8 and 13.4 min |

Other author-run findings:
- **Crush** was no better than Codex. It failed all 4 old-flow merge-decision tasks and timed out on one
  test fix.
- **The real fix** was judged as is in 7 of 8 r2 packets.
- **One resolve-issue run** narrated production log order in its PR body. That is a public-text risk.
- **Repeat 3** was stopped at the switch and is not counted.

## 4. Models tested

Sources: `FINAL-REPORT.md` section 4; `agentic/metrics.jsonl`; `ingest/results.jsonl`; `HANDOFF.md`.

| Model | Where tested | Result | Verdict |
|---|---|---|---|
| `gpt-6.2-sol` (cloud) | seeded, real rounds, gate | baseline | baseline |
| `qwen4-512` = `qwen4-4bit` | all rigs, gate, live | see above | **chosen** for the reviewers |
| `qwen4-full` (unquantized, newer) | gate; 16/75 seeded cells (stopped at the switch) | equal at the gate, about 6x slower | not adopted |
| `qwen3.8-flash-next-8bit` | gate | equal within noise, less reliable, slower | not adopted |
| `qwen3.8-flash-next` (unquantized) | seeded 74/75, real 59/59 | as good as or better than `qwen4-512` by one round of 12, about 5x the time; same role-rule gap; it re-reads the whole prompt when Codex adds a mid-run developer message | close second (replaced on the gateway by the 8-bit build) |
| `qwen3.8-flash-next`, first run | old corpus, old gateway | 6/39 reviews | disqualified then; the cause was gateway tool-call bugs and old prompts |
| `mistral-5-nano` | seeded, real, old corpus, scripted | lost cells; over-blocks | closed |
| `qwen3-coder-next` | agentic and scripted, old corpus | 9/39 reviews (28 empty); scripted reviews rubber-stamp | disqualified |
| `deepseek-v4.1-flash-1214` | scripted (old corpus); agentic pilot | pilot: 1 ok, 9 timeouts at 3x limits; median 90 min | closed: too slow for the agent shape |
| `mistral-5-flash` | scripted, old corpus, 8 PRs | usefulness 5.0; 5/11 confirmed blockers found; batch 438 min | dropped; no reason recorded |
| `ministral-3-14b`, `deepseek-v4-flash-0731`, `mistral-small-3.2`, `devstral-small-2`, `glm-5.3-flash` | ingest sweep only | - | dropped before review; no reason recorded |
| `nemotron-3-ultra-local`, `qwen3-coder-480b` | listed in the scripted matrix | no run | never run |

Prompt reading at a 100K-token prompt, one request, time to first token (source: `ingest/results.jsonl`):

| Model | Time to first token |
|---|---|
| `qwen4-512` | 33.2 s |
| `qwen3-coder-next` | 44.0 s |
| `qwen3.8-flash-next` | 60.8 s |
| `mistral-5-nano` | 80.2 s |

Review shape: the scripted no-harness reviewer with a verifier pass blocked 7/11 seeded defects on
`qwen4-512`. The agentic Codex shape blocked 11/11.

## 5. Speed and the inference host [measured]

Sources: `HANDOFF.md` (12-28 23:10 UTC), `kv-cache/REPORT.md`, `cost/REPORT.md` T4.
- **Parallel streams.** Raw decode on `qwen4-512` barely changes with parallel streams: 55, 62 and 52 tok/s
  at 1, 2 and 4 streams. Parallel slots pay off because they fill the gaps while tools run.
- **Prefix cache.** The prompt prefix is reused inside a run. The median time to first token of a
  follow-up request is 0.49 s at a 41K-token prompt (`qwen4-512`). Reuse from one run to the next is
  unreliable, for reasons not known.
- **Where run time goes.** Prompt reading is 6-12% of run wall time. Generation is 47-92%. Reasoning is
  73-80% of output tokens. A lower reasoning effort would save more than every cache option together. It
  was not tested.
- **Cloud reviewers in CI.** Agent wall time p50 0.4-1.0 min, p90 0.6-7.4 min.

## 6. Cost [measured]

Source: `cost/REPORT.md` T6. It projects a month from 6.8 days of `gpt-6.2-sol` usage, in an unusually busy
week. Per-reviewer figures are good to about +/-20%.

| Activity | Projected cloud $/month |
|---|---|
| 5 specialist reviewers | $156.94 |
| Merge decision | $82.35 |
| resolve-issue | $50.21 |
| fix-test-failures | $5.14 |
| diagnose-failure | $3.68 |
| resolve-pr-conflicts | $0.38 |
| Total attributed | $299.17 (report range $300-340) |

The reviewer saving is "up to $157". Three reviewers moved to the cheaper `gpt-6.1-terra` after the
baseline, so the real saving is lower. It was not re-measured. The power and hardware cost of the local
host is not measured.

## 7. Not measured or not verified

- `combined-review`, the small-PR reviewer, on a local model: 7/15 seeded cells ran, at 4.1-33.2 min each.
  The escalation step parsed every comment. Not judged. Its cloud baseline did not run.
- No fallback to the cloud has been seen in production.
- Repeats 2 and 3 of the reviewer cells.
- Author repeat 3.
- The split merge-decision replay beyond 27 rounds of repeat 1.
- A cloud cost test of the merge decision.
- The inference server's version and cache settings. The gateway's context size per slot. A gateway fix for
  non-JSON tool-call arguments.
- Whether the judges kept to the read limits. Single-labeller relabels of the old corpus.
- The audit numbers use the `019fd84e` prompts. 18 later prompt commits changed the reviewers, the small
  tier, `combined-review`, and a merge decision that never pushes.
