# AI GitHub Actions Pipelines

This document describes the AI-assistant-backed GitHub Actions pipelines in this repository. These pipelines enable AI-powered issue resolution, PR creation, code review, and automated test failure fixes.

The pipeline plumbing (file names, job names, labels, slash commands, branch prefix) is tool-agnostic: the underlying AI tool can be swapped without renaming anything. Agent commits carry the bot identity that `configure-ai.sh` sets for the tool in use (for example `codex[bot]` with an `.invalid` email). That address maps to no GitHub account, so it does not trip GitHub's "require approval for first-time contributors" gate.

## Overview

For a short introduction to the review design and its trade-offs, read
[REVIEW_PIPELINE_OVERVIEW.md](./REVIEW_PIPELINE_OVERVIEW.md) first.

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

## Shared Pipeline

The review pipeline and the assistant are reusable workflows. This repository holds the only copy. Another
repository calls them and passes a few inputs. A pipeline change then happens once and is reviewed once.

| Part | File | Who owns it |
|------|------|-------------|
| Review jobs | `.github/workflows/agent-code-review.yml` (`workflow_call`) | shared |
| Assistant jobs | `.github/workflows/agent-assistant.yml` (`workflow_call`) | shared |
| Agent runner, hook gate | `.github/actions/run-ci-agent/` | shared |
| Shared steps of the reviewer jobs | `.github/actions/run-reviewer/` | shared |
| Agent CLI setup | `.devcontainer/ai-tool.env`, `configure-ai.sh`, `run-ai.sh` | shared |
| Prompts | `.github/ci/prompts/` | shared |
| Helper scripts | `.github/scripts/` | shared |
| Triggers, concurrency, permissions, inputs | `ai-code-review.yml`, `ai-assistant.yml` | each repository |
| Rules for agents | `.github/ci/repo-rules.md` | each repository |
| Paths that always get the full review | `.github/ci/critical-paths.txt` (optional) | each repository |

**Inputs.** Each caller passes these:

| Input | Meaning |
|-------|---------|
| `ci_image` | The CI agent image of the calling repository |
| `setup_command` | Makes a checkout ready to build and activates the git hooks. Every agent job runs it in its container |
| `issue_branch_prefix` | Branch prefix of the PRs that the issue agent opens. Default `ai/issue-` |
| `merge_issue_prs_on_go` | Review only. `true` squash-merges those PRs on a GO, but only into the default branch. Default `false` |
| `loki_url` | Optional Loki address |

The secrets `WORKFLOW_PAT` and `AI_API_KEY` are passed by name.

**Rules for agents.** The action puts `.github/ci/repo-rules.md` between the preamble and the prompt. Put a rule
there when it holds for one repository only: the coverage minimum, a naming rule, where a document lives. The
file is read from the caller’s default branch, so an old branch gets the current rules. If the file is
absent there, the repository rules section is empty. Keep repository facts out of the shared prompts.
The file also holds the repository's **risk profile**: its critical paths, the results that are severe, and
the edge cases it accepts. The shared blocking bar reads those entries (see "Blocking bar" under
[2.8](#28-merge-decision)). Without them, only exposed private data and an unnoticed, lasting wrong state
make an edge case a blocker.

**What a calling repository must have:**

- The caller files `.github/workflows/ai-code-review.yml` (name `AI Code Review`) and
  `.github/workflows/pr-tests.yml` (name `PR Tests`). The shared workflow starts both by name.
- A job named `All Required Tests` in PR Tests.
- Every event type that the callers and `pr-tests.yml` here listen for. A missing type turns that path off without
  an error. For example, without `issues: unlabeled` the removal of `ai-started` starts nothing.
- A concurrency group in PR Tests for the branch and commit, with `cancel-in-progress: true`. Otherwise a draft that
  becomes ready can finish PR Tests twice on one commit, and the reviews start twice.
- The make targets `unit-tests`, `integration-tests` and `pre-commit`, and the hook `.githooks/pre-push`.
- `scripts/loki-query.sh` and `scripts/influx-query.sh`.
- Self-hosted runners with the labels `self-hosted` and `homelab`.

**Which revision runs.** `get-context` (review) and `authorize` or `prepare-targets` (assistant) read
`job.workflow_repository` and `job.workflow_sha`: the repository and commit of the shared workflow file. Every
job checks the prompts, scripts and action out from there into `.git/ci-pipeline`. So the workflow and its
files always match, and a PR branch cannot change the prompt that reviews it. `github.workflow_sha` would be
wrong here, because it names the caller's commit.

**Names of the checks.** A job in a called workflow shows up as `<caller job> / <job>`, for example
`review / All Required Agent Reviews`. The required check is the commit status `All Required Agent Reviews`,
which the pipeline posts itself.

**Permissions.** The caller's `permissions` are the upper limit. A called job that asks for more fails the whole
run at startup. `make test-ai-pipeline` checks this repository's callers.

### Downstream Config Hand-Off

Deployment config lives in a private downstream repository, so a PR here cannot supply it. The hand-off is:

1. The public PR adds an opt-in feature that is inert without the config. Its body has a `Downstream config:`
   section that names the keys and what each controls, with no values. `.github/ci/repo-rules.md` states when
   reviewers treat the missing config as a merge note.
2. A same-repository PR merges. `notify-pr-merged.yml` notifies the private repository.
3. The private repository's sync review files an `[Upstream Sync]` issue.
4. Its issue agent opens the private config PR. It takes values only from private sources, and asks the owner
   when a value is missing.

Fork PR merges do not send the notification. When merging a fork PR with a `Downstream config:` section,
the maintainer must open a private config request manually and link the public PR.

**The feature is merged but off until the private PR merges and is deployed.** A local session with private
access may open the private PR itself. It links the public PR, so the sync review files no second request.

### Changing the Pipeline Safely

`workflow_run` and `issue_comment` events run the workflow file from `main`. A broken merge to `main` therefore
breaks the review of the PR that would fix it. Two rules limit the damage.

1. **Other repositories pin a tag.** They call `...@agent-pipeline-v1`, not `@main`. A merge here changes
   nothing for them. After the new version has reviewed a PR here, move the tag:

   ```bash
   git fetch origin main
   git tag -f agent-pipeline-v1 origin/main
   git push -f origin agent-pipeline-v1
   ```

   To roll back, move the tag to the older commit. For a change that a caller must adapt to, such as a new
   required input, start `agent-pipeline-v2`.

2. **Try a risky change before the merge.** A `workflow_dispatch` run takes the workflow file from the branch
   you name. It reviews the given PR with the pipeline of that branch:

   ```bash
   gh workflow run ai-code-review.yml --ref <pipeline-branch> \
     -f pr_number=<N> -f head_ref=<branch of PR N> -f head_repo=<owner/repo> \
     -f tests_passed=true -f run_id=<PR Tests run of PR N>
   ```

   On a draft PR this runs no agent. It checks only that the workflow starts, reads its own revision and posts
   the pending status. The same command with `--ref <older branch>` reviews a repair PR when `main` is broken.

---

## Workflow Files

| Workflow | File | Trigger | Purpose |
|----------|------|---------|---------|
| Agent Assistant (shared) | `agent-assistant.yml` | `workflow_call` | The jobs of AI Assistant |
| Agent Code Review (shared) | `agent-code-review.yml` | `workflow_call` | The jobs of AI Code Review |
| AI Assistant | `ai-assistant.yml` | New issues, ai-started label removal, `/autoresolve` comments, pushes to main | Auto-resolve issues, merge the base into conflicting PRs |
| AI Code Review | `ai-code-review.yml` | PR Tests completion, PR reopened, `/review` comment | Multi-agent code review, fix failures, merge decision |
| PR Tests | `pr-tests.yml` | PRs, pushes to all branches | Run tests, trigger review pipeline |
| AI Diagnose Workflow Failure | `ai-diagnose-workflow-failure.yml` | Failure of a monitored workflow | Diagnose the failure, file an issue when nothing else follows it |
| Update AI CLI Versions | `update-ai-clis.yml` | Weekly schedule, manual dispatch | Open PRs for newer CLI versions and newer models |
| HA Deprecation Check | `ha-deprecation-check.yml` | Monthly schedule, manual dispatch | Scan HA release notes for deprecated APIs, create issues |

---

## 1. AI Assistant (`ai-assistant.yml`)

The main workflow that enables the AI assistant to respond to requests and automatically resolve issues.

### Triggers

The workflow has four primary trigger paths:

- **Issue opened / assigned** (`issues: opened` / `issues: assigned`): Any issue opened by an authorized actor (OWNER / MEMBER / COLLABORATOR) fires the AI automatically. **No opt-in keyword required** in the title or body. This is the primary path for "please fix this." Routed to `resolve-issue`.
- **`ai-started` label removed** (`issues: unlabeled`): The `resolve-issue` job stamps every issue it processes with an `ai-started` label. Removing that label from an open issue is the "try again" gesture — it re-fires the `resolve-issue` job so the AI takes another pass. If the earlier attempt opened a PR, close that PR first: an open or merged PR for the issue also stops a new attempt. The unlabeled trigger is ignored unless the removed label is literally `ai-started` **and** the issue is still open.
- **`/autoresolve` in a comment** (fallback): When a comment contains a plain-text `/autoresolve` token, the AI fires against that comment's context. On an **issue**, it routes to `resolve-issue` (open a PR for the issue). On a **PR**, it routes to `resolve-pr-conflicts` (merge the base into the PR branch, resolve conflicts, run tests, push without force). The `authorize` job strips fenced code blocks, inline code, HTML `<code>` blocks, markdown links, and HTML `<a>` links before searching for the token, so pasted examples and docs never retrigger the workflow.
- **Push to `main`** (auto-fire conflicts): Every merge to `main` runs `prepare-targets`, which scans open PRs for `mergeStateStatus == DIRTY` and dispatches `resolve-pr-conflicts` for eligible PRs. See [resolver eligibility](#13-resolve-pr-conflicts). This catches the common case where parallel PRs touch overlapping files — as one merges, the rest flip to DIRTY without any explicit user action. GitHub does not emit a dedicated "PR became DIRTY" event, so push-to-main is the closest reliable signal. There is no authorization gate on this path; branch protection on `main` already restricts who can push.

Why `/autoresolve` and not `@something`? `@ai`, `@autoresolve`, and similar tags are all real GitHub usernames — using them in comments would ping live users. The slash-command style is unambiguously a bot directive and pings nobody.

The authorize job also short-circuits any comment whose body matches a known auto-generated review heading (e.g. `## Code Review`, `## Merge Decision`). This prevents the code-review pipeline from recursively triggering the AI with its own output.

- **`repository_dispatch: resolve-issue`** (optional): Another workflow queues an issue with `client_payload.issue_number` and `issue_title`. An issue that a workflow creates does not reliably fire the `issues` event. A repository turns this path on by listing the trigger in its caller.

**Start guard.** Before the agent starts, `issue_resolve_guard.py` checks the issue. The job skips the agent when the issue is closed, when it has the `ai-started` label, or when a PR on the issue's branch is open or merged. If the check itself fails, the job fails and no agent starts.

### Concurrency Control

Concurrency is scoped per job, not at the workflow level, so the issue and PR-conflict paths don't interfere:

```yaml
# resolve-issue (issue events)
concurrency:
  group: ai-resolve-issue-${{ issue_number }}
  cancel-in-progress: <only for the retry gesture>

# resolve-pr-conflicts (one matrix instance per PR)
concurrency:
  group: ai-pr-resolve-${{ matrix.target.pr_number }}
  cancel-in-progress: true
```

- A second trigger on the **same issue** waits for the first run. The start guard then skips it. Only the retry gesture (removing `ai-started`) stops the agent in progress. After any other cancel, the guard would skip the new run too, and nobody would work on the issue.
- Two rapid triggers on the **same PR** cancel the prior resolver run and start the newer one with the freshest state.
- Triggers on **different** PRs/issues run in parallel.
- `resolve-pr-conflicts` runs with `max-parallel: 1` so a flood of DIRTY PRs after a big merge doesn't spawn N parallel agents on the self-hosted runner. Each PR's merge is fast; sequencing is fine.

### Jobs

#### 1.1 `authorize`

Decides whether an agent may start. It allows an `OWNER`, `MEMBER` or `COLLABORATOR` author. A comment also needs a plain-text `/autoresolve`. A `repository_dispatch` needs a token with write access, so it is always allowed. The job does not run on a push.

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

**Condition**: Runs on `/autoresolve` in an issue comment, on a `resolve-issue` dispatch, and on `issues` events when:
- `action == 'opened'` — every new issue by an authorized actor
- `action == 'assigned'` — a manual trigger for an issue that no agent has taken yet
- `action == 'unlabeled' && label.name == 'ai-started' && issue.state == 'open'` — the retry gesture: removing the `ai-started` label from a still-open issue tells the AI to take another pass

**Workflow**:
1. Checks the start guard (see "Triggers")
2. Waits 5 minutes (on `opened` events only) so the issue author can refine the description, then labels the issue with `ai-started`
3. Analyzes the issue title, body, and **all comments** on the issue (including any PR review feedback from a previous attempt)
4. Explores the codebase to understand context
5. Runs the design step if the change is large (see below)
6. Implements fixes or features
7. Creates a branch (`issue_branch_prefix` plus the number, here `ai/issue-{number}`)
8. Runs the pre-review if the change is large (see below)
9. Opens a PR with the solution

> **Note:** The 5-minute delay (step 2) only fires when `action == opened`. Retries triggered via `assigned` or by removing the `ai-started` label skip the wait entirely.

**Design step.** `resolve-issue.md` lists what makes a change large. For a small change the agent skips the step and
says so in the PR body. For a large change it writes a short design note before any code and verifies its external
signals. It then runs `.github/scripts/review_design_note.sh`, which has another model review the note. The agent
fixes or rebuts each finding, with at most two reviews. It checks the signals again before a second review and before
implementing the final design. If any signal is unverified, it comments on the issue and opens no PR. The note, the
reviewer's name and the answers go under `## Design` in the PR body, where `design-review` compares the code with them.

- `DESIGN_REVIEW_TOOL` and `DESIGN_REVIEW_MODEL` in the job's `env` choose the reviewer. The tool is `claude` or
  `codex`. Both use the job's `AI_API_KEY`, because the gateway serves both. No extra secret is needed.
- If the reviewer fails or is not set, the script starts a fresh run of the implementer's own tool and model. The
  `Reviewer:` line says so. To use one model for both roles on purpose, set the implementer's values or leave them empty.
- The implementer waits for the reviewer, so only one model runs at a time.
- Each attempt stops after 10 minutes and counts against the job's 90-minute agent deadline.
- The reviewer works in a temporary worktree without `GH_TOKEN`. Unsetting that variable does not remove credentials
  persisted in the checkout's shared Git config, so authenticated Git commands may still work. The worktree is not a
  security boundary.

**Pre-review.** Before `gh pr create`, the agent runs `.github/scripts/pre_review.sh` once. A blocker found here costs
one agent run, not a review round.

1. The script asks `review_tier.py` which [tier](#review-tiers) CI would pick for round 1. For `small` or a config-only
   change it stops there.
2. For `full`, one reviewer reads the diff, the issue and the blocking bar. It does not see the agent's conversation.
3. The agent fixes the findings that meet the bar, or declines them with a reason. There is no second pass.
4. The PR body gets a `## Pre-review` section with the script's first line and the answers.

- The prompt is `pre-review.md`. Interactive sessions use the same prompt; see
  [PRE_REVIEW.md](../agents/PRE_REVIEW.md).
- `DESIGN_REVIEW_TOOL` and `DESIGN_REVIEW_MODEL` choose the reviewer, as in the design step. There is no other model
  pin. If that model fails, the implementer's own model reviews with a fresh context.
- All attempts together stop after 15 minutes. They count against the 90-minute agent deadline.
- **It fails open.** If no reviewer answers, the script prints `Pre-review: did not run (<reason>)` and exits 0. The
  agent opens the PR.
- **Enforcement is weak on purpose.** Only the prompt makes the agent run the script and fix the findings. After the
  agent, the step `Check the pre-review record` compares the script's saved line with the PR body. A missing run or a
  missing line gives a warning on the workflow run. It never fails the job or blocks the PR. Nothing checks that
  a finding was really fixed. The CI review is the gate.
- The script itself holds the one-pass limit: a second run on the branch prints the first answer again.

**`ai-started` is sticky.** Once added, the workflow never automatically removes it. Its only consumer is the retry trigger itself: if you want the AI to try again on the same issue, hand-remove the label and a new `resolve-issue` run fires.

**Timeout**: 120 minutes

### Labels

- **`ai-started`** (sticky): added by `resolve-issue` to every issue it processes; removed by hand to retry.
- **`ai-resolving`** (transient): added by `resolve-pr-conflicts` at job start, removed at job end. Used by `prepare-targets` to skip in-flight PRs so a second push to main mid-merge doesn't re-fire the agent on the same branch.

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
- The comment must **start with** `/review`. Any other comment gets its own concurrency group and ends as skipped, so a reviewer comment cannot replace a pending review
- The `/review` token must appear as **plain text** — not inside a fenced code block, inline code, or HTML `<code>` tag (enforced by `has_plain_token.py`)
- The comment author must be a repository **OWNER**, **MEMBER**, or **COLLABORATOR**
- The PR must be **open** (see [Merged or Closed PRs](#merged-or-closed-prs))

`/review` always forces a full review. It also restarts a stopped review loop at round 1; see "Review Rounds and the Stop Rule".

The run ID passed on to `fix-test-failures` is the newest completed PR Tests run for the PR head: its SHA, branch
and head repository. It is not the newest run on the branch, which can be for another commit. If no such run
exists, the run ID is empty. While PR Tests still run, `/review` starts no agent. It saves the restart, and the
test completion starts the review.

### Concurrency Control

```yaml
concurrency:
  group: ai-review-pr-${{ pr_number }}  # the branch name when no PR is known
  cancel-in-progress: false  # Complete first review, don't restart
```

### Jobs Flow

```
get-context
     │
     ├─── (PR merged or closed) ──► STOP (no agent, no status, no failure)
     │
     ├─── (go_carried_over = true) ──► SKIP (post the carried-over GO and the status)
     │
     ├─── (tests_passed = none) ──► STOP (no result for this head: no agent, no status)
     │
     ├─── (config_only = true) ──► STREAMLINED (skip to merge-decision)
     │
     ├─── (review_tier = small) ──► combined-review ──► only the specialists
     │                              that it escalates ──► merge-decision
     │
     ├──────────────────────────────────────────┐
     │                                          │
     ▼ (tests failed)                           ▼ (tests passed, tier = full: all in parallel)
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
     │                                          ├── (NO-GO, hand-off) ──► implement-blockers
     │                                          │                        (pushes: next round)
     │                                          │◄──────────────────────────────┘
     └──────────────────────────────────────────┤
                                                ▼
                                       all-reviews-passed
                                     (posts the commit status)
```

**PR Tests result:** A `success` starts the reviews. A `failure` or `timed_out` starts `fix-test-failures`. A cancelled, skipped or stale run does nothing, and neither does a run for a commit that is no longer the PR head. The run for the current head starts its own review.

### Draft PR Handling

Draft PRs are completely skipped by the review pipeline to support TDD workflows where tests may intentionally fail during development.

**When a PR is marked as draft:**
- `fix-test-failures` is skipped (allows intentional test failures)
- All review jobs are skipped (combined, design, code, test, concurrency, docs)
- `merge-decision` is skipped
- Summary comment indicates draft status with instructions to mark ready for review
- The `All Required Agent Reviews` commit status is set to `pending` ("Draft PR: agent reviews run when it is marked ready for review"), never `success`. The ruleset requires only that status, so a draft that skipped every review must not look reviewed. `pending` was chosen over posting nothing so the missing check explains itself on the PR page.
- The draft check runs before the check for a carried-over GO, so an approved PR that became a draft again gets `pending`, not `success`. The job reads the draft state again before it posts either status.

**To enable reviews:** Mark the PR as "Ready for review" in GitHub. `pr-tests.yml` listens for `ready_for_review` (in addition to `opened`, `synchronize` and `reopened`), so this starts PR Tests, which then triggers the review pipeline. If the ready run cancels an in-flight draft test run on the same commit, the cancelled completion skips review and repair. `get-context` reads the draft flag from the pull request API at run time, so the new run is not treated as a draft. Converting a PR back to a draft starts nothing; the next push posts a fresh `pending` status.

`make test-ci-draft-review-status` guards both behaviours.

**Use case:** TDD workflows where you want to:
1. Write failing tests first
2. Push to get CI feedback on test structure
3. Implement the feature
4. Mark ready for review when tests pass

### Merged or Closed PRs

Agents review only an open PR. A PR can merge or close at any point of a run, so the pipeline checks more than once:

- **At the start.** `get-context` gives no `pr_number` for a PR that is not open. No other job starts. This covers
  `/review` on a merged PR and a run that left the queue after the merge.
- **At the start of each agent job.** A job can wait a long time for a runner. Its first step runs
  `.github/scripts/pr_open.sh`. If the PR is not open, the job skips all its work and succeeds with the output
  `pr_open=false`. No later agent job starts.
- **Before each push.** `fix-test-failures` and `implement-blockers` check again after the agent finishes. They push
  nothing to a merged or closed PR. `implement-blockers` also skips its report when this check stops the push.
  A branch that is gone also ends the job cleanly. The conflict resolver makes the same check before its own push.
- **After waiting for PR Tests.** `fix-test-failures` checks the PR before acting on the test result.
  If the PR merged or closed, the job ends without posting a status or comment or starting another review.
- **At the end.** `all-reviews-passed` reports nothing: no commit status, no round marker, no label, no summary and
  no failure. The run ends as a success, so no workflow-failure issue is filed.

Once a job reported `pr_open=false`, the run approves nothing, even if the PR is open again. The reopen starts its
own full review.

An API failure counts as open. An open PR therefore never loses its review or its required status to a failed
lookup. A small gap stays: if the branch disappears in the seconds between the check and the checkout, the job fails.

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

### Review Tiers

`get-context` picks a tier for each round. In round 1 it judges the diff of the whole PR. In rounds 2 and 3 it
judges only the changes since the last reviewed commit (see "Fix rounds" below).
`.github/scripts/review_tier.py` decides, and any doubt means `full`. A config-only PR has no tier.

| Tier | Agents in a round |
|------|-------------------|
| `small` | `combined-review`, the specialists that it escalates (often none), `merge-decision` |
| `full` | Five specialists (four without Go code), `merge-decision` |

A round is `small` when all of these hold:

- **One plugin.** Every file is a doc (Markdown, or a diagram source under `docs/`), a test (`_test.go`, or a data
  file under `testdata/`), a YAML file in `configs/`, or Go code in one `internal/plugins/<name>/`.
  The low-risk files below are the only addition.
- **Few low-risk files.** A `Makefile`, or a Go test helper under `test/`, may also change. The limit is 20 changed
  lines in at most 2 such files. A reviewer can check that many lines one by one.
- **No shared code and no pipeline.** These are always `full`: all other code under `internal/` (such as
  `internal/state` and `internal/ha`), `pkg/`, `cmd/`, `go.mod`, `go.sum`, a Dockerfile, `AGENTS.md`, `CLAUDE.md` and
  every dot-directory. So the pipeline never reviews its own change in the small tier. A file of an unknown kind,
  such as a script, is also `full`.
- **Few lines.** At most 60 changed lines outside docs and tests, and at most 250 in all. Added and removed
  lines both count. One agent can trace a change of that size through its callers in one pass. The total leaves
  room for the scenario test that a small fix needs.
- **No change of concurrent structure.** Each added or removed Go line in production code is searched. These give `full`:
  - a goroutine, a channel, a channel operation or a `select`;
  - a `sync` type, an `atomic.` type or call, a compare-and-swap, or a wait;
  - a `.Load(` or `.Store(` call, even if the receiver is not atomic;
  - a timer, a ticker or a sleep, and context cancellation;
  - a lifecycle line: `Start(`, `Stop(`, `Shutdown(`, `Close(`, `close(`, `Reset(` or a `cancel` call;
  - a subscription that is added or removed. A changed handler in an existing subscription does not count;
  - a lock call that is removed or changed. Examples are `Lock` that becomes `RLock`, and a dropped `defer`.

  A line that only adds `Lock()` or `Unlock()` does not count. Plugin code locks everywhere, so that line alone says
  little. The combined reviewer is told to check each changed lock call, and it can escalate.
  In tests, only a line that starts concurrent work or adds a primitive counts.
  This is a text search. It cannot see a `range` over a channel, or an access that moved out of a lock when no
  lock line changed. It compares lock calls per file, so it also misses a lock call that moved inside the file.
- **No critical path.** No file is under a prefix in the repository's `.github/ci/critical-paths.txt`. The file has
  one prefix per line and is read from the default branch. Without the file there are no critical paths.
  Here the list holds the plugins `security`, `environmental`, `waterflow`, `infrastructure`, `sensorhealth`,
  `evcharger`, `loadshedding` and `tesla`. The file gives the reason for each.
  Each repository needs its own list. A downstream repository without one gets no protection for its private
  plugins: a short change to a security plugin there can be `small`.
- **No merge commit** since the last reviewed commit. Such a commit is a conflict resolution, or hides one. In
  round 1 nothing was reviewed yet, so any merge commit in the PR gives `full`.

**Fix rounds.** Rounds 2 and 3 usually review a fix for named blockers. An earlier round already reviewed the code
around the fix. So the rules above apply to the changes since the last reviewed commit, with two differences:

- Several plugins may change.
- The limits are 100 changed lines outside docs and tests, and 300 in all. A fix for a few blockers with its
  scenario test fits. A larger change is new work, so it gets `full`.

A critical path, shared code, a pipeline file, concurrent structure or a merge commit in those changes still gives
`full`. There is one exception.

**A fix round that changes only prose is `small`.** This holds also under a critical path and in shared code. One reader
can check a few sentences. Prose is a doc, and a Go line that is blank or a `// ` comment. These are not prose, so the
normal rules judge them:

- a comment in any other file type, and a `/* */` block;
- a compiler directive such as `//go:build`, a cgo line, and an `// Output:` line of an example;
- a renamed Go file, or one with no changed line;
- agent prompts, `AGENTS.md`, `CLAUDE.md` and every file in a dot-directory.

The limit of 300 lines and the merge commit rule still apply. When every blocker of a round is a documentation finding,
the implementation agent still fixes it, and its push normally gets this small round. The check is a text search: a line
in a Go raw string that starts with `// ` counts as a comment.

If the branch was rewritten, the whole PR is judged again. A push after a GO starts at round 1, so it is also
judged by the whole PR. The combined reviewer gets the same review scope as the specialists. It reads the unfixed
blockers in the last Merge Decision, says whether each is fixed, and checks that the fix broke nothing nearby.

**Escalation.** The combined reviewer covers design, code, tests, concurrency and docs in one pass. When something
specific worries it and it cannot settle the question, it ends its comment with that facet and its concern:

```
ESCALATE: concurrency = manager.go: the new callback reads the zone map || docs = <concern>
```

`parse_escalation.py` reads this line. The specialist of each named facet then runs as in the full
tier, with its own context and prompt, and always with the top model. It gets the concern as a lead, and it also
reviews its whole domain, so one concern does not narrow the review. The parser accepts other letter case, bold and
backticks. It accepts nothing else than `none` or known facets that each have a concern: any other line, or no line,
fails the job, and so do two lines that differ. The parser fails closed on the malformed forms that it can recognize.
Some others still lose a facet: `code = a and tests = b` reads as one concern, and an entry on the next line is not
read. The backstop is the Merge Decision, which reads the whole combined comment. The strict check can also reject a
valid concern, for example one that contains `; docs:`. That fails the job and costs a `/review`.

**What the gate needs.** A skipped specialist is fine in the small tier only when `combined-review` succeeded
and did not escalate that facet. If `combined-review` fails, is cancelled, posts no comment in this run or posts no
line that the parser understands,
`merge-decision` does not run and the required status is not set.

**Watch the escalation rate.** The summary comment shows the tier with its reason, and the escalated facets. If most
small PRs escalate most facets, the tier saves nothing: a PR that escalates all five costs one run more than
`full`. Then tune the thresholds in `review_tier.py` or the ESCALATION text in `review-combined.md`.

**What a small PR gives up.** Five independent readings become one. A defect that the first pass neither reports nor
finds worrying gets no second look, except for the spot check of the Merge Decision. When a PR changes from `small` to
`full` in a later round, the specialists review only the changes since the last round. The earlier lines keep only
the review of the first pass. In a small fix round, one agent instead of five checks the fix. It can miss a defect that
the fix adds, such as a wrong lock order. `/review` gives the whole PR a review in its current tier.

### Approval Carry-Over

An approved PR often starts to conflict with the base branch when another PR merges. The conflict resolver
(`resolve-pr-conflicts` in `ai-assistant.yml`) then merges the base into the PR. An eligible clean merge carries approval over. A conflict resolution gets a scoped review.

`get-context` checks this with git, not with an agent. It reads the newest Merge Decision comment. The GO carries
over to the new head when all of these hold:

- The newest Merge Decision is a GO that names its `**Reviewed head:**`.
- That head has a successful `All Required Agent Reviews` status. GitHub Actions created the status, and it
  points to a successful run of `ai-code-review.yml`. A comment alone proves nothing, because people can write
  comments.
- The PR was not reopened after that GO, and nobody asked for `/review`.
- The reviewed head is an ancestor of the current head.
- Every other commit since then is already on the base branch, or is a merge with two parents whose second
  parent is on the base branch.
- Each of those merges is exactly git's own merge of its parents: `git show --remerge-diff` prints nothing.

Then no agent runs. The workflow posts a short Merge Decision comment that names the new head, and the status
"GO carried over", if that head is still the PR head and the PR is ready for review.
The same check covers a merge that a person makes, such as the "Update branch" button. The
`agent-reviews-passed` label is no longer set or read.

**A conflict resolution gets a review of the resolution only.** The summary marker of the approving round
records its verdict and the reviewed commit. For older markers without a verdict, a successful review status on the recorded SHA identifies an approval. A push after an approval starts a new count at round 1. Its
REVIEW SCOPE is the changes since that commit. For a merge of the base branch, the scope names
`git show --remerge-diff`: the lines where the merge commit differs from git's own merge. The reviewers read
the resolution even when taking the base side removed the change from the PR diff.

A fix commit, rewritten history that drops the approved commit, or a merge from another branch is reviewed
by the same rule: the changes since the approved commit, or the whole PR when that commit is no longer an
ancestor. `make test-ai-pipeline` covers each case with a real git repository.

### Review Rounds and the Stop Rule

A round is one pass of the reviewers and the merge decision. When the implementation agent pushes after a
NO-GO, PR Tests run on the new head and start the next round. Six rules keep that loop short.

**1. Follow-up reviews use the last reviewed commit.** The first review and an explicit restart cover the
whole PR. A push after a GO starts at round 1 with the previously reviewed SHA as its scope anchor.
(A marker from an older pipeline version can carry `pushed=<sha>`, from when the Merge Decision could push. For
a GO, that head counts on from the round. For a NO-GO, that head gets no round. New markers have no such field.)
The scope includes changes since that commit, plus any blockers the last Merge Decision left unfixed.
Base merges use the remerge diff as described under [Approval Carry-Over](#approval-carry-over).
If the anchor is no longer an ancestor, review the whole PR. For defects in previously reviewed code
outside that scope, open an issue.

**2. One mistake is one finding.** When the same mistake is at several call sites, the reviewer lists them
all in one finding, and the fix covers them all in one push. Without this rule, a reviewer can report one
call site per round. The rule is about one mistake repeated in the code. It does not ask a reviewer to list
every edge case of a feature.

**3. The loop stops when agents cannot finish the PR.** After a NO-GO, `all-reviews-passed` stops the loop
when one of these holds. The step "Apply the stop rule" in `merge-decision` decides the first three, so the
hand-off in rule 4 and the stop use one rule:

| Condition | Source |
|-----------|--------|
| The blocker needs the owner's decision | `**Needs owner decision:** yes` in the Merge Decision comment |
| The count of unfixed blockers did not fall | `**Unfixed blockers:** N`, compared with the last round |
| Round 3 ended in NO-GO | the round counter |
| A hand-off (rule 4) ended without a new head | the result of `implement-blockers` and the live PR head |
| The NO-GO handed nothing off, and nobody else pushed | `hand_off`, the reviewed head and the live PR head |

The Merge Decision answers `yes` only when an unfixed blocker exists because the issue or PR request
cannot be built as asked, because two owner requirements conflict, or because the fix is out of
proportion. Follow any answer the owner already gave on the PR. A blocker with a known fix that is in
proportion is implementation work for the agents, also when the fix is one line.

**A fix stays in proportion.** A fix is out of proportion when it changes code that other features share,
adds stored state, or is larger than the PR's own change to production code. The Merge Decision then asks
the owner to accept the limit or to approve the larger fix. The implementation agent does not build such a
fix: it reports the blocker as "too large", with what the fix would touch and the choice for the owner.
If that leaves no commit, the loop stops, and the report in the PR carries the choice. If other fixes were
pushed, the next round runs, and its Merge Decision asks the owner. An owner comment that
approves a named fix lifts the limit for that fix only. `repo-rules.md` names the shared code of this
repository.

**4. Every fix goes to an implementation agent.** A blocker of any size means NO-GO. The Merge Decision names every
blocker as a task under `### Unfixed blockers`. When a NO-GO names at least one blocker
and none of the first three conditions stops the loop, `implement-blockers` gets those blockers as its task
(see [2.9](#29-implement-blockers)).
Its push starts PR Tests and the next round in the normal way.

**5. The Merge Decision pushes nothing.** A push makes a new head, and a new head costs PR Tests and a full round.
So each finding is one of two things. A blocker means NO-GO. Anything else is a **merge note**: one line under
`### Merge notes` in the decision. It does not block, and the owner or a follow-up handles it. A GO is therefore always
the end of the loop, and it covers the head that it names. The agent gets the job's own token
with `contents: read`, not `WORKFLOW_PAT`, so it cannot push, merge or post the required status. A GO also never covers
a later commit: the status goes on the reviewed head, and any new commit that is not a clean base merge gets a review.
What follows a NO-GO:

| NO-GO case | What the workflow does |
|------------|------------------------|
| Hand-off | `implement-blockers` builds on the reviewed head. Its push starts the next round. No new head: the loop stops |
| A stop condition of rule 3 | The loop stops. No agent pushes |
| No hand-off and no stop condition (zero blockers, or no count) | The loop stops, unless someone else pushed in the meantime |

How this stays bounded:

- **The implementation run is part of the round that handed off.** It writes no round marker and no count.
  Round 1 or round 2 can hand off. Round 3 never does, because a NO-GO in round 3 stops the loop. So a loop
  has at most two implementation runs.
- **The stop rule runs first.** "Apply the stop rule" in `merge-decision` decides on this round's count
  before any hand-off. A hand-off is never compared with itself. The next round compares its count with the
  count of the round that handed off, so the implementation must lower the count. New blockers in its own
  code count too. If the count does not fall, the loop stops: the PR does not converge.
- **No new head, no next round, so the loop stops.** If the implementation agent makes no commit, the hook
  gate or the push fails, the job fails or the job cannot start (for example on a fork), the stop step adds the
  label and names the reason. A push by someone else during the run (outcome `head-moved`) starts its own
  round, so the loop goes on.

**6. Later rounds may block on two things only.** In round 2 or 3 a finding blocks only when it is one of these:

- **Carried over.** The previous Merge Decision kept the blocker, and its story still goes wrong.
- **A regression.** A change after the last reviewed commit broke ordinary use. That use worked on that commit, or it
  works on the base branch.

Everything else becomes a merge note, also a severe edge case and a finding under an explicit blocking rule. Without
this rule, each fix gave the next round something new to block on. The text is `LATER ROUNDS` in `_blocking-bar.md`. The
REVIEW SCOPE of round 2 and 3 points to it, and the Merge Decision enforces it. A push after a GO is round 1, so the
rule does not apply there. The cost: a severe edge case that a fix adds, or that round 1 missed, no longer blocks. Read
the merge notes before you merge. `/review` starts at round 1 with the full bar.

To stop the loop, the job adds a label and posts a "Review Loop Stopped" comment. The label says what the owner faces:

| Label | When | What the owner does |
|-------|------|---------------------|
| `review-round-limit` | Round 3 ended in NO-GO, and the Merge Decision says `**Needs owner decision:** no` | Merge with the known gaps that the comment lists, or push a fix and comment `/review` |
| `needs-owner-decision` | Every other stop | Answer the question in the Merge Decision, or act on the reason in the comment |

The workflow creates a missing label. While either label is on the PR, a push starts no reviewer, no merge
decision, no test repair and no conflict resolution. The `All Required Agent Reviews` job fails with a message that points to the comment. The fixes
that the implementation agent pushed stay on the branch.

**To start again**, the owner comments `/review` or reopens the PR. Both remove either label and post a short
"Review loop restarted" comment. Round 1 reviews the whole PR. The comment says whether round 1 already ran in the
same run or comes next. It saves the restart, because the reviews can run in a later workflow run, after PR Tests finish.

**Where the state lives.** The Agent Review Summary comment of a complete round carries a hidden marker with
the round number, the reviewed commit, the count of unfixed blockers and the verdict. A round is complete when every
reviewer finished and the merge decision posted its comment in that run. The decision comment carries a hidden marker
with the run ID and attempt, and it must come from `github-actions[bot]`. After an incomplete round, the next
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
- `pipeline_repo`, `pipeline_sha`: The repository and commit of the shared workflow (see "Shared Pipeline")
- `tests_passed`: `true` starts the reviews, `false` starts the test fixer, `none` does nothing
- `fix_attempts`: Number of previous fix attempts (from labels)
- `out_of_scope_triaged`: Whether this commit already had an unrelated failure triaged and re-run
- `triggering_sha`: SHA that triggered the workflow (for conflict detection)
- `go_carried_over`, `go_reviewed_head`: Whether the last GO covers the current head, and the commit it names (see [Approval Carry-Over](#approval-carry-over))
- `same_head_no_go`: Whether this commit already got a NO-GO. A test re-run on it starts no new round
- `loop_stopped`: Whether the `needs-owner-decision` or `review-round-limit` label stops the review loop for this run
- `review_round`, `prev_blockers`, `head_sha`: Round number, the last round's count of unfixed blockers, and the PR head
- `review_scope_b64`: The REVIEW SCOPE block that every review prompt and `merge-decision.md` includes
- `is_draft`: Whether the PR is a draft (skips auto-fix and all reviews for TDD support)
- `config_only`: Whether the PR only modifies files in `configs/` (skips heavy reviews)
- `has_go_code`: Whether the PR modifies any `.go` files (required for concurrency review)
- `review_tier`, `review_tier_reason`: `small` or `full`, and why (see [Review Tiers](#review-tiers)). Empty for a config-only PR
- `cross_pr_context_b64`: Base64-encoded digest of recent merged PRs and file change history (capped at 15KB), passed to combined-review, design-review, code-review, and merge-decision

#### 2.2 `fix-test-failures`

Automatically fixes failing tests (up to 3 attempts).

**Condition**: Tests failed AND fix_attempts < 3

**Workflow**:
1. Stops without using an attempt if the PR head is no longer the commit whose tests failed
2. The agent reads the failed test logs, fixes what the PR broke and commits. It does not push
3. The hook gate runs the pre-push hook on that commit in the agent's container and returns failures to the agent (see "Hook Gate")
4. The workflow pushes the commit that the gate validated. `--force-with-lease` on the tested commit makes the push fail if the author pushed in the meantime
5. Only then it adds the `ai-fix-attempt-N` label, posts the "Fix Attempt" comment and dispatches PR Tests
6. If tests pass, triggers AI Code Review. If they still fail, triggers another fix attempt (self-retry)
7. After 3 failed attempts, posts a comment to the PR requesting human intervention

**Scope**: The agent fixes only failures that the PR caused. A failure is out of scope when the failing test
and its package are outside the PR's diff, and nothing in the diff plausibly affects that test. For an
out-of-scope failure (usually a flaky test elsewhere), the agent pushes nothing. It finds or opens an issue for
the test, re-runs the failed jobs once with `gh run rerun --failed`, and comments on the PR. A runner, network or
registry error gets the re-run but no issue. A passing re-run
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

**Condition**: Tests passed on current commit (verified via commit status check). The five specialists (2.3 to 2.7) run in the full tier. In the small tier each runs only when `combined-review` escalated its facet, after that job.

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
- **Design note**: If the PR body has one (see [resolve-issue](#14-resolve-issue)), does the code follow it? An unexplained difference fails the alignment check. A large issue PR without a note is mentioned, not blocked.
- **Scope check** (scope creep): Does the diff match the PR title/issue scope? Flags >300 lines of non-test code beyond what the title implies as BLOCKING scope creep.
- **Production resilience**: New external integrations must have retry logic, appropriate timeouts, and graceful degradation
- **Cross-PR context**: Considers whether the PR contradicts or undermines recently merged changes
- Is this a good design for the problem?
- What predictable challenges or edge cases exist?
- Are there simpler or more robust alternatives?
- Does it fit with existing architecture?

**Reference**: `docs/architecture/ARCHITECTURE.md`, `docs/reference/SHADOW_STATE.md`

**Actions**: Posts design analysis with intent validation, concerns, and suggestions. Does not push fixes (comment-only).

#### 2.4 `ai-review`

General code quality review. Runs in parallel with other reviews. Includes cross-PR context to detect divergence from recent changes.

**Condition**: Tests passed

**Focus Areas**:
- Shadow state pattern compliance
- Proper mutex usage for WebSocket writes
- Race conditions
- Code coverage (minimum in `repo-rules.md`)
- Error wrapping with context
- Table-driven test patterns

**Actions**: Comments on issues found. Does not push fixes (comment-only).

**All reviewers**: They do not run tests, because PR Tests already passed on the head. After each reviewer, a "Verify comment was posted" step posts a fallback comment if the PR has none from that reviewer.

**Shared steps.** Each reviewer is its own job, and each runs its own agent in its own container. They share their steps in two ways:

- `.github/actions/run-reviewer` runs the agent through `run-ci-agent`, then runs the fallback check. Its inputs hold what differs: the prompt file, the comment heading, the log file, the deadline, and the extra `env` and `pre_script` lines that the prompt needs.
- The steps before that (the test check and the two checkouts) cannot be in the action, because the second checkout brings the action. `ai-review` defines them with YAML anchors (`&verify-tests`), and the other reviewer jobs repeat them with aliases (`*verify-tests`). Edit them in `ai-review`.

If a checkout fails, the action cannot start, so the PR gets no fallback comment. The job fails and the review summary shows it.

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
- **PR-specific issues** are reported (add `t.Parallel()`, reduce sleeps, optimize setup)
- **Infrastructure improvements** are filed as GitHub issues for broader test optimization opportunities

**Actions**: Comments on test issues with precise file:line references. Does not push fixes (comment-only).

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

**Actions**: Comments on concurrency issues with precise file:line references. Does not push fixes (comment-only).

#### 2.7 `docs-review`

Documentation synchronization review.

**Condition**: Tests passed on current commit (verified via commit status check)

**Pre-Flight Check**: Before running the review, verifies that "All Required Tests" commit status is `success` on the current HEAD. If tests haven't passed, the review is skipped to avoid reviewing broken code that can't be merged anyway.

**What blocks**: only a false statement that leads an operator to a wrong action or config. An omission does not.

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

**Actions**: Comments on needed documentation updates. Does not push fixes (comment-only).

The job `combined-review` replaces these five in the small tier; see [2.11](#211-combined-review).

#### 2.8 `merge-decision`

Final decision maker that synthesizes all reviews and makes a go/no-go call.

**Condition**: Tests passed on current commit (verified via commit status check), and every review job
finished with `success` or `skipped`. In the small tier `combined-review` must have succeeded. If a reviewer fails, times out, or is cancelled, `merge-decision` does
not run, and `all-reviews-passed` fails. A GO without every review would be a decision made on missing input.

**Pre-Flight Check**: Before running, verifies that "All Required Tests" commit status is `success` on the current HEAD.

**Responsibilities**:
1. Reads all previous review comments on the PR
2. **Judges every finding** as the editor of the reviews. It keeps a reviewer's blocker only when it can write the finding's story in one line and name what makes it ordinary use or severe, or when an explicit blocking rule applies. Otherwise it writes `Downgraded:` with the reason. In doubt it keeps the finding, after the downgrade check. Each "Worth Considering" item becomes one line under `### Merge notes`. That line is the record: it needs no code, no doc change and no issue.
3. **Spot checks** the 2-3 most-changed files: does the PR do what its description says in ordinary use? It does not search for edge cases that the reviewers did not raise
4. **Cross-PR check**: Verifies the PR doesn't conflict with or undermine recently merged changes
5. Checks for merge conflicts with the base branch. A conflict is a merge note: GitHub does not merge the PR, and `/autoresolve` starts the conflict resolver. This is for a conflict that appears during the round. When the PR already conflicts as the run starts, `resolve-merge-conflicts` runs after the reviews in place of the Merge Decision, and its push starts a new round
6. Makes a GO/NO-GO decision based on all review results and its own verification

**Blocking bar.** Every review prompt, `merge-decision.md` and `implement-blockers.md` carry the same `BLOCKING BAR` block. It has one copy, `_blocking-bar.md`, which each prompt includes. Its frame:

- **The reviewer's job** is to find the few things that make the PR wrong to merge, not everything that could go wrong.
- **A blocker is a story.** The reviewer writes: who does what, the wrong result, and what ends it. The story must pass three tests: the PR causes it, the steps are ordinary use (a normal day with everything running), and the result costs something.
- **An edge case is not a blocker.** A story is an edge case when it needs a restart, a reconnect or an outage, a call that fails or stalls, two separate events that must coincide, a hand edit of stored state, malformed input, device or service behavior outside the feature's supported contract, or a change by hand while the feature is part way through an action. Existing contracts, docs, tests and intentional handling on the base branch count as evidence of support even if the PR description and repository rules are silent. An edge case stays Worth Considering when the base branch handles the case, and when the wrong state lasts until the next ordinary event. For a PR that exists to handle such an event, the main path is ordinary use and every further condition makes an edge case.
- **Count the conditions.** The reviewer lists each thing the story needs beyond normal operation. The event that the PR exists to handle does not count. One condition makes it an edge case, in every round. "Each step can happen on a normal day" is not enough.
- **A severe result is the exception.** An edge case blocks when the repository rules name its path as critical or its result as severe, when it exposes private data, or when it leaves a device or a stored value wrong where nobody would notice and ordinary use does not put it right.
- **A recoverable severe race gets one backstop.** If a bounded check can end the wrong state before the severe consequence, ask for that check rather than a guard on each order. Another order is Worth Considering only if the backstop prevents the severe consequence in that order; cleaning up after a disclosure does not count. If recovery cannot prevent the consequence, require prevention instead. The regression scenario tests the actual fix, whether that is a backstop or prevention.
- **Decided limits stay decided.** The PR description can document a non-blocking edge case. Only explicit owner acceptance or a repository rule can waive an ordinary-use regression, and neither waives a severe result or an applicable explicit blocking rule.
- **Explicit blocking rules** still apply, with their exceptions, to what they name and no more. Test the behavior the PR adds or fixes, including any required first-event replay. Accepted, non-blocking edge cases do not need extra scenario coverage.
- **Two rules block only in named cases.** Scenario coverage blocks when a runtime change has no scenario test on the changed path at all, when an assertion was weakened or deleted to pass, or when a new test cannot fail for its bug. One more variant, ordering, boundary or negative case is Worth Considering. Documentation blocks when a doc that the PR changed or had to update says something false that leads an operator to a wrong action or config. An omission, an incomplete diagram, imprecise wording or a hypothetical contributor workflow is Worth Considering. If such a finding hides a wrong behavior, the reviewer reports the behavior, and the normal bar judges it.

From round 2 the finding must also be inside the REVIEW SCOPE and pass rule 6 under [Review Rounds and the Stop Rule](#review-rounds-and-the-stop-rule). The specialty prompts follow the bar: the concurrency prompt calls an ordering problem between two events an edge case, and the design prompt treats behavior during an outage of a service as an edge case. Only non-blocking edge cases get documentation instead of a fix. The implementation agent fixes every blocker the Merge Decision kept; it does not reclassify findings or skip a required regression replay.

The bar is generic. What a repository tolerates is in its `.github/ci/repo-rules.md` risk profile.

**Kept blockers name their test.** Each "Kept" line of a Merge Decision starts with the test the blocker passes: `ordinary use`, `severe edge case`, or `rule:` and the explicit rule. A blocker that fits none of the three is downgraded. For a severe edge case the agent names the severe result and the missing fix. It reads the earlier Merge Decisions and downgrades another order of the same race only if the backstop prevents the severe consequence in that order.

**Every kept blocker has a base check.** Each "Kept" line ends with a sentence that starts with "Base check:". It says whether the base branch behaves the same way, and how the agent checked. If the base branch has the same problem, the finding becomes a merge note: "Downgraded: the base branch has it". The one exception is a problem that the issue or the PR description says this PR fixes. Without the exception, a bug fix that does not work could pass.

**Every downgrade of a reviewer's blocker has a check.** Before the agent downgrades a "Blocking Issues" item, it answers three questions from the code. Does the base branch do the right thing in the story? If so, and the story needs no condition beyond normal operation, the finding is a regression in ordinary use and stays. Which assertion fails when the fix is removed? If the agent cannot name one for a "test cannot fail" or "no scenario test" finding, the finding stays. Does a changed doc disagree with the code in a way that leads an operator to a wrong action? Then it stays. The agent writes "no cost" only after none of the costs in the bar applies. The check covers a downgrade for "edge case" or "no cost" only: the rules for later rounds, decided limits and problems that the base branch has stand as written. The test question applies only to a PR that changes runtime behavior. If it still cannot decide, it keeps the finding. In replays of recorded rounds, models that downgraded without this check ruled GO over real regressions more often.

**Override rule.** The merge-decision agent applies the same bar and explicit rules to its own findings. A blocker that it keeps requires NO-GO regardless of individual approvals.

**Decision criteria** apply to the reviewed head.

- **GO** when no blocker remains.
- **NO-GO** when a blocker remains or tests fail.

An evidence check finding can block only if it meets the blocker rules for the current round.

**Replay rule scope**: Reviewers ask a code bug fix to replay the first wrong production event and the path the fix changes, not the whole incident. They do not ask a config-only change for a replay.

**Actions**: Posts a final comment with the merge decision (🟢 GO or 🔴 NO-GO). It pushes nothing. On NO-GO it names the blockers under `### Unfixed blockers`. `implement-blockers` runs only when the stop rule permits a hand-off (rules 3–5 under "Review Rounds and the Stop Rule").

**Output.** The parser reads every page of PR comments. It uses the last Merge Decision that carries the marker of this run and attempt and comes from `github-actions[bot]`. A GO must name the head that this run reviewed. A GO for another commit counts as NO-GO. If the agent never started, for example after a failed checkout, there is no verdict. The required check then fails as incomplete, not as a NO-GO. The job passes the parsed verdict (`GO` or `NO-GO`) to `all-reviews-passed`. It also passes the `**Unfixed blockers:**` count and the `**Needs owner decision:**` answer, which the stop rule reads, and the `### Unfixed blockers` section (the whole comment if it has none), which is the task of `implement-blockers`. "Apply the stop rule" turns these into `stop_reason`, `stop_label` and `hand_off`. The "Kept" lines go into the comment of a round-limit stop. On `yes`, the comment has a "Decision for the owner" section with the question and the options.

#### Agent containers and timeouts

`run-ci-agent` starts each agent with `docker run` on the host's Docker daemon. The container is not a child
of the job. When a job times out or is cancelled, the runner kills only the `docker` client process. So the
action names each container and stops it in an `if: always()` step. It also passes `--init`, so a forwarded
SIGTERM reaches the agent. Without these, a timed-out reviewer keeps running and posts its review after the
merge decision (this happened on PR #1366).

The action copies the prompt, the preamble, the CLI scripts and the hook gate out of its own revision and mounts
them read-only. A prompt can use the variables from `env` and every variable that `pre_script` exports. Any
other `$NAME` stays as written, so shell examples in a prompt reach the agent unchanged.

When the container fails, the action writes a fixed `CI agent failed` annotation. The review summary shows
job results and links to the workflow run. The job log shows setup output and fixed hook-gate outcomes. The
agent conversation (the transcript) can contain production evidence. It never goes to the job log, the job
summary or a PR comment. The `transcript_retention_days` input defaults to `0`, so the action does not upload
either log unless the caller opts in. To compare models in a private repository, set
`transcript_retention_days: '7'` on `run-ci-agent`. The action uploads the transcript and any hook-gate log as
`transcript-<container name>` for seven days. Repository readers can download it until it expires or someone
deletes it. The action checks `github.event.repository.private` and never uploads these logs for a public repository.

#### Git hooks for agents that commit

Four prompts commit or push: `resolve-issue.md`, `resolve-pr-conflicts.md` (two call sites),
`fix-test-failures.md` and `implement-blockers.md`. The first two push themselves. The test
fixer and the implementation agent only commit (see "Hook Gate"). All of this happens inside the agent container. That container has Go, so the repo's hooks can
run there.

- **Activation.** Every agent job runs the caller's `setup_command` before the prompt. Here that is
  `bash .githooks/install-hooks.sh`, which sets `core.hooksPath=.githooks`. Every worktree
  then runs its own copy of the hooks. The agent's own commit and push then run the hooks, and the agent sees the output and can fix
  the cause.
- **When setup fails.** The jobs that repair a broken branch (test fixer, both conflict resolvers) warn and start
  the agent anyway. In every other job, tests already passed on the head, so a failed setup is a real fault and
  fails the job.
- **The runner never runs the hooks.** The runner container has no Go. One workflow step pushes: the test fixer
  publishes the commit that the gate validated, with `core.hooksPath=/dev/null`.
- **What the push tests.** `pre-push` tests the working tree, not one commit. The prompts therefore
  require a clean tree (`git status --porcelain` prints nothing), no edit between the last rebase or merge and
  the push, and `--no-verify` never. The push is the final hook run.
- **Conflict jobs.** `resolve-pr-conflicts.md` requires `make pre-commit` on the merged tree before the merge
  commit. It pushes without force. A non-fast-forward rejection means the author pushed; a hook failure means
  fix, amend the merge commit and push again; a network error means retry once, then report.
- **Time.** The hooks run inside the job's existing timeout. They share the test cache with
  `make unit-tests` and `make integration-tests`, so a run that already passed those is cheap.
- **Guard test.** `make test-ci-agent-hooks` (`.github/ci/test_agent_hooks.py`) fails if a committing agent
  call site skips the setup, if another runner step commits or pushes, or if a prompt drops the rules above.
  The `Detect Changes` job in `pr-tests.yml` runs it.

#### Hook Gate

The test fixer and the implementation agent commit but do not push. `run-ci-agent` runs `hook-gate.sh` after the
agent's first turn, in the same container:

1. `HEAD` equals the tested commit and no tracked change remains: outcome `no-candidate`. Nothing is pushed.
2. `HEAD` does not descend from the tested commit: the gate fails.
3. The tree is not clean: the agent gets a repair turn.
4. The gate runs `.githooks/pre-push` with the arguments and stdin that a real push gives it.
5. The hook passed: outcome `validated`. It failed: the gate resumes the agent's session with the hook output, up
   to `hook_repair_turns` times (default 2).

The agent ends a repair turn with `GATE: retry` or `GATE: abandon <reason>`. A repair turn that changes nothing ends
the gate. The workflow publishes a commit only when the outcome is `validated` and the commit is still `HEAD`. The
gate resumes with `codex exec resume`, so it needs `AI_TOOL=codex`. It is a quality control, not a security boundary.
The job log shows the gate's outcome. The gate summary is not uploaded.

#### Hook Timing

One deadline, `timeout_minutes`, covers the agent, every hook run and every repair turn. In a gated job the first
turn stops early enough to leave 3 minutes of reserve and one hook run. A repair turn starts only if enough time
is left to run the hook once more.

| Job | Agent deadline | One hook run | Repair turns | Job timeout | Job timeout, local model |
|-----|----------------|--------------|--------------|-------------|--------------------------|
| `fix-test-failures` | 90 min | at most 15 min | 2, at most 10 min each | 135 min | 255 min |
| `implement-blockers` | 90 min | at most 15 min | 2, at most 10 min each | 120 min | 240 min |
| `resolve-issue` | 90 min | in the agent's own push | none | 120 min | 240 min |
| `merge-decision` | 60 min | none | none | 90 min | 180 min |
| Both conflict resolvers | 60 min | in the agent's own push | none | 120 min | 210 min |
| `ai-review` | 50 min | none | none | 80 min | 160 min |
| Other reviewers, with `combined-review` | 30 min | none | none | 60 min | 120 min |

The job timeout leaves room for the wait for the test status (7 minutes), three image pulls (17 minutes) and, in the
fix job, the PR Tests run (15 minutes).

When an activity is switched to a local model (see [Local Models](#local-models)), the action doubles the agent
deadline and the cap of one repair turn (`local_timeout_multiplier`). The cap of one hook run stays, because the
hook does not use the model. The local job timeout is the usual one, plus the added agent time, plus 30 minutes
for the wait for a slot and the start check. `test_local_model.py` checks this sum.

#### 2.9 `implement-blockers`

Builds the fixes for the blockers that a NO-GO Merge Decision named. See rule 4 under "Review Rounds and the Stop
Rule" for when it runs and how it counts.

**Condition**: The PR is authorized, ready and from this repository. Tests passed. The `merge-decision` job
succeeded with a NO-GO of this run, and "Apply the stop rule" answered `hand_off=true`: no owner decision, the
loop does not stop, and at least one blocker is unfixed. A stopped loop, a carried-over GO and a NO-GO head
that is tested again skip it, as they skip every other agent job.

**Task and context.** The task is the `### Unfixed blockers` section of the Merge Decision comment that this
run's parser accepted: it carries the run marker and comes from `github-actions[bot]`. The prompt
`implement-blockers.md` also gets the PR description, the linked issue and the PR comments of owners, members
and collaborators. Those are context, not tasks, so an owner's answer to an earlier question reaches the agent.
Comments of other users do not reach the prompt.

**Workflow**:
1. Checks out the PR branch without stored credentials. The checkout and live PR head must both match
   the reviewed SHA. The Merge Decision pushes nothing, so that is the normal case.
   A different head gets its own round. Before stopping a hand-off that produced no push, the workflow
   checks the live head again against the same expected SHA. If the lookup still fails after retries,
   the workflow skips the stop. The owner can use `/review` if the PR needs another round.
2. The agent fixes exactly the listed blockers and keeps the feature. It writes any required failing scenario
   test first, uses the smallest mechanism, and updates docs and diagrams. It commits and does not push.
   It writes a per-blocker report to `.git/implement-blockers-report.md`
3. The hook gate runs the pre-push hook on that commit and gives the agent its failures (see "Hook Gate")
4. The workflow pushes the validated commit with `WORKFLOW_PAT` and `--force-with-lease` on the start commit.
   The push starts PR Tests and the next round. A push by the author in the meantime wins (outcome `head-moved`)
5. Posts the report as the "Implementation of Unfixed Blockers" comment, with a line that says whether the
   push happened

**Outputs**: `outcome` (`pushed`, `head-moved`, `nothing`, or empty after a failure) and `pushed_sha`. The stop
step reads `outcome`.

#### 2.10 `all-reviews-passed`

Aggregator job for branch protection.

**Purpose**: Creates a single status check that indicates all reviews completed AND the merge decision is GO

**Creates Commit Status**: `All Required Agent Reviews` on the PR head SHA

**Merge Decision Check**: This job checks the actual merge decision output from `merge-decision`, not just whether the job succeeded. If the merge decision is `NO-GO`, the workflow fails even if all review jobs completed successfully. This ensures the summary accurately reflects whether the PR is ready to merge.

**Tests not verified**: If a reviewer cannot verify passing tests in time, its job fails without posting a review.
This includes the combined reviewer in the small tier. The Merge Decision does not run after a reviewer fails.
If the Merge Decision itself cannot verify passing tests, it fails without a verdict.
The summary marks each job that times out waiting for tests as skipped. The round does not pass.

**Summary status line**: The summary comment says "✅ All reviews passed" only when this job's check passed.
A GO verdict alone is not enough. If any review job failed or was cancelled, the status line shows ❌.

**Post-Review Actions**:
1. Creates the `All Required Agent Reviews` commit status on the commit that this run reviewed, only after a GO. A later push gets its own round
2. Records a carried-over GO as a short Merge Decision comment for the new head
3. Posts a summary comment showing all agent statuses in a table format, including the actual merge decision verdict (🟢 GO or 🔴 NO-GO), the review tier with the escalated facets, the round number and the hidden round marker. After a hand-off it says that an implementation run started and shows its result. The job waits for `implement-blockers`, so the summary comes after that run
4. Removes the `needs-owner-decision` and `review-round-limit` labels on `/review` or reopen
5. Posts the stop after a NO-GO under the conditions in [Review Rounds and the Stop Rule](#review-rounds-and-the-stop-rule)
6. With `merge_issue_prs_on_go`, squash-merges a PR of the issue agent. The newest GO must name the current head, both required checks must pass on it and the merge state must be `CLEAN`. The PR must also target the default branch of the repository.
   The step reads the base branch at merge time. It compares the full branch names exactly. It skips a stacked PR, and the summary comment says so. A person merges that PR or changes its base

#### 2.11 `combined-review`

The only reviewer that always runs in the small tier (see [Review Tiers](#review-tiers)). It covers design, code, tests,
concurrency and docs in one pass.

**Condition**: Tests passed, `review_tier = small`, and the same draft, carry-over and stop checks as the other reviewers.

**Workflow**:
1. Runs `review-combined.md` through `run-reviewer` on the top model, and posts one "Combined Review" comment
2. The step "Read the escalated facets" takes the comment with the marker of this run from the `WORKFLOW_PAT` account
   and gives it to `parse_escalation.py`
3. The specialists of the escalated facets start when the job ends

**When it fails**: the agent fails, posts no comment in this run, or writes no `ESCALATE:` line that the parser
understands. Then no specialist and no Merge Decision runs, and the required status is not set. Comment `/review` to try again.

**Outputs**: `escalated` (facets, space-separated) and `concerns` (JSON object, facet to concern).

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

Only `tier=full` triggers both the `unit-tests` and `integration-tests` jobs. `tier=scoped` runs a narrowed unit-test step directly. `tier=docs` skips both. Any unknown or unclassified change defaults to `full`. A rename counts as two files, the old path and the new one.

The `changes` job also detects broader path groups for optional jobs:
- `code`: `homeautomation-go/**`, `configs/**`, `.github/workflows/**`
- `docker`: Dockerfile, go.mod, go.sum, *.go, configs

---

## 4. AI Diagnose Workflow Failure (`ai-diagnose-workflow-failure.yml`)

Diagnoses failed workflow runs. An agent classifies the failure. Then `.github/scripts/failure_issue.py` decides
whether to file an issue, and whether that issue starts the issue agent.

### Triggers

- **workflow_run**: When any monitored workflow completes with failure
  - PR Tests
  - Build and Push Docker Image
  - Publish-Screenshots
  - Trigger Private Security Rebuild
  - Notify Private Repo of PR Merge
  - AI Assistant
  - AI Code Review

### Who Follows a Failure

| Category | Which run | Issue | Starts the issue agent |
|----------|-----------|-------|------------------------|
| `ACTIONS_FAILURE` | Any | Yes | No |
| `TEST_FAILURE`, `CONFIG_FAILURE` | PR Tests with an open PR | No: `fix-test-failures` owns it | No |
| `TEST_FAILURE`, `CONFIG_FAILURE` | A run from a fork | No: the author of the fork owns it | No |
| `TEST_FAILURE`, `CONFIG_FAILURE` | An AI workflow | Yes | No: this is the loop guard |
| `TEST_FAILURE`, `CONFIG_FAILURE` | Any other run | Yes | **Yes** |
| `INFRASTRUCTURE_FAILURE` | Any | No: it is transient | No |

A test failure has a failing test that the agent can reproduce. A pipeline failure often has none, and its diagnosis
can name the wrong cause. So a person reads an `ACTIONS_FAILURE` issue first. To start the agent on such an issue,
comment `/autoresolve` on it.

**Loop guard.** The issue agent runs in "AI Assistant". If a failure of that workflow started the agent again, one
broken run could start the next without end. So a workflow whose name starts with `AI ` never starts the agent. Give
each new agent workflow such a name if you add it to the triggers.

### Duplicate Failure Issues

An open `github-actions` issue for the same workflow and run ID stops diagnosis. The filing job checks again after
diagnosis. For test or config failures, it also checks for an open issue in the same workflow with the same category.
A pipeline failure is tracked by run ID, so an issue for a different run does not block it.
Close an issue when its failure is fixed. The checks list issues instead of searching because the search index can lag.

Diagnoses of one workflow run in series:

```yaml
concurrency:
  group: diagnose-failure-${{ github.event.workflow_run.conclusion == 'failure' && github.event.workflow.name || github.run_id }}
  cancel-in-progress: false
```

This lets each filing step see issues from earlier diagnoses. A group keeps only the newest pending run.
A burst of failures can drop a diagnosis in the middle.

The name comes from `workflow.name`. A workflow with a `run-name` puts that text into `workflow_run.name`, so that
field differs from run to run.

### Jobs

| Job | Token | What it does |
|-----|-------|--------------|
| `check-failure` | Read-only | Stops if an issue is open for this run. Finds who owns a test failure of this run. |
| `diagnose-failure` | Read-only | Runs the agent. The agent writes a JSON verdict with a category and the issue text. |
| `file-issue` | See below | Checks the verdict and looks for duplicates on a fresh machine. Files issues that pass both checks. |

The token of the filing step decides whether the agent starts:

- **Tracking issue:** the step uses `github.token`. GitHub starts no workflow for an issue from that token.
- **Issue that starts the agent:** the step uses `WORKFLOW_PAT`. GitHub then fires `issues.opened`, and
  `ai-assistant.yml` starts `resolve-issue`. No `repository_dispatch` is sent, so there is one start event.

### Issue Format

- Title: `Workflow Failure: {workflow_name} run #{run_id} - {summary}`
- Labels: `bug`, `github-actions`
- Body: run link, event, branch, commit, category, failure analysis and suggested fix

The issue is public. The prompt tells the agent to describe the mechanism and to paste no log lines.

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

---

## Required Secrets

| Secret | Used By | Purpose |
|--------|---------|---------|
| `ANTHROPIC_API_KEY` | ai-assistant.yml, ai-code-review.yml, ai-diagnose-workflow-failure.yml, ha-deprecation-check.yml | Authenticates the Claude Code CLI via the self-hosted LiteLLM Anthropic-compatible passthrough |
| `WORKFLOW_PAT` | ai-assistant.yml, ai-code-review.yml, ai-diagnose-workflow-failure.yml, ha-deprecation-check.yml, update-ai-clis.yml | Push workflow file changes, create PRs/issues that trigger workflows |
| `PRIVATE_REPO_TRIGGER_TOKEN` | notify-pr-merged.yml | Cross-repo workflow triggers |

The workflows also pass `ANTHROPIC_BASE_URL=https://llm-cloud.featherback-mermaid.ts.net/anthropic/` into the devcontainer so the CLI hits the LiteLLM proxy rather than the public Anthropic API.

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

### Agent diagnostics

Use job results, fixed status messages and workflow summaries to diagnose public workflow runs. The deprecation check parses its result on the runner and removes the local output afterward. Agent transcripts can contain private tool output and must stay out of public logs, summaries, and artifacts. Private repositories can opt in to transcript artifacts (see [Agent containers and timeouts](#agent-containers-and-timeouts)).

### Common Issues

| Issue | Cause | Solution |
|-------|-------|----------|
| "Detected newer commits - aborting" | Author pushed while AI was fixing | Normal - AI yields to human |
| Max fix attempts reached | Tests keep failing after 3 tries | Human intervention needed (PR will have a comment) |
| "Automated Fix Failed" comment | All 3 fix attempts exhausted | Review the linked test run, fix manually |
| Run succeeds but reviews nothing | The PR merged or closed before or during the run | Expected. See [Merged or Closed PRs](#merged-or-closed-prs) |
| Review job skipped | Tests haven't passed on current commit | Wait for tests to pass or fix them first |
| Reviews skipped with "GO carried over" | The last GO covers the current head | Comment `/review` or reopen the PR to force a full review |
| Run fails at startup with no job | The caller grants fewer permissions than a called job asks for, or the pinned tag does not exist | Compare the caller with "Shared Pipeline" |
| Reviews skipped (draft PR) | PR is marked as draft | Mark PR as "Ready for review" to enable reviews |
| Only a Combined Review ran | The round is in the small tier and nothing was escalated | Expected. The summary comment shows the tier and its reason |
| Reviews skipped (config-only) | PR only modifies `configs/` files | Expected - config PRs use streamlined review |
| AI doesn't respond on a comment | Body missing a plain-text `/autoresolve` token, or token is inside a code block / link | Post a comment with `/autoresolve` as plain text (not inside backticks or a markdown link) |
| AI didn't run on a newly opened issue | Issue author is not an OWNER / MEMBER / COLLABORATOR | Check the `authorize` job logs — external contributors' issues are intentionally skipped |
| Want to re-run AI on an issue after it finished | `resolve-issue` only fires once per issue open | Remove the `ai-started` label from the (still-open) issue — that re-fires `resolve-issue` |
| Automatic dispatch skipped a DIRTY PR | The PR is a draft or its current head lacks a successful review status. See [resolver eligibility](#13-resolve-pr-conflicts). | Use `/autoresolve` to request resolution manually |
| `resolve-pr-conflicts` skipped a DIRTY PR | PR has the `ai-resolving` label (a previous run is still in flight, or crashed without cleanup) | Wait for the in-flight run, or hand-remove the label and post `/autoresolve` on the PR |
| `resolve-pr-conflicts` aborted with "head moved" | Author pushed to the PR branch while the agent was working | Normal — the agent yields to humans. Re-comment `/autoresolve` once your push has landed |
| Workflow failure issue not created | A duplicate issue is open, the review pipeline owns the failure, or the failure is transient | See "Who Follows a Failure" and "Duplicate Failure Issues" in section 4. Close the open issue if its failure is fixed |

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

The shared pipeline runs the Codex CLI through the self-hosted LiteLLM OpenAI-compatible passthrough. The workflow files set the model for each job. The other two agent workflows set no tool, so they use the default in `ai-tool.env`: Claude Code.

The model for each path is overridable per-workflow via env vars passed into the run-ci-agent composite action: `CODEX_MODEL` (codex path) and `CLAUDE_MODEL` (claude path). Defaults live in `.devcontainer/configure-ai.sh` (codex) and `.devcontainer/run-ai.sh` (claude). Jobs that set no model use these defaults, in this repository and in repositories that call the shared pipeline.

| Pipeline/Job | Tool | Model | Rationale |
|-------------|------|-------|-----------|
| `agent-assistant.yml` resolve-issue | codex | `gpt-6.2-sol` | Issue resolution is open-ended |
| `agent-assistant.yml` resolve-issue, design note review and pre-review | claude | `claude-opus-5-6` | A model other than the implementer |
| `agent-code-review.yml` combined, code and design review, Merge Decision, both fix jobs | codex | `gpt-6.2-sol` | Judging behavior, intent and severity, and writing code, need the top tier |
| `agent-code-review.yml` test, concurrency and docs review | codex | `gpt-6.1-terra` | Each checks a narrow domain against written rules, and the Merge Decision judges its findings. In the small tier an escalated one uses `gpt-6.2-sol`, because the first pass found the question hard |
| Both conflict resolvers | codex | `gpt-6.1-terra` | A conflict is a bounded, focused task |
| `ai-diagnose-workflow-failure.yml` | claude | `claude-sonnet-5-6` | Failure triage and classification |
| `ha-deprecation-check.yml` | claude | `claude-sonnet-5-6` | Release-note scanning and issue creation |

A repository variable can move each Codex activity from the model in this table to a local model. See
[Local Models](#local-models).

The workflow display names are `AI Assistant`, `AI Code Review`, and `AI Diagnose Workflow Failure`, with filenames `ai-assistant.yml`, `ai-code-review.yml`, and `ai-diagnose-workflow-failure.yml`. Plumbing is tool-agnostic so the underlying CLI can be swapped without renaming anything.

### Local Models

The gateway can also serve models that run on local hardware. They cost no API tokens, but they are slower and
the hardware serves only a few requests at one time. Each Codex activity of the shared pipeline can move to a
local model on its own. The cloud model stays the default and the fallback.

To test a model before you set these variables, follow
[local-model-evaluation/README.md](./local-model-evaluation/README.md). It holds the test cases, the commands,
the pass rules and the scripts of the evaluation that led to this switch.

**The switch.** The shared workflows read repository variables of the calling repository. A reusable workflow
sees the caller's `vars`, so each calling repository switches for itself.

| Variable | Value | Activity |
|----------|-------|----------|
| `CI_LOCAL_MODEL` | the model name on the gateway, for example `my-local-model` | The one local model for all activities |
| `CI_LOCAL_REVIEWERS` | `true` | `combined-review` and the five specialist reviewers |
| `CI_LOCAL_RESOLVE_ISSUE` | `true` | `resolve-issue` |
| `CI_LOCAL_CONFLICTS` | `true` | Both conflict resolvers |
| `CI_LOCAL_FIX_TESTS` | `true` | `fix-test-failures` |
| `CI_LOCAL_MERGE_DECISION` | `true` | `merge-decision` |
| `CI_LOCAL_IMPLEMENT_BLOCKERS` | `true` | `implement-blockers` |

An activity uses the local model only when its variable is exactly `true` and `CI_LOCAL_MODEL` is set. Any other
state is the cloud model of the [Model Selection](#model-selection) table. The job passes the name to the
`local_model` input of `run-ci-agent`. The `CODEX_MODEL` line of the job stays: it is the fallback. The design
note review and the pre-review inside `resolve-issue` keep their own model from another family. The two Claude
Code workflows have no switch. A Codex job never runs a Claude model: the action refuses a local name that
starts with `claude`.

To switch an activity, set `CI_LOCAL_MODEL` once, then set the activity's variable:

```bash
gh variable set CI_LOCAL_MODEL --body my-local-model
gh variable set CI_LOCAL_REVIEWERS --body true
# Back to the cloud model:
gh variable delete CI_LOCAL_REVIEWERS
```

A change applies to runs that start after it. Before you switch an activity, check on your own PRs that the local
model is good enough for it. Judging and open-ended fixing need more from a model than a review against written
rules. Start with one activity and read its job summaries.

**What the action does with a local model** (`.github/actions/run-ci-agent/local-model.sh`, inside the agent
container, after the pre-script and before the agent starts):

1. **Slot.** It takes one of `local_max_parallel` slots (default 8). If none gets free within
   `local_slot_wait_minutes` (default 20), the agent runs on the cloud model.
2. **Start check.** It sends one small request to the local model and waits up to `local_preflight_seconds`
   (default 180), because a model that is not loaded yet answers slowly. The check needs a completed request
   with HTTP 200. A failure gets one retry, even if the gateway sends HTTP 200 headers before the body times out.
   If the second request also fails, the agent gives its slot back. It runs on the cloud model.
3. **Codex config.** `configure-ai.sh` writes the config again with the local model and the settings a local model
   needs: no reasoning summaries, no web search, a context window of 327,680 tokens with auto-compaction at
   100,000, the Responses API, and a long stream idle timeout.
4. **Deadlines.** The agent deadline and the repair-turn cap are doubled (see [Hook Timing](#hook-timing)). The
   wait for a slot and the start check do not count against the agent deadline.

The job summary gets one line for each agent: `**Model (<job>):** This agent used the local model.`, or the
reason for the fallback and `This agent used the cloud model.` A fallback is also a warning annotation on the
run. The `model_backend` output of the action is `local` or `cloud`. The container hands over one outcome word
and the action prints a fixed sentence for it, so no agent text reaches the public log this way.

**The fallback happens only before the agent starts.** Once the agent runs, the model does not change. If the
local model fails in the middle of a run, the job fails, exactly as with a cloud model. So one PR comment never
mixes two models, and a half-done run is never repeated silently on a paid model.

**What protects the model host.**

- *One model.* All activities share the one name in `CI_LOCAL_MODEL`. A repository cannot ask for two local
  models at the same time.
- *At most `local_max_parallel` agents.* A slot is a Docker volume (`ci-agent-local-model-slot-<n>`) that the
  action mounts into the agent container. The agent holds a `flock` on it until its container ends, also when the
  job is cancelled or times out. Every agent container on one Docker host sees the same volumes, whichever runner
  or repository started it. A GitHub `concurrency` group is not used for this: a group keeps one pending job and
  cancels the others, and it does not reach across repositories.

What this does not guarantee:

- Two repositories with different `CI_LOCAL_MODEL` values can ask for two models. Give every repository that
  shares a model host the same value.
- When you change `CI_LOCAL_MODEL`, runs that already started keep the old name. Turn the activity variables off
  and wait for those runs to end, then change the name.
- The slots count agents on one Docker host. Runners on a second Docker host have their own slots. Callers must
  also use the same `local_max_parallel`.
- The default of 8 lets a full review round and other agents start together. Set `local_max_parallel` no higher
  than the number of parallel requests the model server accepts. More agents at once make each agent slower,
  so check the longest job against its time limit when you raise the number.
  The right number also depends on the model. Some models gain total throughput from more parallel requests,
  and some do not. Measure the model in `CI_LOCAL_MODEL` before you raise the number, and again when you
  change the model.
- A slot limits agents, not requests. An agent usually has one request open. `resolve-issue` can add one when a
  review script falls back to the implementer's model.
- Other users of the gateway are outside this limit.

**Transcripts.** To compare models in a private repository, opt in to seven-day transcript retention (see
[Agent containers and timeouts](#agent-containers-and-timeouts)). A public repository has no transcript artifact.

### Weekly Model Updates

The `update-ai-models` job of `update-ai-clis.yml` runs each Monday. It reads the gateway's model lists: the Anthropic route for Claude names, the OpenAI route for GPT names. `.github/scripts/update_model_pins.py` then finds each `*_MODEL` pin in `.github/` and `.devcontainer/`, by its shape and not by its file. If the list has a higher version of the same family and tier, the job opens a PR with old → new for each pin, and updates the table above.

- It never changes the tier, never proposes a preview for a stable pin, and never merges. CLI versions get their own PR.
- It sees only models that the gateway lists. A model name outside a `*_MODEL` variable is not checked.
- It does not see repository variables, so it never changes `CI_LOCAL_MODEL`.
- A closed PR comes back the next week while a newer model is listed.
- Repositories that call the pipeline at a tag get the new models when the tag moves (see [Changing the Pipeline Safely](#changing-the-pipeline-safely)).

To see the result without a change, save both `GET /v1/models` answers and run the script without `--write`.

### Swapping the Backing AI Tool

The shared workflows set `AI_TOOL=codex` in their agent jobs. Change the jobs’ `env-file`
overrides to select another tool. The test fixer’s hook gate requires Codex. For jobs that use
the default, edit `.devcontainer/ai-tool.env` in the shared pipeline revision.

The calling workflow supplies `AI_API_KEY` as a named input in its `secrets` mapping. Both callers
in this repository map it from `vars.AI_API_KEY`. Update that mapping or its value when changing
backends. The shared CLI wrapper exports the key under the selected tool’s environment variable.

**Per-job override (individual jobs only):** Individual jobs can override the tool and model by injecting variables into the workflow's `env-file` block. For example, to run a specific job with Codex at a particular model version:

```yaml
env-file: |
  AI_TOOL=codex
  CODEX_MODEL=gpt-5.5
```

The equivalent override for Claude is `AI_TOOL=claude` with `CLAUDE_MODEL=claude-sonnet-4-6`. These env vars are picked up by `configure-ai.sh` (which writes the tool-specific on-disk config) and `run-ai.sh` (which selects the right CLI invocation). Per-job overrides take precedence over the global `ai-tool.env` defaults.

What each script does on a swap:

- **`ai-tool.env`** — Single source of truth for `AI_TOOL` + `AI_BASE_URL`. Sourced by both scripts below. The
  environment can override each gateway address: set `CODEX_LITELLM_URL` (OpenAI-compatible path) or
  `CLAUDE_LITELLM_URL` (Anthropic-compatible path) before the file is sourced. Use this where the default
  address cannot be reached. Do not commit a machine-specific address: CI sources the same file.
- **`configure-ai.sh`** — Verifies the selected tool's binary is in the devcontainer image, picks a matching bot git identity (`claude[bot]` / `codex[bot]`) with an email using the RFC 6761 `.invalid` TLD (e.g. `claude-bot@ci.invalid`) so it cannot map to any GitHub account and avoids tripping the first-time contributor gate, and writes any on-disk config the CLI requires (e.g. `~/.codex/config.toml`, and `~/.codex/local.config.toml` for the non-default `codex --profile local`).
- **`run-ai.sh`** — Takes `$PROMPT` as `$1`, exports the right tool-specific env vars (`ANTHROPIC_API_KEY` / `ANTHROPIC_BASE_URL` for Claude, `OPENAI_API_KEY` for Codex), and `exec`s the CLI with the right flags.

Adding a new tool (e.g. a different backend) requires adding a `case` arm to both `configure-ai.sh` and `run-ai.sh`, plus baking the tool's binary into the devcontainer Dockerfile. Update the workflow overrides for the jobs that should select the new tool.

### Why Devcontainers?

1. **Consistent Environment**: Same tools and dependencies across all runs
2. **Caching**: Devcontainer image is cached in GHCR for fast startup
3. **Tool Access**: The AI assistant runs with full access to git, gh CLI, make, go, etc.

### Why Parallel Reviews?

The review jobs run in parallel (after context gathering) to reduce wall-clock time from ~45 min to ~15-20 min. To prevent git conflicts from concurrent pushes:
1. All reviewers are **comment-only** — they have `contents: read` permissions and are explicitly instructed not to push
2. The merge-decision agent runs after all reviews complete and pushes nothing either. After a NO-GO, `implement-blockers` runs only if the stop rule allows the hand-off. The workflow pushes its fix only if validation passes and the branch has not moved.
3. This eliminates the conflict risk entirely while preserving the ability to auto-fix issues

### Why Max 3 Fix Attempts?

- Prevents infinite loops if the issue can't be fixed automatically
- Leaves clear trail via labels (`ai-fix-attempt-1`, etc.)
- Human can review after 3 attempts

---

## Extending the Pipelines

### Adding a New Review Specialist

1. Add a new job to `agent-code-review.yml` that depends on `get-context` (runs in parallel with other reviews)
2. Follow the pattern:
   ```yaml
   new-review:
     needs: [get-context, combined-review]
     if: |
       !cancelled() &&
       needs.get-context.result == 'success' &&
       needs.get-context.outputs.pr_number != '' &&
       needs.get-context.outputs.go_carried_over != 'true' &&
       needs.get-context.outputs.loop_stopped != 'true' &&
       needs.get-context.outputs.same_head_no_go != 'true' &&
       needs.get-context.outputs.tests_passed == 'true' &&
       (needs.get-context.outputs.review_tier != 'small' || <the combined reviewer escalated this facet>)
     # ... runs-on, timeout-minutes and permissions as in the other reviewers ...
     steps:
       - *verify-tests
       - *checkout-pr
       - *checkout-pipeline

       - name: New review
         if: steps.verify-tests.outputs.verified == 'true'
         uses: ./.git/ci-pipeline/.github/actions/run-reviewer
         with:
           heading: New Review
           prompt_file: .git/ci-pipeline/.github/ci/prompts/review-new.md
           # ... the other inputs as in the other reviewers ...
   ```
   Add the job to `REVIEWERS` and `FACETS` in `.github/scripts/test_ai_code_review.py`, and the facet to
   `parse_escalation.py`, `review-combined.md` and the escalation check in `all-reviews-passed`.
3. Add to `merge-decision` needs to include the new reviewer's result
4. Add to `all-reviews-passed` needs and check
5. Add to the summary comment in `all-reviews-passed`
6. Document the new reviewer's focus area in this file

### Modifying AI Prompts

Prompts live in `.github/ci/prompts/`, and every calling repository uses them. Every agent gets the shared preamble
(`_preamble.md`) and the repository's own `.github/ci/repo-rules.md` prepended automatically before its prompt file.
The preamble sets up production-log tools (Loki, InfluxDB) and the
"Check the Story Against Production Evidence" instruction for all agents.

The preamble also sets the writing style for all agents, under `WRITING STYLE`:

- **Working notes use caveman style.** These are progress messages and the last message in the job log. Short
  fragments cost fewer output tokens.
- **Published text uses PlainTech style.** This is every comment, PR body, commit message body, doc and code
  comment. The rules are short sentences with one idea each, active voice, and the point first.
- **Fixed template parts stay exact.** Headings, hidden markers and verdict lines are parsed by the workflow.

Agent-specific prompts follow the preamble and have three key sections:
- `YOUR TASK`: What the agent should do
- `RULES`: Constraints for this agent in every repository
- Post-task actions: How to report results

Text that several prompts share, but not all, has its own file. A prompt includes it with a line `@include <file>`,
and `run-ci-agent` puts the file's text there. The step fails if the file is missing.

| File | Text | Included by |
|------|------|-------------|
| `_blocking-bar.md` | The BLOCKING BAR, with the rule to keep severity stable | All reviewers, `pre-review.md`, `merge-decision.md`, `implement-blockers.md` |
| `_recent-changes.md` | Recently merged PRs and what to check against them | `review-combined.md`, `review-code.md`, `review-design.md` |
| `_comment-only.md` | Do not push; describe each fix precisely | `review-combined.md`, `review-code.md`, `review-concurrency.md`, `review-test.md` |
| `_inline-comments.md` | How to post line-specific findings | All reviewers except `review-design.md` |
| `_worth-considering.md` | The end of the summary comment | All reviewers |

`review-design.md` and `review-docs.md` have their own wording where their rules differ.

To add an instruction that applies to ALL agents, edit `_preamble.md`.
To add one that holds for this repository only, edit `repo-rules.md`.
To change one agent's behaviour, edit its own `.md` file. To change shared text, edit the included file.

---

## Related Documentation

- [CI_CD_SECURITY.md](./CI_CD_SECURITY.md) - **Security model for AI-powered workflows** (authorization, threat model)
- [BRANCH_PROTECTION.md](./BRANCH_PROTECTION.md) - Branch protection setup
- [DOCKER.md](./DOCKER.md) - Container image details
- [../reference/SHADOW_STATE.md](../reference/SHADOW_STATE.md) - Pattern the AI assistant reviews for
- [../reference/CONCURRENCY_LESSONS.md](../reference/CONCURRENCY_LESSONS.md) - Concurrency reviewer reference
