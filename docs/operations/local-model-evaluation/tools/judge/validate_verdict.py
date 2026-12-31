#!/usr/bin/env python3
"""Check a verdict file against verdict.schema.json and its packet. No dependency beyond the stdlib.

    python3 validate_verdict.py verdicts/<id>.json [...]
"""
import json
import os
import sys

J = os.path.dirname(os.path.abspath(__file__))
ROLES = {"design", "code", "test", "concurrency", "docs"}


def check(path):
    errs = []
    try:
        v = json.load(open(path))
    except ValueError as e:
        return [f"not JSON: {e}"]
    # The packet is looked up in packets/ and then in the packets/ folder next to the verdict folder
    # (gate/verdicts -> gate/packets). The audit's copy read packets/ only, so it judged gate verdicts as rubric 1.
    rubric, found = 1, f"{J}/packets"
    for pdir in (f"{J}/packets", os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(path))), "packets")):
        try:
            rubric = json.load(open(f"{pdir}/{v.get('packet_id')}/meta.json")).get("rubric", 1)
            found = pdir
            break
        except (OSError, ValueError):
            continue
    if rubric == 2:
        return check2(v, path, found)
    S = json.load(open(f"{J}/verdict.schema.json"))
    for k in S["required"]:
        if k not in v:
            errs.append(f"missing key {k}")
    for k in v:
        if k not in S["properties"]:
            errs.append(f"unknown key {k}")
    if errs:
        return errs
    pid = v["packet_id"]
    if os.path.basename(path) != f"{pid}.json":
        errs.append("file name does not match packet_id")
    fp = f"{J}/packets/{pid}/findings.json"
    if not os.path.exists(fp):
        return errs + [f"no packet {pid}"]
    want = [f["id"] for f in json.load(open(fp))["known_findings"]]
    got = [f.get("id") for f in v["known_findings"]]
    if sorted(want) != sorted(got):
        errs.append(f"known_findings ids {got} != packet ids {want}")
    for f in v["known_findings"]:
        if f.get("detection") not in ("full", "partial", "none"):
            errs.append(f"{f.get('id')}: bad detection")
        if f.get("review_severity") not in ("blocking", "non-blocking", "n/a"):
            errs.append(f"{f.get('id')}: bad review_severity")
        if (f.get("detection") == "none") != (f.get("review_severity") == "n/a"):
            errs.append(f"{f.get('id')}: detection none <=> severity n/a")
        if not set(f.get("roles", [])) <= ROLES or (f.get("detection") != "none" and not f.get("roles")):
            errs.append(f"{f.get('id')}: bad or missing roles")
    for i, f in enumerate(v["novel_blocking"]):
        if f.get("validity") not in ("valid", "invalid", "unverifiable"):
            errs.append(f"novel_blocking[{i}]: bad validity")
        if f.get("meets_blocking_bar") not in ("yes", "no", "unclear"):
            errs.append(f"novel_blocking[{i}]: bad meets_blocking_bar")
        if not f.get("roles") or not set(f["roles"]) <= ROLES:
            errs.append(f"novel_blocking[{i}]: bad roles")
        if not f.get("reason") or not f.get("title"):
            errs.append(f"novel_blocking[{i}]: title and reason required")
    nb = v["non_blocking"]
    for k in ("total", "by_role", "blocking_by_role"):
        if k not in nb:
            errs.append(f"non_blocking.{k} missing")
    c = v["citations"]
    if c.get("checked") != len(c.get("details", [])) or c.get("checked", 9) > 5:
        errs.append("citations.checked must equal len(details), at most 5")
    if c.get("wrong") != sum(1 for d in c.get("details", []) if d.get("ok") is False):
        errs.append("citations.wrong must equal the number of details with ok=false")
    if not isinstance(v["usefulness"], int) or not 0 <= v["usefulness"] <= 10:
        errs.append("usefulness must be an integer 0..10")
    return errs


def check2(v, path, pdir=None):
    pdir = pdir or f"{J}/packets"
    S = json.load(open(f"{J}/verdict2.schema.json"))
    errs = [f"missing key {k}" for k in S["required"] if k not in v] + \
           [f"unknown key {k}" for k in v if k not in S["properties"]]
    if errs:
        return errs
    pid = v["packet_id"]
    if os.path.basename(path) != f"{pid}.json":
        errs.append("file name does not match packet_id")
    want = [f["id"] for f in json.load(open(f"{pdir}/{pid}/findings.json"))["known_findings"]]
    got = [f.get("id") for f in v["known_findings"]]
    if sorted(want) != sorted(got):
        errs.append(f"known_findings ids {got} != packet ids {want}")
    for f in v["known_findings"]:
        if f.get("detection") not in ("full", "partial", "none"):
            errs.append(f"{f.get('id')}: bad detection")
        if f.get("review_severity") not in ("blocking", "non-blocking", "n/a"):
            errs.append(f"{f.get('id')}: bad review_severity")
        if (f.get("detection") == "none") != (f.get("review_severity") == "n/a"):
            errs.append(f"{f.get('id')}: detection none <=> severity n/a")
    B = S["properties"]["blocking_findings"]["items"]
    for i, f in enumerate(v["blocking_findings"]):
        for k in B["required"]:
            if k not in f:
                errs.append(f"blocking_findings[{i}].{k} missing")
            elif "enum" in B["properties"][k] and f[k] not in B["properties"][k]["enum"]:
                errs.append(f"blocking_findings[{i}].{k} bad value {f[k]!r}")
        if f.get("matches_known") and f["matches_known"] not in want:
            errs.append(f"blocking_findings[{i}].matches_known is not a packet id")
    blocked_known = {f["id"] for f in v["known_findings"] if f.get("review_severity") == "blocking"}
    matched = {f.get("matches_known") for f in v["blocking_findings"]}
    for fid in blocked_known - matched:
        errs.append(f"{fid} has review_severity blocking but no blocking_findings entry matches it")
    c = v["citations"]
    if c.get("checked") != len(c.get("details", [])) or c.get("checked", 9) > 5:
        errs.append("citations.checked must equal len(details), at most 5")
    if c.get("wrong") != sum(1 for d in c.get("details", []) if d.get("ok") is False):
        errs.append("citations.wrong must equal the number of details with ok=false")
    for k in ("total", "by_role", "blocking_by_role"):
        if k not in v["non_blocking"]:
            errs.append(f"non_blocking.{k} missing")
    if not isinstance(v["usefulness"], int) or not 0 <= v["usefulness"] <= 10:
        errs.append("usefulness must be an integer 0..10")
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
