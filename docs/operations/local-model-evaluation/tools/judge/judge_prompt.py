#!/usr/bin/env python3
"""Print the prompt for one blind judge subagent.

    python3 judge_prompt.py [--out verdicts2] <packet_id> [<packet_id> ...]
    python3 judge_prompt.py --batches 4        # split all pending packets into batches of 4, one prompt each

Batches never put two packets of the same PR together (reads key.json for that; the prompt shows ids only).
Give the printed text, and nothing else, to a fresh general-purpose subagent.
"""
import argparse
import json
import os
import random

J = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(J)


def prompt(ids, out):
    t = open(f"{J}/JUDGE_PROMPT.md").read()
    rub = {json.load(open(f"{J}/packets/{i}/meta.json")).get("rubric", 1) for i in ids}
    assert len(rub) == 1, "do not mix packets of rubric 1 and rubric 2 in one prompt"
    if rub == {2}:
        t = t.replace("RUBRIC.md", "RUBRIC2.md").replace("verdict.schema.json", "verdict2.schema.json").replace(
            "- Verdict schema:", "- Role rules: {JUDGE}/main-bar/ROLE-RULES.md\n- Verdict schema:").replace(
            "novel blocking valid/invalid/unverifiable", "blocking findings valid_block/over_block/invalid/unverifiable").replace(
            "the rubric, the schema and the bare repository", "the rubric, the role rules, the schema and the bare repository")
    paths = "\n".join(f"- {J}/packets/{i}" for i in ids)
    repos = {json.load(open(f"{J}/packets/{i}/meta.json")).get("repo", f"{ROOT}/corpus/repo") for i in ids}
    assert len(repos) == 1, "packets of one prompt must share a repository"
    t = t.replace("{ROOT}/corpus/repo", repos.pop())
    return (t.replace("{PACKET_PATHS}", paths).replace("{OUTDIR}", f"{J}/{out}").replace("{JUDGE}", J)
            .replace("{ROOT}", ROOT))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("ids", nargs="*")
    ap.add_argument("--out", default="verdicts")
    ap.add_argument("--batches", type=int, default=0)
    ap.add_argument("--corpus", default="c1")
    ap.add_argument("--sources", default="")
    a = ap.parse_args()
    if a.batches:
        key = json.load(open(f"{J}/key.json"))
        pend = [p for p in key if not key[p].get("alias_of") and not os.path.exists(f"{J}/{a.out}/{p}.json")
                and key[p].get("corpus", "c1") == a.corpus and (not a.sources or key[p]["source"] in a.sources.split(","))]
        random.shuffle(pend)
        # never two packets of the same PR in one batch (seeded points can share a base PR; r1/r2 of one PR too)
        grp = lambda p: json.load(open(f"{J}/packets/{p}/meta.json")).get("pr")
        batches = []
        for p in pend:
            for b in batches:
                if len(b) < a.batches and grp(p) not in {grp(q) for q in b}:
                    b.append(p)
                    break
            else:
                batches.append([p])
        for i, b in enumerate(batches):
            print(f"===== JUDGE {i + 1}: {' '.join(b)} =====\n{prompt(b, a.out)}\n")
    else:
        print(prompt(a.ids, a.out))


if __name__ == "__main__":
    main()
