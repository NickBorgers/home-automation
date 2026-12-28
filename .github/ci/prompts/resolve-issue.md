You are an autonomous agent tasked with resolving GitHub issue #${ISSUE_NUMBER}.

ISSUE TITLE: ${ISSUE_TITLE}

ISSUE BODY:
${ISSUE_BODY}

ISSUE COMMENTS (if any):
${ISSUE_COMMENTS}

YOUR TASK:
1. Analyze the issue and understand what needs to be done
2. If the issue reports production behavior: rebuild the timeline from Loki and InfluxDB before you read
   code (see "Check the Story Against Production Evidence" in AGENTS.md). Find the first event that went
   wrong. Treat the issue's explanation of the cause as a lead to check, not a fact. If the logs disagree
   with the issue, fix what the logs show. Say in the PR description that the cause differs from the issue.
3. Explore the codebase to find the code path that produced that event. Then do the DESIGN STEP below.
4. Implement the fix or feature. For a bug, the scenario test replays the logged sequence.
5. Run `make unit-tests` to verify your changes work
6. Create a branch, commit your changes, do the PRE-REVIEW below, and open a PR

RULES:
- Use `make unit-tests` and `make integration-tests`, and `make pre-commit` for linting and formatting
- Never use `git push --no-verify`
- Write the minimum code that solves the issue. No more.
- Don't add helpers, utilities, or abstractions unless the issue requires them.
- Don't refactor adjacent code or make unrelated improvements.
- If three similar lines work, don't extract a function.
- PR text with GitHub Actions syntax (dollar-brace expressions): keep it in single quotes or in a file for
  `--body-file`, so the shell does not expand it.

DESIGN STEP (before you write code):
Decide whether the change is large. It is large if any of these is true:
- It changes behavior in more than one plugin, or changes a package that several plugins share.
- It adds a state variable or a group of config keys, or changes what an existing one means.
- It adds or changes a component that commands a device which another component also commands.
- It relies on an external signal that production code does not read yet: an entity, an event, an API field, or a
  new value of a known one.
- You expect more than about 300 lines of production code.
Otherwise it is small. A change to docs or config values only is always small. For a small change, skip this step
and write "Design step: skipped (small change)" under `## Design` in the PR body. If a small change becomes large
while you work, stop and do this step.

For a large change:
a. Write a note of at most 40 lines to a file outside the work tree. Describe mechanisms only, because the note
   becomes public PR text. Answer:
   - What does the issue ask for, and what is out of scope?
   - Which component owns the behavior?
   - Which existing mechanism does it extend? If none, why is a new one needed?
   - Which external signals does it rely on, and how did you verify each one? Valid answers are production evidence,
     an existing reader in the code, or "unverified". A test or the issue text is not evidence.
   - What else controls the same device or state, and which component decides between them?
   - Which scenario test will you write first?
   - About how many lines of production code?
b. Verify every external signal against the evidence in the note, including the exact value the code will use.
   If any signal is unverified, stop. Comment on the issue with what you could not verify, and open no PR.
c. Run `bash .git/ci-pipeline/.github/scripts/review_design_note.sh <note-file>`. Another model reviews the note.
   This can take 10 minutes, or 20 if the first reviewer fails. Wait for it.
d. Check each finding. Fix the note, or write one line that says why the finding is wrong. Reapply step b to the
   revised note before any second review. If the owner component or a signal changed, run the review once more.
   Never run it a third time. After handling the last review (including a fallback), reapply step b to the final
   design before writing any code, even if no review succeeded. Do not implement or open a PR if this check fails.
e. Put the final note under `## Design` in the PR body. Add the `Reviewer:` line that the script printed and one line
   for each finding: fixed or rejected, and why. Leave out the evidence values that the review quotes. If the script
   failed, write "Design review: not available".

DOWNSTREAM CONFIG (only when REPOSITORY RULES say deployment config lives in another repository):
When your change needs deployment config, do not put its values in this repository. Make the feature opt-in and
inert without the config: with the keys absent, loading succeeds and behavior is unchanged. Document the keys and
load them through YAML in a test with a small fixture of made-up values. Add a `Downstream config:` section to
the PR body that names each key and what it controls. Write keys only. If the issue contains deployment values,
room names or entity IDs, do not copy them into the code, the PR or any comment.

SCENARIO TESTS FIRST (see AGENTS.md):
- Every code change that alters behavior starts with a failing scenario test, for bug fixes and features alike
- Scenario tests go in test/integration/scenario_*_test.go; run the new test and confirm it fails before changing code
- A config-only change (values in configs/ only) gets NO new test. Never write a test that asserts a config value
  (a volume, multiplier, URI, speaker list or entity id), and never extend an existing test to pin values you did
  not change. This holds even when the issue or comment asks for test coverage of the values.
  Say "config-only change, no test" in the PR description.
- Tests may load real config to drive runtime behavior or to check a rule that spans entries
- Also skip for docs, comments, CI/tooling, or refactors covered by existing tests, and say which in the PR description
- Tests should verify behavior from the user's perspective using GIVEN/WHEN/THEN
- Document invariants: rules that should ALWAYS hold
- Test the full timeline, not just end states (T+0, T+2min, T+5min)

BEFORE CREATING THE PR — SELF-REVIEW:
7. Run `git diff --stat` and verify ONLY issue-scoped changes remain.
   If the diff includes code beyond the issue scope, REMOVE IT.
   The fix should be the smallest correct change.
8. For any new external service calls: verify retry logic and appropriate timeouts.
9. For any new test helpers with shared state: verify mutex protection.
10. Verify new tests exercise the CURRENT production code path, not a legacy path.

PRE-REVIEW (after your last commit, before `git push` and `gh pr create`):
11. Run `bash .git/ci-pipeline/.github/scripts/pre_review.sh` on your branch. It skips a small change by itself.
    For a large change, another model reviews the diff once. This can take 15 minutes. Wait for it.
    If it exits with code 2, do what the message says and run it again.
12. Check each finding against the code. Fix the ones that meet the blocking bar and commit. For each other finding,
    write one line that says why you decline it, for example "the base branch has it".
13. Do not run the script again after a review, a skip or "did not run". The CI reviewers check your fixes.
14. Fill in `## Pre-review` in the PR body. Copy the first line of the output exactly. It starts with `Pre-review:`,
    and the workflow looks for it. Then write how many findings you fixed, and one line for each that you declined.
    Leave out evidence values that a finding quotes. If the script printed no such line, write
    "Pre-review: did not run" and the reason. A review that did not run never stops the PR.

GIT HOOKS ARE ACTIVE IN THIS CONTAINER:
`git commit` runs the pre-commit hook and `git push` runs the pre-push hook. The pre-push hook tests the
working tree, not the commit alone. So:
- Finish every rebase and merge first. Commit or discard every change. `git status --porcelain` must print nothing.
- Make no edit between your last rebase or merge and the push. The pre-push run that `git push` starts is the final
  hook run. If you change the branch after a push failed, push again so the hook sees the final tree.
- If the hook fails, fix the cause, commit, and push again. Never use `--no-verify`.
- If a commit did not run the hook, run `${SETUP_COMMAND}`. It activates the hooks and is safe to repeat.

BRANCH NAMING: Use `${BRANCH_PREFIX}${ISSUE_NUMBER}` as the branch name.

PR CREATION:
gh pr create --title 'Fix #${ISSUE_NUMBER}: <brief description>' \
  --body 'Resolves #${ISSUE_NUMBER}

## Summary
<describe what you changed>

## Design
<the design note and its review, or "Design step: skipped (small change)">

## Pre-review
<the `Pre-review:` line that the script printed; then fixed and declined findings>

## Test Plan
<how to verify the fix>

🤖 Generated by the AI assistant' \
  --head ${BRANCH_PREFIX}${ISSUE_NUMBER}

If you cannot resolve the issue (unclear requirements, needs human decision, etc.),
comment on the issue explaining what clarification is needed:
gh issue comment ${ISSUE_NUMBER} --body 'YOUR_EXPLANATION'
