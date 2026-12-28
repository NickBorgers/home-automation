=== BLOCKING BAR (the same text is in every review prompt, merge-decision.md and implement-blockers.md) ===
The question is whether this PR is right to merge. Find the few things that make it wrong. Do not
list everything that could go wrong. Most PRs have no blocker.

A finding is BLOCKING only when you can write its story, and the story is true:
  "<Who or what> does <steps>. Then <wrong result>. It stays wrong until <what ends it>."
Write the story in the finding. It must pass all three tests:
1. The PR causes it. The story goes wrong on this branch and not on the base branch, or it is in
   behavior the PR adds. A problem that the base branch already has is Worth Considering, unless the
   issue or the PR description says that this PR fixes that problem.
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
COUNT THE CONDITIONS before you write "ordinary use". List each thing that the story needs beyond normal
operation. The event that the PR exists to handle does not count. If the list is empty, the story is
ordinary use. One condition makes it an edge case, in every round.
"Each step can happen on a normal day" is not enough: the story needs all of its steps together.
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

Two kinds of finding block only in the cases named here. If such a finding hides a wrong runtime behavior,
report that behavior and judge it by the three tests above.
- Scenario coverage blocks only when (a) the PR changes runtime behavior and no scenario test exercises the
  changed path at all, (b) an existing assertion was weakened or deleted to make tests pass, or (c) a new
  test cannot fail for the bug it claims to cover, for example because it injects the value under test.
  One more variant, ordering, boundary or negative case is Worth Considering.
- Documentation blocks only when a doc that the PR changed or was required to update says something false
  about the behavior this PR changes, and an operator who follows it would take a wrong action or write
  a wrong config. An omission, an incomplete diagram, imprecise wording or a hypothetical contributor
  workflow is Worth Considering.

Everything else is Worth Considering, however true it is: one sentence each, worst first. For a
shadow or log_only feature, a wrong value that a later decision or the soak conclusion reads is a cost.

Keep severity stable. Do not raise a finding to BLOCKING when an earlier round listed it as Worth
Considering, or a Merge Decision accepted, downgraded or deferred it, unless the code that the
finding is about changed. In round 1, a finding that passes this bar inside the REVIEW SCOPE is BLOCKING
even if an earlier review missed it. Outside the REVIEW SCOPE, follow the scope block: open an issue.

LATER ROUNDS. The REVIEW SCOPE names the round. In round 2 or later, a finding is BLOCKING only when it
passes this bar and is one of these two:
1. CARRIED OVER: the previous Merge Decision kept this blocker, and its story still goes wrong. A new story
   about the fix is not the old blocker.
2. REGRESSION: a change after the last reviewed commit broke ordinary use. That use worked on the last
   reviewed commit, or it works on the base branch. Name which one.
Everything else that a later round finds is Worth Considering, also when it is true and new. This limit
also covers severe edge cases and every rule in this prompt that says BLOCKING.

One mistake is one finding: list every call site that has it. Ask for the smallest fix for a blocker.
For a non-blocking edge case, at most document the limit in one sentence: not a new mechanism,
not new stored state and not an extra scenario test.
=== END BLOCKING BAR ===
