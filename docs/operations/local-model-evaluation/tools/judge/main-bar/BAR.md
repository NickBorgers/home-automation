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

# Rules outside the bar that say BLOCKING, per reviewer prompt (excerpts with context)

## review-code.md
```
21-- Race conditions
22-- Missing error handling
23-- For a production bug fix, query Loki and InfluxDB for the incident window and find the first wrong event.
24:  Flag as BLOCKING a fix that changes a path the evidence shows did not run or leaves the logged path unguarded.
25-  Treat the PR's account of the cause as a lead, not a fact.
26-
27-
28-${REVIEW_SCOPE}
41-
42-[If no issues: "✅ Approved — {one-sentence summary}" and stop here]
43-
44:### Blocking Issues
45-[Issues that must be fixed before merge. Reference file:line. Skip section if none.]
46-
47-### Worth Considering
48:[Optional. Non-blocking observations, one sentence each. Skip section if nothing worth noting.]
49-
50-### Conclusion
51:[✅ Approved | ⚠️ Needs changes | ❌ Blocking issues]'
```

## review-design.md
```
2-
3-Review like an experienced staff engineer. Be direct and selective.
4-Don't praise the design or list strengths — focus on what you'd actually say in a review.
5:Non-blocking observations are welcome when they steer toward better future decisions, but keep each to one sentence. No justification paragraphs.
6-If the design is sound, keep the review terse — but the two top-line verdicts (Alignment check and Scope check) must still always appear.
7-
8-**CONTEXT:**
9-PR Title: ${PR_TITLE}
25-**YOUR TASK:**
26-1. Read the issue/PR description to understand the problem being solved.
27-2. Examine the code changes (`git diff origin/${PR_BASE_REF}...HEAD`).
28:3. Validate: does the PR solve the stated problem? Gaps between intent and delivery are blocking.
29-4. ALIGNMENT CHECK: Compare the issue's proposed solution against the PR's implementation strategy.
30-   - Quote (verbatim) the issue's proposed algorithm, data sources, or config keys. If the
31-     issue has a "Proposed Solution" / "Algorithm" / "Approach" section, use that. Otherwise
32-     extract the specific sensors, entities, config keys, or decision rules the issue names.
43-     doing Z instead").
44-   - If the issue specifies no algorithm or data sources (e.g., a simple bug report),
45-     note that and mark PASS (N/A) — do not fabricate a quote.
46:   - FAIL is BLOCKING. Do not issue a FAIL for pure style / naming divergence; only for
47-     strategy or data-source divergence. When issuing a FAIL, also list it under
48:     ### Blocking Issues so reviewers scanning that section cannot miss it.
49-5. SCOPE CHECK (did the PR do too MUCH?): Compare the PR title/issue description against
50-   the actual diff.
51-   - Run: `git diff --stat origin/${PR_BASE_REF}...HEAD`
52-   - If the title suggests a narrow fix but the diff introduces new abstractions,
53-     new files, or >300 lines of non-test code beyond what the title implies,
54:     flag as BLOCKING scope creep.
55-   - Count only what differs from the PR base. A file whose content equals `origin/${PR_BASE_REF}`
56-     (`git diff --quiet origin/${PR_BASE_REF} HEAD -- <file>`) is not part of the PR, even when the
57-     three-dot diff lists it.
58-   - Code that an earlier review round or Merge Decision on this PR asked for is not scope
62-   - Note: Scope check catches scope CREEP. Alignment check (step 4) catches scope MISS
63-     (solved adjacent problem).
64-6. PRODUCTION RESILIENCE: For a new external integration, or a path that replaces an existing one:
65:   - Missing retries on a path that replaces a retrying path is BLOCKING.
66-   - Are HTTP timeouts appropriate per operation type? (5-10s for commands, longer for
67-     data transfers. A shared 30s default is usually wrong.)
68:   How a call behaves while its service is down is an edge case under the BLOCKING BAR.
69-7. Evaluate design decisions: could a simpler approach work? Flag a new abstraction or wrapper
70:   type that serves only one call site as BLOCKING over-engineering. A small one-use helper
71-   function is Worth Considering. Step 5's rule about code that an earlier round asked for
72-   applies here too.
73-
74-Reference docs/architecture/ARCHITECTURE.md and docs/reference/SHADOW_STATE.md for context.
91-**Alignment check:** PASS | FAIL — [one-line reason if FAIL]
92-**Scope check:** PASS | FAIL — [one-line reason if FAIL]
93-
94:### Blocking Issues
95-[Issues that must be fixed before merge. Skip section if none.]
96-
97-### Worth Considering
98:[Optional. Non-blocking observations, one sentence each. Skip section if nothing worth noting.]
99-
100-### Conclusion
101:[✅ Approved | ⚠️ Needs changes | ❌ Blocking issues]'
102-
103-Both verdicts must always appear at the top of the comment, even on a clean approval.
104:If both are PASS and there are no Blocking Issues, the Conclusion is ✅ Approved and
105-Worth Considering may be omitted.
```

## review-test.md
```
8-- Workflows: YAML syntax, action refs, permissions
9-- Config: syntax validation
10-
11:ANTI-PATTERNS TO FLAG AS BLOCKING:
12-- Race conditions in test helpers: shared mutable state (slices, maps, counters) accessed
13-  from HTTP handlers or goroutines without mutex protection. grep for 'append(' in test
14-  files and verify synchronization.
15-- assert.Eventually in shared test helpers: should be require.Eventually (assert continues
16-  on failure causing cascading errors, require stops the test cleanly).
17-- Weakened assertions: if the PR relaxes numeric thresholds in assertions (e.g., >= 80% to
18:  >= 50%, <= 1 to <= 2), this is BLOCKING unless the commit message explains why the
19-  original threshold was wrong (not just flaky).
20-- Dead code path testing: if production config/code has removed a feature or code path,
21-  flag NEW tests that exercise the removed path instead of the current production path.
22-- Config-value tests: a new or changed test that copies a value from configs/ into Go and asserts
27-  won't work. Check for existing helpers like waitForProcessing(), waitForServiceCallsToStabilize().
28-
29-Every code change that alters behavior needs a scenario test (see "Scenario Tests First" in
30:AGENTS.md). Flag one without a scenario test as BLOCKING unless the PR description names an allowed
31-exception. The allowed exceptions are config-only changes (values in configs/ only) and changes
32-with no runtime behavior: docs, comments, CI and tooling, or a refactor that existing tests already
33:cover. If the named exception does not fit the diff, flag it as BLOCKING too. Never ask for a test
34-of a config-only change. Test the behavior the PR adds or fixes, including any required first-event
35:replay. Do not ask for extra scenario coverage for an accepted, non-blocking edge case.
36-Reference existing patterns in test/integration/scenario_*_test.go.
37-
38-For a production bug fix that changes code, compare the scenario test with the Loki and InfluxDB timeline.
39:Flag as BLOCKING a test that replays a sequence production did not record or fails to cover the first
40-wrong event. The replay needs the first wrong event and the code path the fix changes. It does not need
41-the rest of the incident. When the test fails without the fix and passes with it on that path, do not ask
42-for more of the recorded sequence.
43-
69-
70-[If no issues: "✅ Approved — {one-sentence summary}" and stop here]
71-
72:### Blocking Issues
73-[Issues that must be fixed before merge. Skip section if none.]
74-
75-### Worth Considering
76:[Optional. Non-blocking observations, one sentence each. Skip section if nothing worth noting.]
77-
78-### Conclusion
79:[✅ Approved | ⚠️ Needs changes | ❌ Blocking issues]'
```

## review-concurrency.md
```
12-- Goroutine leaks (missing context cancellation)
13-- Channel deadlocks
14-An ordering problem is different. It needs one event inside a short window around another, a restart
15:or a slow call, so it is an edge case under the BLOCKING BAR.
16-
17-ALSO CHECK TEST CODE (test helpers have real race conditions caught by -race):
18-- Mock servers with shared mutable state (slices, maps) appended from HTTP handlers.
19-- Test helpers with counters/accumulators accessed from goroutines without sync.
39-
40-[If no issues: "✅ Approved — {one-sentence summary}" and stop here]
41-
42:### Blocking Issues
43-[Race conditions, missing locks, etc. Reference file:line. Skip section if none.]
44-
45-### Worth Considering
46:[Optional. Non-blocking observations, one sentence each. Skip section if nothing worth noting.]
47-
48-### Conclusion
49:[✅ Approved | ⚠️ Needs changes | ❌ Blocking issues]'
```

## review-docs.md
```
9-
10-Run `git diff origin/${PR_BASE_REF}...HEAD` to see changes.
11-
12:Only check docs relevant to the actual code changes:
13:- Plugin changes → VISUAL_ARCHITECTURE.md, ARCHITECTURE.md, docs/flows/
14:- New Subscribe() → State Variable Dependency Graph
15:- Concurrency fix → CONCURRENCY_LESSONS.md
16:- Workflow changes (.github/workflows/*.yml) → the pipeline document named in REPOSITORY RULES
17-
18-If Mermaid edits needed: run `make validate-mermaid` after editing.
19-
20:A doc finding is BLOCKING when a doc in the list above says something false about what this PR
21-changes, or lacks an update that the list above maps to this change. An edge case or exception that a correct doc
22-does not mention, and wording that could be more exact, are Worth Considering.
23-
24-
38-
39-[If no updates needed: "✅ Approved — {one-sentence summary}" and stop here]
40-
41:### Blocking Issues
42-[Docs that MUST be updated before merge. Describe exact changes needed. Skip section if none.]
43-
44-### Worth Considering
45:[Optional. Non-blocking observations, one sentence each. Skip section if nothing worth noting.]
46-
47-### Conclusion
48:[✅ Approved | ⚠️ Needs changes | ❌ Blocking issues]'
```
