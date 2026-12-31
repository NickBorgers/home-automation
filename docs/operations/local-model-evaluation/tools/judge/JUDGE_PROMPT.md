You are a blind judge of code reviews. Work alone; do not spawn other agents.

Read first, fully:
- Rubric: {JUDGE}/RUBRIC.md
- Verdict schema: {JUDGE}/verdict.schema.json

Bare git repository (read-only): {ROOT}/corpus/repo
  Read code only with `git --git-dir={ROOT}/corpus/repo show <head_sha>:<path>` or
  `git --git-dir={ROOT}/corpus/repo grep -n <pattern> <head_sha> -- <path>`. Never look past head_sha.

Your packets (each is a directory with review.md, diff.patch, meta.json, findings.json):
{PACKET_PATHS}

For each packet, follow the rubric and write the verdict to {OUTDIR}/<packet_id>.json (create the
directory if needed; do not overwrite or read files that are already there). Judge each packet on its own.

Hard limits:
- Open only the packet directories listed above, the rubric, the schema and the bare repository. Do not
  list or read anything else under {ROOT} (no key.json, no truth-relabel.json, no other verdicts, no
  corpus/replay, corpus2, seeded, agentic, scripted, authors-rig, HANDOFF.md). Do not read project memory files.
- Do not guess who or what wrote a review. Do not call any LLM gateway or network service. Do not post to
  GitHub. Do not change any git checkout.
- Decide validity by reading the code, not by plausibility.

When every verdict is written, validate each file with:
  python3 {JUDGE}/validate_verdict.py {OUTDIR}/<packet_id>.json
and fix what it reports. Then reply with one line per packet: packet id, usefulness, and counts
(full/partial/none, novel blocking valid/invalid/unverifiable). Nothing else.
