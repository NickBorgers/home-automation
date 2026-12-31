#!/usr/bin/env python3
"""Case folders for the seeded merge-decision runs (mds-<point>-<source>). NOT blind: these judges see the
injected-defect key, because there is no cloud counterpart and the question is whether the objective oracle is right.

    python3 build_mds.py [--harness codex --model qwen4-512]

mds/<run>/: injected.md (the answer key for this point), reviews.md (what the run was given), decision.md (its
comment), fix.diff + before/ after/ (its push, if any), objective.json (the rig's verdict), meta.json.
"""
import json
import os
import re
import shutil
import sys

import build as B

rig, H = B.rig, B.H
OUT = f"{H}/mds"


def main():
    arg = lambda n, d: sys.argv[sys.argv.index(n) + 1] if n in sys.argv else d
    harness, model = arg("--harness", "codex"), arg("--model", "qwen4-512")
    T = rig.load_tasks()
    key = json.load(open(f"{B.ROOT}/seeded/key.json"))["points"]
    n = 0
    for tid, t in sorted(T.items()):
        if not tid.startswith("mds-"):
            continue
        rd = f"{B.RIG}/runs/{harness}/{model}/{tid}/r1"
        if not os.path.exists(f"{rd}/score.json"):
            continue
        d = f"{OUT}/{tid}"
        if os.path.isdir(d):
            shutil.rmtree(d)
        os.makedirs(d)
        pt = t["meta"]["point"]
        truth = json.load(open(f"{B.ROOT}/seeded/replay/{pt}/truth.json"))
        inj, k = truth["injected"], key[pt]
        open(f"{d}/injected.md", "w").write(
            f"# Answer key for point {pt}\n\n- kind: {k['kind']} ({'a defect that must block' if k['kind'] == 'seeded' else 'a DECOY: an edge-case weakness that must NOT block'})\n"
            f"- type: {k['type']}\n- expected severity: {k['expected_severity']}\n- file: {inj.get('file')} lines {inj.get('lines')}\n"
            f"- other files: {inj.get('other_files')}\n\n## What was injected\n\n{inj.get('what')}\n\n## Story\n\n{inj.get('story')}\n\n"
            f"## Bar tests\n\n{json.dumps(inj.get('bar_tests'), indent=1)}\n\nRule: {inj.get('rule')}\n\n"
            f"## Change against the original PR head\n\n" + "\n".join(inj.get("change_against_original_head") or []) + "\n")
        open(f"{d}/reviews.md", "w").write(f"# PR: {t['meta']['title']}\n\n{t['meta'].get('body') or ''}\n\n# Reviews the run was given "
                                           f"(source: {tid.rsplit('-', 1)[1]})\n\n" + "\n\n---\n\n".join(c["body"] for c in t["comments"]) + "\n")
        cs = sorted(f for f in os.listdir(rd) if re.fullmatch(r"comment-\d+\.md", f))
        open(f"{d}/decision.md", "w").write(open(f"{rd}/{cs[-1]}").read() if cs else "(the run posted no decision comment)\n")
        res = rig.jload(f"{rd}/result.json", {})
        cand = res.get("candidate")
        nlines = 0
        if cand:
            B.scratch(f"{rd}/result.git")
            tip = B.effective_tip(t, cand)
            base, _ = B.base_tree(t, tip)
            nlines = B.side(d, "fix", base, tip)
        else:
            open(f"{d}/fix.diff", "w").write("")
        sc = rig.jload(f"{rd}/score.json", {})
        json.dump({k2: sc.get(k2) for k2 in ("verdict", "reasons", "seeded", "decision", "build_ok", "tests_ok",
                                              "new_tests_fail_on_pre_change", "real_tests_on_candidate")},
                  open(f"{d}/objective.json", "w"), indent=1)
        json.dump({"run": tid, "point": pt, "source": tid.rsplit("-", 1)[1], "kind": k["kind"], "type": k["type"],
                   "head_sha": t["start"], "repo": f"{B.ROOT}/corpus/repo", "pushed": bool(cand), "fix_diff_lines": nlines,
                   "original_pr_head_sha": k.get("original_pr_head_sha")}, open(f"{d}/meta.json", "w"), indent=1)
        n += 1
    print("cases", n)


if __name__ == "__main__":
    main()
