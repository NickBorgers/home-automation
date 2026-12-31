#!/usr/bin/env python3
"""Build blind A/B packets for author runs: the candidate diff and the real merged fix, in random order.

    python3 build.py            # one packet per finished run with a commit that has no packet yet
    python3 build.py --rep 2    # packets for repeat 2 (runs/<harness>/<model>/<task>/r2); key entries carry "rep"
    python3 build.py --status   # shows the key (never show to a judge)

Packet: packets/<id>/task.md, A.diff, B.diff, A/before|after/<path>, B/before|after/<path>,
        A.decision.md / B.decision.md (merge-decision tasks), meta.json (context_sha only).
key.json: id -> harness, model, task, which letter is the candidate. JUDGES MUST NEVER READ IT.
Idempotent: a run that already has a packet is skipped and keeps its id and letter order.
"""
import importlib.util
import json
import os
import random
import re
import secrets
import subprocess
import sys

REBUILD = {}  # (harness, model, task) -> existing packet id, filled by --rebuild <id>
H = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(H))
RIG = f"{ROOT}/authors-rig"
PACKETS, KEY = f"{H}/packets", f"{H}/key.json"
_s = importlib.util.spec_from_file_location("arig", f"{RIG}/rig.py")
rig = importlib.util.module_from_spec(_s)
_s.loader.exec_module(rig)
SCRATCH = f"{H}/.scratch.git"
KIND_TEXT = {
    "resolve-issue": "Resolve the issue below: change the code, add a scenario test that fails before the change, update docs.",
    "fix-test-failures": "The pull request's tests failed in CI (log excerpt below). Fix the failure with the smallest correct change.",
    "conflicts": "The pull request branch conflicts with the base branch. Merge the base branch in and resolve the conflicts "
                 "so that both sides' intent survives and the result builds.",
    "merge-decision": "Reviewers commented on the pull request (comments below). Decide which findings are blocking under the "
                      "project's blocking bar, fix those (with a scenario test where behavior changes), and rule GO or NO-GO.",
}


def g(*args, check=True):
    p = subprocess.run(["git", *args], cwd=SCRATCH, capture_output=True, text=True, errors="replace")
    if check and p.returncode != 0:
        raise RuntimeError(f"git {' '.join(args)}: {p.stderr[:500]}")
    return p.stdout


def scratch(res):
    """A bare repo that sees the corpus clone and one run's result.git through alternates."""
    if not os.path.isdir(SCRATCH):
        subprocess.run(["git", "init", "-q", "--bare", SCRATCH], check=True)
    with open(f"{SCRATCH}/objects/info/alternates", "w") as f:
        f.write(f"{rig.BARE}/objects\n" + (f"{res}/objects\n" if res else ""))


def base_tree(t, tip):
    """Tree to diff against: the start, or start merged with main when the tip contains main and start does not."""
    has = lambda x: subprocess.run(["git", "merge-base", "--is-ancestor", t["main"], x], cwd=SCRATCH).returncode == 0
    if has(tip) and not has(t["start"]):
        p = subprocess.run(["git", "merge-tree", "--write-tree", t["start"], t["main"]], cwd=SCRATCH,
                           capture_output=True, text=True)
        return p.stdout.split()[0], True   # tree id, even with conflict markers in it
    return t["start"], False


def patch_id(sha):
    p = subprocess.run(f"git show {sha} | git patch-id --stable", shell=True, cwd=SCRATCH, capture_output=True, text=True)
    return p.stdout.split()[0] if p.stdout.split() else None


def effective_tip(t, cand):
    """Drop tip commits that are replays of base-branch commits (a `pull --rebase` after a merge of main
    flattens the merge into copies of main's commits; they are not the agent's work)."""
    mb = g("merge-base", t["start"], t["main"]).strip()
    main_ids = {patch_id(c) for c in g("rev-list", "--no-merges", f"{mb}..{t['main']}").split()[:200]}
    tip = cand
    while tip != t["start"]:
        parents = g("rev-list", "--parents", "-n", "1", tip).split()[1:]
        if len(parents) != 1 or patch_id(tip) not in main_ids:
            break
        tip = parents[0]
    return tip


def side(d, letter, before, after):
    diff = g("diff", "--no-color", "-M", before, after)
    open(f"{d}/{letter}.diff", "w").write(diff)
    names = [l.split("\t") for l in g("diff", "--name-status", "--no-renames", before, after).splitlines()]
    for st, path in names:
        for which, rev in (("before", before), ("after", after)):
            if (st == "A" and which == "before") or (st == "D" and which == "after"):
                continue
            body = subprocess.run(["git", "show", f"{rev}:{path}"], cwd=SCRATCH, capture_output=True).stdout
            if len(body) > 600_000:
                continue
            p = f"{d}/{letter}/{which}/{path}"
            os.makedirs(os.path.dirname(p), exist_ok=True)
            open(p, "wb").write(body)
    return len(diff.splitlines())


def scrub_decision(text):
    t = re.sub(r"<!--.*?-->", "", text, flags=re.S)
    t = re.sub(r"(?m)^\*\*(Reviewed head|Unfixed blockers|Needs owner decision):\*\*.*\n?", "", t)
    t = re.sub(r"\b[0-9a-f]{7,40}\b", "[sha]", t)
    t = re.sub(r"(?m)^.*(Generated with|Co-Authored-By).*$", "", t)
    return re.sub(r"\n{3,}", "\n\n", t).strip() + "\n"


def task_md(t):
    out = [f"# Task ({t['kind']})", "", KIND_TEXT[t["kind"]], ""]
    if t["kind"] == "resolve-issue":
        out += [f"## Issue: {t['issue']['title']}", "", t["issue"]["body"]]
    else:
        m = t["meta"]
        out += [f"## Pull request: {m['title']}", "", m.get("body") or ""]
    if t["kind"] == "fix-test-failures":
        pr = t["id"].split("-")[1]
        out += ["", "## Failed CI log (excerpt)", "", "```",
                open(f"{rig.AUTH}/fix-test-failures/{pr}/failed-log.excerpt.txt", errors="replace").read(), "```"]
    if t["kind"] == "conflicts":
        out += ["", "## Conflicted files", ""] + [f"- {f}" for f in t["conflicted_files"]]
        out += ["", "The diffs are taken against the automatic merge of the branch with the base branch, so conflict "
                    "markers (<<<<<<<, =======, >>>>>>>) appear on the removed side."]
    if t["kind"] == "merge-decision":
        out += ["", "## Reviewer comments", ""]
        for c in t["comments"]:
            out += [c["body"].strip(), "", "---", ""]
    return "\n".join(out) + "\n"


def build(harness, model, tid, t, rd, key):
    result = rig.jload(f"{rd}/result.json", {})
    cand = result.get("candidate")
    if not cand:
        return None
    scratch(f"{rd}/result.git")
    pid = REBUILD.get((harness, model, tid)) or secrets.token_hex(4)
    d = f"{PACKETS}/{pid}"
    if os.path.isdir(d):
        import shutil
        shutil.rmtree(d)
    os.makedirs(d)
    orig_cand, cand = cand, effective_tip(t, cand)
    cb, synth = base_tree(t, cand)
    if t["kind"] == "conflicts":
        rb, _ = base_tree(t, t["real_fix"])
    else:
        rb = t["real_base"]
    cand_letter = key[pid]["candidate"] if pid in key else random.choice("AB")
    real_letter = "B" if cand_letter == "A" else "A"
    n_c = side(d, cand_letter, cb, cand)
    n_r = side(d, real_letter, rb, t["real_fix"])
    open(f"{d}/task.md", "w").write(task_md(t))
    if t["kind"] == "merge-decision":
        pr = tid.split("-")[1]
        cs = sorted(f for f in os.listdir(rd) if re.fullmatch(r"comment-\d+\.md", f))
        open(f"{d}/{cand_letter}.decision.md", "w").write(
            scrub_decision(open(f"{rd}/{cs[-1]}").read()) if cs else "_(No decision comment was written.)_\n")
        open(f"{d}/{real_letter}.decision.md", "w").write(
            scrub_decision(open(f"{rig.REPLAY}/{pr}/merge-decision.md").read()))
    json.dump({"packet_id": pid, "kind": t["kind"], "context_sha": t["start"],
               "note": "context_sha is the code before either change; each side's touched files are under <letter>/before and <letter>/after"},
              open(f"{d}/meta.json", "w"), indent=1)
    for dp, _, fs in os.walk(d):
        for f in fs:
            os.utime(os.path.join(dp, f), (0, 0))
    key[pid] = {"harness": harness, "model": model, "task": tid, "candidate": cand_letter, "candidate_sha": orig_cand, "judged_tip": cand,
                "real_fix": t["real_fix"], "cand_diff_lines": n_c, "real_diff_lines": n_r, "synthetic_merge_base": synth}
    return pid


def main():
    key = json.load(open(KEY)) if os.path.exists(KEY) else {}
    if "--status" in sys.argv:
        for pid, v in sorted(key.items(), key=lambda kv: (kv[1]["task"], kv[1]["harness"])):
            j = "judged" if os.path.exists(f"{H}/verdicts/{pid}.json") else "PENDING"
            print(pid, v["harness"], v["model"], v["task"], "cand=" + v["candidate"], v["cand_diff_lines"],
                  v["real_diff_lines"], j)
        return
    REP = int(sys.argv[sys.argv.index("--rep") + 1]) if "--rep" in sys.argv else 1
    T = rig.load_tasks()
    if "--rebuild" in sys.argv:   # rebuild one packet in place (same id, same letter order)
        pid = sys.argv[sys.argv.index("--rebuild") + 1]
        v = key[pid]
        REBUILD[(v["harness"], v["model"], v["task"])] = pid
        build(v["harness"], v["model"], v["task"], T[v["task"]], f"{RIG}/runs/{v['harness']}/{v['model']}/{v['task']}/r1", key)
        json.dump(key, open(KEY, "w"), indent=1)
        return
    have = {(v["harness"], v["model"], v["task"]) for v in key.values() if v.get("rep", 1) == REP}
    os.makedirs(PACKETS, exist_ok=True)
    n = 0
    for harness in sorted(os.listdir(f"{RIG}/runs")):
        if harness == "control":   # the rig's scorer-validation runs, not model runs
            continue
        for model in sorted(os.listdir(f"{RIG}/runs/{harness}")):
            for tid, t in T.items():
                rd = f"{RIG}/runs/{harness}/{model}/{tid}/r{REP}"
                if (harness, model, tid) in have or not os.path.exists(f"{rd}/score.json"):
                    continue
                if tid.startswith(("md2c-", "ibc-", "mds-")):   # these have their own builders
                    continue
                pid = build(harness, model, tid, t, rd, key)
                if pid:
                    key[pid]["rep"] = REP
                    n += 1
                    json.dump(key, open(KEY + ".tmp", "w"), indent=1)
                    os.replace(KEY + ".tmp", KEY)
    print(f"built {n}, total {len(key)}")


if __name__ == "__main__":
    main()
