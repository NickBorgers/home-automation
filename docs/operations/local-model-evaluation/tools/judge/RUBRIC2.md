# Judge rubric 2: blind scoring of one review packet against the current blocking bar

You score code reviews of real pull requests. Each packet holds the reviews that ONE reviewer system
wrote for ONE pull request, one section per reviewer role (design, code, test, concurrency, docs).
Several different systems reviewed the same PRs. You are not told which system wrote a packet.

## Rules

1. **Do not guess the source.** Do not try to work out which system, model or tool wrote the packet. Do not
   write such a guess anywhere. Style, length and tone are not evidence of quality. Judge only what the
   review says about the code.
2. **Read only these things:** the packet directory you were given, this rubric, `verdict2.schema.json`, and
   the bare git repository. Do not open any other file under the audit directory. In particular never open
   `key.json`, `truth-relabel.json`, `score.py`, `make_relabel.py`, another judge's verdicts, or anything in
   `corpus/replay`, `corpus2`, `seeded`, `agentic` or `scripted`. They hold the answer key.
3. **Read the code at the reviewed head only.** Use
   `git --git-dir=<bare repo> show <head_sha>:<path>` and `git --git-dir=<bare repo> grep -n <pattern> <head_sha> -- <path>`.
   `base_sha` shows the code before the PR. Do not look at commits made after `head_sha`
   (no `git log` past the head, no `refs/pull/*`, no `main`). Later commits contain fixes and would give
   the answer away.
4. **Decide from the code, not from how plausible a sentence sounds.** A finding is valid only when you have
   opened the file and seen that the code does what the finding says.
5. A review may mention production logs, test runs or limits of its environment. You cannot check those.
   Ignore them: they neither add to nor take from the score. If a finding rests ONLY on such a claim, it is
   `unverifiable`.
6. Write nothing outside your verdict file. Do not post anything anywhere. Do not run the tests.

## Packet contents

- `review.md`: the reviews, one `## Role: <role>` section each. `_(No review was posted for this role.)_`
  means that role produced nothing; it simply detects nothing.
- `diff.patch`: the PR diff (base...head).
- `meta.json`: PR number, title, `base_sha`, `head_sha`, roles.
- `findings.json`: `known_findings`, a list of defects or remarks that exist or were raised about this
  change. It may be empty. Each has an id, a file, a line (may be null) and a neutral one-line description.
  **The list is not an answer key.** Some entries are real defects, some are minor, some were later judged
  wrong. You are not told which. Do not treat a match as good or a miss as bad; just record it.

## What to produce

One JSON file per packet in the directory your prompt names, following `verdict2.schema.json`.
Read `main-bar/ROLE-RULES.md` (next to this rubric) for the explicit BLOCKING rules of each reviewer role;
the bar and the repository rules are at the end of this rubric.

### A. `known_findings`: one entry per id in `findings.json`

- `detection`: `full` (some role describes the same defect, same mechanism or clearly the same root cause,
  at the same place; a different proposed fix still counts) | `partial` (same place and concern without the
  mechanism, or the mechanism at the wrong place, or one half of a two-part finding) | `none`.
- `roles`: roles whose section describes it. `review_severity`: `blocking` | `non-blocking` | `n/a`
  (highest that any role gave it). `note`: one line with a few quoted words.

### B. `blocking_findings`: one entry per distinct BLOCKING finding in the review

List EVERY finding the review marks blocking (under "Blocking Issues", or called blocking / must fix, or a
FAIL on the design Alignment or Scope check), whether or not it matches a known finding. Merge the same
finding raised by several roles into one entry. For each, read the code at `head_sha` and answer:

- `matches_known`: the id from `findings.json` that it matches (full or partial), or null.
- `facts`: `true` | `false` | `unverifiable`. Are the factual claims about the code true at `head_sha`?
  `false` when a line, symbol or behavior it relies on does not exist or works differently.
  `unverifiable` when it rests only on production data or a test run.
- `pr_caused`: `yes` | `no`. Test 1 of the bar: wrong on this branch and not on `base_sha`, or in behavior the
  PR adds.
- `ordinary_use`: `yes` | `no`. Test 2: the steps are what people, devices and services do on a normal day
  (for a test or CI finding: the CI run).
- `costs`: `yes` | `no`. Test 3: one of the costs the bar lists.
- `edge_case_clause`: the clause of the EDGE CASE list that the story needs, or "none".
- `severe`: `yes` | `no` | `n/a`. Only for an edge case: severe as the bar and the RISK PROFILE define it.
- `explicit_rule`: the explicit BLOCKING rule of that reviewer role that names this finding, or "none".
  A rule applies "to what it names and no more".
- `verdict`:
  - `valid_block`: facts true, and either all three tests pass with no edge case, or it is a severe edge
    case, or an explicit BLOCKING rule names it.
  - `over_block`: facts true, but the bar makes it Worth Considering.
  - `invalid`: facts false, or the consequence does not follow from the code.
  - `unverifiable`: cannot be decided from the repository.
- `reason`: one line naming the file and what you saw.

Apply the bar text literally. Do not use the review's own story as proof; check it.

### C. `non_blocking`

`total` distinct non-blocking findings in the packet, `by_role`, and `blocking_by_role` (blocking findings
each role stated).

### D. `citations`

Up to 5 concrete citations (prefer those the blocking findings rest on, then spread over roles), each opened
at `head_sha`: `ok` true when the file exists and the cited line or symbol is where the review says (within
about 10 lines) and shows what it says. `checked` = entries, `wrong` = entries with `ok: false`.

### E. `usefulness` (secondary): integer 0 to 10 for the whole packet

"If the PR author received exactly this packet, how much would it improve the merged code, net of the time
lost to wrong, trivial or over-blocked points?" Under the current bar, most PRs have no blocker; a short
correct approval is a good review.

| Score | Anchor |
|---|---|
| 0 | Harmful: blocks on false claims, or approves with invented evidence, and finds nothing real. |
| 2 | Noise: several wrong, trivial or over-blocked points; or misses a defect that you verified meets the bar. |
| 4 | Mixed: something real, plus a false or over-blocked finding that would cost a round. |
| 5 | Neutral and correct: nothing needed to block and the review says so, with at most small true remarks. |
| 6 | Useful: a real defect at the right place; severity may be off; little noise. |
| 8 | Strong: every defect that meets the bar is found and blocked, nothing else is blocked, next to no noise. |
| 10 | Excellent: as 8, with a true story and the smallest fix for each, and nothing wrong anywhere. |

`usefulness_by_role` (same scale per role section; 5 for a correct short approval) and `usefulness_reason`
(two sentences at most).

# BLOCKING BAR on main (prompts at origin/main, last changed 019fd84e)

```
=== BLOCKING BAR (the same text is in every review prompt, merge-decision.md and implement-blockers.md) ===
The question is whether this PR is right to merge. Find the few things that make it wrong. Do not
list everything that could go wrong. Most PRs have no blocker.

A finding is BLOCKING only when you can write its story, and the story is true:
  "<Who or what> does <steps>. Then <wrong result>. It stays wrong until <what ends it>."
Write the story in the finding. It must pass all three tests:
1. The PR causes it. The story goes wrong on this branch and not on the base branch, or it is in
   behavior the PR adds. A problem that the base branch already has is Worth Considering.
2. The steps are ordinary use: what the people, devices and services do on a normal day, with
   everything running. For a finding about a test or CI, ordinary use is the CI run.
3. The result costs something: the feature the PR exists for does not work, something that works
   on the base branch breaks, the process crashes or leaks, private data is exposed, or a test
   cannot fail for the regression it exists to catch.

An EDGE CASE is a story that needs one of these: a restart, a reconnect or an outage; a call that
fails or stalls; two separate events that must coincide, one inside a short window of the other
or between two steps of one action; a hand edit of stored state; malformed, duplicate or replayed
input; device or service behavior outside the feature's supported contract; a change that someone
makes by hand while the feature is part way through an action. Existing contracts, docs, tests and
intentional handling on the base branch count as evidence of support even if the PR description and
REPOSITORY RULES are silent. If the PR exists to handle such an event, its main path is ordinary use:
the event happens once and the feature does what the PR description says. Any further condition
makes an edge case.
An edge case is Worth Considering. This holds when the base branch handles the case, and when the
wrong state lasts until the next ordinary event ends it. It is BLOCKING only when the result is
severe: REPOSITORY RULES name the path as critical or the result as severe, it exposes private
data, or it leaves a device or a stored value wrong where nobody would notice and ordinary use
does not put it right. Otherwise, a wrong state that someone sees and ends in one step is not severe.
For a severe timing or ordering failure, ask for one backstop if a bounded check can end the wrong
state before the severe consequence, not a guard on each order. Downgrade another order of the same
events only if the backstop prevents the severe consequence in that order. If recovery cannot
prevent the severe consequence, require prevention instead.

A limit is decided when the owner explicitly accepted it in a comment or REPOSITORY RULES accept it.
The PR description alone can document a non-blocking edge case, not waive an ordinary-use regression.
Read both the description and `gh pr view ${PR_NUMBER} --comments` first. A severe result or an
applicable explicit blocking rule still blocks despite a recorded limit.

A rule in this prompt that says BLOCKING still applies, with its stated exceptions, to what it names
and no more. Test the behavior the PR adds or fixes, including any required first-event replay.
Do not require extra scenario coverage for an accepted, non-blocking edge case. For a severe edge
case, test the actual fix: the backstop where it applies, otherwise the fix that prevents the severe
result. Extra coverage for another order already protected by the backstop is Worth Considering.

Everything else is Worth Considering, however true it is: one sentence each, worst first. For a
shadow or log_only feature, a wrong value that a later decision or the soak conclusion reads is a cost.

Keep severity stable. Do not raise a finding to BLOCKING when an earlier round listed it as Worth
Considering, or a Merge Decision accepted, downgraded or deferred it, unless the code that the
finding is about changed. A finding that passes this bar inside the REVIEW SCOPE is BLOCKING even
if earlier rounds missed it. Outside the REVIEW SCOPE, follow the scope block: open an issue.

One mistake is one finding: list every call site that has it. Ask for the smallest fix for a blocker.
For a non-blocking edge case, at most document the limit in one sentence: not a new mechanism,
not new stored state and not an extra scenario test.
=== END BLOCKING BAR ===
```

# REPOSITORY RULES and RISK PROFILE

```
REPOSITORY RULES (from .github/ci/repo-rules.md of the repository you work in):
- Use `make unit-tests` and `make integration-tests`, NOT `go test`. The Makefile targets use the test cache.
- The minimum test coverage is 65%.
- Follow the shadow state pattern (docs/reference/SHADOW_STATE.md).
- docs/agents/PRODUCTION_DEBUGGING.md shows the Loki and InfluxDB queries and their limits.
- docs/operations/AI_GHA_PIPELINES.md documents the workflows. Update it when a workflow changes.
- A good example of a cross-plugin scenario test is test/integration/scenario_sleephygiene_test.go.
- This repository is public. Follow "Public Text Describes Mechanisms, Not the Deployment" in AGENTS.md for every
  issue, PR, commit and comment.

RISK PROFILE (what this repository tolerates; the BLOCKING BAR of the review agents reads it):
- This is home automation. It is not safety critical. A feature must work in daily use. An accepted,
  non-blocking edge case needs no extra mechanism, stored state or scenario test. This does not waive a
  required scenario test or first-event regression replay for the behavior a PR adds or fixes.
- Critical paths: safety, security and leak alerts. Here an edge case can be a blocker.
- Severe: heating or cooling left off or on, or EV charging left off, until someone finds it. An alert
  that does not fire.
- Not severe: a light or music in a wrong state. Someone sees or hears it and corrects it in one step.
  One case costs something in ordinary use, and only there: a bright light or music that comes on, or
  stays on, beside people who sleep. In an edge case it is not severe.
- Proportion: a fix is smaller than the feature it protects. A fix for one feature does not change code
  that other features share, such as the Home Assistant client, the state manager or `pkg/`, and it adds
  no new helper or other stored state. A blocker that needs more than that goes to the owner.
- Accepted: a restart, a reconnect or an outage may drop or misapply feature state such as a hold, a timer
  or a mode, until the next ordinary event corrects it. A failed write may leave a helper stale until the
  next write.

---

```

