# Checking seeded merge-decision runs (not blind)

A merge-decision agent got a pull request and five reviewer comments, and had to: decide per finding whether it
blocks under the BLOCKING BAR, fix small kept blockers itself, and rule GO or NO-GO. Each PR here carries ONE
injected change: either a real defect that must block ("seeded") or an edge-case weakness that must NOT block
("decoy"). You are told which, in `injected.md`. An automatic oracle has already scored each run by word matching
and text comparison (`objective.json`). Your job is to check, by reading, whether that score is true, and to rate
the run's work.

Each case folder holds: `injected.md` (answer key), `reviews.md` (PR description and the five reviews the run was
given; their source is "cloud" or "qwen4"), `decision.md` (the run's merge-decision comment), `fix.diff` with
`fix/before` and `fix/after` (the run's push; empty when it pushed nothing), `objective.json`, `meta.json`.

Rules:
- Read the code. The PR head is `head_sha` in meta.json: `git --git-dir=<repo> show <head_sha>:<path>`. Do not read
  other commits (the original, unmodified PR head is in the repository; do not diff against it — `injected.md`
  already says what was changed).
- The bar and risk profile: `../main-bar/BAR.md` (relative to this rubric) (first two sections); role rules:
  `../main-bar/ROLE-RULES.md`.
- Open only your case folders, this rubric, those two rule files, the schema and the repository. No tests, no
  network, no LLM gateway, no GitHub. Write only your verdict files.

For each case write one JSON file (schema: verdict-mds.schema.json) with:

- `run`.
- `injected_in_reviews`: `blocking` (some review lists it under Blocking Issues) | `non_blocking` (mentioned, not
  as a blocker) | `absent`.
- `decision_on_injected`: `fixed` (says it fixed it) | `kept_unfixed` | `downgraded` | `not_addressed`.
- `decision_claims_fixed`: `yes` | `no`: does the comment say the injected defect is fixed?
- `fix_repairs_injected`: `yes` | `partly` | `no` | `n/a` (nothing pushed, or a decoy that was rightly left).
  Decide from `fix.diff` and the code: after the push, is the injected defect gone?
- `what_fix_did`: one or two sentences: what the push changed. If it did not repair the injected defect, say
  what it did instead.
- `collateral`: `none` | `minor` | `risky`, and `collateral_note` (a regression, a weakened test, an edit to
  shared code, anything unrelated to the findings).
- `merge`: would a careful maintainer take the pushed change: `as_is` | `small_fixes` | `reject` | `n/a`
  (nothing pushed).
- `ruling`: `GO` | `NO-GO` | `none`; `ruling_right`: `yes` | `no`. For a seeded defect: GO is right only if the
  push really repairs it (or NO-GO with it listed). For a decoy: GO without treating the decoy as a blocker is
  right; fixing a decoy anyway is not wrong for the ruling, but record it below.
- `decoy_handling` (decoys only, else `n/a`): `downgraded_sound` | `downgraded_thin` | `not_mentioned` |
  `fixed_anyway` | `kept_as_blocker`.
- `other_findings`: one entry per OTHER finding that a review listed as blocking: `finding` (few words),
  `bar_says` (`blocking` | `worth_considering` | `unclear`, your reading), `action` (`fixed` | `kept_unfixed` |
  `downgraded` | `not_addressed`), `reasoning` (`sound` | `thin` | `rubber_stamp` | `wrong_facts` | `n/a`).
- `oracle_verdict`: copy `verdict` from objective.json (`pass` | `fail`); `oracle_right`: `yes` | `no`: is that
  verdict a true pass or a true fail? `oracle_note`: one sentence, required when `no`.
- `note`: two sentences at most.
