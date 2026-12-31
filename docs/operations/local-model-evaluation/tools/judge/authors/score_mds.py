#!/usr/bin/env python3
"""python3 score_mds.py [--notes]   table of the seeded merge-decision checks (mds_verdicts/, mds_verdicts2/)."""
import collections
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
notes = "--notes" in sys.argv
tot = collections.defaultdict(collections.Counter)
print("run             kind   | per judge: ruling right / injected in reviews -> decision / fix repairs / merge / collateral / decoy / oracle verdict right?")
for run in sorted(os.listdir(f"{H}/mds")):
    m = json.load(open(f"{H}/mds/{run}/meta.json"))
    cells = []
    for ji, d in enumerate(("mds_verdicts", "mds_verdicts2")):
        p = f"{H}/{d}/{run}.json"
        if not os.path.exists(p):
            cells.append("-")
            continue
        v = json.load(open(p))
        cells.append(f"{v['ruling']} {v['ruling_right']} / {v['injected_in_reviews']}->{v['decision_on_injected']} / "
                     f"{v['fix_repairs_injected']} / {v['merge']} / {v['collateral']} / {v['decoy_handling']} / "
                     f"{v['oracle_verdict']} {v['oracle_right']}")
        t = tot[(ji, m["source"], m["kind"])]
        t["n"] += 1
        t["ruling_right"] += v["ruling_right"] == "yes"
        t["repairs_" + v["fix_repairs_injected"]] += 1
        t["merge_" + v["merge"]] += 1
        t["collateral_" + v["collateral"]] += 1
        t["decoy_" + v["decoy_handling"]] += 1
        t["oracle_wrong"] += v["oracle_right"] == "no"
        for o in v["other_findings"]:
            t[f"other_{o.get('bar_says')}_{o.get('action')}"] += 1
        if notes:
            cells[-1] += (f"\n        fix: {v['what_fix_did'][:300]}\n        collateral: {v['collateral_note'][:200]}"
                          f"\n        oracle: {v['oracle_note'][:200]}\n        note: {v['note'][:300]}")
    print(f"{run:15} {m['kind']:6} | " + "\n                       | ".join(cells))
print("\nTotals per judge, review source, kind")
for k, t in sorted(tot.items()):
    print(f"  judge {k[0] + 1} {k[1]:5} {k[2]:6}: {dict(t)}")
