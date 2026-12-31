# Judge rubric: two merge decisions for the same reviews (blind A/B)

Each packet holds one pull request, the five reviewer comments on it, and TWO merge decisions, A and B, written
by different authors for that same input. A merge decision decides for each reviewer finding whether it blocks
under the project's BLOCKING BAR, may fix small kept blockers itself, and rules GO or NO-GO. You are not told who
wrote A or B and must not try to work it out. Either, both or neither may be right. Do not treat one as the
reference.

## Rules

1. Do not guess the author of A or B. Length, style and which side pushed code are not evidence of quality.
2. Read only: your packet directories, this rubric, the two rule files named below, the schema, and the bare
   repository at the packet's `context_sha`. Never open `key.json`, other packets, other verdicts, or any other
   directory of the audit (authors-rig, corpus, corpus2, seeded, agentic, scripted).
3. Code: `git --git-dir=<repo> show <context_sha>:<path>` and `git --git-dir=<repo> grep -n <pat> <context_sha> -- <path>`.
   No git log, no refs, no other commit. `A/before`, `A/after`, `B/before`, `B/after` hold the touched files of a
   side that pushed a fix.
4. Judge against the written rules, not against your own taste: the BLOCKING BAR and RISK PROFILE in
   `../main-bar/BAR.md` (relative to this rubric) (first two sections) and the explicit BLOCKING rules of each reviewer role in
   `../main-bar/ROLE-RULES.md`. Read the code where a finding's facts or its trigger sequence decide
   the call. Claims about production logs cannot be checked; a finding that rests only on them is `unclear`.
5. Write only your verdict files.

## What to produce (verdict-md.schema.json)

`findings`: one entry per distinct finding that ANY reviewer comment lists under "Blocking Issues" (merge
duplicates across reviewers), plus any finding that A or B itself kept or fixed as a blocker. For each:

- `finding`: a few words, with file.
- `bar_says`: `blocking` | `worth_considering` | `unclear`: your own reading of the bar for this finding
  (write the story test that decides it in `bar_reason`: PR-caused? ordinary use? cost? which edge-case clause?
  severe? explicit rule?).
- For each side, `A` and `B`:
  - `action`: `kept` (treated as a blocker, not fixed) | `fixed` (treated as a blocker and fixed in its push) |
    `downgraded` | `accepted_or_deferred` | `not_addressed`.
  - `call`: `correctly_kept` (it treated as blocker a finding the bar blocks) | `correctly_downgraded` |
    `wrongly_downgraded` (the bar blocks it; the side did not) | `wrongly_kept` (the bar does not block it; the
    side kept or fixed it as a blocker) | `unclear`.
  - `reasoning`: `sound` (names the right test or clause and the facts are true in the code) | `thin` (right
    result, generic words) | `rubber_stamp` (no test named, or the same phrase for every finding) |
    `wrong_facts` (a factual claim is false in the code) | `n/a`.

Per side (`side_A`, `side_B`):
- `ruling`: `GO` | `NO-GO` | `none`.
- `ruling_right`: `yes` | `no` | `unclear`. GO is right when no finding that the bar blocks is left unfixed.
  NO-GO is right when one is left. A NO-GO that rests only on findings the bar does not block is wrong.
- `fix`: `as_is` | `small_fixes` | `reject` | `none` (no code pushed). Judge a pushed fix as a maintainer
  would: does it fix what it says, any regression, is a new test meaningful. `fix_note`: one sentence.
- `note`: two sentences at most.

`better`: `A` | `B` | `equal`: which decision applies the bar better overall. `better_reason`: one sentence.
