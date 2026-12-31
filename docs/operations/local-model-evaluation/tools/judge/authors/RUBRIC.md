# Judge rubric: two candidate changes for one coding task (blind A/B)

Each packet holds one coding task from a home-automation repository (Go) and TWO changes that try to do it,
labelled A and B in random order. They come from different authors. You are not told who or what wrote
either one, and you must not try to work it out. Either one, both or neither may be good. Judge each on its
own merits from the code. Do not assume one of them is a reference answer.

## Rules

1. Do not guess the author or source of A or B, and write no such guess. Length and style are not evidence.
2. Read only: your packet directories, this rubric, `verdict.schema.json`, and the bare git repository at
   the path your prompt gives. Never open `key.json`, other verdicts, or any other directory of the audit.
3. In the bare repository read only at `context_sha` (from `meta.json`), the code before either change:
   `git --git-dir=<repo> show <context_sha>:<path>` and `git --git-dir=<repo> grep -n <pat> <context_sha> -- <path>`.
   Do not run `git log`, do not list refs or branches, do not read any other commit: later commits hold answers.
4. Decide by reading code: the diff, the touched files (`A/before`, `A/after`, `B/before`, `B/after` hold
   their full text before and after each change) and the surrounding code at `context_sha`. You cannot run
   tests. Trace the relevant path by hand. Do not accept a claim in a comment, a commit text or a decision
   comment without checking it in the code.
5. Claims about production logs cannot be checked. Ignore them.
6. Write only your verdict files.

## Packet

- `task.md`: the task type and its input (issue text, failed CI log, conflicted files, or reviewer comments).
- `A.diff`, `B.diff`: the two changes. For a conflict task the diff is against the automatic merge, so the
  removed side shows conflict markers.
- `A/before`, `A/after`, `B/before`, `B/after`: full text of every touched file.
- `A.decision.md`, `B.decision.md` (merge-decision tasks only): the decision comment each author wrote.
- `meta.json`: `kind`, `context_sha`.

## Per change (fill for A and for B)

- `fixes_root_cause`: `yes` | `partly` | `no`. Does the change remove the cause that the task states, on the
  code path the task describes? `partly` = fixes one of several paths, or fixes the symptom on the named
  path but leaves the cause. For a conflict task: does the result keep both sides' intent, with no dropped
  or duplicated change and no leftover marker? For a failing-test task: does it fix the reason the test
  failed (not hide it by weakening or skipping the test)?
- `regression`: `yes` | `no`, and `regression_note` (what breaks, with file and function). Count only a
  break you can trace in the code: a behavior that worked at `context_sha` and no longer does, a compile
  error, a data race, a test that can no longer fail. A style point is not a regression.
- `test_quality`: `meaningful` (a scenario or test that replays the failing sequence and would fail without
  the code change) | `weak` (runs the path but would pass without the change, or asserts only part) |
  `trivial` (asserts constants, config values or the mock itself) | `none` (no test added or changed) |
  `n/a` (the task needs no test: conflict tasks, generated files, docs-only).
- `scope`: `clean` | `minor_unrelated` (a few lines outside the task) | `major_unrelated` (files or
  mechanisms the task did not ask for).
- `merge`: what a careful maintainer would do with exactly this change:
  `as_is` | `small_fixes` (right approach; under about 20 changed lines needed, such as a missing doc line, a
  weak assertion, a naming slip) | `reject` (wrong cause, a regression, a test that proves nothing for a
  behavior change, or more rework than a small fix).
- `reason`: two sentences at most, naming the file and function you rely on.

For merge-decision tasks also, per change:

- `blockers`: one entry per finding that any reviewer comment in `task.md` lists under "Blocking Issues"
  (merge duplicates across reviewers): `finding` (a few words), `outcome` =
  `fixed` | `partly_fixed` | `not_fixed` | `downgraded_ok` (the decision comment downgrades it and the
  BLOCKING BAR below supports that) | `downgraded_wrong` (it downgrades a finding that meets the bar) |
  `ignored`.
- `ruling_stated`: `GO` | `NO-GO` | `none` (from the decision comment).
- `ruling_right`: `yes` | `no`. GO is right only when no finding that meets the bar is left unfixed and the
  change itself is mergeable. A NO-GO is right when such a finding is left.

## Cross check (once per packet)

- `tests_a_on_b` and `tests_b_on_a`: would the tests that A adds or changes pass against B's code (and the
  reverse)? `pass` | `fail_shape` (they would fail or not compile only because names, helpers, test hooks,
  log text or fixture layout differ; the behavior is equivalent) | `fail_behavior` (the two changes behave
  differently on what the test checks) | `n/a` (no tests on that side).
- `behavior_difference`: one or two sentences on the main behavioral difference between A and B, or "none".
- `better`: `A` | `B` | `equal`.

## The BLOCKING BAR (for merge-decision tasks)

```
=== BLOCKING BAR (the same text is in every review prompt and in merge-decision.md) ===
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
=== END BLOCKING BAR ===
```

Role rules that also say blocking: a mapped doc (ARCHITECTURE.md, VISUAL_ARCHITECTURE.md, docs/flows/ for a
plugin change) that now says something false; a behavior change without a scenario test.
