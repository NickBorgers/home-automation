# Pre-Review Before a Pull Request

Read this before you open a pull request for a change that the size gate calls `full`.

One reviewer with a fresh context checks a large change before its PR opens. It uses the same blocking bar as the
CI reviewers. A blocker found here costs one agent run. The same blocker found in CI costs a full review round, a
fix run and another review round.

## Steps

1. Commit the change. The gate and the reviewer read commits only.
2. Run `make pre-review-tier`. It asks `review_tier.py`, the script that picks the review tier in CI.
   - `small` or `config-only`: skip the review. Go to step 5.
   - `full`: go on.
3. Run the review **once**:
   - **Claude Code:** start the `pre-pr-review` subagent. Give it the base branch and the request or issue text.
     Do not give it your reasoning.
   - **Other tools, or no subagent available:** run `make pre-review REQUEST=<file>`. The file holds the request
     text. This can take 15 minutes.
4. Check each finding. Fix it if it meets the blocking bar. Otherwise decline it with a reason.
   Do not ask for a second pre-review. The CI review checks your fixes.
5. Add the "Pre-review" section to the PR body.

If the reviewer cannot run, open the PR anyway and say so. The CI review is still the gate.

## The PR Body Section

When the review ran:

```markdown
## Pre-review
Pre-review: 3 findings by the pre-pr-review subagent at abc1234
Fixed: 2. Declined: 1.
- `manager.go:120`, stale value after a reload: declined, the base branch has it.
```

When it did not, copy the line that the script printed, or write it yourself:

```markdown
## Pre-review
Pre-review: skipped (small: 12 changed production lines, 40 in all)
```

```markdown
## Pre-review
Pre-review: did not run (claude timed out; codex is not installed)
```

Findings can quote production facts. Leave those out, as for all public text.

## The Script

`.github/scripts/pre_review.sh` runs the gate and the reviewer.

- **Reviewer.** With `AI_API_KEY` set, it uses the CI gateway. `DESIGN_REVIEW_TOOL` and `DESIGN_REVIEW_MODEL` choose
  the model. Without the key, it uses the login of the local `claude` CLI with read-only tools, then `codex`.
- **Isolation.** The reviewer works in a temporary worktree at your last commit.
- **Time limit.** All attempts together get 15 minutes. `PRE_REVIEW_SECONDS` changes that.
- **One pass.** The answer is saved in the git directory, per branch. A second run prints the saved answer and starts
  no reviewer. A run that failed is not a pass, but do not repeat it.
- **Base branch.** `PRE_REVIEW_BASE` changes it. The default is the default branch of `origin`.
- **Exit codes.** 0 means "open the PR", also when the reviewer could not run. 2 means wrong use, such as
  uncommitted changes.

The rules live in `.github/ci/prompts/pre-review.md` and `_blocking-bar.md`. The subagent and the script both read
them there. The issue agent in CI also runs the script; see "Pre-review" in
[AI_GHA_PIPELINES.md](../operations/AI_GHA_PIPELINES.md).

Nothing blocks a PR that skipped this step.
