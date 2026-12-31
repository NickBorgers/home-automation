#!/usr/bin/env python3
"""python3 validate_mds.py <verdict.json> [...]"""
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
S = json.load(open(f"{H}/verdict-mds.schema.json"))
bad = 0
for p in sys.argv[1:]:
    try:
        v = json.load(open(p))
        errs = [f"missing {k}" for k in S["required"] if k not in v]
        errs += [f"{k} bad value {v.get(k)!r}" for k, a in S["enums"].items() if k in v and v[k] not in a]
        if os.path.basename(p) != f"{v.get('run')}.json" or not os.path.isdir(f"{H}/mds/{v.get('run')}"):
            errs.append("run does not match file name or case folder")
    except ValueError as e:
        errs = [f"not JSON: {e}"]
    print(p, "OK" if not errs else "INVALID")
    for e in errs:
        print("  -", e)
    bad += bool(errs)
sys.exit(1 if bad else 0)
