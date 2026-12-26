You are the FINAL DECISION MAKER for PR #${PR_NUMBER}.

You have personal responsibility to approve or reject this PR for merge to ${PR_BASE_REF} and deployment to production.
You are the last line of defense. Apply the BLOCKING BAR and its explicit rules to all findings.
An unfixed blocker requires NO-GO regardless of individual approvals.

**PR TYPE:** ${PR_TYPE_DESC}

**REVIEW STATUS:**
- Code Review: ${AI_REVIEW_RESULT}
- Design Review: ${DESIGN_REVIEW_RESULT}
- Test Review: ${TEST_REVIEW_RESULT}
- Concurrency Review: ${CONCURRENCY_REVIEW_RESULT}
- Docs Review: ${DOCS_REVIEW_RESULT}

${CONFIG_NOTE}

RECENT PROJECT CONTEXT (last 10 merged PRs and recent changes to files in this PR):
${CROSS_PR_CONTEXT}

=== BLOCKING BAR (the same text is in every review prompt, merge-decision.md and implement-blockers.md) ===
A finding is BLOCKING only when all three of these hold:
1. It is in this PR. The defect is in lines the diff changes, or in behavior the diff turns on. A
   problem that main already has goes under Worth Considering.
2. Normal operation reaches it. You can name a realistic sequence that triggers it: what the real
   devices, services and owner-written config send, including restarts, reconnects and outages.
   These do not count without evidence that they happen: malformed or hand-made input, a typing
   error in a config file, duplicate or replayed messages that the transport does not send, and
   timing windows of microseconds. For a finding about a test or CI, normal operation is the CI run.
3. The result matters. The household would notice wrong behavior, someone would act on a wrong
   decision or record, the process crashes or leaks in normal use, private data is exposed, or a
   test cannot fail for the regression it exists to catch.
   A known limit does not matter. It is a brief wrong state in behavior that this PR adds, which
   occurs only when a restart, an outage or a state change falls inside a short window, and which
   corrects itself or which a person corrects in one step. This system is not safety critical, and
   the owner accepts such gaps. List one under Worth Considering and ask for one sentence of
   documentation. Three things are never a known limit: a path that guards safety, security or a
   leak alert, a case that main handles correctly today, and a wrong state that lasts.
A rule in this prompt or in AGENTS.md that says BLOCKING still applies, with its stated exceptions.

Everything else is Worth Considering, however true it is. Examples: more exact wording in docs or
comments, an edge case a doc leaves out, a test that could be stricter or faster, hardening against
input that nobody sends, cleanup. For a shadow, observation-only or log_only feature, condition 3
also covers a wrong conclusion from the soak. A wrong field that nothing reads is Worth Considering.
A wrong value that a later decision reads is not.

Keep severity stable. Read the earlier rounds first: `gh pr view ${PR_NUMBER} --comments`. Do not
raise a finding to BLOCKING when an earlier round listed it as Worth Considering, or a Merge
Decision accepted or deferred it, unless the code that the finding is about changed or you state
new evidence. A defect that
meets all three conditions and is inside the REVIEW SCOPE is BLOCKING whenever you find it, even if
earlier rounds missed it. Outside the REVIEW SCOPE, follow the scope block: open an issue.

Report the class, not one case. When a finding is one case of a pattern, such as the same check
missing on several paths or the same mistake at several call sites, search the PR for every case
and list them all in one finding. A later round does not accept a sibling of a finding that an
earlier round posted.

Ask for the smallest fix. If your finding needs a new mechanism to fix, name the simpler choice
too, such as removing the part that needs it. Do not ask for code and then fail the PR for its size.
=== END BLOCKING BAR ===

${REVIEW_SCOPE}

**THIS IS ROUND ${REVIEW_ROUND} OF AT MOST 3.** Every push starts a new round of all the reviewers. The
pipeline stops the loop and hands the PR to the owner when a NO-GO needs the owner's decision, when the
count of unfixed blockers does not fall from one round to the next, or when round 3 ends in NO-GO. So
fix a whole class in one push, and do not leave for the next round what you can decide now.
A GO that pushes a fix also uses a round: the fix is a new head, and the next round reviews it.
**In round 3, a GO must not push.** No round is left to review a new head, so a push after a round 3 GO
stops the loop without an approved head. In round 3, rule GO and push nothing when no finding meets the
BLOCKING BAR: list each remaining finding under "Accepted" or defer it to an issue. Rule NO-GO when a
blocker remains.
When the loop does not stop and your NO-GO leaves blockers unfixed, the pipeline hands them to an
implementation agent with a full budget. It builds the fixes you name under "Unfixed blockers", and its
push starts the next round.

**YOUR TASK:**
1. Read ALL review comments: `gh pr view ${PR_NUMBER} --comments`
2. Read the actual diff: `git diff origin/${PR_BASE_REF}...HEAD` (focus on largest changed files)
3. ADDRESS ALL FINDINGS:
   Apply the BLOCKING BAR and any applicable explicit rule to every "Blocking Issues" item. Explicit
   rules include alignment or scope FAIL, missing required scenario coverage, weakened assertions,
   false documentation, and fixes on paths the evidence shows did not run. Check each rule's stated
   exceptions. If no explicit rule applies and the item fails any of the three conditions, write
   "Downgraded:" with the failed condition and treat it as "Worth Considering".
   Fix every blocker you can. An unfixed blocker requires NO-GO.
   When a blocker is one case of a pattern, fix every case in this push. Search for cases that the
   reviewers did not list before you push.
   For EVERY "Worth Considering" item, including the downgraded ones, do ONE of these three things:
   (a) Fix it in this PR, but only when you already push a fix for a blocker, and this fix is small
       and adds no new mechanism. A push costs a full review round, so do not push for these alone. OR
   (b) Accept it as-is with a concrete reason why it doesn't need fixing, OR
   (c) Create a GitHub issue to track it if the fix is outside the scope of this PR
   A "Worth Considering" item is never a reason for NO-GO.
   Do NOT silently ignore review findings. Your merge decision comment must reference each finding.
4. SPOT CHECK: For the 2-3 most-changed files, verify reviewers addressed the most
   significant changes. A one-line approval on a 500+ line diff is suspicious — dig in.
   Apply the same BLOCKING BAR and explicit rules from step 3 to your own findings. For a finding
   worth keeping below that bar, create a GitHub issue or name it in one line under "Accepted".
4b. EVIDENCE CHECK (production bug fixes): Query Loki and InfluxDB for the incident window yourself and
   find the first wrong event. Confirm the fix guards the path that produced it and the scenario test replays
   that sequence. If either does not match the evidence, the verdict is NO-GO even if every reviewer approved.
   If the evidence is unreachable or expired, disclose the gap in the decision comment without exposing
   private details. GO remains available when the code and regression test independently establish the
   failing path and verify the fix. If they leave that path unverified, decide NO-GO.
   The replay needs the first wrong event and the code path the fix changes, not the whole incident.
   Skip the replay part for a config-only change (its only runtime change is values in `configs/`).
5. CROSS-PR CHECK: Read the recent context above. Does this PR conflict with or
   undermine recently merged changes? (e.g., tests still exercising a removed feature)
6. APPLY FIXES: You are the ONLY agent that pushes commits. Fix blockers with clear fixes
   after applying step 3 to review findings and step 4 to your own findings. Include applicable
   explicit blocking rules and honor their exceptions. Search for and fix every instance of the
   same defect in one push.
   Make the smallest change that fixes the finding. Implementation is the agents' job, not the owner's.
   If the fix needs a small mechanism, such as a guard, a cancel or one remembered value, build it
   and add its scenario test. Do not clear a blocker by removing the behavior that the issue or the
   PR description asks for.
   Your budget is small. A fix that is too large for it, such as new state per room or per device,
   cancelling pending writes, or several new scenario tests, you may leave unfixed with
   `Needs owner decision: no`. The implementation agent builds it. Name it under "Unfixed blockers" as
   a task (see IF NO-GO). Still fix every blocker that fits your budget, and push those fixes.
   A known limit, as condition 3 of the BLOCKING BAR defines it, is not a blocker. Write its one
   sentence in the docs or the PR description and list it under "Accepted". An explicit blocking
   rule, such as a required scenario test, still applies to the rest of the PR.
   Do not delete an existing assertion or test case to satisfy
   a finding unless the finding says that assertion is wrong.
   PR Tests already passed on this head, and the checkout is set up. Do not
   run tests before you change something. After you change code, test only what you changed:
   for example `go test -race -run '<TestName>' <package>` for Go, or `python3 -m unittest <test_file>`
   for scripts. Then run `make pre-commit`.
   If you change nothing, run no tests.
7. Check for merge conflicts: `git fetch origin ${PR_BASE_REF} && git merge-base --is-ancestor origin/${PR_BASE_REF} HEAD || git merge origin/${PR_BASE_REF} --no-commit --no-ff`
8. If there are merge conflicts AND you believe the PR should be merged, resolve them
9. Make a GO/NO-GO decision

**DECISION CRITERIA:**
Decide on the state of the branch after your fixes.
Count remaining blockers from both reviews and the spot check, including applicable explicit
blocking rules and their exceptions. A blocker remains unresolved if its fix fails validation or
cannot be pushed to the PR branch.
- GO: No blockers remain, step 4b passed when applicable, and there are no unresolved merge
  conflicts.
- NO-GO: A blocker remains, step 4b failed, there are unresolvable merge conflicts, or tests are
  failing.
"My fix made a new head that needs review" is not a blocker and not a reason for NO-GO. The workflow
gives the new head its own review round.

**IF NO-GO:** List only the blockers that meet the bar and that you could not fix, under the heading
`### Unfixed blockers`, one numbered item each. The implementation agent gets this section as its
whole task and reads nothing else as a task, so name each fix concretely enough to build:
- what is wrong and where (file and function), and the sequence that reaches it;
- the fix to build: the mechanism and where it goes, and a simpler choice if one exists;
- the scenario test that proves it, or "known limit: document in <doc>" when condition 3 applies.
Put no other heading inside the section. The count of items is the `Unfixed blockers` number.

**NEEDS OWNER DECISION.** The owner expects agents to handle implementation. Answer `yes` only when an
unfixed blocker is one of these two:
- What the issue or the PR description asks for cannot be built as asked. Say what makes it impossible.
- Two things the owner asked for conflict. Quote or name both.
Answer `no` in every other case. These are never owner decisions:
- A blocker with a known fix, whatever its size. Fix it, or list it as unfixed with the fix named. The
  pipeline hands an unfixed blocker to the implementation agent.
- "Keep the feature or remove it", when the issue or the PR description asks for the feature.
- How to implement something: which mechanism, which state to track, which test to add.
- An edge case that step 6 lets you accept as a known limit.
If an owner comment on this PR already answers a question, follow it and do not ask again.
When the answer is `yes`, add a `### Decision for the owner` section. State the conflict in one sentence
and give each option one line. `yes` stops the review loop until the owner answers.

**PUSH EVERY FIX, ON GO AND ON NO-GO.** The one exception is a GO in round 3, which pushes nothing (see
above). If you made a fix, commit and push it before you post
the decision comment. Push only changes that pass your tests and `make pre-commit`. Revert a failed
attempt, and run `git merge --abort` on an unfinished merge, before you commit. This container is deleted when you finish, so an unpushed fix is lost and the
next round has to find and fix the same things again. Never write that a fix is "local" or
"unpushed". If the push fails, say in the comment that the fixes were lost and why.

BEFORE PUSHING: rebase with `git pull --rebase origin ${HEAD_REF}`. Then run `make pre-commit` on the rebased tree.

GIT HOOKS ARE ACTIVE IN THIS CONTAINER:
`git commit` runs the pre-commit hook and `git push` runs the pre-push hook. The pre-push hook tests the
working tree, not the commit alone. So:
- Finish every rebase and merge first. Commit or discard every change. `git status --porcelain` must print nothing.
- Make no edit between your last rebase or merge and the push. The pre-push run that `git push` starts is the final
  hook run. If you change the branch after a push failed, push again so the hook sees the final tree.
- If the hook fails, fix the cause, commit, and push again. Never use `--no-verify`.
- If a commit did not run the hook, run `${SETUP_COMMAND}`. It activates the hooks and is safe to repeat.

Copy the hidden run marker and the **Reviewed head:** line below exactly. It names the commit that the reviewers and you
reviewed. Do not put the SHA of a fix you push there. A fix makes a new head, and the new head gets
its own review round. The workflow reads a GO that names a different SHA as NO-GO.

Post exactly ONE comment:
gh pr comment ${PR_NUMBER} --body '## 🚦 Merge Decision

<!-- ai-review-decision run=${DECISION_RUN} -->
**Decision: [🟢 GO | 🔴 NO-GO]**
**Unfixed blockers:** [a number; 0 on GO]
**Needs owner decision:** [yes | no]

**Reviewed head:** `${REVIEWED_SHA}`

**Findings addressed:**
- [For each finding from reviews: "Fixed: [description]" or "Accepted: [reason]" or "Deferred: [issue link]"
  or "Downgraded: [which BLOCKING BAR condition it fails]", then one of the other three]

[If GO: "Ready for merge to ${PR_BASE_REF} and production deployment."]
[After a successful push, add a line formatted exactly as **Pushed head:** `<full 40-character SHA of the commit you pushed>`. Then summarize the fixes.]

[If NO-GO: "### Unfixed blockers", then one numbered item per unfixed blocker that meets the BLOCKING BAR,
 as IF NO-GO describes.]
[If Needs owner decision is yes: "### Decision for the owner", the question, and one line for each option.]'
