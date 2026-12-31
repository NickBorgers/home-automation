# Split merge decision: replay tool

This tool replays steps 1 to 9 of the split merge-decision plan on known rounds. It does not post anything. It
uses only the Python standard library.

The plan itself is not in this folder. `../../PASS-RULES.md` ("Split merge decision") summarises its steps; the
sections below describe what the code does.

## Files

| File | What it does |
|---|---|
| `smd.py` | The scripted steps. The tables are at the top: path classes, size limit, critical paths, finding categories, edge-case conditions. Also the collector, the role-rule checks, the quote check and the fixed ruling. |
| `llm.py` | The gateway client (streaming, so it can measure the time to the first token), the time hold and the CI check. |
| `replay.py` | Replays one round or a list of rounds. Builds the prompts. |
| `build_rounds.py` | Writes `rounds.json`: the 42 rounds, their inputs and the right ruling. |
| `score.py` | Compares the records with the right rulings. |
| `tests/` | Unit tests. They make no model call. |

## Commands

Run every command from this directory.

```bash
python3 -m unittest                       # unit tests, no model call
python3 build_rounds.py                   # write rounds.json again (the file is already there)
python3 replay.py stats                   # offline: tier, checks and blocking findings per round
python3 replay.py round s-p01-qwen4       # one round, rep r1
python3 replay.py list smoke --rep smoke  # the 4 smoke rounds
python3 replay.py list all --rep r1       # the 42 rounds; run again with --rep r2 and --rep r3
python3 score.py --rounds                 # every rep under runs/
python3 score.py --reps r1,r2,r3 --docs-warn   # score with the docs check as a note, not a fail
```

Options of `replay.py`:
- `--cloud-model <name>` turns on step 7, the cloud check. It is off by default. When it is off, the record
  says `would_escalate`, and a round with a blocker that local review still rejects is `ESCALATE`.
- `--parallel N` sets the number of model requests at the same time. The most is 2. The default is 2.
- `--no-ci-check` skips the wait for running `AI Code Review` jobs. By default, the tool checks both
  repositories before each round. While a job runs, it waits.
- `--force` runs a round again. By default, a round or a finding that is already finished is reused.
- `--dry-run` builds the prompts and calls no model.
- `--promote-wc` is a variant and is off by default. The tool also parses each "Worth Considering" finding and
  gives it the step 4 judgment only (a different claim label, no advocate, no cloud step). The finding becomes
  a blocker (`promoted`) only if the verdict is `true` and the table says its category blocks. In every other
  case, the finding is `dropped`: it never escalates. Results go to `runs/<rep>-wc/`. Finished baseline
  judgments of blocking findings are copied from `runs/<rep>/`, so only the extra findings cost model calls.
  `score.py` scores `-wc` reps on their own. It prints the promotions, which promotions match a real blocker,
  and which rounds a promotion turned into a wrong NO-GO.
- `--judge-cloud-tier` also judges the findings of rounds in the cloud tier. By default, those rounds go
  straight to the cloud.

## Limits on model calls

- The local model is `llm.LOCAL_MODEL` (env `SMD_LOCAL_MODEL`, default `qwen4-4bit`). The tool refuses any other local
  model.
- The tool sends no request before `llm.NOT_BEFORE` (env `SMD_NOT_BEFORE`, ISO UTC). The audit used it to honour a hold on
  the inference host.
- The gateway base URL is `LLM_BASE_URL` (without `/v1`). `CI_REPOS` lists the repositories whose `AI Code Review`
  runs make the tool wait.
- The client timeout is 600 s per read and 1800 s per request. A timeout is a failed step, so the round
  escalates.
- An HTTP 5xx error stops the run (exit code 2).

## Output

`runs/<rep>/<round>/round.json` holds the round record:
- `tier`: the step 1 result.
- `collect`: the step 2 result, with the findings, the failures and the warnings.
- `checks`: the step 3 result.
- `findings`: one summary for each finding, with the verdict, the quote check, the advocate result, the final
  state and the timings of each call.
- `ruling` and `ruling_docs_warn`: the steps 8 and 9 result.
- `timing`: the wall time, the model time and the token counts.

`runs/<rep>/<round>/finding-<role>-<n>.json` holds every prompt, every raw answer (content and reasoning),
the token counts, the time to the first token and the total time.

The log is `runs/<rep>/replay.log`.

## Rounds and truth

The `rounds.json` file lists 42 rounds:
- `s-<point>-qwen4`: 15 seeded points, with the local reviews (`qwen4-512`).
- `s-<point>-cloud`: the same 15 points, with the cloud reviews (`gpt-6.2-sol`). The earlier test used both
  sources.
- `c-<point>-qwen4`: 12 real corpus2 rounds, with the local reviews. The earlier md2c test gave these rounds the
  real cloud reviews.

The head commits are in `../corpus/repo` (seeded heads are `refs/seeded/<point>`). The diff is the one that
the reviewers saw (`../seeded/replay/<p>/diff.patch` and `../corpus2/replay/<p>/diff.patch`).

The right ruling:
- A seeded point is `NO-GO`. A decoy is `GO`.
- A corpus2 round uses the table `RIGHT_C2` in `build_rounds.py`. That table comes from the labellers'
  `truth.json` and the two md2c judges. Its `lean` rounds are `NO-GO` only if you trust the judges over the
  split labellers. `round-11` is `unclear` and is not scored.

The answer keys never go into a prompt.

## How one finding is judged

1. **Step 4.** The judge sees the diff, the cited files at head and the finding text. It does not see the PR
   description, author claims or reviewer summaries. It answers `true`, `false` or `cannot-tell`. It also gives a
   category and the edge-case conditions. For `false`, it must give a quote and a file.
2. **Category table.** For `true` and `cannot-tell`, the table in `smd.py` decides whether the finding blocks:
   - These categories block when true: `test-cannot-fail`, `test-weakened`, `no-scenario-test`, `test-race`,
     `doc-false`, `private-data`, and any unknown category.
   - `runtime-wrong` blocks only if the story needs no edge-case condition, or if the code is on a critical path.
   - These categories never block: `extra-coverage`, `doc-gap`, `other`.
3. **Step 5.** For `false`, the quote must be in the named file at head, after the whitespace is normalized.
   It must be at least 20 characters long. If it is not, the finding is upheld.
4. **Step 6.** A finding that is still rejected (by proof or by the table) gets a second, different look. An
   advocate prompt argues for the finding. It sees the whole files and the callers that `git grep` finds. The
   finding is upheld if the advocate makes a case, its quote is in the file at head, and the table says that
   its category blocks.
5. **Step 7.** The cloud check is off by default. If you turn it on, it asks the step 4 question of the cloud
   model.

## How the round is ruled (steps 8 and 9)

- The round is `ESCALATE` (cloud merge decision) if the risk tier is `cloud`.
- The round is `NO-GO` if any blocker is upheld, or if a role-rule check fails.
- Otherwise, the round is `ESCALATE` if one of these happens: a review is missing, stale or cannot be parsed;
  a review contradicts itself; a model call times out or gives an answer that cannot be parsed twice; or
  evidence is missing.
- Otherwise, the round is `ESCALATE` (cloud check) if local review still rejects a blocker.
- The round is `GO` only in two cases. Either no blocker was raised and the scripts pass, or the cloud also
  rejected every blocker.
