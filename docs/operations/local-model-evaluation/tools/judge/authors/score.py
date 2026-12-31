#!/usr/bin/env python3
"""Join author A/B verdicts with key.json and the rig's objective score.json.

    python3 score.py           # per-run table, totals per harness, real-fix control
    python3 score.py --notes   # also the judges' reasons
"""
import collections
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(H))
RIG = f"{ROOT}/authors-rig"
key = json.load(open(f"{H}/key.json"))
notes = "--notes" in sys.argv
rows, tot, ctrl = [], collections.defaultdict(collections.Counter), collections.Counter()
runs = {}
for harness in sorted(os.listdir(f"{RIG}/runs")):
    if harness == "control":
        continue
    for model in sorted(os.listdir(f"{RIG}/runs/{harness}")):
        for task in sorted(os.listdir(f"{RIG}/runs/{harness}/{model}")):
            p = f"{RIG}/runs/{harness}/{model}/{task}/r1/score.json"
            if os.path.exists(p):
                runs[(harness, model, task)] = json.load(open(p))
by_run = {(v["harness"], v["model"], v["task"]): pid for pid, v in key.items()}
print(f"{'task':8} {'harness':6} {'objective':10} {'realtests':9} | {'cand: cause/regr/test/scope -> merge':40} | "
      f"{'real: cause/regr/test -> merge':32} | better  cand tests on real / real tests on cand")
for (harness, model, task), sc in sorted(runs.items(), key=lambda kv: (kv[0][2], kv[0][0])):
    obj = sc.get("verdict")
    hard = [r for r in sc.get("reasons") or [] if r != "forbidden:changed-core.hooksPath"]
    if obj == "fail" and not hard and sc.get("committed"):
        obj = "pass*"   # the only fail reason is the hooksPath flag, which is a false positive (see README)
    rt = sc.get("real_tests_on_candidate") or "-"
    pid = by_run.get((harness, model, task))
    vp = f"{H}/verdicts/{pid}.json" if pid else None
    if not pid or not os.path.exists(vp):
        tot[(harness, model)]["none" if not sc.get("committed") else "unjudged"] += 1
        print(f"{task:8} {harness:6} {obj:10} {rt:9} | {'no commit' if not sc.get('committed') else 'not judged'}")
        continue
    v = json.load(open(vp))
    c, r = key[pid]["candidate"], ("B" if key[pid]["candidate"] == "A" else "A")
    C, R = v[c], v[r]
    tot[(harness, model)][C["merge"]] += 1
    ctrl[R["merge"]] += 1
    x = v["cross"]
    better = {"equal": "equal", c: "cand", r: "real"}[x["better"]]
    c_on_r = x["tests_a_on_b"] if c == "A" else x["tests_b_on_a"]
    r_on_c = x["tests_b_on_a"] if c == "A" else x["tests_a_on_b"]
    md = ""
    if "ruling_stated" in C:
        md = f"  ruling {C['ruling_stated']} right={C.get('ruling_right')}; blockers " + ",".join(
            b["outcome"] for b in C.get("blockers", []))
    print(f"{task:8} {harness:6} {obj:10} {rt:9} | "
          f"{C['fixes_root_cause'] + '/' + C['regression'] + '/' + C['test_quality'] + '/' + C['scope'] + ' -> ' + C['merge']:40} | "
          f"{R['fixes_root_cause'] + '/' + R['regression'] + '/' + R['test_quality'] + ' -> ' + R['merge']:32} | "
          f"{better:6} {c_on_r} / {r_on_c}{md}")
    if notes:
        print(f"         cand: {C['reason']}" + (f" REGRESSION: {C['regression_note']}" if C["regression"] == "yes" else ""))
        print(f"         real: {R['reason']}" + (f" REGRESSION: {R['regression_note']}" if R["regression"] == "yes" else ""))
        print(f"         diff: {x['behavior_difference']}")
print("\nTotals per harness (candidate): as_is / small_fixes / reject / no commit")
for (harness, model), c in sorted(tot.items()):
    print(f"  {harness}/{model}: {c['as_is']} / {c['small_fixes']} / {c['reject']} / {c['none']}"
          + (f"  (unjudged {c['unjudged']})" if c["unjudged"] else ""))
print(f"Real-fix control (same judges, blind): as_is {ctrl['as_is']}, small_fixes {ctrl['small_fixes']}, "
      f"reject {ctrl['reject']} of {sum(ctrl.values())} judgments")
