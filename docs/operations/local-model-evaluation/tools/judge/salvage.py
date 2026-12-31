#!/usr/bin/env python3
"""Salvage rule for agentic cells that posted no comment: use the last agent message of the Codex
transcript when it is a finished review, not a progress note.

    python3 salvage.py            # counts per model: posted / salvageable / stub, by failure mode

A message is a review when it is at least 300 characters long and carries a verdict marker (a Conclusion
heading, an Approved / Needs changes / Blocking issues verdict, or the design check lines) and does not end
with an announcement of a next step ("Let me ...", "Now checking ...", trailing colon).
"""
import collections
import json
import os
import re

J = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(J)
RUNS = f"{ROOT}/agentic/runs"
VERDICT = re.compile(r"(?im)^#{2,4} *conclusion|✅|❌|⚠️|\*\*alignment check:?\*\*|^\W*(approved|needs changes|blocking issues)\b")
NEXT_STEP = re.compile(r"(?is)(let me [^.\n]*|now (checking|let me|i(?:'ll| will| need))[^.\n]*|:)\s*$")


def last_message(model, pr, role, rep=1):
    p = f"{RUNS}/{model}/{pr}/{role}/r{rep}/transcript.jsonl"
    msg = ""
    if not os.path.exists(p):
        return msg
    for line in open(p):
        try:
            e = json.loads(line)
        except ValueError:
            continue
        it = e.get("item") or {}
        if e.get("type") == "item.completed" and it.get("type") == "agent_message":
            msg = it.get("text") or ""
    return msg


def is_review(t):
    t = (t or "").strip()
    return len(t) >= 300 and bool(VERDICT.search(t)) and not NEXT_STEP.search(t[-200:])


def review_text(t):
    """Drop a preamble before the first review heading, if there is one."""
    m = re.search(r"(?m)^(#{1,3} [^\n]*Review|\*\*[A-Za-z ]*Review\*\*)", t)
    return t[m.start():] if m else t


def main():
    last = {}
    for line in open(f"{ROOT}/agentic/metrics.jsonl"):
        d = json.loads(line)
        last[(d["model"], str(d["pr"]), d["role"], d.get("rep", 1))] = d
    c = collections.defaultdict(collections.Counter)
    for (model, pr, role, rep), d in sorted(last.items()):
        if d.get("summary_produced"):
            c[model]["posted"] += 1
            continue
        ok = is_review(last_message(model, pr, role, rep))
        c[model]["salvageable" if ok else "stub"] += 1
        c[model][f"{d.get('failure_mode')}:{'salvageable' if ok else 'stub'}"] += 1
    for model, x in sorted(c.items()):
        n = sum(x[k] for k in ("posted", "salvageable", "stub"))
        print(f"{model:22} cells {n}  posted {x['posted']}  salvageable {x['salvageable']}  stub {x['stub']}  "
              f"-> salvaged completion {x['posted'] + x['salvageable']}/{n}   "
              + str({k: v for k, v in x.items() if ':' in k}))


if __name__ == "__main__":
    main()
