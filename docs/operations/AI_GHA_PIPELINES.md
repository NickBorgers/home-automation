# AI GitHub Actions Pipelines

This document describes the AI-assistant-backed GitHub Actions pipelines in this repository. These pipelines enable AI-powered issue resolution, PR creation, code review, and automated test failure fixes.

The pipeline plumbing (file names, job names, labels, mention tag, secret name, branch prefix) is tool-agnostic: the underlying AI tool can be swapped without renaming anything. Commits from the interactive assistant (`ai-assistant.yml`) are attributed to the tool currently configured (e.g. `claude[bot]`). Commits from the review pipeline (`ai-code-review.yml`) are attributed to `github-actions[bot]` — this avoids mapping to the claude[bot] GitHub App, which would otherwise trip GitHub's "require approval for first-time contributors" gate and block PR Tests from running until a maintainer manually approves.

## Overview

The repository uses several interconnected workflows that leverage an AI assistant to automate software development tasks:

```
┌──────────────────────────────────────────────────────────────────────────┐
│                           TRIGGER EVENTS                                  │
├──────────────────────────────────────────────────────────────────────────┤
│ Issue Opened / │ /autoresolve in │  PR Tests Complete/Failed  │ Monthly  │
│ ai-started     │ comment or      │                            │          │
│ unlabeled      │ review          │                            │          │
└───────┬────────┴────────┬──────────┴─────────┬─────────────────┴────┬────┘
        │                 │                    │                      │
        ▼                 ▼                    ▼                      ▼
┌───────────────┐ ┌───────────────┐ ┌──────────────────┐ ┌──────────────────┐
│ ai-assistant  │ │ ai-assistant  │ │ ai-code-review   │ │ ha-deprecation-  │
│ resolve-issue │ │ ai job        │ │ review.yml       │ │ check.yml        │
└───────────────┘ └───────────────┘ └──────────────────┘ └────────┬─────────┘
        │                 │                    │                   │
        ▼                 ▼                    │          (creates issues)
┌──────────────────────────────────────────────┤                   │
│                                              │◄──────────────────┘
│  DEVCONTAINER EXECUTION                      │◄───────────────────┐
│  AI assistant runs inside a cached           │                    │
│  devcontainer with full access               │                    │
│                                              │                    │
└──────────────────────────────────────────────┘                    │
                                                                    │
                       ┌────────────────────────────────────────────┘
                       │
                       ▼
              ┌────────────────────┐
              │ ai-diagnose-       │
              │ workflow-failure   │  (on workflow failures)
              └────────────────────┘
```

## Security

**Important:** These workflows implement authorization checks to prevent prompt injection attacks. See [CI_CD_SECURITY.md](./CI_CD_SECURITY.md) for the full security model.

Key security measures:
- **Authorization checks**: Only repository collaborators/members/owners can trigger the AI assistant
- **Devcontainer isolation**: Always built from `main` branch, never from PR branches
- **Fork PR blocking**: Fork PRs are blocked from running on the self-hosted runner (security). Maintainers must test fork contributions manually

## Workflow Files

| Workflow | File | Trigger | Purpose |
|----------|------|---------|---------|
| AI Assistant | `ai-assistant.yml` | New issues, ai-started label removal, `/autoresolve` comments, pushes to main | Auto-resolve issues, merge the base into conflicting PRs |
| AI Code Review | `ai-code-review.yml` | PR Tests completion, PR reopened, `/review` comment | Multi-agent code review, fix failures, merge decision |
| PR Tests | `pr-tests.yml` | PRs, pushes to all branches | Run tests, trigger review pipeline |
| AI Diagnose Workflow Failure | `ai-diagnose-workflow-failure.yml` | Any workflow failure | Diagnose Actions config problems (not test failures) |
| HA Deprecation Check | `ha-deprecation-check.yml` | Monthly schedule, manual dispatch | Scan HA release notes for deprecated APIs, create issues |

---

## 1. AI Assistant (`ai-assistant.yml`)

The main workflow that enables the AI assistant to respond to requests and automatically resolve issues.

### Triggers

The workflow has four primary trigger paths:

- **Issue opened / assigned** (`issues: opened` / `issues: assigned`): Any issue opened by an authorized actor (OWNER / MEMBER / COLLABORATOR) fires the AI automatically. **No opt-in keyword required** in the title or body. This is the primary path for "please fix this." Routed to `resolve-issue`.
- **`ai-started` label removed** (`issues: unlabeled`): The `resolve-issue` job stamps every issue it processes with an `ai-started` label. Removing that label from an open issue is the "try again" gesture — it re-fires the `resolve-issue` job so the AI takes another pass (useful when the previous attempt got stuck or produced the wrong PR). The unlabeled trigger is ignored unless the removed label is literally `ai-started` **and** the issue is still open.
- **`/autoresolve` in a comment** (fallback): When a comment contains a plain-text `/autoresolve` token, the AI fires against that comment's context. On an **issue**, it routes to `resolve-issue` (open a PR for the issue). On a **PR**, it routes to `resolve-pr-conflicts` (merge the base into the PR branch, resolve conflicts, run tests, push without force). The `authorize` job strips fenced code blocks, inline code, HTML `<code>` blocks, markdown links, and HTML `<a>` links before searching for the token, so pasted examples and docs never retrigger the workflow.
- **Push to `main`** (auto-fire conflicts): Every merge to `main` runs `prepare-targets`, which scans open PRs for `mergeStateStatus == DIRTY` and dispatches `resolve-pr-conflicts` for eligible PRs. See [resolver eligibility](#13-resolve-pr-conflicts). This catches the common case where parallel PRs touch overlapping files — as one merges, the rest flip to DIRTY without any explicit user action. GitHub does not emit a dedicated "PR became DIRTY" event, so push-to-main is the closest reliable signal. There is no authorization gate on this path; branch protection on `main` already restricts who can push.

Why `/autoresolve` and not `@something`? `@ai`, `@autoresolve`, and similar tags are all real GitHub usernames — using them in comments would ping live users. The slash-command style is unambiguously a bot directive and pings nobody.

The authorize job also short-circuits any comment whose body matches a known auto-generated review heading (e.g. `## Code Review`, `## Merge Decision`). This prevents the code-review pipeline from recursively triggering the AI with its own output.

### Concurrency Control

Concurrency is scoped per job, not at the workflow level, so the issue and PR-conflict paths don't interfere:

```yaml
# resolve-issue (issue events)
concurrency:
  group: ai-resolve-issue-${{ issue_number }}
  cancel-in-progress: true

# resolve-pr-conflicts (one matrix instance per PR)
concurrency:
  group: ai-pr-resolve-${{ matrix.target.pr_number }}
  cancel-in-progress: true
```

- Two rapid triggers on the **same** issue or PR cancel the prior run and start the newer one with the freshest state.
- Triggers on **different** PRs/issues run in parallel.
- `resolve-pr-conflicts` runs with `max-parallel: 1` so a flood of DIRTY PRs after a big merge doesn't spawn N parallel agents on the self-hosted runner. Each PR's merge is fast; sequencing is fine.

`cancel-in-progress: true` prevents queued work from racing stale context.

**When the guard trips (GitHub Actions summary messaging):**
- In-flight runs flip to the yellow `Cancelled` badge within seconds; the GitHub Actions run summary surfaces the callout "Superseded by another run in `ai-resolve-issue-<number>` or `ai-pr-resolve-<number>`," so you immediately know a newer request preempted it.
- Runs blocked before they start show up in the Actions summary as `Skipped by concurrency guard` with the same superseded message, making it obvious the skip was intentional and not a workflow failure.
- Only the newest comment gets a response; stale runs never emit results because GitHub immediately launches a fresh execution with the latest payload.
- Treat the coloured cancellation/skip messaging as confirmation that the guard worked — no manual cleanup required.

### Jobs

#### 1.1 `build-devcontainer`

Builds and caches a devcontainer image to speed up subsequent runs.

- **Guard (critical)**: Runs **only** when the `authorize` job sets `should_run_ai=true`. For issue events this just means the actor is authorized and the event action is one of `opened`, `assigned`, or `unlabeled` on the `ai-started` label. For comment/review events it additionally requires a plain-text `/autoresolve` token in the body (ignoring fenced/inline code and markdown/HTML links) AND the body must not match any known auto-generated review heading.
- **Actions callout**: When the guard skips this job, the workflow summary surfaces the skip reason so maintainers understand why no rebuild occurred and that the container cache remains untouched.
- Pushes to `ghcr.io/nickborgers/home-automation-devcontainer`
- **Skip optimization**: Skips the build entirely when `.devcontainer/` files haven't changed in the PR and the image already exists in GHCR. Falls back to always building for new issues and non-PR contexts.
- **Output**: `should_build_devcontainer` — consumed by downstream steps via conditional `if` guards
- **Why it matters**: The guard keeps routine comments (status updates, reactions, etc.) from burning self-hosted minutes — the container build triggers only when the AI assistant is actually going to run.

#### 1.2 `prepare-targets`

Builds the list of PRs that `resolve-pr-conflicts` should fan out over. Runs for both auto-fire and manual paths.

**Condition**:
- `push` event on `main` — no authorization needed (branch protection gates pushes), OR
- `issue_comment` event where the comment is on a PR, the actor is authorized, and the body contains a plain-text `/autoresolve`.

**Workflow**:
1. **Push path**: `gh api repos/{owner}/{repo}/pulls` enumerates open PRs (REST endpoint used because `gh pr list --json` does not expose `author_association`, which gates trusted-author filtering). For each PR (excluding any already labeled `ai-resolving`), poll `gh pr view --json mergeStateStatus,mergeable` up to ~30s — GitHub computes mergeability asynchronously, so freshly-affected PRs return `UNKNOWN` for several seconds. Keep non-draft PRs whose `mergeStateStatus == DIRTY` and whose current head has a successful `All Required Agent Reviews` status. See [resolver eligibility](#13-resolve-pr-conflicts).
2. **Comment path**: emit a single-element list with the commented PR. The agent itself re-confirms the conflict and exits cleanly if the PR is already mergeable.

Outputs a JSON array `[{pr_number, head_ref}, …]` consumed by `resolve-pr-conflicts` as a matrix.

#### 1.3 `resolve-pr-conflicts`

Merges the base branch into a conflicting PR, resolves the conflicts in-context, runs `make unit-tests`, and pushes one merge commit without force. One matrix instance per target from `prepare-targets`.

The same resolver is also used by `ai-code-review.yml` after review agents have posted comments. If tests and review jobs pass but GitHub reports `mergeStateStatus == DIRTY`, the review workflow runs conflict resolution with the PR body, linked issue context, PR comments, review summaries, and inline review comments. The current review run then stops without marking reviews passed; the resolver push starts a fresh PR Tests run and a fresh AI Code Review run for the new head. If conflict resolution itself fails (agent error or push failure), `merge-decision` is skipped for this run — there is no fallback to a manual merge verdict; the next CI run triggered by a new commit or re-run will resume the normal pipeline.

**Condition**: `always()`, `prepare-targets` succeeded, and `has_targets == 'true'`. The `always()` is required. On a push, `authorize` is skipped, and GitHub skips every job below a skipped job unless its condition calls a status function.

**Workflow**:
1. Adds the `ai-resolving` label so concurrent push-triggered runs skip this PR (the `prepare-targets` filter excludes labeled PRs).
2. Runs the agent (`.github/ci/prompts/resolve-pr-conflicts.md`) inside the CI image:
   - Verifies the PR head SHA hasn't moved since the trigger fired; if it has, aborts cleanly with a comment.
   - Confirms `mergeStateStatus == DIRTY`; if already mergeable, comments "no conflict" and exits.
   - `git merge --no-commit --no-ff origin/<base_ref>`, then resolves each conflict by reading both sides plus surrounding code on the new base, preserving the PR's stated intent. It edits the conflicted files. If validation requires editing a file that merged cleanly, the resolver reports the edit and the need for a new review.
   - `make unit-tests` to validate, then one merge commit and a plain `git push`. Hooks run normally; never `--no-verify`.
   - Comments on the PR with what was resolved and the new head SHA.
3. Removes the `ai-resolving` label (`if: always()`).

**Which PRs the push path takes**: only a PR that the agents approved. `prepare-targets` keeps a conflicting PR when it is not a draft and its head has a successful `All Required Agent Reviews` status. The resolver job checks both facts again before the agent starts, because the job can wait behind other PRs. The container uses that approved SHA for its pre-push guard and exits at startup if the head has moved or the PR became a draft. A draft, an unreviewed PR or a PR with a NO-GO is left alone. A person can still ask for any PR with `/autoresolve`.

**Why a merge and not a rebase**: a merge keeps the commits that the agents reviewed, so git can prove what changed since the review. An eligible clean base merge keeps approval (see [Approval Carry-Over](#approval-carry-over)), and a PR in review keeps its last reviewed commit for the next round's scope. A plain push also cannot overwrite a commit that the author pushed in the meantime: the push is rejected and the agent stops.

**Why `max-parallel: 1`**: a flood of DIRTY PRs right after a big merge would otherwise spawn N parallel agents on the self-hosted runner. Sequencing keeps load bounded; each merge is fast.

#### 1.4 `resolve-issue`

Automatically resolves newly opened issues and re-runs on explicit retry requests.

**Condition**: Runs on `issues` events when:
- `action == 'opened'` — every new issue by an authorized actor
- `action == 'assigned'` — assignment is treated as an explicit re-invocation
- `action == 'unlabeled' && label.name == 'ai-started' && issue.state == 'open'` — the retry gesture: removing the `ai-started` label from a still-open issue tells the AI to take another pass

**Workflow**:
1. Labels issue with `ai-started` (idempotent — will no-op if already present)
2. Waits 5 minutes (on `opened` events only) to allow the issue author to refine the description before ingestion
3. Analyzes the issue title, body, and **all comments** on the issue (including any PR review feedback from a previous attempt)
4. Explores the codebase to understand context
5. Implements fixes or features
6. Creates a branch (`ai/issue-{number}`)
7. Opens a PR with the solution

> **Note:** The 5-minute delay (step 2) only fires when `action == opened`. Retries triggered via `assigned` or by removing the `ai-started` label skip the wait entirely.

**`ai-started` is sticky.** Once added, the workflow never automatically removes it. Its only consumer is the retry trigger itself: if you want the AI to try again on the same issue, hand-remove the label and a new `resolve-issue` run fires.

**Timeout**: 120 minutes

### Labels

- **`ai-started`** (sticky): added by `resolve-issue` to every issue it processes; removed by hand to retry.
- **`ai-resolving`** (transient): added by `resolve-pr-conflicts` at job start, removed at job end. Used by `prepare-targets` to skip in-flight PRs so a second push to main mid-merge doesn't re-fire the agent on the same branch.

### Artifacts

- `resolve-issue-conversation-log`: full conversation log from issue resolution.
- `resolve-pr-conflicts-conversation-log-<pr_number>`: full conversation log from each PR conflict resolution (one per matrix instance).
- Retention: 7 days.

---

## 2. AI Code Review (`ai-code-review.yml`)

A sophisticated multi-agent review system that runs after PR tests complete.

### Triggers

- **workflow_run**: When "PR Tests" workflow completes
- **pull_request**: When a PR is reopened (resets reviews to allow re-review)
- **workflow_dispatch**: Manual trigger with PR details
- **issue_comment**: When a PR comment contains a plain-text `/review` token (collaborators/owners/members only)

#### The `/review` command

Posting `/review` as plain text in any PR comment re-triggers the full review cycle. This is useful when you want to force a re-review after making changes without reopening the PR, or when the automatic review was skipped.

Security checks applied before the command takes effect:
- The comment must be on a **PR**, not a plain issue (checked via `pull_request.url` field)
- The `/review` token must appear as **plain text** — not inside a fenced code block, inline code, or HTML `<code>` tag (enforced by `has_plain_token.py`)
- The comment author must be a repository **OWNER**, **MEMBER**, or **COLLABORATOR**

When all checks pass, the `agent-reviews-passed` label is removed so the full review cycle runs again.
`/review` also restarts a stopped review loop at round 1; see "Review Rounds and the Stop Rule".

The run ID passed on to `fix-test-failures` is the newest completed PR Tests run for the PR head: its SHA, branch
and head repository. It is not the newest run on the branch, which can be for another commit. If no such run
exists, the run ID is empty.

### Concurrency Control

```yaml
concurrency:
  group: ai-review-${{ branch_name }}
  cancel-in-progress: false  # Complete first review, don't restart
```

### Jobs Flow

```
get-context
     │
     ├─── (reviews_already_passed = true) ──► SKIP (just create commit status)
     │
     ├─── (config_only = true) ──► STREAMLINED (skip to merge-decision)
     │
     ▼
build-devcontainer
     │
     ├──────────────────────────────────────────┐
     │                                          │
     ▼ (tests failed)                           ▼ (tests passed, all run in parallel)
fix-test-failures                    ┌──────────┼──────────┐──────────┐──────────┐
     │                               │          │          │          │          │
     │ (triggers new test run)       ▼          ▼          ▼          ▼          ▼
     │                          design-    ai-       test-    concur-   docs-
     │                          review     review    review   rency-    review
     │                               │          │          │  review        │
     │                               └──────────┼──────────┘──────┘────────┘
     │                                          ▼
     │                                    merge-decision
     │                                          │
     └──────────────────────────────────────────┤
                                                ▼
                                       all-reviews-passed
                                     (adds agent-reviews-passed label)
```

**Devcontainer caching:** To keep AI runs fast while still picking up infrastructure changes, the `build-devcontainer` job hashes the `.devcontainer/` directory on the `main` branch and publishes the build as both `latest` and `treehash-<hash>` in GHCR. If the tree hash tag already exists, the build is skipped and the existing image is reused.

### Draft PR Handling

Draft PRs are completely skipped by the review pipeline to support TDD workflows where tests may intentionally fail during development.

**When a PR is marked as draft:**
- `build-devcontainer` is skipped (no container needed)
- `fix-test-failures` is skipped (allows intentional test failures)
- All review jobs are skipped (design, code, test, concurrency, docs)
- `merge-decision` is skipped
- Summary comment indicates draft status with instructions to mark ready for review
- The `All Required Agent Reviews` commit status is set to `pending` ("Draft PR: agent reviews run when it is marked ready for review"), never `success`. The ruleset requires only that status, so a draft that skipped every review must not look reviewed. `pending` was chosen over posting nothing so the missing check explains itself on the PR page.
- The draft check runs before the `agent-reviews-passed` label check, so a PR that carried the label and was converted back to a draft still gets `pending`, not `success`. The draft run checks that the PR is still a draft before it removes the label and posts pending. If the label survives when the PR is ready for review again, see [Approval Carry-Over](#approval-carry-over) for when a tested head can inherit approval.

**To enable reviews:** Mark the PR as "Ready for review" in GitHub. `pr-tests.yml` listens for `ready_for_review` (in addition to `opened`, `synchronize` and `reopened`), so this starts PR Tests, which then triggers the review pipeline. If the ready run cancels an in-flight draft test run on the same commit, the cancelled completion skips review and repair. `get-context` reads the draft flag from the pull request API at run time, so the new run is not treated as a draft. Converting a PR back to a draft starts nothing; the next push posts a fresh `pending` status.

`make test-ci-draft-review-status` guards both behaviours.

**Use case:** TDD workflows where you want to:
1. Write failing tests first
2. Push to get CI feedback on test structure
3. Implement the feature
4. Mark ready for review when tests pass

### Config-Only PR Optimization

PRs that only modify files in `configs/` receive streamlined review:

| Review Job | Skipped for Config-Only | Reason |
|------------|------------------------|--------|
| design-review | Yes | No design decisions to review |
| ai-review | Yes | No code to review |
| test-review | Yes | No tests to review |
| concurrency-review | Yes | No Go code to analyze |
| docs-review | Yes | Config changes don't need doc updates |
| merge-decision | No | Still runs to validate and approve |

The summary comment indicates the PR type and shows reviews as "⏭️ Skipped (config-only)".

### Review Skip Mechanism

The workflow uses the `agent-reviews-passed` label to avoid reviewing the same commit twice.

1. After all reviews complete successfully, the label is added to the PR
2. A later run skips the full review cycle if the label is present and the current head has a successful `All Required Agent Reviews` commit status or qualifies under [Approval Carry-Over](#approval-carry-over)
3. When a PR is **reopened** or the **/review command** is used, the label is removed to allow re-review

### Approval Carry-Over

An approved PR often starts to conflict with the base branch when another PR merges. The conflict resolver
(`resolve-pr-conflicts` in `ai-assistant.yml`) then merges the base into the PR. An eligible clean merge carries approval over. A conflict resolution gets a scoped review.

`get-context` checks this with git, not with an agent. The approval carries over to the new head when all of
these hold:

- The PR has the `agent-reviews-passed` label. The successful PR Tests run is for the current head SHA, and that SHA’s latest completed `All Required Tests` check is successful.
- Every commit since the approved commit is a merge with two parents, and the second parent is on the base
  branch. At most five merges are followed.
- Each merge is exactly git's own merge of its parents: `git show --remerge-diff` prints nothing.
- The commit below the merges has a successful `All Required Agent Reviews` status.

Then no agent runs. The workflow posts "Approval carried over" to the verified SHA if it is still the PR head and the PR is ready for review.
The same check covers a merge that a person makes, such as the "Update branch" button.

**A conflict resolution gets a review of the resolution only.** The summary marker of the approving round
records its verdict and the reviewed commit. For older markers without a verdict, a successful review status on the recorded SHA identifies an approval. A push after an approval starts a new count at round 1, and its
REVIEW SCOPE is the changes since that commit. For a merge of the base branch, the scope names
`git show --remerge-diff`: the lines where the merge commit differs from git's own merge. The reviewers read
the resolution even when taking the base side removed the change from the PR diff.

A fix commit, rewritten history that drops the approved commit, or a merge from another branch is reviewed
by the same rule: the changes since the approved commit, or the whole PR when that commit is no longer an
ancestor. `make test-ai-pipeline` covers each case with a real git repository.

### Review Rounds and the Stop Rule

A round is one pass of the reviewers and the merge decision. When the merge decision pushes a fix, PR Tests
run on the new head and start the next round. Three rules keep that loop short.

**1. Follow-up reviews use the last reviewed commit.** The first review and an explicit restart cover the
whole PR. A push after a GO starts at round 1 with the previously reviewed SHA as its scope anchor.
The scope includes changes since that commit, plus any blockers the last Merge Decision left unfixed.
Base merges use the remerge diff as described under [Approval Carry-Over](#approval-carry-over).
If the anchor is no longer an ancestor, review the whole PR. For defects in previously reviewed code
outside that scope, open an issue.

**2. A finding names the whole class.** When a finding is one case of a pattern, the reviewer lists every
case in one finding, and the merge decision fixes every case in one push. A later round does not accept a
sibling of an earlier finding. Without this rule, a reviewer can report one call site per round.

**3. The loop stops when agents cannot finish the PR.** After a NO-GO, `all-reviews-passed` stops the loop
when one of these holds:

| Condition | Source |
|-----------|--------|
| The blocker needs the owner's decision | `**Needs owner decision:** yes` in the Merge Decision comment |
| The count of unfixed blockers did not fall | `**Unfixed blockers:** N`, compared with the last round |
| Round 3 ended in NO-GO | the round counter |

To stop the loop, the job adds the `needs-owner-decision` label and posts a "Review Loop Stopped" comment.
While the label is on the PR, a push starts no reviewer, no merge decision, no test repair and no conflict
resolution. The `All Required Agent Reviews` job fails with a message that points to the comment. The fixes
that the Merge Decision pushed stay on the branch.

**To start again**, the owner comments `/review` or reopens the PR. Both remove the label and post a short
"Review loop restarted" comment. The next round is round 1 and reviews the whole PR. The comment saves the
restart, because the reviews can run in a later workflow run, after PR Tests finish.

**Where the state lives.** The Agent Review Summary comment of a complete round carries a hidden marker with
the round number, the reviewed commit, the count of unfixed blockers and the verdict. A round is complete when every
reviewer finished and the merge decision posted its comment in that run. After an incomplete round, the next
run repeats the same round with the same scope, and the stop rule does not apply. The parser ignores a Merge
Decision comment from an earlier run. The stop comment and the restart comment carry markers that reset the
count. The reviewed commit is the PR head when the run started. A reviewer checks out the branch later, so it
can see a newer commit but never an older one; the next round then reviews a little too much, never too little. `get-context` reads only markers in comments from `github-actions[bot]`, so a commenter cannot forge
a round or a commit. A round limit is not a pass: a stopped PR is never approved, only handed over.

`make test-ai-pipeline` covers the round state, the stop rule and the wiring of every agent job.

### Jobs

#### 2.1 `get-context`

Extracts PR and issue context for downstream jobs.

**Outputs**:
- `pr_number`, `pr_title`, `pr_body_b64`: PR details (base64 encoded for special chars)
- `issue_number`, `issue_title`, `issue_body_b64`: Linked issue details
- `tests_passed`: Whether the triggering test run passed
- `fix_attempts`: Number of previous fix attempts (from labels)
- `out_of_scope_triaged`: Whether this commit already had an unrelated failure triaged and re-run
- `triggering_sha`: SHA that triggered the workflow (for conflict detection)
- `reviews_already_passed`: Whether the labeled PR head has a passing review status or qualifies under [Approval Carry-Over](#approval-carry-over)
- `loop_stopped`: Whether the `needs-owner-decision` label stops the review loop for this run
- `review_round`, `prev_blockers`, `head_sha`: Round number, the last round's count of unfixed blockers, and the PR head
- `review_scope_b64`: The REVIEW SCOPE block that every review prompt and `merge-decision.md` includes
- `approval_carried_over`: Whether an earlier approval covers the current head (see "Approval Carry-Over")
- `is_draft`: Whether the PR is a draft (skips auto-fix and all reviews for TDD support)
- `config_only`: Whether the PR only modifies files in `configs/` (skips heavy reviews)
- `has_go_code`: Whether the PR modifies any `.go` files (required for concurrency review)
- `cross_pr_context_b64`: Base64-encoded digest of recent merged PRs and file change history (capped at 15KB), passed to design-review, code-review, and merge-decision

#### 2.2 `fix-test-failures`

Automatically fixes failing tests (up to 3 attempts).

**Condition**: Tests failed AND fix_attempts < 3

**Workflow**:
1. Checks if author pushed newer commits (avoids conflicts)
2. Analyzes failed test logs: `gh run view ${RUN_ID} --log-failed`
3. Identifies root cause (failing tests, coverage < 65%, linting)
4. Fixes issues in code
5. Commits and pushes fix (the pre-commit and pre-push hooks run in the agent container; see "Git hooks for agents that commit")
6. Triggers new PR Tests run
7. If tests pass, triggers AI Code Review
8. If tests still fail, triggers another fix attempt (self-retry)
9. After 3 failed attempts, posts a comment to the PR requesting human intervention

**Scope**: The agent fixes only failures that the PR caused. A failure is out of scope when the failing test
and its package are outside the PR's diff, and nothing in the diff plausibly affects that test. For an
out-of-scope failure (usually a flaky test elsewhere), the agent pushes nothing. It finds or opens an issue for
the test, re-runs the failed jobs once with `gh run rerun --failed`, and comments on the PR. A passing re-run
starts the reviews through the normal `workflow_run` trigger. If the re-run fails again on the same commit,
the comment's commit marker prevents another fix attempt or re-run. If the re-run passes but a genuinely
in-scope failure then appears on the same commit, the guard still blocks further fix attempts — pushing a
new commit is the only escape hatch in that case. On PR #1383, a flaky-test fix pushed into
an unrelated PR conflicted with a separate fix for the same test on `main`.

**Run correlation**: After a fix, the job dispatches PR Tests with `return_run_details` and uses only the run ID
that the dispatch API returns. It never takes the newest run on the branch, which can be an older run or one
started by another push. Before it posts the `All Required Tests` status or starts the next review or fix
attempt, it reads the run again and checks that its repository and head SHA are this repository and the tested
commit. If the dispatch returns no run ID, or the check fails, the job fails and reports
nothing. A cancelled or skipped run reports nothing and starts no fix attempt. A fix on a head branch in another
repository (a fork) is not dispatched, because a dispatch here would test this repository's branch of the same
name; the job fails and a maintainer must test that commit.

**Self-Retry Mechanism**: Because `workflow_run` events don't fire for workflows triggered via `workflow_dispatch`, the fix job manually triggers the next fix attempt when tests still fail. This ensures the retry loop works correctly regardless of how the workflow was initiated.

**Failure Notification**: When all 3 fix attempts are exhausted, a comment is automatically posted to the PR:
- Indicates automated fix failed
- Links to the most recent failed test run
- Requests human intervention

**Labels**: Adds `ai-fix-attempt-N` label to track attempts

**Max Attempts**: 3 (after which human intervention is required)

#### 2.3 `design-review`

Design validation and critical design review specialist. Runs in parallel with other reviews.

**Condition**: Tests passed on current commit (verified via commit status check)

**Pre-Flight Check**: Before running the review, verifies that "All Required Tests" commit status is `success` on the current HEAD. If tests haven't passed, the review is skipped to avoid reviewing broken code that can't be merged anyway.

**Purpose**: This reviewer serves two functions:
1. **Intent Validation**: Two mandatory checks run on every PR:
   - **Alignment check** — did the PR solve the same problem the issue proposed (scope miss)? FAIL is blocking. Both `Alignment check:` and `Scope check:` verdicts always appear at the top of every review comment.
   - **Scope check** — did the PR do too much beyond what was asked (scope creep)?
2. **Design Critique**: Critically reviews the design decisions for quality, trade-offs, and potential issues

**Focus Areas**:
- Does the PR solve the stated problem?
- Are there gaps between requirements and implementation?
- **Alignment check**: Does the PR implement the same algorithm/data sources the linked issue proposed, or does it solve an adjacent/simpler problem? FAIL is blocking. Both `Alignment check:` and `Scope check:` verdicts always appear at the top of every review comment.
- **Scope check** (scope creep): Does the diff match the PR title/issue scope? Flags >300 lines of non-test code beyond what the title implies as BLOCKING scope creep.
- **Production resilience**: New external integrations must have retry logic, appropriate timeouts, and graceful degradation
- **Cross-PR context**: Considers whether the PR contradicts or undermines recently merged changes
- Is this a good design for the problem?
- What predictable challenges or edge cases exist?
- Are there simpler or more robust alternatives?
- Does it fit with existing architecture?

**Reference**: `docs/architecture/ARCHITECTURE.md`, `docs/reference/SHADOW_STATE.md`

**Actions**: Posts design analysis with intent validation, concerns, and suggestions. Does not push fixes (comment-only; merge-decision applies fixes).

#### 2.4 `ai-review`

General code quality review. Runs in parallel with other reviews. Includes cross-PR context to detect divergence from recent changes.

**Condition**: Tests passed

**Focus Areas**:
- Shadow state pattern compliance
- Proper mutex usage for WebSocket writes
- Race conditions
- Code coverage (65% minimum)
- Error wrapping with context
- Table-driven test patterns

**Actions**: Comments on issues found. Does not push fixes (comment-only; merge-decision applies fixes).

#### 2.5 `test-review`

QA-focused test review.

**Condition**: Tests passed on current commit (verified via commit status check)

**Pre-Flight Check**: Before running the review, verifies that "All Required Tests" commit status is `success` on the current HEAD. If tests haven't passed, the review is skipped to avoid reviewing broken code that can't be merged anyway.

**Focus Areas**:
- Missing tests for new features
- Tests with timing dependencies (may fail at certain times of day)
- Slow tests
- Test quality issues
- **Test execution time analysis** (new/modified tests taking >1s or >5s)
- **Anti-pattern detection** (BLOCKING): race conditions in test helpers, assert.Eventually in shared helpers (should be require.Eventually), weakened assertions without justification, dead code path testing, time.Sleep without justification

**Test Performance Analysis**:
The test reviewer analyzes whether PRs increase test execution time:
- Identifies slow tests (>1s) and very slow tests (>5s)
- Checks for unnecessary `time.Sleep` calls, missing `t.Parallel()`, repeated expensive setup
- **PR-specific issues** are fixed directly (add `t.Parallel()`, reduce sleeps, optimize setup)
- **Infrastructure improvements** are filed as GitHub issues for broader test optimization opportunities

**Actions**: Comments on test issues with precise file:line references. Does not push fixes (comment-only; merge-decision applies fixes).

#### 2.6 `concurrency-review`

Specialized concurrency/race condition review.

**Condition**: Tests passed on current commit AND `has_go_code = true` (verified via commit status check and file classification)

**Pre-Flight Check**: Before running the review, verifies that "All Required Tests" commit status is `success` on the current HEAD. If tests haven't passed, the review is skipped to avoid reviewing broken code that can't be merged anyway.

**Focus Areas**:
- Missing mutex locks on shared state
- Incorrect `sync.RWMutex` usage
- WebSocket write serialization (`writeMu`)
- Goroutine leaks (missing context cancellation)
- Channel deadlocks
- **Test code**: Mock servers with shared mutable state, test helpers with unprotected counters/accumulators

**Reference**: `docs/reference/CONCURRENCY_LESSONS.md`

**Actions**: Comments on concurrency issues with precise file:line references. Does not push fixes (comment-only; merge-decision applies fixes).

#### 2.7 `docs-review`

Documentation synchronization review.

**Condition**: Tests passed on current commit (verified via commit status check)

**Pre-Flight Check**: Before running the review, verifies that "All Required Tests" commit status is `success` on the current HEAD. If tests haven't passed, the review is skipped to avoid reviewing broken code that can't be merged anyway.

**Focus Areas**:
| Code Change | Docs to Update |
|-------------|----------------|
| New plugin | VISUAL_ARCHITECTURE.md, ARCHITECTURE.md |
| Plugin removed | VISUAL_ARCHITECTURE.md, ARCHITECTURE.md |
| New Subscribe() | State Variable Dependency Graph |
| State variable added | migration_mapping.md, VISUAL_ARCHITECTURE.md |
| Concurrency fix | CONCURRENCY_LESSONS.md |
| Plugin logic | Relevant logic flow diagram |
| Workflow changes (.github/workflows/*.yml) | AI_GHA_PIPELINES.md |

**Actions**: Comments on needed documentation updates. Does not push fixes (comment-only; merge-decision applies fixes).

#### 2.8 `merge-decision`

Final decision maker that synthesizes all reviews and makes a go/no-go call.

**Condition**: Tests passed on current commit (verified via commit status check), and every review job
finished with `success` or `skipped`. If a reviewer fails, times out, or is cancelled, `merge-decision` does
not run, and `all-reviews-passed` fails. A GO without every review would be a decision made on missing input.

**Pre-Flight Check**: Before running, verifies that "All Required Tests" commit status is `success` on the current HEAD.

**Responsibilities**:
1. Reads all previous review comments on the PR
2. **Addresses all findings** by applying the blocking bar and its explicit rules. Writes `Downgraded:` for an item that fails a condition and is subject to no explicit blocking rule. Fixes blockers where possible. For each "Worth Considering" item, either accepts it with justification, creates a tracking issue, or applies a small fix that adds no new mechanism alongside a blocker fix.
3. **Spot checks** the 2-3 most-changed files to verify reviewers addressed significant changes
4. **Cross-PR check**: Verifies the PR doesn't conflict with or undermine recently merged changes
5. Checks for merge conflicts with main branch
6. Resolves merge conflicts if the PR should be merged
7. Makes a GO/NO-GO decision based on all review results and its own verification

**Blocking bar.** The five review prompts and `merge-decision.md` carry the same `BLOCKING BAR` block. A finding blocks when it is in the PR, normal operation reaches it, and the result matters. Explicit blocking rules also apply, subject to their stated exceptions. From round 2 the finding must also be inside the REVIEW SCOPE. The block also holds the rule to report a whole class of defect in one finding. Edit the block in all six prompts together.

**Override rule.** The merge-decision agent applies the same conditions and explicit rules to its own findings. An unfixed blocker requires NO-GO regardless of individual approvals.

**Decision criteria** apply to the branch after the agent's fixes.

- **GO** when all blockers are fixed, any required evidence check passed, tests pass, and the branch has no unresolved merge conflicts.
- **NO-GO** when a blocker remains unfixed, a required evidence check fails, tests fail, or merge conflicts cannot be resolved.

**Replay rule scope**: Reviewers ask a code bug fix to replay the first wrong production event and the path the fix changes, not the whole incident. They do not ask a config-only change for a replay.

**Actions**: Applies fixes identified by reviewers, resolves merge conflicts, and posts a final comment with the merge decision (🟢 GO or 🔴 NO-GO). It pushes every fix it makes, on GO and on NO-GO: the container is deleted at the end of the job, so an unpushed fix is lost and the next round repeats the same findings. This is the **only agent that pushes commits** in the review pipeline.

**Output.** The parser reads every page of PR comments and uses the last comment that matches the Merge Decision heading. The job passes the parsed verdict (`GO` or `NO-GO`) to `all-reviews-passed`. It also passes the `**Unfixed blockers:**` count and the `**Needs owner decision:**` answer, which the stop rule reads. On `yes`, the comment has a "Decision for the owner" section with the question and the options.

#### Agent containers and timeouts

`run-ci-agent` starts each agent with `docker run` on the host's Docker daemon. The container is not a child
of the job. When a job times out or is cancelled, the runner kills only the `docker` client process. So the
action names each container and stops it in an `if: always()` step. It also passes `--init`, so a forwarded
SIGTERM reaches the agent. Without these, a timed-out reviewer keeps running and posts its review after the
merge decision (this happened on PR #1366).

#### Git hooks for agents that commit

Four prompts commit or push: `resolve-issue.md`, `resolve-pr-conflicts.md` (two call sites),
`merge-decision.md` and `fix-test-failures.md`. In every one, the agent runs `git commit` and `git push`
itself, inside the agent container. That container has Go, so the repo's hooks can run there.

- **Activation.** The `pre_script` of each of those call sites runs `bash .githooks/install-hooks.sh`.
  If the installer fails (for example, a PR branch deleted it), the job warns and the agent still starts, so a broken branch cannot lock out the agent that would repair it. The installer links `.githooks/pre-commit` and `.githooks/pre-push` into `.git/hooks`. The agent's own commit and
  push then run the hooks, and the agent sees the output and can fix the cause. The repo sets no
  `core.hooksPath`; the symlinks do the job. The links live in the checkout that the runner shares, so the
  runner can see them too.
- **The runner never runs the hooks.** The runner container has no Go. No workflow `run:` step commits or
  pushes, so nothing on the runner starts a hook. Publishing is the agent's push, not a runner step.
- **What the push tests.** `pre-push` tests the working tree, not one commit. The four prompts therefore
  require a clean tree (`git status --porcelain` prints nothing), no edit between the last rebase or merge and
  the push, and `--no-verify` never. The push is the final hook run.
- **Conflict jobs.** `resolve-pr-conflicts.md` requires `make pre-commit` on the merged tree before the merge
  commit. It pushes without force. A non-fast-forward rejection means the author pushed; a hook failure means
  fix, amend the merge commit and push again; a network error means retry once, then report.
- **Time.** The hooks run inside the job's existing timeout. They share the test cache with
  `make unit-tests` and `make integration-tests`, so a run that already passed those is cheap.
- **Guard test.** `make test-ci-agent-hooks` (`.github/ci/test_agent_hooks.py`) fails if a committing agent
  call site skips the install, if a runner step commits or pushes, or if a prompt drops the rules above.
  The `Detect Changes` job in `pr-tests.yml` runs it.

#### 2.9 `all-reviews-passed`

Aggregator job for branch protection.

**Purpose**: Creates a single status check that indicates all reviews completed AND the merge decision is GO

**Creates Commit Status**: `All Required Agent Reviews` on the PR head SHA

**Merge Decision Check**: This job checks the actual merge decision output from `merge-decision`, not just whether the job succeeded. If the merge decision is `NO-GO`, the workflow fails even if all review jobs completed successfully. This ensures the summary accurately reflects whether the PR is ready to merge.

**Summary status line**: The summary comment says "✅ All reviews passed" only when this job's check passed.
A GO verdict alone is not enough. If any review job failed or was cancelled, the status line shows ❌.

**Post-Review Actions**:
1. Creates the `All Required Agent Reviews` commit status
2. Adds the `agent-reviews-passed` label to the PR (only when merge decision is GO)
3. Posts a summary comment showing all agent statuses in a table format, including the actual merge decision verdict (🟢 GO or 🔴 NO-GO), the round number and the hidden round marker
4. Removes the `needs-owner-decision` label on `/review` or reopen
5. Applies the stop rule after a NO-GO (see "Review Rounds and the Stop Rule")

---

## 3. PR Tests (`pr-tests.yml`)

Standard test workflow that gates merging and triggers AI reviews. Jobs run on GitHub-hosted `ubuntu-latest` runners.

**Fork PR blocking:** Fork PRs are blocked at the `changes` gate job. The `all-tests-passed` aggregator job also includes the fork check directly since it uses `if: always()` which bypasses dependency skipping. Maintainers must manually test fork contributions.

### Triggers

- Pull requests to any branch (same-repo only; fork PRs are skipped)
- Manual trigger with optional ref

### Jobs

| Job | Description |
|-----|-------------|
| `changes` | Classifies changed files into a tier (docs/scoped/full), detects code/docker paths, and runs the AI Code Review workflow-step tests for every eligible tier |
| `style-checks` | Go formatting, linting (`make ci-style-checks`) |
| `unit-tests` | Unit tests with coverage (`make unit-tests-impl`) |
| `integration-tests` | Integration test suite (`make integration-tests-impl`) |
| `config-tests` | YAML validation, Spotify URI checks |
| `diagram-validation` | Generated diagram freshness for PRs matching the code filter (`make validate-diagrams`) |
| `docker-build` | Build validation + smoke test (DEV_MODE) |
| `agents-md-size` | Runs `make validate-agents-md` after `changes` succeeds, for every eligible tier |
| `all-tests-passed` | Aggregates required results for branch protection and requires the size check to succeed |

### Docker Smoke Test

The `docker-build` job includes a container startup smoke test:
1. Starts the container in `DEV_MODE` (uses mock Home Assistant server)
2. Waits up to 30 seconds for the container to become healthy
3. Verifies the `/health` endpoint responds
4. Checks `/dashboard` and `/api/shadow` endpoints (non-fatal)

This catches initialization panics that wouldn't be detected by unit tests alone.

### Path Filtering and Tier Classification

A workflow-step test failure fails the `changes` gate. Run `make test-ai-pipeline` locally to reproduce the check.

The `changes` job runs `.githooks/classify-changes.sh` (the same script the pre-push hook uses) to sort changed files into a tier:

| Tier | When | What the tier skips |
|------|------|---------------------|
| `docs` | Only docs/markdown changed | Go tests. PR CI runs the size check. The local pre-push hook runs diagram validation and the size check. |
| `scoped` | Only config files that no integration test reads from disk changed | Full unit and integration suites; only runs unit tests of the packages that read the changed configs |
| `full` | Anything else, or any doubt | Nothing — runs everything |

Only `tier=full` triggers both the `unit-tests` and `integration-tests` jobs. `tier=scoped` runs a narrowed unit-test step directly. `tier=docs` skips both. Any unknown or unclassified change defaults to `full`.

The `changes` job also detects broader path groups for optional jobs:
- `code`: `homeautomation-go/**`, `configs/**`, `.github/workflows/**`
- `docker`: Dockerfile, go.mod, go.sum, *.go, configs

---

## 4. AI Diagnose Workflow Failure (`ai-diagnose-workflow-failure.yml`)

Automatically diagnoses workflow failures to determine if they're GitHub Actions configuration problems (which need issues filed) versus normal test/code failures (which are handled by the existing review pipeline).

### Triggers

- **workflow_run**: When any monitored workflow completes with failure
  - PR Tests
  - Build and Push Docker Image
  - Publish-Screenshots
  - Trigger Private Security Rebuild
  - Notify Private Repo of PR Merge
  - AI Assistant
  - AI Code Review

### Concurrency Control

```yaml
concurrency:
  group: diagnose-failure-${{ workflow_run.id }}
  cancel-in-progress: false
```

### Jobs

#### 4.1 `build-devcontainer`

Builds the devcontainer from the `main` branch when needed, tagging the resulting image with both `latest` and `treehash-<hash>`. If a matching tree hash tag already exists in GHCR, the job skips the rebuild and reuses the cached image, keeping diagnosis runs fast while still updating whenever `.devcontainer/` changes land on `main`.

#### 4.2 `check-failure`

Pre-flight checks before running diagnosis.

**Checks**:
1. Workflow actually failed (not success, cancelled, or skipped)
2. Not diagnosing the diagnosis workflow itself (prevents infinite loops)
3. No existing open issue for this workflow run

**Outputs**: Workflow metadata for the diagnosis job

#### 4.3 `diagnose-failure`

Runs the AI assistant to analyze the failure and classify it.

**Classification Categories**:

| Category | Description | Action |
|----------|-------------|--------|
| `TEST_FAILURE` | Unit tests, integration tests, code compilation | No issue - handled by AI Code Review |
| `CONFIG_FAILURE` | Issues in configs/ (YAML validation, etc.) | No issue - handled by AI Code Review |
| `INFRASTRUCTURE_FAILURE` | Transient external service availability issues | No issue - self-resolves |
| `ACTIONS_FAILURE` | GitHub Actions workflow definition problems | **Create issue** |

**ACTIONS_FAILURE Examples** (issues created):
- Workflow YAML syntax errors
- Missing or invalid action references
- Invalid triggers or event configurations
- Missing required secrets or environment variables
- Permission issues with GitHub tokens
- Docker build failures in workflow steps (not Dockerfile)
- Job dependency issues
- Runner environment issues

**INFRASTRUCTURE_FAILURE Examples** (no issue - transient):
- GitHub Cache Service errors (502, 503, timeouts, EOF)
- Container registry availability issues (MCR, GHCR, Docker Hub)
- Network connectivity issues (EOF, connection reset, timeouts)
- Rate limiting from external services
- DNS resolution or TLS/SSL handshake failures to external services

**NOT ACTIONS_FAILURE** (no issue):
- Go test failures (`make unit-tests`, `make integration-tests`)
- Code compilation errors (`go build`)
- Style/lint check failures (staticcheck, gofmt)
- Coverage below threshold
- Application Dockerfile build failures

### Issue Format

When an `ACTIONS_FAILURE` is detected, an issue is created with:
- Title: `Workflow Failure: {workflow_name} run #{run_id} - Actions Configuration Issue`
- Labels: `bug`, `github-actions`
- Body: Failure analysis, relevant logs, suggested fix, files to review

---

## 5. HA Deprecation Check (`ha-deprecation-check.yml`)

Proactively scans Home Assistant release notes for deprecated APIs and checks if the codebase uses them. Creates GitHub issues for any deprecated usage found, which the existing `resolve-issue` job in `ai-assistant.yml` will auto-fix.

### Triggers

- **Schedule**: 5th of each month at 10am UTC (HA typically releases on the first Wednesday)
- **Manual**: `workflow_dispatch` with optional `ha_version` input (validated as `YYYY.M[.P]`) to check a specific release

### Concurrency Control

```yaml
concurrency:
  group: ha-deprecation-check
  cancel-in-progress: true
```

### Jobs

#### 5.1 `build-devcontainer`

Checks if the devcontainer image already exists in GHCR and only builds if missing. Since this is a monthly job, it relies on other workflows (`ai-assistant.yml`, `pr-tests.yml`) to keep the image up to date.

#### 5.2 `check-deprecations`

Runs the AI assistant to perform a three-phase check:

1. **Gather Deprecations**: Fetches HA release notes from the blog, looking for deprecated service calls, entity attributes, WebSocket API changes, and renamed parameters
2. **Scan Codebase**: Searches plugin code and configs for usage of any deprecated APIs found
3. **Report**: Creates one GitHub issue per deprecated API found (with `ha-deprecation` label), skipping duplicates

**Issue Integration**: Issues are created with the standard `ha-deprecation` label; the `resolve-issue` job in `ai-assistant.yml` now fires automatically on every newly opened issue by an authorized actor (no keyword opt-in required), so these issues are picked up and turned into fix PRs as soon as they're created.

**Token Note**: Uses `WORKFLOW_PAT` (not `GITHUB_TOKEN`) so created issues trigger the `resolve-issue` workflow.

**Result Codes**:

| Result | Meaning |
|--------|---------|
| `NO_DEPRECATIONS_FOUND` | Codebase is up to date |
| `ISSUES_CREATED <N>` | Created N issues for deprecated API usage |
| `ALL_DUPLICATES` | Deprecations found but already tracked in existing issues |
| `FETCH_FAILED` | Could not retrieve HA release notes (workflow fails) |
| Unrecognized | Could not parse AI output (workflow fails) |

### Artifacts

- `deprecation-check-output`: Full AI output in JSONL format
- Retention: 30 days (longer than default since this runs monthly)

---

## Required Secrets

| Secret | Used By | Purpose |
|--------|---------|---------|
| `ANTHROPIC_API_KEY` | ai-assistant.yml, ai-code-review.yml, ai-diagnose-workflow-failure.yml, ha-deprecation-check.yml | Authenticates the Claude Code CLI via the self-hosted LiteLLM Anthropic-compatible passthrough |
| `WORKFLOW_PAT` | ai-assistant.yml, ai-code-review.yml, ha-deprecation-check.yml, update-ai-clis.yml | Push workflow file changes, create PRs/issues that trigger workflows |
| `PRIVATE_REPO_TRIGGER_TOKEN` | notify-pr-merged.yml | Cross-repo workflow triggers |

The workflows also pass `ANTHROPIC_BASE_URL=https://llm.featherback-mermaid.ts.net/anthropic/` into the devcontainer so the CLI hits the LiteLLM proxy rather than the public Anthropic API.

### Why `WORKFLOW_PAT`?

GitHub's `GITHUB_TOKEN` has limitations:
1. Cannot push changes to workflow files (`.github/workflows/`)
2. PRs created with `GITHUB_TOKEN` don't trigger other workflows

The `WORKFLOW_PAT` is a Personal Access Token with `repo` and `workflow` scopes.

---

## Branch Protection Integration

The workflows create commit statuses that can be used in branch protection rules:

| Status Context | Created By | When |
|----------------|------------|------|
| `All Required Tests` | fix-test-failures | After automated fix passes tests |
| `All Required Agent Reviews` | all-reviews-passed | After all review jobs complete |

### Recommended Branch Protection Settings

```yaml
Required status checks:
  - "All Required Tests"
  - "All Required Agent Reviews"

Required approvals: 0  # AI assistant provides automated review
```

---

## Debugging

### View Conversation Logs

1. Go to the workflow run in GitHub Actions
2. Download the `ai-conversation-log` artifact
3. Parse the JSONL file for the full conversation

### Common Issues

| Issue | Cause | Solution |
|-------|-------|----------|
| "Detected newer commits - aborting" | Author pushed while AI was fixing | Normal - AI yields to human |
| Max fix attempts reached | Tests keep failing after 3 tries | Human intervention needed (PR will have a comment) |
| "Automated Fix Failed" comment | All 3 fix attempts exhausted | Review the linked test run, fix manually |
| Review job skipped | Tests haven't passed on current commit | Wait for tests to pass or fix them first |
| Reviews skipped with "already passed" | Approval label and passing review status on the current head | Close and reopen PR to re-run reviews |
| Reviews skipped (draft PR) | PR is marked as draft | Mark PR as "Ready for review" to enable reviews |
| Reviews skipped (config-only) | PR only modifies `configs/` files | Expected - config PRs use streamlined review |
| Devcontainer build slow | First run or cache miss | Subsequent runs use cached image; builds are skipped entirely when `.devcontainer/` files are unchanged |
| AI doesn't respond on a comment | Body missing a plain-text `/autoresolve` token, or token is inside a code block / link | Post a comment with `/autoresolve` as plain text (not inside backticks or a markdown link) |
| AI didn't run on a newly opened issue | Issue author is not an OWNER / MEMBER / COLLABORATOR | Check the `authorize` job logs — external contributors' issues are intentionally skipped |
| Want to re-run AI on an issue after it finished | `resolve-issue` only fires once per issue open | Remove the `ai-started` label from the (still-open) issue — that re-fires `resolve-issue` |
| Automatic dispatch skipped a DIRTY PR | The PR is a draft or its current head lacks a successful review status. See [resolver eligibility](#13-resolve-pr-conflicts). | Use `/autoresolve` to request resolution manually |
| `resolve-pr-conflicts` skipped a DIRTY PR | PR has the `ai-resolving` label (a previous run is still in flight, or crashed without cleanup) | Wait for the in-flight run, or hand-remove the label and post `/autoresolve` on the PR |
| `resolve-pr-conflicts` aborted with "head moved" | Author pushed to the PR branch while the agent was working | Normal — the agent yields to humans. Re-comment `/autoresolve` once your push has landed |
| Workflow failure issue not created | Diagnosed as TEST_FAILURE or CONFIG_FAILURE | Expected - these are handled by AI Code Review |

### Manual Triggers

All workflows support `workflow_dispatch` for manual testing:

```bash
# Trigger AI Code Review manually
gh workflow run "AI Code Review" \
  -f head_ref="your-branch" \
  -f head_repo="owner/repo" \
  -f pr_number="123" \
  -f tests_passed="true" \
  -f run_id="12345678"
```

---

## Architecture Decisions

### Model Selection

Most pipelines invoke Claude Code CLI with `claude-sonnet-4-6` via the self-hosted LiteLLM Anthropic-compatible passthrough. The `resolve-issue` job in `ai-assistant.yml` is the exception — it runs the Codex CLI against `gpt-5.5` via the LiteLLM OpenAI-compatible passthrough.

The model for each path is overridable per-workflow via env vars passed into the run-ci-agent composite action: `CODEX_MODEL` (codex path) and `CLAUDE_MODEL` (claude path). Defaults live in `.devcontainer/configure-ai.sh` (codex) and `.devcontainer/run-ai.sh` (claude).

| Pipeline/Job | Tool | Model | Rationale |
|-------------|------|-------|-----------|
| `ai-assistant.yml` resolve-issue | codex | `gpt-5.5` | Issue resolution; uses Codex per cross-repo alignment |
| `ai-code-review.yml` review and merge jobs | claude | `claude-sonnet-4-6` | Consistent review quality across the pipeline |
| `ai-diagnose-workflow-failure.yml` | claude | `claude-sonnet-4-6` | Failure triage and classification |
| `ha-deprecation-check.yml` | claude | `claude-sonnet-4-6` | Release-note scanning and issue creation |

The workflow display names are `AI Assistant`, `AI Code Review`, and `AI Diagnose Workflow Failure`, with filenames `ai-assistant.yml`, `ai-code-review.yml`, and `ai-diagnose-workflow-failure.yml`. Plumbing is tool-agnostic so the underlying CLI can be swapped without renaming anything.

### Swapping the Backing AI Tool

The pipelines route every CLI invocation through `.devcontainer/run-ai.sh`, which reads `.devcontainer/ai-tool.env` to decide which tool to actually run. There are two ways to swap the tool:

**Global swap (all jobs):** A one-file change to `ai-tool.env`:

1. Edit `.devcontainer/ai-tool.env` and change `AI_TOOL` to the desired value (currently `claude` or `codex`). The `AI_BASE_URL` for that tool is selected automatically by the `case` block in the same file.
2. If the new tool needs a different API key, update the `ANTHROPIC_API_KEY` secret value in GitHub Actions settings — the secret name is kept for historical reasons, but the value can hold whatever key the new tool needs. (Workflow env blocks map it to a generic `AI_API_KEY` that `run-ai.sh` re-exports under the tool-specific env var name.)
3. Rebuild the devcontainer image once so the next CI run picks up the new `ai-tool.env`.

**Per-job override (individual jobs only):** Individual jobs can override the tool and model by injecting variables into the workflow's `env-file` block. For example, to run a specific job with Codex at a particular model version:

```yaml
env-file: |
  AI_TOOL=codex
  CODEX_MODEL=gpt-5.5
```

The equivalent override for Claude is `AI_TOOL=claude` with `CLAUDE_MODEL=claude-sonnet-4-6`. These env vars are picked up by `configure-ai.sh` (which writes the tool-specific on-disk config) and `run-ai.sh` (which selects the right CLI invocation). Per-job overrides take precedence over the global `ai-tool.env` defaults.

What each script does on a swap:

- **`ai-tool.env`** — Single source of truth for `AI_TOOL` + `AI_BASE_URL`. Sourced by both scripts below.
- **`configure-ai.sh`** — Verifies the selected tool's binary is in the devcontainer image, picks a matching bot git identity (`claude[bot]` / `codex[bot]`) with an email using the RFC 6761 `.invalid` TLD (e.g. `claude-bot@ci.invalid`) so it cannot map to any GitHub account and avoids tripping the first-time contributor gate, and writes any on-disk config the CLI requires (e.g. `~/.codex/config.toml`).
- **`run-ai.sh`** — Takes `$PROMPT` as `$1`, exports the right tool-specific env vars (`ANTHROPIC_API_KEY` / `ANTHROPIC_BASE_URL` for Claude, `OPENAI_API_KEY` for Codex), and `exec`s the CLI with the right flags.

Adding a new tool (e.g. a different backend) requires adding a `case` arm to both `configure-ai.sh` and `run-ai.sh`, plus baking the tool's binary into the devcontainer Dockerfile. Workflow YAML files do **not** need to change.

### Why Devcontainers?

1. **Consistent Environment**: Same tools and dependencies across all runs
2. **Caching**: Devcontainer image is cached in GHCR for fast startup
3. **Tool Access**: The AI assistant runs with full access to git, gh CLI, make, go, etc.

### Why Parallel Reviews?

The review jobs run in parallel (after context gathering and devcontainer build) to reduce wall-clock time from ~45 min to ~15-20 min. To prevent git conflicts from concurrent pushes:
1. All 5 parallel reviewers are **comment-only** — they have `contents: read` permissions and are explicitly instructed not to push
2. The merge-decision agent is the **sole agent that pushes fixes**, running sequentially after all reviews complete
3. This eliminates the conflict risk entirely while preserving the ability to auto-fix issues

### Why Max 3 Fix Attempts?

- Prevents infinite loops if the issue can't be fixed automatically
- Leaves clear trail via labels (`ai-fix-attempt-1`, etc.)
- Human can review after 3 attempts

### Why Artifact Upload on `always()`?

Conversation logs are uploaded even on failure to help debug:
- What the AI tried
- Where it failed
- Full context for investigation

---

## Extending the Pipelines

### Adding a New Review Specialist

1. Add a new job that depends on `get-context` and `build-devcontainer` (runs in parallel with other reviews)
2. Follow the pattern:
   ```yaml
   new-review:
     needs: [get-context, build-devcontainer]
     if: |
       needs.get-context.outputs.pr_number != '' &&
       needs.get-context.outputs.reviews_already_passed != 'true' &&
       needs.get-context.outputs.tests_passed == 'true'
     # ... steps ...
   ```
3. Add to `merge-decision` needs to include the new reviewer's result
4. Add to `all-reviews-passed` needs and check
5. Add to the summary comment in `all-reviews-passed`
6. Document the new reviewer's focus area in this file

### Modifying AI Prompts

Prompts live in `.github/ci/prompts/`. Every agent gets the shared preamble
(`_preamble.md`) prepended automatically before its own prompt file.
The preamble sets up production-log tools (Loki, InfluxDB) and the
"Check the Story Against Production Evidence" instruction for all agents.

Agent-specific prompts follow the preamble and have three key sections:
- `YOUR TASK`: What the agent should do
- `IMPORTANT RULES`: Repository-specific constraints
- Post-task actions: How to report results

To add an instruction that applies to ALL agents, edit `_preamble.md`.
To change one agent's behaviour, edit its own `.md` file.

---

## Related Documentation

- [CI_CD_SECURITY.md](./CI_CD_SECURITY.md) - **Security model for AI-powered workflows** (authorization, threat model)
- [BRANCH_PROTECTION.md](./BRANCH_PROTECTION.md) - Branch protection setup
- [DOCKER.md](./DOCKER.md) - Container image details
- [../reference/SHADOW_STATE.md](../reference/SHADOW_STATE.md) - Pattern the AI assistant reviews for
- [../reference/CONCURRENCY_LESSONS.md](../reference/CONCURRENCY_LESSONS.md) - Concurrency reviewer reference
