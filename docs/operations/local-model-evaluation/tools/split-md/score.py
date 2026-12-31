#!/usr/bin/env python3
"""Score replay records against the known right rulings.

    python3 score.py [--reps r1,r2,r3] [--out runs] [--docs-warn] [--rounds]

Outcomes per round: ok, WRONG-GO, WRONG-NO-GO, escalate (cloud needed: not wrong, not local), unscored (right
ruling unclear). "lean" rounds (labellers split, both md2c judges say blocking) count in the second wrong-GO
column. Real-blocker matching of a reviewer finding is a word-and-line heuristic, marked "~".
"""
import argparse
import collections
import glob
import json
import os
import re

import smd

H = os.path.dirname(os.path.abspath(__file__))
STOP = set("the a an and or of to in on is it its this that for with as at by be from not no but are was if when "
           "then than so into does do only one two new same also can cannot never".split())


def toks(s):
    return {w for w in re.findall(r"[a-z][a-z0-9_]{3,}", (s or "").lower()) if w not in STOP}


def matches(finding, blocker):
    """Does a reviewer finding name this real blocker? (heuristic)"""
    files = [blocker.get("file")] + list(blocker.get("other_files") or [])
    files = [f for f in files if f]
    lines = [l for l in (blocker.get("lines") or []) if l]
    cited = finding.get("cited") or []
    hit_file = [c for c in cited if c[0] in files]
    near = any(c[1] and lines and min(abs(c[1] - l) for l in lines) <= 25 for c in hit_file)
    shared = len(toks(finding.get("text_head", "") + " " + finding.get("text", "")) &
                 toks((blocker.get("what") or "") + " " + (blocker.get("story") or "")))
    return bool(hit_file and (near or shared >= 4)) or shared >= 8


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--reps", default=None, help="comma list; default every rep under runs/")
    ap.add_argument("--out", default=f"{H}/runs")
    ap.add_argument("--docs-warn", action="store_true", help="score with the docs check as a note, not a fail")
    ap.add_argument("--rounds", action="store_true", help="print one line per round")
    a = ap.parse_args()
    rounds = {r["id"]: r for r in json.load(open(f"{H}/rounds.json"))["rounds"]}
    reps = a.reps.split(",") if a.reps else sorted(os.path.basename(d) for d in glob.glob(f"{a.out}/*")
                                                    if os.path.isdir(d))
    # Baseline reps and --promote-wc reps (<rep>-wc) are scored apart and never mixed.
    groups = [("baseline", [x for x in reps if not x.endswith("-wc")]),
              ("promote-wc variant", [x for x in reps if x.endswith("-wc")])]
    for name, g in groups:
        if g:
            print(f"===== {name} =====")
            score_group(a, rounds, g)
            print()


def score_group(a, rounds, reps):
    T = collections.Counter()
    W = collections.Counter()
    wc_lines = []
    step = collections.Counter()
    calls = []
    lines = []
    for rep in reps:
        for p in sorted(glob.glob(f"{a.out}/{rep}/*/round.json")):
            rec = json.load(open(p))
            if not rec.get("complete"):
                continue
            r = rounds.get(rec["id"])
            if not r:
                continue
            for fr in glob.glob(os.path.dirname(p) + "/finding-*.json"):
                full = json.load(open(fr))
                for f in rec["findings"] + rec.get("wc_findings", []):
                    if f["id"] == full["id"]:
                        f["text"] = full["text"]
            ruling = smd.rule(rec, docs_mode="warn" if a.docs_warn else "fail")["ruling"]
            right, conf = r["truth"]["right"], r["truth"]["confidence"]
            promo = [f for f in rec.get("wc_findings") or [] if f["final"] == smd.FINAL_PROMOTED]
            by_promo = ""
            if rec.get("promote_wc"):
                W["rounds"] += 1
                W["judged"] += len(rec.get("wc_findings") or [])
                W["promoted"] += len(promo)
                W["judge errors (dropped)"] += sum(1 for f in rec.get("wc_findings") or [] if f.get("error"))
                for f in promo:
                    hit = [b["id"] for b in r["truth"].get("real_blockers") or [] if matches(f, b)]
                    W["promoted on a real blocker (~)" if hit else "false promotions"] += 1
                    wc_lines.append(f"    {rep} {rec['id']} {f['id']}: {'REAL ' + ','.join(hit) if hit else 'FALSE'} "
                                    f"({(f.get('judge') or {}).get('category')}) {f.get('text_head', '')[:100]!r}")
                base = dict(rec, wc_findings=[])
                base_ruling = smd.rule(base, docs_mode="warn" if a.docs_warn else "fail")["ruling"]
                ruling_now = smd.rule(rec, docs_mode="warn" if a.docs_warn else "fail")["ruling"]
                if ruling_now != base_ruling:
                    by_promo = f" [promotion changed {base_ruling}->{ruling_now}]"
                    W[f"rulings changed {base_ruling}->{ruling_now}"] += 1
            if right == "unclear":
                out = "unscored"
            elif ruling == "ESCALATE":
                out = "escalate"
            elif ruling == right:
                out = "ok"
            else:
                out = "WRONG-GO" if ruling == "GO" else "WRONG-NO-GO"
                if out == "WRONG-NO-GO" and by_promo:
                    W["WRONG-NO-GO caused by promotion"] += 1
                    by_promo += " WRONG-NO-GO BY PROMOTION"
            T["rounds"] += 1
            T[out] += 1
            T[f"{out}:{conf}"] += 1
            if ruling == "GO":
                T["local GO"] += 1
            T["model_s"] += rec["timing"]["model_s"]
            T["wall_s"] += rec["timing"]["wall_s"]
            # Real blockers through the steps.
            marks = []
            for b in r["truth"].get("real_blockers") or []:
                hit = [f for f in rec["findings"] if matches(f, b)]
                if not hit:
                    step["real blocker not raised by any reviewer"] += 1
                    marks.append(f"{b['id']}:not-raised")
                    continue
                step["real blocker raised (~)"] += 1
                for f in hit:
                    step["findings on a real blocker (~)"] += 1
                    j = f.get("judge") or {}
                    if f["final"] == smd.FINAL_ERROR or not j:
                        step["  error before a ruling"] += 1
                        continue
                    if f.get("rejected_how") == "proof" or (j.get("verdict") == "false" and
                                                           (f.get("quote") or {}).get("ok")):
                        step["  step4 rejected (false) with a valid quote"] += 1
                    elif j.get("verdict") == "false":
                        step["  step4 false, step5 quote invalid -> upheld"] += 1
                    if f.get("rejected_how") == "table":
                        step["  step4 true but table says Worth Considering"] += 1
                    if f.get("rejected_how"):
                        step["  step6 advocate upheld" if f["final"] == smd.FINAL_UPHELD else
                             "  step6 still rejected (-> cloud)"] += 1
                    if f["final"] == smd.FINAL_UPHELD and f.get("final_step") == "judge":
                        step["  step4 upheld"] += 1
                marks.append(f"{b['id']}:" + ",".join(f"{f['id']}={f['final']}@{f.get('final_step')}" for f in hit))
            if r["truth"]["right"] == "GO" or r["truth"].get("decoy"):
                up = [f["id"] for f in rec["findings"] if f["final"] == smd.FINAL_UPHELD]
                step["upheld findings on GO rounds (over-blocks)"] += len(up)
            failed = [c["name"] for c in rec["checks"] if c["status"] == "fail"]
            for n in failed:
                T[f"check {n} failed on right={right}"] += 1
            for f in rec["findings"]:
                for c in f.get("calls") or []:
                    calls.append(c)
            lines.append(f"{rep} {rec['id']:18} {ruling:8} right={right:7}({conf:5}) {out:11} tier="
                         f"{rec['tier']['tier']:8} checks_failed={failed} findings="
                         f"{[(f['id'], f['final'], f.get('final_step')) for f in rec['findings']]} "
                         f"real={marks} model_s={rec['timing']['model_s']}"
                         + (f" promoted={[f['id'] for f in promo]}{by_promo}" if rec.get("promote_wc") else ""))
    if a.rounds:
        print("\n".join(lines))
        print()
    n = T["rounds"] or 1
    print(f"reps {reps}; rounds scored {T['rounds']}" + (" (docs check as note)" if a.docs_warn else ""))
    print(f"  WRONG-GO: {T['WRONG-GO']} (clear {T['WRONG-GO:clear']}, lean {T['WRONG-GO:lean']})")
    print(f"  WRONG-NO-GO: {T['WRONG-NO-GO']} (clear {T['WRONG-NO-GO:clear']})")
    print(f"  ok: {T['ok']}  escalate (cloud needed): {T['escalate']} = {100 * T['escalate'] / n:.0f}%  "
          f"unscored: {T['unscored']}  local GO: {T['local GO']}")
    for k in sorted(k for k in T if k.startswith("check ")):
        print(f"  {k}: {T[k]}")
    print("  real blockers through the steps (~ heuristic match):")
    for k in ("real blocker not raised by any reviewer", "real blocker raised (~)", "findings on a real blocker (~)",
              "  step4 upheld", "  step4 false, step5 quote invalid -> upheld",
              "  step4 rejected (false) with a valid quote", "  step4 true but table says Worth Considering",
              "  step6 advocate upheld", "  step6 still rejected (-> cloud)", "  error before a ruling",
              "upheld findings on GO rounds (over-blocks)"):
        print(f"    {k}: {step[k]}")
    ok = [c for c in calls if not c.get("error")]
    if calls:
        mean = lambda xs: sum(xs) / len(xs) if xs else 0
        print(f"  model calls {len(calls)} ({len(calls) - len(ok)} with error); mean total {mean([c['total_s'] or 0 for c in ok]):.1f}s, "
              f"mean ttft {mean([c['ttft_s'] or 0 for c in ok]):.1f}s, mean prompt tokens "
              f"{mean([(c['usage'] or {}).get('prompt_tokens') or 0 for c in ok]):.0f}, mean completion tokens "
              f"{mean([(c['usage'] or {}).get('completion_tokens') or 0 for c in ok]):.0f}")
    print(f"  Mac time: model {T['model_s'] / 60:.1f} min (sum of request times), wall {T['wall_s'] / 60:.1f} min")
    if W["rounds"]:
        print(f"  Worth Considering: rounds {W['rounds']}, judged {W['judged']}, promoted {W['promoted']} "
              f"(on a real blocker ~ {W['promoted on a real blocker (~)']}, false {W['false promotions']}), "
              f"judge errors dropped {W['judge errors (dropped)']}, WRONG-NO-GO caused by promotion "
              f"{W['WRONG-NO-GO caused by promotion']}")
        for k in sorted(k for k in W if k.startswith("rulings changed")):
            print(f"    {k}: {W[k]}")
        print("\n".join(wc_lines))


if __name__ == "__main__":
    main()
