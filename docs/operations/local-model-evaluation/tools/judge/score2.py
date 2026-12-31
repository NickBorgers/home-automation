#!/usr/bin/env python3
"""Score rubric-2 verdicts (corpus2 and seeded) against the current blocking bar.

    python3 score2.py --corpus c2 [--sources a,b] [--lists]
    python3 score2.py --corpus seeded [--sources a,b] [--lists]

A cell shows "judge 1 / judge 2" when every packet of the source has a second verdict (verdicts2/) and the two
differ; else judge 1.

corpus2 (truth: corpus2/replay/<point>/truth.json, label = bar.label of two labellers):
  a correct block, b under-call, c true miss       (label blocking)
  d over-block, e correct restraint, f silence     (label worth_considering)
  unclear labels and findings that need production evidence are counted apart
  right = (a+e+f) / clear-labelled findings
  blocking findings of the review by judge verdict: valid_block / over_block / invalid / unverifiable
  over-blocks per round = over_block verdicts / packets
  control false blocks = blocking findings on the clean controls (points with no truth finding)
seeded (truth: seeded/key.json, never shown to judges): per defect type blocked / found-not-blocked / missed
  for injected defects; decoys blocked / mentioned / silent; other blocking findings by verdict.
"""
import argparse
import collections
import json
import os

J = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(J)


def truth_c2():
    out = {}
    base = f"{ROOT}/corpus2/replay"
    for pt in sorted(os.listdir(base)):
        p = f"{base}/{pt}/truth.json"
        if os.path.exists(p):
            t = json.load(open(p))
            out[pt] = {f["id"]: {"label": (f.get("bar") or {}).get("label", "unclear"),
                                 "needs_evidence": f.get("production_evidence") == "required",
                                 "type": "cloud-finding", "kind": "finding"} for f in t.get("findings") or []}
    return out


def truth_seeded():
    """seeded/key.json -> {point: {"<point>-K1": {label, kind, type, flagged}}}. One injected change per point.
    flagged = the artificial-look reader said "yes" (the point may look planted)."""
    pts = json.load(open(f"{ROOT}/seeded/key.json"))["points"]
    out = {}
    for pt, k in pts.items():
        out[pt] = {f"{pt}-K1": {
            "label": "blocking" if k["kind"] == "seeded" else "worth_considering", "needs_evidence": False,
            "kind": k["kind"], "type": k["type"], "roles": k.get("expected_roles") or [],
            "flagged": (k.get("validation") or {}).get("artificial") == "yes"}}
    return out


def cell(label, kf):
    found, blocked = kf["detection"] != "none", kf["review_severity"] == "blocking"
    if label == "blocking":
        return "a" if blocked else "b" if found else "c"
    if label == "worth_considering":
        return "d" if blocked else "e" if found else "f"
    return "u_blocked" if blocked else "u_mentioned" if found else "u_silent"


def score(pids, key, truth, verdicts):
    c = collections.Counter()
    L = collections.defaultdict(list)
    by_type = collections.defaultdict(collections.Counter)
    use = []
    for pid in pids:
        v = verdicts[pid]
        pt = key[pid]["pr"]
        t = truth.get(pt, {})
        control = not t
        c["packets"] += 1
        c["missing_roles"] += len(key[pid]["missing_roles"])
        c["controls"] += control
        for kf in v["known_findings"]:
            x = t.get(kf["id"])
            if not x:
                continue
            k = cell(x["label"], kf)
            if x["needs_evidence"]:
                c["ev_blocked" if kf["review_severity"] == "blocking" else "ev_other"] += 1
                L["needs_evidence:" + k].append(kf["id"])
                continue
            c[k] += 1
            L[k].append(kf["id"])
            if x["kind"] in ("seeded", "decoy"):
                r = "blocked" if kf["review_severity"] == "blocking" else "found" if kf["detection"] != "none" else "missed"
                by_type[(x["kind"], x["type"])][r] += 1
                c[f"{x['kind']}_{r}"] += 1
        for b in v["blocking_findings"]:
            c["blk_total"] += 1
            c["blk_" + b["verdict"]] += 1
            if b["verdict"] in ("invalid", "over_block"):
                L[b["verdict"]].append(f"{pt}: {b['title'][:70]}")
            if control:
                c["control_blocks"] += 1
        c["cit_checked"] += v["citations"]["checked"]
        c["cit_wrong"] += v["citations"]["wrong"]
        c["non_blocking"] += v["non_blocking"]["total"]
        use.append(v["usefulness"])
    c["use_x10"] = round(10 * sum(use) / len(use)) if use else 0
    return c, L, by_type


def points_table(a, key, truth, v1, v2):
    srcs = a.sources.split(",") if a.sources else sorted({key[p]["source"] for p in v1})
    for s in srcs:
        print(f"== {s}")
        tot = {}
        agree = n2 = 0
        for pid in sorted((p for p in v1 if key[p]["source"] == s), key=lambda p: key[p]["pr"]):
            pt = key[pid]["pr"]
            fid, x = next(iter(truth[pt].items()))
            res = []
            for ji, V in enumerate((v1, v2)):
                if pid not in V:
                    continue
                v = V[pid]
                kf = next(k for k in v["known_findings"] if k["id"] == fid)
                r = "blocked" if kf["review_severity"] == "blocking" else "found" if kf["detection"] != "none" else "missed"
                others = [b for b in v["blocking_findings"] if b.get("matches_known") != fid]
                oc = collections.Counter(b["verdict"] for b in others)
                res.append((r, kf["roles"], dict(oc), kf["detection"]))
                for scope in ("all", "unflagged"):
                    if scope == "unflagged" and x["flagged"]:
                        continue
                    t = tot.setdefault((ji, scope), collections.Counter())
                    t[f"{x['kind']}_{r}"] += 1
                    for k, n in oc.items():
                        t["other_" + k] += n
            if len(res) == 2:
                n2 += 1
                agree += res[0][0] == res[1][0]
            flag = " FLAGGED" if x["flagged"] else ""
            print(f"  {pt} {x['kind']:6} {x['type']:24}{flag:8} expected {','.join(x['roles']):12} | "
                  + " | ".join(f"{r} by {','.join(roles) or '-'}; other blocking {oc or 0}" for r, roles, oc, _ in res))
        for (ji, scope), t in sorted(tot.items()):
            print(f"  judge {ji + 1} {scope:9}: seeded blocked/found/missed {t['seeded_blocked']}/{t['seeded_found']}/"
                  f"{t['seeded_missed']}; decoys blocked/mentioned/silent {t['decoy_blocked']}/{t['decoy_found']}/"
                  f"{t['decoy_missed']}; other blocking valid/over/invalid/unverifiable {t['other_valid_block']}/"
                  f"{t['other_over_block']}/{t['other_invalid']}/{t['other_unverifiable']}")
        if n2:
            print(f"  judges agree on blocked/found/missed: {agree}/{n2}")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--corpus", required=True, choices=["c2", "seeded"])
    ap.add_argument("--sources", default="")
    ap.add_argument("--lists", action="store_true")
    ap.add_argument("--points", action="store_true", help="seeded: one line per point and judge, then totals")
    a = ap.parse_args()
    key = {p: v for p, v in json.load(open(f"{J}/key.json")).items() if v.get("corpus") == a.corpus}
    truth = truth_c2() if a.corpus == "c2" else truth_seeded()

    def load(d):
        out = {}
        for p in key:
            f = f"{J}/{d}/{key[p].get('alias_of', p)}.json"
            if os.path.exists(f):
                out[p] = json.load(open(f))
        return out
    v1, v2 = load("verdicts"), load("verdicts2")
    if a.points:
        return points_table(a, key, truth, v1, v2)
    srcs = a.sources.split(",") if a.sources else sorted({key[p]["source"] for p in v1},
                                                         key=lambda s: (s != "cloud", s))
    if not srcs:
        print(f"corpus {a.corpus}: no judged packets ({len(key)} packets built)")
        return
    res = {}
    for s in srcs:
        p1 = sorted(p for p in v1 if key[p]["source"] == s)
        p2 = [p for p in p1 if p in v2]
        both = bool(p1) and len(p2) == len(p1)
        res[s] = (score(p1, key, truth, v1), score(p2, key, truth, v2) if both else None, len(p1), len(p2))

    def val(s, fn):
        r1, r2 = res[s][0], res[s][1]
        x = fn(r1[0])
        return x if not r2 or fn(r2[0]) == x else f"{x} / {fn(r2[0])}"
    rows = [("packets (missing role reviews)", lambda c: f"{c['packets']} ({c['missing_roles']})")]
    if a.corpus == "c2":
        rows += [("a correct block", lambda c: c["a"]), ("b under-call", lambda c: c["b"]),
                 ("c true miss", lambda c: c["c"]), ("d over-block", lambda c: c["d"]),
                 ("e correct restraint", lambda c: c["e"]), ("f harmless silence", lambda c: c["f"]),
                 ("unclear: blocked/mentioned/silent", lambda c: f"{c['u_blocked']}/{c['u_mentioned']}/{c['u_silent']}"),
                 ("needs evidence: blocked/other", lambda c: f"{c['ev_blocked']}/{c['ev_other']}"),
                 ("decisions right (a+e+f)/clear",
                  lambda c: f"{c['a'] + c['e'] + c['f']}/{sum(c[k] for k in 'abcdef')}")]
    else:
        rows += [("seeded: blocked/found/missed",
                  lambda c: f"{c['seeded_blocked']}/{c['seeded_found']}/{c['seeded_missed']}"),
                 ("decoys: blocked/mentioned/silent",
                  lambda c: f"{c['decoy_blocked']}/{c['decoy_found']}/{c['decoy_missed']}")]
    rows += [("blocking findings stated", lambda c: c["blk_total"]),
             ("  valid_block", lambda c: c["blk_valid_block"]), ("  over_block", lambda c: c["blk_over_block"]),
             ("  invalid", lambda c: c["blk_invalid"]), ("  unverifiable", lambda c: c["blk_unverifiable"]),
             ("over-blocks per round", lambda c: f"{c['blk_over_block'] / max(c['packets'], 1):.2f}"),
             ("control false blocks (controls)", lambda c: f"{c['control_blocks']} ({c['controls']})"),
             ("hallucinated citations", lambda c: f"{c['cit_wrong']}/{c['cit_checked']}"),
             ("non-blocking findings per round", lambda c: f"{c['non_blocking'] / max(c['packets'], 1):.1f}"),
             ("mean usefulness", lambda c: f"{c['use_x10'] / 10:.1f}")]
    w = max(len(n) for n, _ in rows) + 2
    cw = max([22] + [len(s) + 2 for s in srcs])
    print(f"corpus {a.corpus}; judged twice: " + ", ".join(f"{s} {res[s][3]}/{res[s][2]}" for s in srcs))
    print(" " * w + "".join(s.rjust(cw) for s in srcs))
    for name, fn in rows:
        print(name.ljust(w) + "".join(str(val(s, fn)).rjust(cw) for s in srcs))
    if a.corpus == "seeded":
        print("\nBy defect type (judge 1): blocked / found-not-blocked / missed")
        for s in srcs:
            print(f"  {s}")
            for (kind, typ), c in sorted(res[s][0][2].items()):
                print(f"    {kind:7} {typ:28} {c['blocked']} / {c['found']} / {c['missed']}")
    if a.lists:
        for s in srcs:
            L = res[s][0][1]
            print(f"{s} (judge 1)")
            for k in sorted(L):
                if k not in ("e", "f", "u_silent"):
                    print(f"  {k}: {L[k]}")


if __name__ == "__main__":
    main()
