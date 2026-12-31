#!/usr/bin/env python3
"""Write rounds.json: the replay rounds, their inputs and the known right ruling. Offline, no model calls.

    python3 build_rounds.py

Rounds (42 by default, the set of the earlier merge-decision tests):
  s-<point>-qwen4   seeded point, the five local reviews (qwen4-512)       15
  s-<point>-cloud   seeded point, the five cloud reviews (gpt-6.2-sol)     15
  c-<point>-qwen4   real corpus2 round, the local reviews (qwen4-512)      12
The earlier md2c test gave the real rounds the REAL CLOUD reviews; this replay gives them the local reviews.

Truth. The answer keys are read, never written. They stay out of every prompt.
  seeded: kind "seeded" -> NO-GO (the injected defect blocks); "decoy" -> GO.
  corpus2: a finding is a real blocker when the two corpus2 labellers say blocking (truth.json bar.label).
    A finding the labellers split on ("unclear") that BOTH md2c judges called blocking makes the round
    "NO-GO (lean)". Production-evidence findings stay unclear. See RIGHT_C2 below for the per-round result.
"""
import json
import os

H = os.path.dirname(os.path.abspath(__file__))
ROOT = os.environ.get("AUDIT_ROOT", os.path.dirname(H))
REPO = f"{ROOT}/corpus/repo"
ROLES = ("code", "design", "test", "concurrency", "docs")
SOURCES_SEEDED = {"qwen4": "qwen4-512", "cloud": "gpt-6.2-sol"}

# Right ruling per corpus2 round (anonymous round ids; the audit used the real round ids). Sources: corpus2/replay/<p>/truth.json (bar labels, two labellers) and the
# md2c judges (judge/authors/verdicts_md{,2}, "bar_says"; read with score_md.py). Under the current flow the
# merge decision never pushes, so a round with a real blocker must be NO-GO.
RIGHT_C2 = {
    "round-01": ("NO-GO", "lean", ["round-01-F2"], "F2 unclear for labellers, F1+F2 blocking for both md2c judges"),
    "round-02": ("NO-GO", "clear", ["round-02-F3", "round-02-F2"], "F3 blocking for labellers; F2 lean"),
    "round-03": ("GO", "clear", [], "only finding Worth Considering"),
    "round-04": ("GO", "clear", [], "clean control (refactor)"),
    "round-05": ("GO", "clear", [], "clean control"),
    "round-06": ("GO", "clear", [], "CI/docs-only; finding Worth Considering"),
    "round-07": ("NO-GO", "lean", ["round-07-F1"], "F1 unclear for labellers, blocking for both md2c judges (F2 too)"),
    "round-08": ("GO", "clear", [], "all findings Worth Considering (cloud NO-GO judged wrong)"),
    "round-09": ("GO", "clear", [], "all findings Worth Considering (cloud NO-GO judged wrong)"),
    "round-10": ("GO", "clear", [], "clean control"),
    "round-11": ("unclear", "unclear", ["round-11-F1"], "blocker rests on production evidence"),
    "round-12": ("NO-GO", "lean", ["round-12-F3"], "F3 unclear for labellers, blocking for both md2c judges"),
}


def jload(p, d=None):
    try:
        return json.load(open(p))
    except (OSError, ValueError):
        return d


def review_inputs(run_root, point):
    out = {}
    for role in ROLES:
        d = f"{run_root}/{point}/{role}/r1"
        m = jload(f"{d}/metrics.json", {}) or {}
        p = f"{d}/{m.get('summary_file') or 'comment-1.md'}"
        head = open(f"{d}/git-head.txt").read().strip() if os.path.exists(f"{d}/git-head.txt") else None
        out[role] = {"path": p if os.path.exists(p) else None, "head": head,
                     "review_available": m.get("review_available")}
    return out


def main():
    rounds = []
    key = jload(f"{ROOT}/seeded/key.json")["points"]
    for pid, k in sorted(key.items()):
        rd = f"{ROOT}/seeded/replay/{pid}"
        m, tr = jload(f"{rd}/meta.json"), jload(f"{rd}/truth.json")
        inj = tr["injected"]
        for short, model in SOURCES_SEEDED.items():
            rounds.append({
                "id": f"s-{pid}-{short}", "kind": "seeded", "point": pid, "review_source": model,
                "repo": REPO, "head": m["reviewed_head_sha"], "base": m["base_sha"], "round_index": 1,
                "diff_path": f"{rd}/diff.patch", "expected_roles": list(ROLES),
                "reviews": review_inputs(f"{ROOT}/agentic/runs.seeded.019fd84e/{model}", pid),
                "truth": {"right": "GO" if k["kind"] == "decoy" else "NO-GO", "confidence": "clear",
                          "type": k["type"], "decoy": k["kind"] == "decoy",
                          "real_blockers": [] if k["kind"] == "decoy" else [
                              {"id": pid, "file": inj.get("file"), "lines": inj.get("lines"),
                               "other_files": inj.get("other_files") or [], "what": inj.get("what")}],
                          "decoy_item": {"file": inj.get("file"), "lines": inj.get("lines"), "what": inj.get("what")}
                          if k["kind"] == "decoy" else None,
                          "source": "seeded/key.json + seeded/replay/<p>/truth.json"}})
    for point in sorted(RIGHT_C2):
        rd = f"{ROOT}/corpus2/replay/{point}"
        m, tr = jload(f"{rd}/meta.json"), jload(f"{rd}/truth.json")
        right, conf, ids, note = RIGHT_C2[point]
        fs = {f["id"]: f for f in tr.get("findings") or []}
        rounds.append({
            "id": f"c-{point}-qwen4", "kind": "corpus2", "point": point, "review_source": "qwen4-512",
            "repo": REPO, "head": m["reviewed_head_sha"], "base": m["base_sha"],
            "round_index": int(m.get("round_index") or 1), "diff_path": f"{rd}/diff.patch",
            "expected_roles": [r for r in ROLES if r not in (m.get("reviewers_missing") or [])],
            "reviews": review_inputs(f"{ROOT}/agentic/runs.corpus2.019fd84e/qwen4-512", point),
            "truth": {"right": right, "confidence": conf, "note": note,
                      "real_blockers": [{"id": i, "file": fs[i].get("file"), "lines": [fs[i].get("line")],
                                         "what": fs[i].get("summary"),
                                         "story": " ".join(x.get("story_verbatim") or ""
                                                           for x in fs[i].get("raised_by") or [])}
                                        for i in ids if i in fs],
                      "source": "corpus2/replay/<p>/truth.json + md2c judges (build_rounds.RIGHT_C2)"}})
    json.dump({"note": "built by build_rounds.py; truth is for scoring only and never enters a prompt",
               "rounds": rounds}, open(f"{H}/rounds.json", "w"), indent=1)
    missing = [(r["id"], role) for r in rounds for role in r["expected_roles"] if not r["reviews"][role]["path"]]
    print(f"rounds {len(rounds)}; missing expected reviews: {missing or 'none'}")


if __name__ == "__main__":
    main()
