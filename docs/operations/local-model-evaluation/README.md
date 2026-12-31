# Local LLMs in an agentic code-review pipeline: how we tested them

This folder holds what you need to repeat our evaluation of local LLMs on your own pipeline and hardware:
the test cases, the commands, the pass rules, the results and the scripts. We ran it from 2026-12-25 to
2026-12-31 on the AI review pipeline of this repository. The pipeline runs CI agents (Codex CLI) in GitHub
Actions. Five specialist reviewers, a merge decision and several author agents work on each pull request.

> **Answer keys are in this folder.** `tools/seeded/key.json` says which detection points are real defects
> and which are decoys. `tools/judge/gate/key.json` maps gate packets to the model that wrote them. A
> reviewer or judge that reads a key is no longer blind. Blinding in our runs was enforced this way, and no
> more strongly:
> - Packets have random ids, file times set to the epoch, and model or tool names scrubbed from the text.
> - Key files were set to mode `000` while judges ran, then back to `600` for scoring.
> - Each judge prompt names the only files the judge may open and forbids the keys, the run folders and
>   any commit after the reviewed head.
> - The orchestrating agent knew the keys and never judged.
>
> Judges ran as the same OS user, so nothing stronger stopped them. Nobody audited whether they kept to the
> read limits.

## What we did and what we learned

**Goal.** Move paid cloud-model tokens of the CI agents to models on one local Apple-silicon workstation with
large unified memory. The host serves one model at a time, with 4 (later 8) parallel request slots. The
quality must stay close to the cloud models, `gpt-6.2-sol` and `gpt-6.1-terra`.

**Method.**
1. We replayed each CI agent offline: the same container image, the same prompts pinned to one pipeline
   commit, and the same Codex CLI. A stub `gh` serves the PR and records what the agent posts. A logging
   proxy records every model request.
2. We ran each agent on fixed test sets:
   - 15 seeded points (11 injected defects and 4 decoys), to measure detection.
   - 12 real review rounds, to measure restraint on real PRs.
   - Author tasks (fix an issue, fix a failing test, resolve conflicts) and merge-decision cases.
3. Fresh agents judged every output blind against a written rubric. Two judges judged most packets.
4. Later we cut the reviewer test to a 19-cell "gate", about 2 hours of host time per model, so the host
   is not held for a day.

**Headline results.** Numbers and their sources are in [RESULTS-SUMMARY.md](RESULTS-SUMMARY.md).

| Activity | Result | Status |
|---|---|---|
| 5 specialist reviewers | `qwen4-4bit` blocked 11/11 seeded defects and 0/4 decoys, the same as the cloud. It over-blocked much less (0.07 vs 0.73 per point). On real rounds it found the cloud's valid blockers but did not block them: of 9 it blocked 0, found 5 and missed 4. Reviews take minutes instead of under a minute. | Switched to local |
| Merge decision | The local decider ruled right in 9-10 of 12 real rounds, the same as or better than the cloud (9/12). But it downgraded two real blockers in one round, which made a wrong GO. | Kept on cloud |
| resolve-issue | Oracle passed 8/8. Blind A/B against the real merged fix: no reject. | Ready, small sample |
| fix-test-failures, conflict resolvers | Passed on 2 tasks each, in two repeats. | Ready, low value |
| implement-blockers | 1 PR, 2 rounds. The cloud was better in one round and equal in the other. | Not enough evidence |

**What failed.**
- **The first harness shape.** A scripted reviewer with no harness and a verifier pass blocked 7/11 seeded
  defects. The verifier downgraded real defects. The agentic Codex shape blocked 11/11.
- **Several models.**
  - `qwen3-coder-next` and an early `qwen3.8-flash-next` run posted few reviews (9/39 and 6/39). The
    gateway then had tool-call bugs, and the prompts were old. A later `qwen3.8-flash-next` run did well.
  - `mistral-5-nano` lost 15 of 75 cells and over-blocked.
  - `deepseek-v4.1-flash-1214` timed out in 9 of 10 pilot cells, even at 3x the time limits.
- **Our first corpus.** After the pipeline's blocking bar changed, only 6 of its 21 "confirmed blockers"
  still blocked. We built new sets.
- **Two process mistakes.** Two models ran on the host at once, which spoiled the timing data of that
  window. A restarted queue ran 19 cells twice.

**What we changed.**
- We added seeded points (detection) and real rounds reviewed under the current bar (restraint).
- We switched the reviewers only, behind a repository variable, with fallback to the cloud before the agent
  starts.
- We built a short gate for later models.
- We designed a split merge decision (narrow per-finding local judgments, scripted rule checks, a fixed
  ruling, cloud on escalation). Its replay is partial: see RESULTS-SUMMARY.md.

**The main open risk.** Local reviewers find rule-based problems but do not block them: a missing scenario
test, a test that cannot fail, stale docs. On 6 hard real cells the cloud blocked 5. No local model
blocked more than 2. A different local model did not close this gap.

## The method on one page

1. **Pin the pipeline.** Copy the prompts, the workflow and the agent scripts of one commit
   (`tools/agentic/bin/snapshot-pipeline.sh <commit>`). Every model of one comparison uses the same
   snapshot.
2. **Build the inputs.** Use a bare clone of the repository that holds every head SHA. Add:
   - seeded heads as `refs/seeded/<id>`;
   - one folder per replay point with `meta.json`, `diff.patch` and, for scoring only, `truth.json`.
   See [TEST-CASES.md](TEST-CASES.md).
3. **Replay.** `tools/agentic/rig.py` runs one reviewer role on one point in the CI image, offline. The
   working copy holds only the reviewed head and the base: no later commit, no `.env`. Cloud runs use the
   CI Codex config unchanged. Local runs add the local settings. One model at a time on the host.
4. **Package blind.** `tools/judge/build_packets.py` writes one packet per (source, point). It has random
   ids and scrubbed names, and the key is kept apart.
5. **Judge.** Fresh agents follow `tools/judge/RUBRIC2.md`, read the code at the reviewed head, and write
   JSON verdicts. The validator checks each verdict.
6. **Score.** `tools/judge/score2.py` (full sets) or `tools/judge/score_gate.py` (gate) joins the verdicts
   with the key.
7. **Decide** with the rules in [PASS-RULES.md](PASS-RULES.md).

## Order to run for a new model

1. Smoke test: one seeded cell on the new model (`rig.py run`). Check that a review was posted and that
   no request failed.
2. Prepare or reuse the [gate baseline packets](COMMANDS.md#prepare-the-gate-baselines) for both sets.
   Keep the baseline packets and their key for later candidates on the same inputs.
3. The gate: `tools/gate/gate.sh <model>`. It runs 19 cells with CI priority, in about 2 hours.
4. Build the gate packets, judge them blind, and score them against the baselines.
5. Only if the gate shows a gain: run the candidate on the full seeded set (75 cells) and the real
   rounds (59 cells). Use two judges.
6. For author roles: the author rig tasks, then the blind A/B judging. For the merge decision: the
   md2c/mds cases or the split merge-decision replay.

Commands, run times and pitfalls are in [COMMANDS.md](COMMANDS.md).

## Files

| File | What it holds |
|---|---|
| [TEST-CASES.md](TEST-CASES.md) | Every test set: what each case is, why it is there, how it was built |
| [COMMANDS.md](COMMANDS.md) | Setup, exact commands per stage, options, run times, pitfalls |
| [PASS-RULES.md](PASS-RULES.md) | Rubric summary, counting rules, the gate, noise, repeats, blinding, the merge-decision bar, shadow mode |
| [RESULTS-SUMMARY.md](RESULTS-SUMMARY.md) | Headline tables per activity and per model, with source files |
| `tools/` | Copies of the scripts, rubrics, schemas, judge prompt and keys. Its layout mirrors the audit folder |

## What is included and what is not

Included:
- the rigs, the gate runner, the queue script, the judge builders, the validators and the scorers;
- the split merge-decision replay with its 57 unit tests;
- the rubrics, schemas and judge prompt template;
- the seeded answer key, with each injection described as a mechanism.

Changes against the originals are listed in [COMMANDS.md](COMMANDS.md#changes-in-the-copies).

Not included, and why:
- **The 12 real rounds.** Their diffs, review texts and labels are not here. The real reviews cite
  production evidence. TEST-CASES.md describes each round as a
  mechanism and gives the file formats, so you can build an equal set from your own PRs.
- **Seeded inputs.** The seeded heads, diffs and `truth.json` files are not here. The PR texts and the
  original review comments in them hold deployment details. The key and the injection descriptions are
  here, so the points can be rebuilt on the public commits.
- **Run outputs.** Transcripts, request logs, packets and verdicts are not here. They quote real reviews and
  are large.
- **Author-rig inputs** (issue texts, CI logs, real fixes): their formats are documented instead.
- **Pipeline snapshots.** The prompts are public files of this repository. Rebuild them with
  `snapshot-pipeline.sh`.
- **Gateway and host configuration.** Set `LLM_BASE_URL` to your own OpenAI-compatible gateway.

Not measured or not verified (details in RESULTS-SUMMARY.md):
- The new `combined-review` reviewer (small PRs) was never judged on a local model. 7 of 15 cells ran.
- The split merge-decision replay is partial: 27 of 42 rounds, one repeat.
- Reviewer cells ran once each. Repeats 2 and 3 were deferred.
- Inference-server cache settings, the server version and the gateway's context size per slot were not
  verified.
- The cost of power and hardware for the local host was not measured.
