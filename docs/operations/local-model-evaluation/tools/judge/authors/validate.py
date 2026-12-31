#!/usr/bin/env python3
"""python3 validate.py verdicts/<id>.json [...]  -- checks a verdict against verdict.schema.json (stdlib only)."""
import json
import os
import sys

H = os.path.dirname(os.path.abspath(__file__))
S = json.load(open(f"{H}/verdict.schema.json"))
SIDE = S["$defs"]["side"]


def enum_ok(spec, val):
    return "enum" not in spec or val in spec["enum"]


def check(path):
    try:
        v = json.load(open(path))
    except ValueError as e:
        return [f"not JSON: {e}"]
    errs = [f"missing {k}" for k in S["required"] if k not in v]
    if errs:
        return errs
    pid = v["packet_id"]
    if os.path.basename(path) != f"{pid}.json" or not os.path.isdir(f"{H}/packets/{pid}"):
        errs.append("packet_id does not match file name or packet")
        return errs
    md = json.load(open(f"{H}/packets/{pid}/meta.json"))["kind"] == "merge-decision"
    for L in "AB":
        s = v[L]
        for k in SIDE["required"] + (["blockers", "ruling_stated", "ruling_right"] if md else []):
            if k not in s:
                errs.append(f"{L}.{k} missing")
            elif not enum_ok(SIDE["properties"][k], s[k]):
                errs.append(f"{L}.{k} bad value {s[k]!r}")
        for b in s.get("blockers", []) if md else []:
            if b.get("outcome") not in SIDE["properties"]["blockers"]["items"]["properties"]["outcome"]["enum"]:
                errs.append(f"{L}.blockers outcome bad: {b.get('outcome')!r}")
        if s.get("regression") == "yes" and not s.get("regression_note"):
            errs.append(f"{L}.regression_note required")
    c = S["properties"]["cross"]
    for k in c["required"]:
        if k not in v["cross"]:
            errs.append(f"cross.{k} missing")
        elif not enum_ok(c["properties"][k], v["cross"][k]):
            errs.append(f"cross.{k} bad value")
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
