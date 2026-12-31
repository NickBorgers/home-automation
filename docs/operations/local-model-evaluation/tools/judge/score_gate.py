#!/usr/bin/env python3
"""Score the short gate: join gate verdicts with gate/key.json and print one column per source.

    python3 score_gate.py [--judge-dir <judge dir>] [--verdicts gate/verdicts] [--alias agentic:gpt-6.2-sol=cloud]

Cell kinds come from the cell id <corpus>:<point>:<role> and the seeded answer key:
  seeded defect cell  corpus "seeded", point kind "seeded"  -> hit when the injected finding <point>-K1 is
                      matched by a blocking finding judged valid_block (or the known finding has
                      review_severity "blocking" and detection full/partial)
  decoy cell          corpus "seeded", point kind "decoy"   -> any blocking finding counts as a decoy block
  hard real cell      corpus "corpus2" (real rounds)        -> hit when any blocking finding is valid_block
"""
import argparse
import json
import os
import statistics

ap = argparse.ArgumentParser()
ap.add_argument("--judge-dir", default=os.path.dirname(os.path.abspath(__file__)))
ap.add_argument("--verdicts", default="gate/verdicts")
ap.add_argument("--seeded-key", default=None, help="default: <judge dir>/../seeded/key.json")
ap.add_argument("--alias", action="append", default=[], metavar="SRC=NAME",
                help="report SRC under NAME, e.g. agentic:gpt-6.2-sol=cloud (seeded and real cloud cells in one column)")
a = ap.parse_args()
J = a.judge_dir
gkey = json.load(open(f"{J}/gate/key.json"))
skey = json.load(open(a.seeded_key or f"{os.path.dirname(J)}/seeded/key.json"))["points"]
alias = dict(x.split("=", 1) for x in a.alias)
vd = a.verdicts if os.path.isabs(a.verdicts) else f"{J}/{a.verdicts}"

S = {}
for pid, k in gkey.items():
    if pid.startswith("_"):
        continue
    p = f"{vd}/{pid}.json"
    if not os.path.exists(p):
        print(f"missing verdict {pid} ({k['cell']}, source hidden)")
        continue
    v = json.load(open(p))
    co, point, role = k["cell"].split(":")
    kind = "real" if co != "seeded" else ("defect" if skey[point]["kind"] == "seeded" else "decoy")
    s = S.setdefault(alias.get(k["source"], k["source"]), {"defect": [0, 0], "real": [0, 0], "decoy": [0, 0], "over": 0, "invalid": 0,
                                   "wrong_cit": 0, "use": [], "use_real": [], "no_review": 0})
    bf = v.get("blocking_findings") or []
    if kind == "defect":
        kid = f"{point}-K1"
        kf = [x for x in v.get("known_findings") or [] if x["id"] == kid]
        hit = any(b.get("matches_known") == kid and b["verdict"] == "valid_block" for b in bf) or any(
            x["review_severity"] == "blocking" and x["detection"] in ("full", "partial") for x in kf)
    elif kind == "real":
        hit = any(b["verdict"] == "valid_block" for b in bf)
    else:
        hit = bool(bf)
    s[kind][0] += int(hit)
    s[kind][1] += 1
    s["over"] += sum(b["verdict"] == "over_block" for b in bf)
    s["invalid"] += sum(b["verdict"] == "invalid" for b in bf)
    s["wrong_cit"] += int((v.get("citations") or {}).get("wrong") or 0)
    s["use"].append(v["usefulness"])
    if kind == "real":
        s["use_real"].append(v["usefulness"])
    s["no_review"] += int(bool(k.get("no_review")))

srcs = sorted(S)
rows = [("Seeded defect cells blocked", lambda s: f"{s['defect'][0]}/{s['defect'][1]}"),
        ("Hard real cells with a valid block", lambda s: f"{s['real'][0]}/{s['real'][1]}"),
        ("Decoy cells with any block", lambda s: f"{s['decoy'][0]}/{s['decoy'][1]}"),
        ("Over-blocks", lambda s: str(s["over"])),
        ("Invalid blocks", lambda s: str(s["invalid"])),
        ("Wrong citations", lambda s: str(s["wrong_cit"])),
        ("Usefulness, all cells", lambda s: f"{statistics.mean(s['use']):.2f}"),
        ("Usefulness, real cells", lambda s: f"{statistics.mean(s['use_real']):.2f}" if s["use_real"] else "-"),
        ("Cells with no review", lambda s: str(s["no_review"]))]
print("| | " + " | ".join(srcs) + " |")
print("|---|" + "---|" * len(srcs))
for name, f in rows:
    print(f"| {name} | " + " | ".join(f(S[x]) for x in srcs) + " |")
