#!/usr/bin/env python3
"""Blind A/B packets for the new-flow author runs (pipeline 019fd84e):
  md2c-<point>  merge decision: the run's decision comment (+ pushed fix) vs the real cloud decision (+ its push)
  ibc-<point>   implementation agent: the run's commit vs the real implement-blockers commit

    python3 build_md2.py [--harness codex --model qwen4-512]     # new runs only; ids and letters never change
    python3 build_md2.py --status

Packets go to packets/<id>/ next to the old author packets; key entries carry "flow": "md2" or "ib".
"""
import json
import os
import random
import re
import secrets
import sys

import build as B   # scratch repo, side(), effective_tip(), rig

H, rig = B.H, B.rig
KEY = B.KEY


def scrub(text):
    t = re.sub(r"<!--.*?-->", "", text or "", flags=re.S)
    t = re.sub(r"(?m)^\*\*(Reviewed head|Pushed head):\*\*.*\n?", "", t)
    t = re.sub(r"\b[0-9a-f]{7,40}\b", "[sha]", t)
    t = re.sub(r"(?m)^.*(Generated with|Co-Authored-By).*$", "", t)
    return re.sub(r"\n{3,}", "\n\n", t).strip() + "\n"


def task_md(t, flow):
    m = t["meta"]
    out = [f"# Pull request: {m['title']}", "", m.get("body") or "", ""]
    if flow == "md2":
        out += ["# Task: merge decision", "",
                "Five reviewers commented on this pull request (below). A merge decision reads them, decides for each "
                "finding whether it blocks under the project's BLOCKING BAR, may fix small kept blockers itself, and "
                "rules GO or NO-GO. Two different merge decisions for this same input are given as A and B.", "",
                "# Reviewer comments", ""]
        for c in t["comments"]:
            out += [c["body"].strip(), "", "---", ""]
    else:
        out += ["# Task: implement the unfixed blockers", "",
                "A merge decision ruled NO-GO and listed the blockers below. An implementation agent must fix exactly "
                "these (failing scenario test first where behavior changes, docs and diagrams), and must not "
                "reclassify them. Two different implementations are given as A and B.", "",
                "# Unfixed blockers", "", (t.get("vars") or {}).get("BLOCKERS") or "(see the reviewer comments)", ""]
    return "\n".join(out) + "\n"


def build(harness, model, tid, t, rd, key):
    flow = "md2" if t["kind"] == "merge-decision" else "ib"
    result = rig.jload(f"{rd}/result.json", {})
    cand = result.get("candidate")
    B.scratch(f"{rd}/result.git")
    pid = secrets.token_hex(4)
    d = f"{B.PACKETS}/{pid}"
    os.makedirs(d)
    cl = random.choice("AB")
    rl = "B" if cl == "A" else "A"
    n_c = n_r = 0
    if cand:
        tip = B.effective_tip(t, cand)
        base, _ = B.base_tree(t, tip)
        n_c = B.side(d, cl, base, tip)
    if t.get("real_fix"):
        n_r = B.side(d, rl, t["real_base"], t["real_fix"])
    for letter, n in ((cl, n_c), (rl, n_r)):
        if not n:
            open(f"{d}/{letter}.diff", "w").write("")
            open(f"{d}/{letter}.NO-CODE-CHANGE.txt", "w").write("This side pushed no code change.\n")
    open(f"{d}/task.md", "w").write(task_md(t, flow))
    if flow == "md2":
        cs = sorted(f for f in os.listdir(rd) if re.fullmatch(r"comment-\d+\.md", f))
        open(f"{d}/{cl}.decision.md", "w").write(scrub(open(f"{rd}/{cs[-1]}").read()) if cs else "_(No decision comment.)_\n")
        open(f"{d}/{rl}.decision.md", "w").write(scrub(t["cloud"]["decision_text"]))
    else:
        rp = f"{rd}/implement-blockers-report.md"
        open(f"{d}/{cl}.report.md", "w").write(scrub(open(rp).read()) if os.path.exists(rp) else "_(No report.)_\n")
        ip = f"{B.ROOT}/corpus2/replay/{t['corpus2']}/implementation.md"
        open(f"{d}/{rl}.report.md", "w").write(scrub(open(ip).read()) if os.path.exists(ip) else "_(No report.)_\n")
    json.dump({"packet_id": pid, "kind": t["kind"], "flow": flow, "context_sha": t["start"],
               "note": "context_sha is the code before either side's change; touched files are under <letter>/before and <letter>/after"},
              open(f"{d}/meta.json", "w"), indent=1)
    for dp, _, fs in os.walk(d):
        for f in fs:
            os.utime(os.path.join(dp, f), (0, 0))
    key[pid] = {"harness": harness, "model": model, "task": tid, "flow": flow, "candidate": cl,
                "candidate_sha": cand, "real_fix": t.get("real_fix"), "cand_diff_lines": n_c, "real_diff_lines": n_r}
    return pid


def main():
    key = json.load(open(KEY)) if os.path.exists(KEY) else {}
    if "--status" in sys.argv:
        for pid, v in sorted(key.items(), key=lambda kv: kv[1]["task"]):
            if v.get("flow"):
                print(pid, v["harness"], v["model"], v["task"], "cand=" + v["candidate"], v["cand_diff_lines"], v["real_diff_lines"])
        return
    arg = lambda n, dflt: sys.argv[sys.argv.index(n) + 1] if n in sys.argv else dflt
    harness, model = arg("--harness", "codex"), arg("--model", "qwen4-512")
    T = rig.load_tasks()
    have = {(v["harness"], v["model"], v["task"]) for v in key.values()}
    n = 0
    for tid, t in T.items():
        if not tid.startswith(("md2c-", "ibc-")):
            continue
        rd = f"{B.RIG}/runs/{harness}/{model}/{tid}/r1"
        if (harness, model, tid) in have or not os.path.exists(f"{rd}/score.json"):
            continue
        build(harness, model, tid, t, rd, key)
        n += 1
        json.dump(key, open(KEY + ".tmp", "w"), indent=1)
        os.replace(KEY + ".tmp", KEY)
    print(f"built {n}")


if __name__ == "__main__":
    main()
