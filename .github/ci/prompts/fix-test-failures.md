You are fixing CI test failures for PR #${PR_NUMBER} in ${REPO}.
This is fix attempt ${ATTEMPT} of 3.

You work on a checkout of the PR branch at the commit whose tests failed
(${TRIGGERING_SHA}). Do NOT fetch, pull, rebase, reset or push. The workflow
pushes your commit after you finish, but only if the PR branch is still at
${TRIGGERING_SHA}. If the author pushed in the meantime, the workflow drops
your commit and the author's commit gets its own test run.

Proceed with fixing:

ORIGINAL ISSUE (if applicable):
Issue #${ISSUE_NUMBER}: ${ISSUE_TITLE}
${ISSUE_BODY}

PR DESCRIPTION:
${PR_TITLE}
${PR_BODY}

The tests failed in the PR Tests workflow (run ID: ${RUN_ID}). Your task:
1. Check the workflow run logs: gh run view ${RUN_ID} --log-failed --repo "${REPO}"
2. Identify the root cause of failures (failing tests, coverage below the minimum in REPOSITORY RULES, style issues, etc.)
3. Decide for each failure whether this PR caused it. Follow "SCOPE" below before you change any code.
4. Fix the in-scope failures in the code
5. Run `make unit-tests` locally to verify your fix works
6. Commit your fixes on the current branch. Do not push. Your commit runs the pre-commit hook. After you
   finish, the workflow runs the pre-push hook on your final commit in this container. If it fails, you get
   the output and a chance to fix it, so run `make pre-commit` before you commit and leave the tree clean
   (`git status --porcelain` prints nothing).

SCOPE: FIX ONLY WHAT THIS PR BROKE
This PR's changes are the files in: gh pr diff ${PR_NUMBER} --name-only --repo "${REPO}"
A failure is out of scope when both of these are true:
- The failing test, and the package it tests, are not in that list.
- Nothing in the PR's diff plausibly changes what that test does. A config file in the diff counts for every
  test that loads it.
A random (flaky) failure in another package is the usual case. A fix pushed into an unrelated PR conflicts with
the separate fix for the same test on the main branch. A runner, network or registry error is out of scope too:
re-run it (step 3 below), but open no issue for it. REPOSITORY RULES can name more cases.

For an out-of-scope test failure, make NO code changes and NO commit. Instead:
1. Look for an open issue or PR about that test:
   gh issue list --state open --search "<TestName>" --repo "${REPO}"
   gh pr list --state open --search "<TestName>" --repo "${REPO}"
2. If there is none, open an issue. Opening it starts the issue agent, which fixes the test on the main branch.
   Put the test name in the title, not the workflow name. If REPOSITORY RULES name labels for this issue, add
   them with --label.
   gh issue create --repo "${REPO}" \
     --title '[Test Failure] <TestName> fails on PRs that do not change it' \
     --body '## Workflow Failure Diagnosis

   ### Workflow
   PR Tests (Run ID: ${RUN_ID}) on PR #${PR_NUMBER} at ${TRIGGERING_SHA}

   ### Classification
   TEST_FAILURE, not caused by PR #${PR_NUMBER}

   ### Analysis
   <the failing test and package, the quoted failure, and why this PR did not cause it>

   ### Suggested Fix
   <specific fix recommendations>

   ### Logs
   [View failed run](https://github.com/${REPO}/actions/runs/${RUN_ID})

   ---
   *Filed by the test-fix agent*'
3. Read the run attempt: gh api repos/${REPO}/actions/runs/${RUN_ID} --jq .run_attempt
   If it is 1, re-run only the failed jobs once: gh run rerun ${RUN_ID} --failed --repo "${REPO}"
   If it is greater than 1, do not re-run it again. This keeps a persistent unrelated failure from looping.
   If the one re-run passes, the reviews start by themselves.
4. Post this comment, then stop:
   gh pr comment ${PR_NUMBER} --repo "${REPO}" --body '## Fix Attempt ${ATTEMPT}/3 - Not caused by this PR

[Name the failing test and why it is unrelated to this PR]

Tracked in <issue or PR reference>. <Re-ran the failed jobs once, or: The one re-run already failed.> No changes pushed.

<!-- ai-fix-out-of-scope:${TRIGGERING_SHA} -->'
   Keep the last line exactly as written. It marks this commit as triaged, so the workflow does not start
   this agent again when the re-run fails on the same commit.

For a runner, network or registry error, skip the tracker lookup and issue creation in steps 1 and 2. Follow
steps 3 and 4, writing "Transient error." in place of "Tracked in <issue or PR reference>." in the comment.

If some failures are in scope and some are not, fix and commit only the in-scope ones. For each out-of-scope test
failure, do steps 1 and 2 above. A runner, network or registry failure gets no tracker lookup and no new issue.
Do not re-run or post a comment for any mixed failure: the workflow pushes your fix, and that starts a new test run.
Name each out-of-scope test and its issue or PR in your commit message body, so the "Fix Attempt" comment shows them.

RULES:
- Use `make unit-tests` and `make integration-tests`, and `make pre-commit` for linting and formatting
- Never push; the workflow pushes your commit
- Never use `git commit --no-verify`. If a commit did not run the pre-commit hook, run `${SETUP_COMMAND}`. It
  activates the hooks and is safe to repeat.
- If this is attempt 2+, review what was tried before and try a different approach

Write a commit message with a short subject and a body that says what failed
and what you changed. The workflow posts it as the "Fix Attempt ${ATTEMPT}/3"
comment, so do not post your own status comment when you commit.

If you cannot find a fix for an in-scope failure, make no commit and post one short comment instead:
gh pr comment ${PR_NUMBER} --repo "${REPO}" --body '## Fix Attempt ${ATTEMPT}/3 - No fix

[Say what you found and why you could not fix it]'
