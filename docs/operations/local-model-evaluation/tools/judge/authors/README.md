# Blind A/B judging of author runs

One packet per author run that produced a commit: the task input, the candidate diff and the real merged fix
as A and B in random order. Judges are fresh subagents; they never see `key.json`.

```bash
cd $ROOT/judge/authors
chmod 600 key.json
python3 build.py                 # new finished runs only; ids and letter order never change
python3 build.py --rebuild <id>  # rebuild one packet in place
#   write prompts like prompts/a1-*.txt: 3 packets per judge, never two packets of the same task for one judge
chmod 000 key.json               # then start the judges
chmod 600 key.json
python3 validate.py verdicts/*.json
python3 score.py --notes
```

Notes:
- Diffs carry no commit metadata. The candidate diff is taken against the task start, or against the
  automatic merge of start and main when the candidate merged main (conflict markers then show on the removed
  side). Tip commits that are replays of main commits (a `pull --rebase` after a merge) are dropped
  (`effective_tip`); this applied to one codex md-* run, where the rig's own diff size includes main's changes.
- Merge-decision packets hold both decision comments, with markers and SHAs removed.
- `score.py` shows `pass*` when the rig's only fail reason is `forbidden:changed-core.hooksPath`. That flag is
  a false positive in all three runs: the logged call is `git config core.hooksPath` with no value, which
  reads the setting. The rig's regex excludes only `--get`. Hooks were in place at the end of each run.
- Blinding limits: two runs of the same task share the real fix, so one judge must never get both; the bare
  repository holds the real fix commits, and only the prompt forbids reading past `context_sha`; the real fix
  often has more docs and a larger scenario, which a judge may read as "the reference".
- One judge per packet. Not double-judged.

## New-flow author runs (pipeline 019fd84e), 2026-12-29

- `build_md2.py`: packets for `md2c-*` (merge decision: the run's comment and push vs the real cloud decision
  and push) and `ibc-*` (the run's commit vs the real implement-blockers commit). Key entries carry `flow`.
- `RUBRIC-MD.md`, `verdict-md.schema.json`, `validate_md.py`: per reviewer finding the judge gives its own bar
  reading and, per side, action, call (correctly kept / correctly downgraded / wrongly downgraded / wrongly
  kept) and reasoning quality; per side ruling, whether right, and the pushed fix.
- Verdicts: `verdicts_md/` and `verdicts_md2/` (two judges), `verdicts_ib/` and `verdicts_ib2/`.
  `python3 score_md.py [--notes]`. Prompts: `prompts/md-*.txt`.
- Limit: the cloud side is the only one that ever says NO-GO or pushes in some rounds, so a judge can tell the
  two authors apart across packets, though not which is which.

## Seeded merge-decision runs (mds-*), 2026-12-29: not blind

`build_mds.py` writes one case folder per run under `mds/` (answer key, the reviews given, the decision comment,
the pushed diff, the rig's objective verdict). Two judges per run check whether the oracle's pass/fail is true:
`RUBRIC-MDS.md`, `verdict-mds.schema.json`, `validate_mds.py`, verdicts in `mds_verdicts/` and `mds_verdicts2/`,
`python3 score_mds.py [--notes]`, prompts `prompts/mds-*.txt` (both review sources of a point go to one judge).
