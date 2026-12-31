# Merge decision and implementation agent: the flow at pipeline commit 019fd84e

Source: `pipeline-019fd84e/` (snapshot of `.github/workflows/agent-code-review.yml`,
`.github/ci/prompts/merge-decision.md`, `implement-blockers.md`, `repo-rules.md` at 019fd84e, the last
commit that changed the prompts; PRs #1695, #1698, #1705, #1707, #1709). Line numbers refer to the
snapshot of `agent-code-review.yml`.

## Who does what

| | merge-decision (job, line 2084) | implement-blockers (job, line 2336) |
|---|---|---|
| Role | Judge. "Editor of the reviews, not one more reviewer." Rules GO or NO-GO. | Builder. Builds exactly the blockers that a NO-GO listed. Must not reclassify them. |
| Starts when | Tests passed, all five reviews succeeded or were skipped, no conflict job ran. | The merge decision of this run ruled a current NO-GO and the stop rule set `hand_off=true`. |
| Edits code | Only with a GO, and only when every kept blocker has a small fix (a guard, a doc correction, one test). If one kept blocker does not fit, it fixes nothing. | Yes. Smallest mechanism; failing scenario test first; docs and diagrams. Stays in the files the PR already changes, plus tests and docs. |
| Pushes | Itself, with `git push`, only with a GO (and never in round 3). A NO-GO pushes nothing: `git reset --hard <reviewed sha>` before the comment. | Never. It commits. The hook gate runs the pre-push hook on the commit in the container (up to 2 repair turns through `codex exec resume`). The workflow then pushes the validated SHA with `--force-with-lease` on the start SHA. |
| Output | One PR comment `## 🚦 Merge Decision` with the run marker, `Decision`, `Unfixed blockers: N`, `Needs owner decision`, `Reviewed head`, a line per finding (`Kept (ordinary use / severe edge case / rule: …)`, `Downgraded: …`, `Accepted`, `Deferred`, `Fixed`), `Pushed head` after a GO push, and on NO-GO a `### Unfixed blockers` section. | Commits, plus `.git/implement-blockers-report.md` (one entry per blocker: `Fixed`, `Not fixed: <why>`, `Not fixed: too large`). The workflow posts the report as the comment `## 🛠️ Implementation of Unfixed Blockers`. The agent posts nothing itself. |
| Agent deadline | 60 min (job 90). | 90 min for first turn, hook runs and repair turns together (job 120). Hook run cap 15 min. |
| Model and tool | Codex CLI, `gpt-6.2-sol`. | Codex CLI, `gpt-6.2-sol`. The gate needs `AI_TOOL=codex`. |
| Setup | `setup_command` required. | `setup_command` required (default); `hook_gate: true`. |

## What the implementation agent gets

The workflow parses the merge decision comment (line 2222). For a NO-GO it takes the text under
`### Unfixed blockers` up to the next heading (the whole comment if that section is missing), cuts it at
20,000 characters and passes it as `BLOCKERS`. The prompt says that list is the whole task. Context only:
PR title and body, the linked issue, `OWNER_COMMENTS` (every PR comment by owner, member or collaborator,
last 40,000 bytes; the five reviews and the merge decision are among them because the agents post as the
owner), the blocking bar, `START_SHA`, `REVIEW_ROUND`, `NEXT_ROUND`, `UNFIXED_BLOCKERS` (the count).
The checkout is the PR branch at the decision head. The job does not start if the PR head moved.

## The stop rule (line 2298) and the loop

After a NO-GO the loop stops, with no hand-off, when one of these holds: `Needs owner decision: yes`;
the round is 3; the count of unfixed blockers did not fall against the last round. Otherwise, with a
count above 0, `hand_off=true`.

- GO, no push: the reviewed head is approved (auto-merge path).
- GO with push (rounds 1 and 2): the push is a new head; the next round reviews it.
- NO-GO with hand-off: implement-blockers runs inside the same round. `pushed` starts PR Tests and the
  next round. `nothing` (no commit), a failed gate or a failed job stop the loop and hand the PR to the
  owner. `head-moved` leaves the author's push to its own round.
- Proportion: a blocker whose smallest fix changes shared code, adds stored state, or is larger than the
  PR's own production change gets no fix and no hand-off (`Needs owner decision: yes`). The implementation
  agent applies the same limit and reports "Not fixed: too large", unless the blocker says "Owner approved".

## What changed against 45b8da1d

- The merge decision no longer builds "small mechanisms plus a scenario test" on a NO-GO path. Its
  editing budget is small, and it is all or nothing: fix every kept blocker and rule GO, or fix nothing
  and rule NO-GO.
- New blocking bar: a blocker needs a true story of ordinary use that the PR causes and that costs
  something. A restart, an outage, a failed call, a short timing window or malformed input is an edge
  case and is Worth Considering unless the result is severe. `repo-rules.md` gains a RISK PROFILE that
  names the critical paths, the severe results, proportion, and the accepted limits.
- Each kept blocker must name the test it passes (`ordinary use`, `severe edge case`, `rule: …`).
  "When in doubt, downgrade."

## Consequence for a local-model design

The two jobs need different abilities. merge-decision is mostly reading and judging (five comments, the
diff, a strict output format that a workflow parses with `grep` and `sed`). implement-blockers is the
author job (edit, test, commit, pass the hook gate). The format of the NO-GO comment is load-bearing: a
missing run marker or first line makes the workflow read NO-GO with nothing to hand off, and a wrong
`Unfixed blockers` number changes the stop rule.

## In the rig

- `md2-<pr>`: `merge-decision.md` of 019fd84e, PR at the reviewed head, the five real cloud reviewer
  comments. Scored on: comment readable by the workflow, ruling, pushed nothing on NO-GO, kept and
  downgraded lines against the truth labels, and the usual code checks when it pushed with a GO.
- `ib-<pr>`: `implement-blockers.md`, same head, hook gate on. `BLOCKERS` is built from the truth file
  (the findings labelled blocking), in the shape of an `### Unfixed blockers` section. It is not the
  output of a real merge decision. `python3 rig.py tasks` names the truth file used.
