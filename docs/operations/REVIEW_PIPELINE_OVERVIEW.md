# How AI Review Works Here: An Overview

This page explains the review pipeline to a reader who has never seen this repository. It covers what
happens to a pull request (PR), why, and what each step costs. The full reference is
[AI_GHA_PIPELINES.md](./AI_GHA_PIPELINES.md).

## The problem

AI agents write most of the code in this repository. One person owns it and cannot read every line.
So review must be automatic, independent of the author, and cheap enough to run on every PR.

Those three goals pull against each other. More reviewers find more defects, but they cost more and take
longer. The pipeline spends review effort where a mistake would hurt, and saves it where a mistake would
not.

## The path of one PR

```mermaid
flowchart TD
    A[Author finishes a change] --> B{Large or risky?}
    B -- yes --> C[Pre-review: one reviewer, one pass]
    B -- no --> D[Open the PR]
    C --> D
    D --> E[Tests: unit, integration, lint]
    E --> F{Review tier}
    F -- small --> G[One combined reviewer]
    F -- full --> H[Five specialist reviewers]
    G -- needs a closer look --> H
    G --> I[Merge Decision]
    H --> I
    I -- GO --> J[Owner merges]
    I -- NO-GO --> K[Implementation agent fixes the blockers]
    K --> L{Round 3 done?}
    L -- no --> E
    L -- yes --> M[Loop stops. Owner decides]
```

## What each step does and what it costs

One "agent run" is one AI model working alone in its own container.

| Step | What it does | Agent runs |
|------|--------------|------------|
| Design step | For an issue that needs a large change, an agent writes a short design note and another model reviews it. This happens before any code. | 1 to 2 |
| Pre-review | One reviewer with a fresh view reads a large change once, before the PR opens. The author fixes what it finds. | 1 |
| Tests | Ordinary automated tests. No AI. A review never starts on failing tests. | 0 |
| Small tier | One combined reviewer covers design, code, tests, concurrency and docs. | 1 |
| Full tier | Five specialists each cover one of those areas, in parallel. | 5 |
| Merge Decision | One agent reads every review and rules GO or NO-GO. It applies one written standard, the blocking bar. | 1 |
| Implementation agent | After a NO-GO, it fixes the listed blockers and pushes. | 1 |

So a small PR that passes costs 2 agent runs. A large PR that passes first time costs 6. Each extra round on
a large PR costs up to 7 more.

## The three balances

### Coverage: many views where it matters

- **Five specialists look at risky changes.** A design reviewer asks if the change does what was asked. The
  others check code, tests, concurrency and docs. Each has its own context, so one cannot talk another out
  of a finding.
- **One combined reviewer looks at small changes.** A change is small when it is short, stays in one plugin,
  starts no new concurrent work and avoids the repository's critical paths.
- **A release valve protects the small tier.** If the combined reviewer sees something that needs depth, it
  names the area. Only that specialist then runs.
- **Anything unknown gets the full tier.** The classifier is a script with fixed rules. When it cannot
  decide, it picks the costlier answer.

### Speed: do not redo work

- **Later rounds read only what changed.** Round 2 reviews the fix, not the whole PR again.
- **A GO changes nothing.** The Merge Decision cannot push. So an approval never starts another round.
- **Tests gate the review.** A PR with failing tests gets a test-fix agent, not five reviewers.
- **A merged or closed PR gets no review.** Each stage checks first.

### Cost: a firm limit on the loop

- **Three rounds at most.** After round 3 the loop stops and labels the PR. The owner then merges with the
  known gaps, or fixes and restarts with a `/review` comment.
- **Later rounds may block only on two things.** A blocker from the last round that is still not fixed, or a
  fix that broke something that worked. Other new findings become merge notes. Without this rule, each fix
  earned a new finding and the loop fed itself.
- **A defect that the main branch already has does not block.** The Merge Decision checks this for every
  blocker and says how it checked.
- **A fix that only changes prose gets the small tier.** A one-sentence doc fix does not pay for five
  reviewers.
- **Narrow reviewers use a lighter model.** The test, concurrency and docs reviewers check written rules.
  Judgment calls keep the top model.

## What the design gives up on purpose

- **A small change gets one reviewer, not five.** A subtle defect in a small diff is more likely to pass.
- **A defect that a fix adds in round 2 may pass as a merge note,** unless it breaks ordinary use. The owner
  should read the merge notes before a merge.
- **Rare timing cases do not block.** A story that needs an extra condition beyond normal operation is an
  edge case. It blocks only when the result is severe.
- **The pre-review is advice.** Nothing fails if an author skips it. The CI review stays the gate.
- **The pipeline never merges.** A person merges every PR.

## What it looked like in practice

These numbers come from one day in December 2026, soon after the tiers went live. They are a small sample.

- 20 PRs got a first verdict. 9 passed in round 1, and 11 needed a fix.
- Every PR that needed a fix reached GO by round 3, except one. That one led to the later-round rule above.
- Of 32 blockers, 20 were real defects, 9 were rule or doc findings, and 3 were wrong.
- Large features failed round 1 far more often than narrow fixes. That led to the pre-review step.
- Only 2 of 27 review rounds took the small tier at first. A replay of the tuned rules on the same rounds
  gave 8.

## Where to read more

| Topic | Section in [AI_GHA_PIPELINES.md](./AI_GHA_PIPELINES.md) |
|-------|---------|
| The tier rules and their limits | Review Tiers |
| Rounds, the stop rule and the labels | Review Rounds and the Stop Rule |
| What may block a merge | The blocking bar, in `.github/ci/prompts/_blocking-bar.md` |
| The `/review` command | The `/review` command |
| The design step for issues | `resolve-issue` |
| Which model does what | Model Selection |
| How to change the pipeline safely | Changing the Pipeline Safely |

The pre-review step for authors is in [docs/agents/PRE_REVIEW.md](../agents/PRE_REVIEW.md).
