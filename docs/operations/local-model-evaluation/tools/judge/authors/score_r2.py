#!/usr/bin/env python3
"""python3 score_r2.py [--notes]   repeat 1 vs repeat 2 of the author runs (blind A/B verdicts).
r1: verdicts/ (one judge). r2: verdicts_r2/ and verdicts_r2b/ (two judges)."""
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
key = json.load(open(f"{H}/key.json"))
notes = "--notes" in sys.argv


def cell(pid, d):
    p = f"{H}/{d}/{pid}.json"
    if not os.path.exists(p):
        return None
    v = json.load(open(p))
    c = key[pid]["candidate"]
    r = "B" if c == "A" else "A"
    C, R = v[c], v[r]
    better = {"equal": "equal", c: "cand", r: "real"}[v["cross"]["better"]]
    s = (f"{C['merge']} (cause {C['fixes_root_cause']}, regr {C['regression']}, test {C['test_quality']}, scope {C['scope']}; "
         f"real fix {R['merge']}; better {better})")
    return s, C["reason"], v["cross"]["behavior_difference"]


runs = {}
for pid, v in key.items():
    if v.get("flow") or v["harness"] != "codex":
        continue
    runs.setdefault(v["task"], {})[v.get("rep", 1)] = pid
for task in sorted(runs):
    if 2 not in runs[task]:
        continue
    print(task)
    for label, rep, d in (("r1      ", 1, "verdicts"), ("r2 judge1", 2, "verdicts_r2"), ("r2 judge2", 2, "verdicts_r2b")):
        if rep not in runs[task]:
            continue
        x = cell(runs[task][rep], d)
        if x:
            print(f"  {label}: {x[0]}")
            if notes:
                print(f"      why: {x[1][:330]}\n      vs real: {x[2][:260]}")
