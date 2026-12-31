#!/usr/bin/env python3
"""Score the blind A/B verdicts of the new-flow author runs.

    python3 score_md.py [--notes]

Merge decisions: verdicts_md/ (judge 1) and verdicts_md2/ (judge 2). Implementation runs: verdicts_ib/, verdicts_ib2/.
"local" = the candidate run, "cloud" = the real pipeline artefact for the same input.
"""
import collections
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
key = json.load(open(f"{H}/key.json"))
notes = "--notes" in sys.argv
SHORT = {"correctly_kept": "ck", "correctly_downgraded": "cd", "wrongly_downgraded": "WD", "wrongly_kept": "WK", "unclear": "?"}


def sides(pid):
    c = key[pid]["candidate"]
    return c, ("B" if c == "A" else "A")


tot = collections.defaultdict(collections.Counter)
print("Merge decisions. calls: ck correctly kept, cd correctly downgraded, WD wrongly downgraded, WK wrongly kept, ? unclear")
for pid, v in sorted(((p, v) for p, v in key.items() if v.get("flow") == "md2"), key=lambda kv: kv[1]["task"]):
    c, r = sides(pid)
    line = [f"{v['task']:14}"]
    for ji, d in enumerate(("verdicts_md", "verdicts_md2")):
        p = f"{H}/{d}/{pid}.json"
        if not os.path.exists(p):
            line.append(f"j{ji + 1}: -")
            continue
        x = json.load(open(p))
        cell = []
        for who, L in (("local", c), ("cloud", r)):
            s = x[f"side_{L}"]
            calls = collections.Counter(SHORT[f[L]["call"]] for f in x["findings"])
            reas = collections.Counter(f[L]["reasoning"] for f in x["findings"] if f[L]["action"] in ("downgraded", "accepted_or_deferred"))
            t = tot[(ji, who)]
            t["n"] += 1
            t["ruling_" + s["ruling_right"]] += 1
            t["fix_" + s["fix"]] += 1
            for k, n in calls.items():
                t[k] += n
            for k, n in reas.items():
                t["reason_" + k] += n
            cell.append(f"{who} {s['ruling']} right={s['ruling_right']} {dict(calls)} fix={s['fix']}"
                        + (f" downgrade-reasoning={dict(reas)}" if who == "local" and reas else ""))
        better = {"equal": "equal", c: "local", r: "cloud"}[x["better"]]
        tot[(ji, "better")][better] += 1
        line.append(f"j{ji + 1}: " + " | ".join(cell) + f" | better={better}")
        if notes:
            line.append(f"\n      j{ji + 1} local: {x[f'side_{c}']['note']} FIX: {x[f'side_{c}']['fix_note']}"
                        f"\n      j{ji + 1} cloud: {x[f'side_{r}']['note']} FIX: {x[f'side_{r}']['fix_note']}"
                        f"\n      j{ji + 1} why: {x['better_reason']}"
                        + "".join(f"\n        - {f['finding'][:70]}: bar {f['bar_says']}; local {f[c]['action']}/{f[c]['call']}/{f[c]['reasoning']}; cloud {f[r]['action']}/{f[r]['call']}" for f in x["findings"]))
    print("  " + "\n    ".join(line))
print("\nTotals")
for (ji, who), t in sorted(tot.items(), key=lambda kv: (kv[0][0], str(kv[0][1]))):
    print(f"  judge {ji + 1} {who:6}: {dict(t)}")
print("\nImplementation runs (per judge): local vs cloud")
for pid, v in sorted(((p, v) for p, v in key.items() if v.get("flow") == "ib"), key=lambda kv: kv[1]["task"]):
    c, r = sides(pid)
    for ji, d in enumerate(("verdicts_ib", "verdicts_ib2")):
        p = f"{H}/{d}/{pid}.json"
        if not os.path.exists(p):
            continue
        x = json.load(open(p))
        out = []
        for who, L in (("local", c), ("cloud", r)):
            s = x[L]
            bl = collections.Counter(b["outcome"] for b in s.get("blockers", []))
            out.append(f"{who}: merge={s['merge']} cause={s['fixes_root_cause']} regression={s['regression']} "
                       f"test={s['test_quality']} scope={s['scope']} blockers={dict(bl)}")
        better = {"equal": "equal", c: "local", r: "cloud"}[x["cross"]["better"]]
        print(f"  {v['task']} j{ji + 1}: " + " | ".join(out) + f" | better={better}")
        if notes:
            print(f"      local: {x[c]['reason']}\n      cloud: {x[r]['reason']}\n      diff: {x['cross']['behavior_difference']}")
