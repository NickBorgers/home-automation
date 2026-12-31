#!/usr/bin/env python3
"""python3 validate_md.py <verdict.json> [...]   checks a merge-decision A/B verdict (stdlib only)."""
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
S = json.load(open(f"{H}/verdict-md.schema.json"))


def check(path):
    try:
        v = json.load(open(path))
    except ValueError as e:
        return [f"not JSON: {e}"]
    errs = [f"missing {k}" for k in S["required"] if k not in v]
    if errs:
        return errs
    if os.path.basename(path) != f"{v['packet_id']}.json" or not os.path.isdir(f"{H}/packets/{v['packet_id']}"):
        errs.append("packet_id does not match file name or packet")
    for i, f in enumerate(v["findings"]):
        for k in S["finding"]["required"]:
            if k not in f:
                errs.append(f"findings[{i}].{k} missing")
        if f.get("bar_says") not in S["finding"]["bar_says"]:
            errs.append(f"findings[{i}].bar_says bad")
        for L in "AB":
            for k, allowed in S["finding"]["side"].items():
                if (f.get(L) or {}).get(k) not in allowed:
                    errs.append(f"findings[{i}].{L}.{k} bad value {(f.get(L) or {}).get(k)!r}")
    for L in ("side_A", "side_B"):
        for k in S["side"]["required"]:
            if k not in v[L]:
                errs.append(f"{L}.{k} missing")
        for k in ("ruling", "ruling_right", "fix"):
            if v[L].get(k) not in S["side"][k]:
                errs.append(f"{L}.{k} bad value {v[L].get(k)!r}")
    if v["better"] not in S["better"]:
        errs.append("better bad value")
    return errs


if __name__ == "__main__":
    bad = 0
    for p in sys.argv[1:]:
        e = check(p)
        print(p, "OK" if not e else "INVALID")
        for x in e:
            print("  -", x)
        bad += bool(e)
    sys.exit(1 if bad else 0)
