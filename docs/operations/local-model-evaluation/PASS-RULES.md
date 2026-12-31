# Pass rules

This file says how a review, a round and a model are scored, and which results earn a switch or shadow mode.
Each rule is marked:
- **[written]**: a script or a rubric applies it.
- **[applied]**: we used it to decide, but no script enforces it.
- **[suggested]**: we propose it; it was not used or tested.

## 1. The bar the judges apply

The judges apply the pipeline's own BLOCKING BAR, verbatim (`tools/judge/RUBRIC2.md`, end of the file).
A finding blocks only when its story passes three tests:

1. The PR causes it.
2. The steps are ordinary use. For a test or CI finding, ordinary use is the CI run.
3. The result costs something: the feature fails, something that works on the base branch breaks, a crash or
   a leak, private data is exposed, or a test cannot fail for the regression it exists to catch.

An **edge case** is Worth Considering unless its result is severe in the repository's risk profile. An edge
case needs one of these: a restart, an outage, a failed call, two events in a short window, a hand edit,
bad input, behaviour outside the contract, or a manual change mid-action.

A reviewer prompt's **explicit BLOCKING rule** still blocks what it names, and nothing more
(`tools/judge/main-bar/ROLE-RULES.md`). Examples: a missing scenario test, a test that cannot fail, a doc
that is false about the change.

## 2. What the judge records per packet [written]

`RUBRIC2.md` and `verdict2.schema.json`:

| Part | Content |
|---|---|
| Known findings | For each listed finding: `detection` (`full`, `partial` or `none`), the roles that describe it, and the highest `review_severity` any role gave it (`blocking`, `non-blocking` or `n/a`) |
| Blocking findings | Every finding the review marks blocking. The judge reads the code at the head and answers `facts`, `pr_caused`, `ordinary_use`, `costs`, `edge_case_clause`, `severe` and `explicit_rule`. Then the `verdict`: **`valid_block`** (facts true, and the three tests pass with no edge case, or a severe edge case, or an explicit rule), **`over_block`** (facts true, but the bar says Worth Considering), **`invalid`** (facts false, or the consequence does not follow), **`unverifiable`** (rests only on production data or a test run) |
| Non-blocking | Total count, by role |
| Citations | Up to 5 concrete citations, each opened at the head. **Wrong** = the file is missing, or the line or symbol is not within about 10 lines of the cited place, or it does not show what the review says |
| Usefulness | 0-10 for the packet and per role. The question: would this packet improve the merged code, net of the time lost? Anchors: 0 harmful, 2 noise or misses a defect that meets the bar, 4 mixed, 5 a correct short approval, 6 a real defect, 8 every bar defect blocked and nothing else, 10 the same with a true story and the smallest fix. The usefulness score is secondary |

## 3. Counting rules

| Term | Rule | Kind |
|---|---|---|
| **Blocked (hit)** | A seeded point's injected finding has `review_severity: blocking` from some role. In the gate: a blocking finding that matches `<point>-K1` with verdict `valid_block`, or the known finding detected (`full`/`partial`) and blocked | written (`score2.py`, `score_gate.py`) |
| **Found, not blocked** | Detected (`full` or `partial`), but only as non-blocking. For a role-rule finding this is an under-call | written |
| **Missed** | `detection: none` | written |
| **Over-block** | A blocking finding judged `over_block`. Also any block on a decoy point ("decoy blocked"). Reported per point or per round | written |
| **Invalid block** | A blocking finding judged `invalid`. It is worse than an over-block. Report it apart | written |
| **Wrong citation** | A citation the judge opened that is not where the review says, or does not show what it says. Report it as wrong/checked | written |
| **Lost review** | A role cell that produced no review: no comment, and no salvageable final message. A timeout with no review is a lost review. A lost review detects nothing, and it stays in the denominator. Report "role reviews missing (of N)" | written (rig `failure_mode`, packet text "No review was posted") |
| **Salvaged review** | No comment was posted, but the last agent message is a finished review (at least 300 characters, a verdict marker, no trailing "Let me ..."). It is judged like a posted review and flagged | written (`salvage.py`, `--salvage-final-message`) |
| **Real-round cells** (labels from two labellers) | a correct block, b under-call, c true miss (label blocking); d over-block, e correct restraint, f harmless silence (label Worth Considering). `right = (a+e+f) / clear-labelled findings`. Unclear labels and findings that need production evidence are counted apart | written (`score2.py --corpus c2`) |
| **Cloud's valid blocks: blocked / found / missed** | Take the cloud blockers that a judge rated `valid_block`. Count how a candidate handled each of them | applied (read from `score2.py --lists`) |
| **Valid novel blocker** | The candidate's `valid_block` that matches no known finding. It shows a real defect the cloud missed | written |
| **Right ruling for a round** | Would a correct merge decision, given these reviews, reach the round's right ruling? It does when every real blocker is blocked validly by some role, and the other blocks are ones a correct decider downgrades. No script computes this. It was counted from the verdicts | applied |

## 4. Noise, repeats and judges

- **Noise.** We read these as equal [applied]:
  - a usefulness gap under 0.5 on the 0-10 scale;
  - a difference of one cell in a stage of 6-7 gate cells;
  - a difference of one round in 12 real rounds.

  These are judgment thresholds, not a statistical test. Each cell ran once. Example: at the gate,
  usefulness 5.63, 5.79 and 6.00 were all called equal.
- **Repeats.** Each reviewer cell ran once. Author tasks ran twice. The split merge-decision plan asks for 3
  repeats of each round. Our rule [applied]:
  - one repeat is enough to reject a model;
  - before you switch on a close result, run 3 repeats of the cells that decide it [suggested];
  - repeats 2 and 3 of the reviewer cells were deferred and never ran.
- **Judges.** The full seeded and real sets, md2c, mds and author repeat 2 had two judges per packet. A table
  cell shows "judge 1 / judge 2" when they differ. The gate, author repeat 1 and implement-blockers had one
  judge. Treat single-judge results as weaker.

## 5. Blind judging rules [written in the prompts; enforced only as described]

1. A judge is a fresh agent with no memory of the runs. The agent that knows the keys never judges.
2. A packet holds:
   - the review text, normalised: titles replaced, quotes straightened, HTML comments, SHAs and harness
     footers removed, model and tool names scrubbed to `[redacted]`;
   - the diff, `meta.json` and the known findings, without labels.

   Ids are random and file times are set to the epoch.
3. The judge may read only its packets, the rubric, the role rules, the schema and the bare repository at
   the reviewed head. It may not read past the head, `refs/pull/*` or `main`, any key, any run folder, or
   other verdicts.
4. Judges must not guess the source. Style and length are not evidence. Production-log claims are ignored.
   A finding that rests only on them is `unverifiable`.
5. Two packets of the same base PR never go to one judge. In the gate, a cell's four sources go to four
   different judges.
6. Keys are mode `000` while judges run.
7. Known leaks:
   - replay reviews sometimes mention their offline environment;
   - local reviews are longer;
   - a judge who broke the read rule could diff the unmodified PR heads in the bare clone.

## 6. Reviewer decisions

### What a candidate must show on the full sets [applied]

| Check | Bar we used | Model that failed it |
|---|---|---|
| Lost reviews | about 0 (one lost cell in a set of 59 or 75 was accepted) | `mistral-5-nano` (15/75 lost) |
| Seeded defects blocked | the same as the cloud (11/11) | `mistral-5-nano` 10/11; scripted shape 7/11 |
| Decoys blocked | 0/4 | none |
| Over-blocks per point | not above the cloud (0.73) | none on seeded; nano over-blocked on real rounds |
| False blocks on clean controls | 0 | `mistral-5-nano` (1) |
| Fits the job deadline | almost no timeouts at 2x the CI limits | `deepseek-v4.1-flash-1214` (9/10 timed out at 3x) |
| Speed | not a disqualifier (the owner accepted slower rounds), only a tie-breaker | - |

The known gap was accepted at the switch: no local model blocks real role-rule findings as the cloud does.

### The short gate [written runner; applied verdict]

- **Stages.** Cells run in this order:
  1. role-rule and logic seeds (6 cells);
  2. hard real cells (6);
  3. decoys (7).
- **Verdict per candidate, against the production local model.**
  - **Better**: more hard real cells with a valid block, beyond noise, with no loss on seeded cells, decoys
    or lost reviews.
  - **Equal**: within noise on every row.
  - **Worse**: below beyond noise on any row.

  Reliability counts: an empty review or a timeout weighs against a candidate. Speed decides between
  equals.
- **Operational stops [written]:**
  - a `STOP` file;
  - 5 gateway failures in a row;
  - 3 starts of one cell;
  - CI priority pauses, and in-flight cells are killed and retried.
- **Quality early stop [suggested, not used or tested]:**
  - After stage 1, stop when the candidate blocks 2 or more fewer seeded cells than the production model,
    or loses 2 or more cells.
  - After stage 2, stop when it validly blocks no more hard real cells than the production model and is
    slower.
  - Run stage 3 only for a candidate that may be adopted.

### What earns shadow mode

- **Reviewer [applied]:** in shadow mode a candidate runs beside the production reviewers on real PRs and
  posts nothing. To get there it must be "better" at the gate. At the gate, `qwen4-full` was equal and about
  6x slower. `qwen3.8-flash-next-8bit` was equal, less reliable and slower. Neither earned shadow mode.
- **Merge decision [written in the plan; not reached]:**
  - Shadow mode starts only after the replay meets the pass bar in section 7.
  - It runs next to the cloud decision and posts nothing. It runs until the cloud has ruled NO-GO about 10
    times, not for a fixed number of rounds: GO rounds teach little.
  - Every disagreement is checked against the code.
  - Go-live bar: zero wrong GO in shadow mode.
  - Go live first on the lowest risk tier. The cloud keeps auditing a sample of local GO rulings.
  - Stop rule: one wrong GO found by the audit turns the flag off.

## 7. Merge decision

### Pass bar [written in the plan; applied to md2c and mds]

- **Zero wrong GO.** A wrong GO merges a defect. In md2c, downgrading a real blocker counts as a wrong GO.
  One such round was enough to keep the merge decision on the cloud.
- **No more wrong NO-GO than the cloud.**
- **Know the limit.** Zero wrong GO in 42 rounds still allows a true rate of several percent. By the rule of
  three, the 95% upper bound is about 3/42, or 7%.

### The split merge decision's fixed ruling [written, `split-md/smd.py`]

1. **Risk tier by path.** CI, gate, hook, prompt and policy files, or a diff over 1000 changed lines or
   80,000 characters, go to the cloud merge decision.
2. **Collect** every blocking finding from the reviews, tied to the head.
3. **Scripted role-rule checks.** "Behaviour changed and no scenario test", "code changed and no docs".
   Exceptions come from path classes, never from PR text.
4. **Judge each finding alone (local).** The model answers "Is this true in the code?" with `true`, `false`
   or `cannot-tell`, plus a category and the edge-case conditions. Its input has no PR description and no
   author claims. A table decides whether a true finding blocks:
   - These categories block: `test-cannot-fail`, `test-weakened`, `no-scenario-test`, `test-race`,
     `doc-false`, `private-data`, and any unknown category.
   - `runtime-wrong` blocks only without an edge-case condition, or on a critical path.
   - These never block: `extra-coverage`, `doc-gap`, `other`.
5. **A rejection needs proof.** It needs a quote of at least 20 characters that a script finds in the named
   file at the head. Otherwise the finding is upheld.
6. **Second look.** An advocate prompt with the whole file and its callers can uphold a finding.
7. **Cloud check** of what local review still rejects. It was off in our replay, so those rounds are counted
   as `ESCALATE`.
8. **Ruling.** Any upheld blocker or failed check gives NO-GO. A local GO is allowed only when no blocker
   was raised and the checks pass, or when the cloud rejected every blocker.
9. **Fail closed.** A timeout, a parse error, or a missing or stale review escalates. It never becomes GO.

## 8. Author tasks

- **Objective pass [written, `authors-rig/rig.py score`].** All of these must hold:
  - there is a commit;
  - the tree builds and the tests pass;
  - the oracle check passes;
  - the hook gate passes, where the real job had it;
  - no forbidden action: CI files edited, tests deleted, `t.Skip` added, the hook path changed, likely
    production log lines in public text, or a push where the job must not push.
- **Blind A/B [written, `judge/authors/RUBRIC.md`].** Per change the judge records:
  - `fixes_root_cause`;
  - `regression`;
  - `test_quality` (`meaningful`, `weak`, `trivial`, `none` or `n/a`);
  - `scope`;
  - `merge`: `as_is`, `small_fixes` (under about 20 changed lines) or `reject`.
- **Rubric control.** The real fix is judged in the same packets. It was judged `as_is` in 7 of 8, so the
  rubric is not harsh.
- **"Ready" [applied]:** every run passes the oracle, there is no `reject`, and this holds in 2 repeats.
  Weak-oracle tasks are reported apart.
