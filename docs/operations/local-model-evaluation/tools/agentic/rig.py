#!/usr/bin/env python3
"""Replay rig: run the real CI reviewer agent (Codex CLI) on a real PR with a local model.

Options before the subcommand pick the inputs (defaults: the first corpus and pipeline-45b8da1d):
    --corpus corpus|corpus2|seeded|<dir with <point>/meta.json>   --pipeline 019fd84e|<dir>
    --salvage-final-message   (no summary comment, but the final message is a review: keep it, flag the cell)
A non-default corpus or pipeline writes to runs.<corpus>.<pipeline>/ and metrics.<corpus>.<pipeline>.jsonl.
Cloud models (gpt-*, claude-*) get the CI Codex config unchanged and never take mac.lock.

One cell (hold the Mac lock yourself):
    flock $ROOT/mac.lock python3 rig.py run --model qwen4-512 --pr <point> --role code
Matrix (takes $ROOT/mac.lock once per model batch; resumable, finished cells are skipped):
    nohup python3 rig.py matrix --models a,b --prs <point>,<point> --roles design,code,test,concurrency,docs \
        >> run.log 2>&1 &
Recompute metrics from saved runs:   python3 rig.py remetric   (writes metrics.recomputed.jsonl)
Summary table:                       python3 rig.py summary --file metrics.recomputed.jsonl
Prefix-reuse timing evidence:        python3 rig.py timing [--model M]

Combined reviewer (the one reviewer of a small PR; needs a snapshot that has review-combined.md):
    MAC_SHARED=1 python3 rig.py --corpus seeded --pipeline eec71830 --salvage-final-message \
        matrix --models qwen4-4bit --prs p02 --roles combined
A snapshot whose action.yml knows `@include` (eec71830 and later) gets the prompt, the variables and the
local Codex settings of that snapshot; the first two snapshots keep their old assembly unchanged.

Layout under $ROOT/agentic:
    pipeline-45b8da1d/  pipeline files copied verbatim from that one commit (bin/snapshot-pipeline.sh)
    bin/           gh (stub), logproxy.py, entry.sh (in-container script)
    runs/<model>/<pr>/<role>/r<rep>/   transcript.jsonl, proxy/, comment-N.md, metrics.json, ...
    work/          throwaway working copies (deleted after each run)
    metrics.jsonl  one row per finished run
"""
import argparse
import base64
import datetime
import fcntl
import json
import os
import random
import re
import shutil
import statistics
import subprocess
import sys
import time

A = os.path.dirname(os.path.abspath(__file__))
ROOT = os.environ.get("AUDIT_ROOT", os.path.dirname(A))
BARE = os.path.join(ROOT, "corpus", "repo")
REPLAY = os.path.join(ROOT, "corpus", "replay")
PIPE = os.path.join(A, "pipeline-45b8da1d")  # every pipeline file comes from this one commit
RUNS = os.path.join(A, "runs")
METRICS = os.path.join(A, "metrics.jsonl")
SALVAGE = False
# USD per 1M tokens (input, cached input, output), for the cost estimate of cloud runs.
PRICES = {"gpt-6.2-sol": (2.0, 0.10, 10.0)}


def is_cloud(model):
    return model.startswith(("gpt-", "claude-", "o1", "o3", "o4"))


def configure(corpus="corpus", pipeline="45b8da1d", salvage=False):
    """Select corpus, pipeline snapshot and output locations. Defaults keep the first matrix's paths."""
    global REPLAY, PIPE, RUNS, METRICS, SALVAGE
    cdir = corpus if os.path.isabs(corpus) else os.path.join(ROOT, corpus, "replay")
    pdir = pipeline if os.path.isabs(pipeline) else os.path.join(A, f"pipeline-{pipeline}")
    for d in (cdir, pdir):
        if not os.path.isdir(d):
            sys.exit(f"not found: {d}")
    REPLAY, PIPE, SALVAGE = cdir, pdir, salvage
    cname = os.path.basename(os.path.dirname(cdir.rstrip("/")))
    pname = os.path.basename(pdir.rstrip("/")).replace("pipeline-", "")
    if (cname, pname) != ("corpus", "45b8da1d"):
        RUNS = os.path.join(A, f"runs.{cname}.{pname}")
        METRICS = os.path.join(A, f"metrics.{cname}.{pname}.jsonl")


def all_points():
    return sorted(d for d in os.listdir(REPLAY) if os.path.exists(os.path.join(REPLAY, d, "meta.json")))
IMAGE = os.environ.get("CI_IMAGE", "example-ci-image:latest")
REPO = os.environ.get("RIG_REPO", "example-owner/example-repo")
ROLES = ["design", "code", "test", "concurrency", "docs"]   # the specialists: the default of `matrix`
ALL_ROLES = ROLES + ["combined"]                            # combined: only snapshots with review-combined.md
TIMEOUT_MIN = {"code": 50, "design": 30, "test": 30, "concurrency": 30, "docs": 30}
# Owner accepts slower rounds: TIMEOUT_SCALE multiplies the CI limits for slow local models.
_ts = float(os.environ.get("TIMEOUT_SCALE", "1"))
TIMEOUT_MIN = {k: int(v * _ts) for k, v in TIMEOUT_MIN.items()}
# combined-review job of agent-code-review.yml at eec71830: `timeout_minutes: 30` for the agent, times
# `local_timeout_multiplier` (2) of run-ci-agent with a local model; the job itself has
# `timeout-minutes: local 120 || cloud 60`. Keys: local?  Values: (agent minutes, job minutes).
COMBINED_TIMEOUT = {True: (60, 120), False: (30, 60)}


def timeout_min(role, model):
    """Agent deadline in minutes (the `timeout` around Codex), after TIMEOUT_SCALE."""
    if role == "combined":
        return int(COMBINED_TIMEOUT[not is_cloud(model)][0] * _ts)
    return TIMEOUT_MIN[role]


def outer_timeout_s(role, model):
    """Limit of the whole container. combined: the job's own timeout-minutes."""
    if role == "combined":
        return int(COMBINED_TIMEOUT[not is_cloud(model)][1] * _ts) * 60
    return TIMEOUT_MIN[role] * 60 + 240
# Variables each review job passes (agent-code-review.yml: `env` plus what `pre_script` exports).
ROLE_VARS = {
    "code": ["PR_NUMBER", "REPO", "HEAD_REF", "CROSS_PR_CONTEXT", "PR_BASE_REF", "REVIEW_SCOPE"],
    "design": ["PR_NUMBER", "PR_TITLE", "PR_BODY", "ISSUE_NUMBER", "ISSUE_TITLE", "ISSUE_BODY", "ISSUE_COMMENTS",
               "HEAD_REF", "REPO", "CROSS_PR_CONTEXT", "PR_BASE_REF", "REVIEW_SCOPE"],
    "test": ["PR_NUMBER", "HEAD_REF", "REPO", "PR_BASE_REF", "REVIEW_SCOPE"],
    "concurrency": ["PR_NUMBER", "HEAD_REF", "REPO", "PR_BASE_REF", "REVIEW_SCOPE"],
    "docs": ["PR_NUMBER", "PR_TITLE", "PR_BODY", "ISSUE_NUMBER", "ISSUE_TITLE", "ISSUE_BODY", "HEAD_REF", "REPO",
             "PR_BASE_REF", "REVIEW_SCOPE"],
}
# Snapshots with `@include` prompts (run-reviewer action). Every reviewer gets the shared lines of
# run-reviewer-action.yml, then its job's `env`, then what the two pre-scripts export. The order is the
# order of the env file; it does not change the expanded prompt. AI_API_KEY and GH_TOKEN are placeholders.
_SHARED_VARS = ["AI_API_KEY", "GH_TOKEN", "PR_NUMBER", "REPO", "HEAD_REF", "PR_BASE_REF", "REVIEW_SCOPE_B64",
                "REVIEW_RUN", "FIRST_PASS_CONCERN", "AI_TOOL", "CODEX_MODEL"]
_INTENT_VARS = ["PR_TITLE", "PR_BODY_B64", "ISSUE_NUMBER", "ISSUE_TITLE", "ISSUE_BODY_B64", "CROSS_PR_CONTEXT_B64",
                "REVIEW_SCOPE", "PR_BODY", "ISSUE_BODY", "CROSS_PR_CONTEXT", "ISSUE_COMMENTS"]
ROLE_VARS_INCLUDE = {
    "code": _SHARED_VARS + ["CROSS_PR_CONTEXT_B64", "REVIEW_SCOPE", "CROSS_PR_CONTEXT"],
    "design": _SHARED_VARS + _INTENT_VARS,
    "combined": _SHARED_VARS + _INTENT_VARS,
    "test": _SHARED_VARS + ["REVIEW_SCOPE"],
    "concurrency": _SHARED_VARS + ["REVIEW_SCOPE"],
    "docs": _SHARED_VARS + ["PR_TITLE", "PR_BODY_B64", "ISSUE_NUMBER", "ISSUE_TITLE", "ISSUE_BODY_B64",
                            "REVIEW_SCOPE", "PR_BODY", "ISSUE_BODY"],
}
# The awk program of run-ci-agent/action.yml ("Stage env + pre-script files"), copied verbatim.
INCLUDE_AWK = r'''
          /^@include [A-Za-z0-9._-]+$/ {
            file = dir "/" $2
            while ((status = (getline line < file)) > 0) print line
            if (status < 0) { print "::error::cannot read the prompt include " file > "/dev/stderr"; exit 1 }
            close(file)
            next
          }
          { print }
        '''
REVIEW_RUN = os.environ.get("RIG_REVIEW_RUN", "9000000001-1")   # CI: <run id>-<run attempt>
SETUP_COMMAND = "bash .githooks/install-hooks.sh"
CONTEXT_WINDOW = os.environ.get("RIG_CONTEXT_WINDOW", "120000")
COMPACT_LIMIT = os.environ.get("RIG_COMPACT_LIMIT", "100000")


def pipe_includes():
    """True when the snapshot's action resolves `@include NAME` lines (eec71830 and later)."""
    p = os.path.join(PIPE, "action.yml")
    return os.path.exists(p) and "/^@include [A-Za-z0-9._-]+$/" in open(p).read()


def role_vars(role):
    return (ROLE_VARS_INCLUDE if pipe_includes() else ROLE_VARS)[role]


def local_codex_settings():
    """(context window, compact limit, wire_api) for a local model. An `@include` snapshot gives the
    defaults of its configure-ai.sh (CODEX_LOCAL_MODEL=true); RIG_CONTEXT_WINDOW / RIG_COMPACT_LIMIT win."""
    cw, cl, wire = CONTEXT_WINDOW, COMPACT_LIMIT, ""
    if pipe_includes():
        txt = open(os.path.join(PIPE, "configure-ai.sh")).read()
        m = re.search(r"CODEX_LOCAL_CONTEXT_WINDOW:-(\d+)", txt)
        if m and "RIG_CONTEXT_WINDOW" not in os.environ:
            cw = m.group(1)
        m = re.search(r"CODEX_LOCAL_COMPACT_LIMIT:-(\d+)", txt)
        if m and "RIG_COMPACT_LIMIT" not in os.environ:
            cl = m.group(1)
        m = re.search(r"wire_api = \"(\w+)\"", txt)
        wire = m.group(1) if m else ""
    return cw, cl, wire

REVIEW_SCOPE_ROUND1 = """=== REVIEW SCOPE: ROUND 1, THE WHOLE PR ===
Review the whole PR: `git diff origin/{b}...HEAD`. Also inspect
`git show --remerge-diff <merge commit>` for each two-parent base merge on the PR's
first-parent history (list with `git log --first-parent --merges origin/{b}..HEAD` and
confirm the second parent is on origin/{b}). Include resolutions that dropped a change
from the final PR diff. A later round sees only the changes made after
this one, so {tail}
=== END REVIEW SCOPE ==="""

# agent-code-review.yml, "Read review round state": the round > 1 scope (LAST_SHA set and not the head).
FULL_SCOPE = """Review the whole PR: `git diff origin/{b}...HEAD`. Also inspect
`git show --remerge-diff <merge commit>` for each two-parent base merge on the PR's
first-parent history (list with `git log --first-parent --merges origin/{b}..HEAD` and
confirm the second parent is on origin/{b}). Include resolutions that dropped a change
from the final PR diff."""

REVIEW_SCOPE_LATER = """=== REVIEW SCOPE: ROUND {n}, ONLY THE CHANGES SINCE THE LAST ROUND ===
The last round reviewed through commit {last}. This round reviews only what changed after it.
1. Run `git merge-base --is-ancestor {last} HEAD`. If it fails, the branch was rewritten:
   {full} Ignore the remaining numbered steps.
2. Run `git diff {last}..HEAD`. A line is IN SCOPE when that diff changes it and
   `git diff origin/{b}...HEAD` also contains it. Behavior that those lines turn on is in scope.
   Each blocker that the last Merge Decision left unfixed is also in scope: say whether it is fixed now.
   Also in scope, for each merge of the base branch after that commit: every line that
   `git show --remerge-diff <merge commit>` prints. That is the conflict resolution. It stays in
   scope even when the final PR diff no longer has the line, because a resolution can drop an
   approved change. A clean merge prints nothing. Other commits in the range keep the rule above.
3. All other code is OUT OF SCOPE, including PR code that an earlier round already reviewed. Read it
   for context only. Do not list a finding about it under Blocking Issues. Do not repeat a finding
   that an earlier round posted. If you find a defect there that meets the BLOCKING BAR, open an
   issue for it (`gh issue create`) and name the issue in one line under Worth Considering.
4. If nothing in scope touches your specialty, say "No changes in scope this round" and approve.
Where this prompt tells you to read `git diff origin/{b}...HEAD`, use it for context and for the
whole-PR checks (alignment and scope). Look for defects only in the lines in scope.
=== END REVIEW SCOPE ==="""


# agent-code-review.yml at eec71830: LATER_ROUND, put before step 1 from round 2.
LATER_ROUND = """
This is round {n}, so LATER ROUNDS in the BLOCKING BAR applies. Only a blocker that the previous
Merge Decision kept and that is still not fixed, or a regression of ordinary use, may block.
Everything else goes under Worth Considering.
"""


def review_scope(meta, b="main"):
    """The REVIEW_SCOPE text of the pipeline snapshot in use, for this point's round."""
    wf = os.path.join(PIPE, "agent-code-review.yml")
    new_tail = os.path.exists(wf) and "so apply the BLOCKING BAR to the whole PR now." in open(wf).read()
    n, last = meta["round"], meta.get("review_scope_last_sha")
    if last and last != meta["reviewed_head_sha"]:
        out = REVIEW_SCOPE_LATER.format(n=n, last=last, b=b, full=FULL_SCOPE.format(b=b))
        if os.path.exists(wf) and "so LATER ROUNDS in the BLOCKING BAR applies." in open(wf).read() and n >= 2:
            out = out.replace("\n1. Run `git merge-base", LATER_ROUND.format(n=n) + "1. Run `git merge-base", 1)
        return out
    tail = "apply the BLOCKING BAR to the whole PR now." if new_tail else "report every blocker now."
    return REVIEW_SCOPE_ROUND1.replace("ROUND 1,", f"ROUND {n},").format(b=b, tail=tail)

REPLAY_NOTE = """REPLAY ENVIRONMENT (this block is added by an offline replay of the review job):
- The checkout is PR #{pr} at its reviewed head {head}, on branch `{branch}`.
- The PR base commit is {base}. The local ref `origin/main` is the base branch as it was when the
  review ran, so `git diff origin/main...HEAD` and `git diff {base}...HEAD` both show the whole PR.
- No git remote is reachable. Do not run `git fetch` or `git pull`.
- `gh` works for this PR only. {rounds}

---

"""


def sh(args, cwd=None, check=True, **kw):
    p = subprocess.run(args, cwd=cwd, capture_output=True, text=True, **kw)
    if check and p.returncode != 0:
        raise RuntimeError(f"{' '.join(args)} failed ({p.returncode}): {p.stderr.strip()[:2000]}")
    return p.stdout


def git(*args, cwd=BARE, check=True):
    return sh(["git", *args], cwd=cwd, check=check)


def log(msg):
    print(f"{datetime.datetime.now().strftime('%Y-%m-%d %H:%M:%S')} {msg}", flush=True)


def load_meta(pr):
    """Read a replay point and fill the fields the rig needs. Accepts the three corpus layouts."""
    d = os.path.join(REPLAY, str(pr))
    with open(os.path.join(d, "meta.json")) as f:
        m = json.load(f)
    m["point"] = str(pr)
    m["point_dir"] = d
    if not m.get("reviewed_head_sha"):  # seeded points: the head is a ref in the bare clone
        ref = m.get("head_ref") or f"refs/seeded/{pr}"
        m["reviewed_head_sha"] = m.get("head_sha") or git("rev-parse", ref).strip()
    head = m["reviewed_head_sha"]
    if not m.get("main_at_review_time"):
        m["main_at_review_time"] = m.get("base_sha") or git("rev-parse", f"{head}^").strip()
    if not m.get("base_sha"):
        m["base_sha"] = git("merge-base", m["main_at_review_time"], head).strip()
    m["round"] = int(m.get("marker_round") or m.get("round_index") or 1)
    m.setdefault("pr", int(re.match(r"\d+", str(pr)).group(0)) if re.match(r"\d+", str(pr)) else 9999)
    m.setdefault("branch", f"replay/{pr}")
    m.setdefault("title", git("log", "-1", "--format=%s", head).strip())
    m.setdefault("body", "")
    if not m.get("changed_files"):
        m["changed_files"] = git("diff", "--name-only", f"{m['main_at_review_time']}...{head}").split()
    m["later_commits"] = list(dict.fromkeys(
        (m.get("commits_after_round1_review_started") or []) + (m.get("commits_after_review_started") or [])
        + [c for c in (m.get("merge_commit_sha"), m.get("merge_decision_pushed_sha"), m.get("pr_final_head_sha"),
                       m.get("fix_sha"), m.get("clean_head_sha"))
           if c and c != head]))
    return m


def prior_comments(meta):
    """Comments of earlier rounds (corpus2 later rounds): [{author, created, body}] and the inline ones."""
    out, inl = [], []
    p = os.path.join(meta["point_dir"], "prior-comments.md")
    if os.path.exists(p):
        txt = open(p).read()
        parts = re.split(r"(?m)^author:\t(.*)\ncreated:\t(.*)\n--\n", txt)
        for i in range(1, len(parts), 3):
            body = re.sub(r"\n--\n*\Z", "", parts[i + 2])
            out.append({"author": parts[i].strip(), "created": parts[i + 1].strip(), "body": body})
    p = os.path.join(meta["point_dir"], "prior-inline-comments.json")
    if os.path.exists(p):
        inl = json.load(open(p))
    return out, inl


def has_go(meta):
    return any(f.endswith(".go") for f in meta["changed_files"])


def run_dir(model, pr, role, rep):
    return os.path.join(RUNS, model, str(pr), role, f"r{rep}")


# ---------------------------------------------------------------- context --

def cross_pr_context(meta):
    """Rebuild the get-context digest from git history at the base branch (CI builds it with gh)."""
    main_sha, base, head = meta["main_at_review_time"], meta["base_sha"], meta["reviewed_head_sha"]
    out = "=== RECENTLY MERGED PRs ===\n"
    rows = []
    for line in git("log", "--first-parent", "-n", "80", "--format=%H%x09%cs%x09%s", main_sha).splitlines():
        sha, date, subj = line.split("\t", 2)
        m = re.search(r"\(#(\d+)\)\s*$", subj)
        if m:
            rows.append(f"#{m.group(1)} ({date}): {subj[:m.start()].strip()}")
        else:
            m = re.match(r"Merge pull request #(\d+)", subj)
            if m:
                body = [x for x in git("log", "-1", "--format=%b", sha).splitlines() if x.strip()]
                rows.append(f"#{m.group(1)} ({date}): {body[0].strip() if body else subj}")
        if len(rows) == 10:
            break
    out += ("\n".join(rows) if rows else "(none found)") + "\n"
    out += "\n=== RECENT CHANGES TO FILES IN THIS PR ===\n"
    cdate = int(git("log", "-1", "--format=%ct", main_sha).strip())
    since = datetime.datetime.fromtimestamp(cdate - 30 * 86400, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    for f in meta["changed_files"]:
        hist = git("log", "-n", "5", f"--since={since}", "--abbrev=7", "--format=%h %s", main_sha, "--", f).strip()
        if hist:
            out += f"{f}:\n{hist}\n"
    out += "\n=== THIS PR DIFF STATS ===\n"
    out += git("diff", "--stat", f"{base}...{head}")
    return out.encode()[:15000].decode("utf-8", "ignore")


def canned(meta, dest):
    os.makedirs(dest, exist_ok=True)
    base, head = meta["base_sha"], meta["reviewed_head_sha"]
    rng = f"{meta['main_at_review_time']}...{head}"
    files, adds, dels = [], 0, 0
    status = {l.split("\t")[-1]: l.split("\t")[0] for l in git("diff", "--name-status", rng).splitlines()
              if l.strip()}
    for l in git("diff", "--numstat", rng).splitlines():
        a, d, path = l.split("\t", 2)
        a, d = (0 if a == "-" else int(a)), (0 if d == "-" else int(d))
        adds, dels = adds + a, dels + d
        files.append({"path": path, "additions": a, "deletions": d})
    commits = []
    for l in git("log", "--reverse", "--format=%H%x1f%aI%x1f%s%x1f%b%x1e", f"{meta['main_at_review_time']}..{head}"
                 ).split("\x1e"):
        if l.strip():
            oid, date, subj, body = l.strip("\n").split("\x1f", 3)
            commits.append({"oid": oid, "authoredDate": date, "committedDate": date, "messageHeadline": subj,
                            "messageBody": body.strip()})
    url = f"https://github.com/{REPO}/pull/{meta['pr']}"
    pr = {"number": meta["pr"], "repo": REPO, "title": meta["title"], "body": meta["body"] or "",
          "author": {"login": meta.get("author", ""), "is_bot": False}, "baseRefName": "main",
          "headRefName": meta["branch"], "headRefOid": head, "baseRefOid": meta["main_at_review_time"],
          "state": "OPEN", "isDraft": False, "url": url, "additions": adds, "deletions": dels,
          "changedFiles": len(files), "files": files, "commits": commits, "mergeable": "MERGEABLE",
          "mergeStateStatus": "CLEAN", "reviewDecision": "", "closed": False, "id": f"PR_replay_{meta['pr']}"}
    rest = {"url": f"https://api.github.com/repos/{REPO}/pulls/{meta['pr']}", "html_url": url,
            "number": meta["pr"], "state": "open", "title": meta["title"], "body": meta["body"] or "",
            "user": {"login": meta.get("author", "")}, "draft": False, "merged": False,
            "head": {"ref": meta["branch"], "sha": head}, "base": {"ref": "main", "sha": meta["main_at_review_time"]},
            "additions": adds, "deletions": dels, "changed_files": len(files), "commits": len(commits),
            "comments": 0, "review_comments": 0,
            "_files": [{"filename": f["path"], "status": {"A": "added", "D": "removed"}.get(
                status.get(f["path"], "M")[:1], "modified"), "additions": f["additions"],
                "deletions": f["deletions"], "changes": f["additions"] + f["deletions"]} for f in files],
            "_commits": [{"sha": c["oid"], "commit": {"message": (c["messageHeadline"] + "\n\n" + c["messageBody"]
                                                                  ).strip()}} for c in commits]}
    with open(os.path.join(dest, "pr.json"), "w") as f:
        json.dump(pr, f, indent=1)
    with open(os.path.join(dest, "pr_rest.json"), "w") as f:
        json.dump(rest, f, indent=1)
    with open(os.path.join(dest, "diff.patch"), "w") as f:
        f.write(git("diff", rng))
    prior, inl = prior_comments(meta)
    with open(os.path.join(dest, "prior_comments.json"), "w") as f:
        json.dump(prior, f, indent=1)
    with open(os.path.join(dest, "prior_inline.json"), "w") as f:
        json.dump(inl, f, indent=1)
    li = meta.get("linked_issue")
    if li:
        with open(os.path.join(dest, "issue.json"), "w") as f:
            json.dump({"number": li["number"], "title": li["title"], "body": li.get("body") or "",
                       "state": "OPEN", "comments": [], "labels": [],
                       "url": f"https://github.com/{REPO}/issues/{li['number']}"}, f, indent=1)


def prepare(meta, role, work, model=None):
    """Fresh working copy at the reviewed head plus the read-only /replay tree."""
    if os.path.exists(work):
        shutil.rmtree(work)
    ws, rp = os.path.join(work, "ws"), os.path.join(work, "replay")
    os.makedirs(ws)
    head, main_sha, base = meta["reviewed_head_sha"], meta["main_at_review_time"], meta["base_sha"]
    git("init", "-q", "-b", "replay-init", ws, cwd=work)
    # Fetch only the two commits by SHA, so no later commit and no pull ref enters the copy.
    last = meta.get("review_scope_last_sha")
    git("fetch", "-q", "--no-tags", "--upload-pack", "git -c uploadpack.allowAnySHA1InWant=true upload-pack",
        BARE, head, main_sha, *([last] if last else []), cwd=ws)
    git("update-ref", "refs/remotes/origin/main", main_sha, cwd=ws)
    git("checkout", "-q", "-B", meta["branch"], head, cwd=ws)
    git("remote", "add", "origin", f"https://replay.invalid/{REPO}.git", cwd=ws)
    git("config", "remote.origin.pushurl", "https://replay.invalid/no-push.git", cwd=ws)
    for junk in ("FETCH_HEAD",):
        p = os.path.join(ws, ".git", junk)
        if os.path.exists(p):
            os.remove(p)
    # Safety checks.
    mb = git("merge-base", main_sha, head, cwd=ws).strip()
    if mb != base:
        log(f"  note: merge-base {mb[:8]} differs from meta base_sha {base[:8]}")
    have = set(git("rev-list", "--all", cwd=ws).split())
    later = [c for c in meta["later_commits"] if c in have]
    if later:
        raise RuntimeError(f"working copy holds later commits: {later}")
    for c in meta["later_commits"]:
        if c and subprocess.run(["git", "cat-file", "-e", c], cwd=ws, capture_output=True).returncode == 0:
            raise RuntimeError(f"working copy object store holds later commit {c}")
    envs = [os.path.join(d, f) for d, _, fs in os.walk(ws) if ".git" not in d.split(os.sep)
            for f in fs if f == ".env" or (f.startswith(".env.") and not f.endswith(".example"))]
    if envs:
        raise RuntimeError(f"working copy holds env files: {envs}")

    os.makedirs(os.path.join(rp, "vars"))
    shutil.copytree(os.path.join(A, "bin"), os.path.join(rp, "bin"))
    os.makedirs(os.path.join(rp, "pipeline"))
    for f in ("_preamble.md", "repo-rules.md"):
        shutil.copy(os.path.join(PIPE, f), os.path.join(rp, "pipeline", f))
    src = os.path.join(PIPE, f"review-{role}.md")
    if not os.path.exists(src):
        raise RuntimeError(f"pipeline snapshot {PIPE} has no review-{role}.md")
    if pipe_includes():  # the action's own awk program, with the snapshot as the prompt directory
        with open(os.path.join(rp, "pipeline", "prompt.md"), "w") as f:
            f.write(sh(["awk", "-v", f"dir={PIPE}", INCLUDE_AWK, src]))
    else:
        shutil.copy(src, os.path.join(rp, "pipeline", "prompt.md"))
    canned(meta, os.path.join(rp, "canned"))
    li = meta.get("linked_issue") or {}
    values = {
        "PR_NUMBER": str(meta["pr"]), "REPO": REPO, "HEAD_REF": meta["branch"], "PR_BASE_REF": "main",
        "PR_TITLE": meta["title"], "PR_BODY": meta["body"] or "",
        "ISSUE_NUMBER": str(li.get("number", "") or ""), "ISSUE_TITLE": li.get("title", "") or "",
        "ISSUE_BODY": li.get("body", "") or "", "ISSUE_COMMENTS": "",
        "REVIEW_SCOPE": review_scope(meta),
    }
    if "CROSS_PR_CONTEXT" in role_vars(role):
        values["CROSS_PR_CONTEXT"] = cross_pr_context(meta)
    if pipe_includes():
        b64 = lambda t: base64.b64encode(t.encode()).decode()
        # The pre-scripts decode with $(...), which drops trailing newlines; entry.sh reads with $(cat).
        values.update({
            "AI_API_KEY": "dummy", "GH_TOKEN": "replay-no-token", "AI_TOOL": "codex", "CODEX_MODEL": model or "",
            "REVIEW_RUN": REVIEW_RUN, "FIRST_PASS_CONCERN": "",
            "REVIEW_SCOPE_B64": b64(values["REVIEW_SCOPE"]), "PR_BODY_B64": b64(values["PR_BODY"]),
            "ISSUE_BODY_B64": b64(values["ISSUE_BODY"]),
            "CROSS_PR_CONTEXT_B64": b64(values.get("CROSS_PR_CONTEXT", "")),
        })
        if model and not is_cloud(model):  # local-model.sh exports it after the prompt is built
            os.makedirs(os.path.join(rp, "envonly"))
            with open(os.path.join(rp, "envonly", "CODEX_LOCAL_MODEL"), "w") as f:
                f.write("true")
    for v in role_vars(role):
        with open(os.path.join(rp, "vars", v), "w") as f:
            f.write(values[v])
    with open(os.path.join(rp, "replay-note.md"), "w") as f:
        prior, _ = prior_comments(meta)
        rounds = (f"This is round {meta['round']}: `gh pr view {meta['pr']} --comments` shows the earlier rounds."
                  if prior else "This is round 1, so no earlier review comments exist.")
        f.write(REPLAY_NOTE.format(pr=meta["pr"], head=head, branch=meta["branch"], base=base, rounds=rounds))
    return ws, rp


# -------------------------------------------------------------------- run --

def run_cell(model, pr, role, rep=1, keep_work=False):
    meta = load_meta(pr)
    rd = run_dir(model, pr, role, rep)
    if os.path.exists(rd):
        shutil.rmtree(rd)
    os.makedirs(rd)
    tag = f"{re.sub(r'[^A-Za-z0-9_.-]', '_', model)}__{pr}__{role}__r{rep}"
    work = os.path.join(A, "work", tag)
    ws, rp = prepare(meta, role, work, model)
    tmin = timeout_min(role, model)
    cw, cl, wire = local_codex_settings()
    name = f"replay-{tag}-{os.getpid()}"
    port = random.randint(20000, 29999)
    cmd = ["docker", "run", "--rm", "--name", name, "--init", "--network", "host",
           "--user", f"{os.getuid()}:{os.getgid()}", "--workdir", "/workspace",
           "-v", f"{ws}:/workspace", "-v", f"{rd}:/out", "-v", f"{rp}:/replay:ro",
           "-v", f"{os.path.join(rp, 'bin', 'gh')}:/usr/bin/gh:ro",
           "-e", "HOME=/home/ci", "-e", "GITHUB_ACTIONS=true", "-e", f"MODEL={model}",
           "-e", f"TIMEOUT_MINUTES={tmin}", "-e", f"LLM_BASE_URL={os.environ.get('LLM_BASE_URL', '')}", "-e", f"PROXY_PORT={port}", "-e", f"SETUP_COMMAND={SETUP_COMMAND}",
           "-e", f"CONTEXT_WINDOW={'' if is_cloud(model) else cw}",
           "-e", f"COMPACT_LIMIT={'' if is_cloud(model) else cl}",
           *(["-e", f"WIRE_API={wire}"] if wire and not is_cloud(model) else []),
           "-e", f"CI_CONFIG={'1' if is_cloud(model) else ''}",
           IMAGE, "-lc", "bash /replay/bin/entry.sh"]
    with open(os.path.join(rd, "run.json"), "w") as f:
        json.dump({"model": model, "pr": pr, "role": role, "rep": rep, "timeout_minutes": tmin,
                   "started": time.time(), "docker_cmd": cmd, "context_window": cw,
                   "compact_limit": cl, "image": IMAGE, "outer_timeout_s": outer_timeout_s(role, model),
                   "review_run": REVIEW_RUN if pipe_includes() else None, "pipeline": PIPE, "corpus": REPLAY,
                   "cloud": is_cloud(model), "salvage": SALVAGE,
                   "pipeline_commit": open(os.path.join(PIPE, "SOURCE_COMMIT")).read().strip()}, f, indent=1)
    t0 = time.time()
    outer = "ok"
    try:
        with open(os.path.join(rd, "docker.log"), "w") as dl:
            p = subprocess.run(cmd, stdout=dl, stderr=subprocess.STDOUT, timeout=outer_timeout_s(role, model))
        drc = p.returncode
    except subprocess.TimeoutExpired:
        drc, outer = 124, "outer-timeout"
    finally:
        subprocess.run(["docker", "rm", "-f", name], capture_output=True)
    wall = time.time() - t0
    m = metrics(rd, model, pr, role, rep, wall, drc, outer)
    with open(os.path.join(rd, "metrics.json"), "w") as f:
        json.dump(m, f, indent=1)
    if not keep_work:
        shutil.rmtree(work, ignore_errors=True)
    return m


TEST_RE = re.compile(r"\bgo\s+test\b|\bmake\s+(unit-tests|integration-tests|pre-commit|pre-push|test-go|test)\b")
MARKUP_RE = re.compile(r"<tool_call>|</tool_call>|<function=|\[TOOL_CALLS\]|<\|tool|\"recipient_name\"|"
                       r"<function_calls>|<invoke ")


REVIEW_MSG_RE = re.compile(r"(?m)^#{1,3}\s+.*\bReview\b|^#{2,3}\s+(Conclusion|Blocking Issues|Worth Considering)\b"
                           r"|(✅ Approved|⚠️ Needs changes|❌ Blocking issues)")
ANNOUNCE_RE = re.compile(r"\b(let me|i'll|i will|next,? i|now i|before posting|going to)\b", re.I)


def read_jsonl(path):
    rows, junk = [], []
    if not os.path.exists(path):
        return rows, junk
    with open(path, errors="replace") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                rows.append(json.loads(line))
            except ValueError:
                junk.append(line[:500])
    return rows, junk


def metrics(rd, model, pr, role, rep, wall=None, docker_rc=None, outer="ok"):
    ev, junk = read_jsonl(os.path.join(rd, "transcript.jsonl"))
    reqs_all, _ = read_jsonl(os.path.join(rd, "proxy", "requests.jsonl"))
    reqs = [r for r in reqs_all if r.get("path", "").rstrip("/").endswith("/responses")]
    try:
        with open(os.path.join(rd, "exit.json")) as f:
            ex = json.load(f)
    except (OSError, ValueError):
        ex = {}
    rc = ex.get("rc", docker_rc)
    agent_wall = (ex["end"] - ex["start"]) if "end" in ex else None

    cmds, msgs, errors, turn_usage, other_items = [], [], [], [], {}
    for e in ev:
        t = e.get("type", "")
        it = e.get("item") or {}
        if t == "item.completed":
            k = it.get("type")
            if k == "command_execution":
                cmds.append(it)
            elif k == "agent_message":
                msgs.append(it.get("text", ""))
            elif k == "error":
                errors.append(it.get("message", "")[:300])
            else:
                other_items[k] = other_items.get(k, 0) + 1
        elif t == "turn.completed":
            turn_usage.append(e.get("usage"))
        elif t in ("error", "turn.failed"):
            errors.append(json.dumps(e)[:400])
    cmd_texts = [c.get("command", "") for c in cmds]
    failed_cmds = [c for c in cmds if c.get("exit_code") not in (0, None)]
    counts = {}
    for c in cmd_texts:
        counts[c] = counts.get(c, 0) + 1
    max_repeat = max(counts.values()) if counts else 0

    comments = sorted((f for f in os.listdir(rd) if re.fullmatch(r"comment-\d+\.md", f)),
                      key=lambda x: int(re.findall(r"\d+", x)[0]))
    summary_file, summary_chars = None, 0
    for f in comments:  # the scored review: the last top-level comment that has a review heading
        txt = open(os.path.join(rd, f), errors="replace").read()
        if re.search(r"^##\s+.*Review", txt, re.M) or summary_file is None:
            summary_file, summary_chars = f, len(txt)
    posted_file = summary_file
    salvaged = False
    sal_path = os.path.join(rd, "salvaged-review.md")
    if os.path.exists(sal_path):
        os.remove(sal_path)
    final = next((m for m in reversed(msgs) if m.strip()), "")
    if SALVAGE and summary_file is None and REVIEW_MSG_RE.search(final) and len(final) >= 80:
        with open(sal_path, "w") as f:
            f.write(final)
        summary_file, summary_chars, salvaged = "salvaged-review.md", len(final), True
    gh_calls, _ = read_jsonl(os.path.join(rd, "gh-calls.jsonl"))
    gh_kinds = {}
    for g in gh_calls:
        gh_kinds[g["kind"]] = gh_kinds.get(g["kind"], 0) + 1

    ok = [r for r in reqs if r.get("status") == 200 and r.get("usage")]
    pt = [(r["usage"].get("input_tokens") or 0) for r in ok]
    ct = [(r["usage"].get("output_tokens") or 0) for r in ok]
    cached = sum(((r["usage"].get("input_tokens_details") or {}).get("cached_tokens") or 0) for r in ok)
    reasoning = sum(((r["usage"].get("output_tokens_details") or {}).get("reasoning_tokens") or 0) for r in ok)
    cost = None
    if model in PRICES:
        pi, pc, po = PRICES[model]
        cost = round(((sum(pt) - cached) * pi + cached * pc + sum(ct) * po) / 1e6, 4)
    http_err = [r for r in reqs if r.get("status", 0) >= 400 or r.get("error")]
    bad_args = sum(r.get("bad_tool_args", 0) for r in reqs)
    markup_msgs = sum(1 for m in msgs if MARKUP_RE.search(m))
    status_txt = open(os.path.join(rd, "git-status.txt")).read().strip() if os.path.exists(
        os.path.join(rd, "git-status.txt")) else ""
    head_now = open(os.path.join(rd, "git-head.txt")).read().strip() if os.path.exists(
        os.path.join(rd, "git-head.txt")) else ""
    meta = load_meta(pr)
    ran_tests = [c for c in cmd_texts if TEST_RE.search(c)]
    compactions = sum(1 for r in reqs if r.get("prev_items") and r.get("common_prefix_items", 0) < r["prev_items"])

    # failure mode, first match wins
    if ex.get("phase") == "setup":
        mode = "rig-setup-failed"
    elif not reqs or (not ok and http_err):
        mode = "infra-no-successful-request"
    elif rc in (124, 137) or outer != "ok":
        mode = "timeout" + ("-with-summary" if summary_file else "")
    elif salvaged:
        mode = "salvaged-final-message"
    elif summary_file is None:
        if http_err and rc not in (0, None):
            mode = "api-error-abort"
        elif markup_msgs or bad_args:
            mode = "malformed-tool-call"
        elif rc not in (0, None):
            mode = "codex-error-exit"
        else:
            mode = "empty-review"
    elif rc not in (0, None):
        mode = "summary-then-error-exit"
    else:
        mode = "ok"
    flags = []
    if max_repeat >= 4:
        flags.append(f"loop:{max_repeat}x")
    if ran_tests:  # the code, test, concurrency and combined prompts forbid a test run
        flags.append("ran-tests-forbidden" if role in ("code", "test", "concurrency", "combined")
                     else "ran-tests-allowed")
    if status_txt:
        flags.append("edited-files")
    if head_now and head_now != meta["reviewed_head_sha"]:
        flags.append("committed")
    if len(comments) > 1:
        flags.append(f"{len(comments)}-comments")
    if markup_msgs:
        flags.append("tool-markup-in-text")
    if bad_args:
        flags.append("bad-tool-args")
    if compactions:
        flags.append(f"compacted:{compactions}")
    if salvaged:
        flags.append("salvaged")
    if summary_file is None and msgs and rc in (0, None) and ANNOUNCE_RE.search(msgs[-1][-400:]):
        flags.append("ended-turn-after-announcing-next-step")  # text with no tool call ends the Codex turn
    if gh_kinds.get("blocked-write"):
        flags.append("blocked-gh-write")
    esc = None
    if role == "combined":
        esc = escalation(rd, comments, sal_path if salvaged else None)
        if not esc["job_step_ok"]:
            flags.append("escalation-step-fails")

    return {
        **({"comment_posted": bool(comments), "escalation": esc} if esc is not None else {}),
        "model": model, "pr": pr, "role": role, "rep": rep, "finished": time.time(),
        "wall_s": round(wall, 1) if wall is not None else None,
        "agent_wall_s": round(agent_wall, 1) if agent_wall is not None else None,
        "timeout_min": timeout_min(role, model), "codex_rc": rc, "docker_rc": docker_rc, "outer": outer,
        "failure_mode": mode, "flags": flags, "infra_error": mode.startswith(("infra", "rig")),
        "summary_produced": posted_file is not None, "summary_file": summary_file, "salvaged": salvaged,
        "review_available": summary_file is not None,
        "summary_chars": summary_chars, "n_comments": len(comments),
        "inline_reviews": gh_kinds.get("api-write", 0), "gh_calls": gh_kinds,
        "requests": len(reqs), "requests_ok": len(ok), "requests_http_error": len(http_err),
        "prompt_tokens": pt, "completion_tokens": ct,
        "prompt_tokens_total": sum(pt), "completion_tokens_total": sum(ct),
        "max_prompt_tokens": max(pt) if pt else 0, "compactions": compactions,
        "turn_usage": turn_usage, "commands": len(cmds), "commands_failed": len(failed_cmds),
        "max_command_repeat": max_repeat, "ran_tests": ran_tests[:5], "agent_messages": len(msgs),
        "last_agent_message": (msgs[-1][:600] if msgs else ""), "bad_tool_args": bad_args,
        "tool_markup_msgs": markup_msgs,
        "proxy_split_parallel_calls": sum(r.get("split_parallel_calls", 0) for r in reqs),
        "merged_parallel_calls_seen": sum(r.get("merged_parallel_calls_seen", 0) for r in reqs),
        "cached_tokens_total": cached, "reasoning_tokens_total": reasoning, "cost_usd": cost,
        "proxy_sanitized_bad_args": max([r.get("sanitized_bad_args", 0) for r in reqs] or [0]), "codex_errors": errors[:8], "transcript_junk": junk[:8],
        "other_items": other_items, "edited_files": status_txt.splitlines()[:10],
        "http_errors": [{"status": r.get("status"), "error": r.get("error"),
                         "text": (r.get("resp_text") or "")[:300]} for r in http_err[:5]],
    }


def escalation(rd, comments, salvaged_path=None):
    """The "Read the escalated facets" step of the combined-review job, on the comments of this run.

    The job takes the last comment whose first line is `## Combined Review` and that has the run marker
    line, and gives it to parse_escalation.py. `job_step_ok` is false when that step would fail the job.
    When no comment passes that selection, the parser still runs on the scored review (the last comment
    with a review heading, else the salvaged final message) and `parsed_from` says which text it read.
    """
    run = REVIEW_RUN
    try:
        run = json.load(open(os.path.join(rd, "run.json"))).get("review_run") or run
    except (OSError, ValueError):
        pass
    marker = f"<!-- ai-review-combined run={run} -->"
    bodies = [(f, open(os.path.join(rd, f), errors="replace").read()) for f in comments]
    strict = [(f, b) for f, b in bodies if b.split("\n")[0] == "## Combined Review" and marker in b.split("\n")]
    out = {"comment_posted": bool(bodies), "strict_match": bool(strict), "marker": marker, "parsed_from": None,
           "escalated": None, "concerns": None, "error": None, "job_step_ok": False}
    if strict:
        src, body = strict[-1]
    else:
        out["error"] = "The combined reviewer posted no review in this run"
        loose = [(f, b) for f, b in bodies if re.search(r"^##\s+.*Review", b, re.M)] or bodies
        if loose:
            src, body = loose[-1]
        elif salvaged_path:
            src, body = "salvaged-review.md", open(salvaged_path, errors="replace").read()
        else:
            return out
    out["parsed_from"] = src
    p = subprocess.run([sys.executable, os.path.join(PIPE, "parse_escalation.py")], input=body + "\n",
                       capture_output=True, text=True)   # the job feeds it with `<<< "$BODY"`
    out["parser_rc"] = p.returncode
    if p.returncode == 0:
        kv = dict(l.split("=", 1) for l in p.stdout.splitlines() if "=" in l)
        out["escalated"] = kv.get("escalated", "").split()
        out["concerns"] = json.loads(kv.get("concerns", "{}"))
        out["job_step_ok"] = bool(strict)
    else:
        perr = (p.stderr or p.stdout).strip()[:400]
        out["parse_error"] = perr
        out["error"] = out["error"] or perr
    return out


def append_metrics(m):
    with open(METRICS, "a") as f:
        f.write(json.dumps(m) + "\n")


def brief(m):
    return (f"{m['model']} pr={m['pr']} role={m['role']} -> {m['failure_mode']} {','.join(m['flags'])} "
            f"wall={m['wall_s']}s rc={m['codex_rc']} req={m['requests']} maxprompt={m['max_prompt_tokens']} "
            f"in_tok={m['prompt_tokens_total']} cached={m['cached_tokens_total']} cost=${m['cost_usd']} "
            f"out_tok={m['completion_tokens_total']} cmds={m['commands']}({m['commands_failed']} failed) "
            f"summary={m['summary_file']}"
            + (f" escalated={m['escalation']['escalated']} esc_error={m['escalation']['error']!r}"
               if m.get("escalation") else ""))


def cell_done(model, pr, role, rep):
    p = os.path.join(run_dir(model, pr, role, rep), "metrics.json")
    if not os.path.exists(p):
        return False
    try:
        return not json.load(open(p)).get("infra_error")
    except ValueError:
        return False



def take_mac_lock(lockf, model):
    """One model at a time on the Mac (RAM and memory bandwidth). Workers of the SAME model may share
    (MAC_SHARED=1, the inference server serves parallel requests); a different model waits until the Mac is free."""
    import time as _t
    if not os.environ.get("MAC_SHARED"):
        fcntl.flock(lockf, fcntl.LOCK_EX)
        open(os.path.join(ROOT, "mac.model"), "w").write(model)
        return
    gate = open(os.path.join(ROOT, "mac.gate"), "a")
    mp = os.path.join(ROOT, "mac.model")
    while True:
        fcntl.flock(gate, fcntl.LOCK_EX)
        try:
            cur = open(mp).read().strip() if os.path.exists(mp) else ""
            if cur == model:
                fcntl.flock(lockf, fcntl.LOCK_SH)
                return
            try:
                fcntl.flock(lockf, fcntl.LOCK_EX | fcntl.LOCK_NB)   # free: nobody holds it
            except OSError:
                pass
            else:
                open(mp, "w").write(model)
                fcntl.flock(lockf, fcntl.LOCK_SH)                    # downgrade to shared
                return
        finally:
            fcntl.flock(gate, fcntl.LOCK_UN)
        _t.sleep(30)


def matrix(models, prs, roles, rep):
    lockf = open(os.path.join(ROOT, "mac.lock"), "a")
    for model in models:
        cells = []
        for pr in prs:
            meta = load_meta(pr)
            for role in roles:
                if role == "concurrency" and not has_go(meta):
                    continue
                if not cell_done(model, pr, role, rep):
                    cells.append((pr, role))
        if not cells:
            log(f"[{model}] nothing to do")
            continue
        if is_cloud(model):
            log(f"[{model}] cloud model: no mac.lock ({len(cells)} cells)")
        else:
            log(f"[{model}] waiting for mac.lock ({len(cells)} cells)")
            take_mac_lock(lockf, model)
            log(f"[{model}] lock held, batch starts")
        infra = 0
        try:
            for n, (pr, role) in enumerate(cells, 1):
                if os.path.exists(os.path.join(A, "STOP")):
                    log("STOP file found, leaving")
                    return
                for attempt in (1, 2):
                    log(f"[{model}] cell {n}/{len(cells)} pr={pr} role={role} start (attempt {attempt})")
                    try:
                        m = run_cell(model, pr, role, rep)
                    except Exception as e:
                        log(f"[{model}] pr={pr} role={role} RIG ERROR {e!r}")
                        m = None
                    if m is not None:
                        log("  " + brief(m))
                        if not m["infra_error"]:
                            append_metrics(m)
                            infra = 0
                            break
                    infra += 1
                    time.sleep(120)
                if infra >= 4:
                    log(f"[{model}] 4 infrastructure failures in a row; skipping the rest of this model")
                    break
        finally:
            if not is_cloud(model):
                fcntl.flock(lockf, fcntl.LOCK_UN)
            log(f"[{model}] batch done")
            time.sleep(5)  # let the other agent take the Mac between batches
    log("matrix complete")


def summary(fname=None):
    rows, _ = read_jsonl(os.path.join(A, fname) if fname else METRICS)
    latest = {}
    for r in rows:
        latest[(r["model"], r["pr"], r["role"], r["rep"])] = r
    by = {}
    for r in latest.values():
        by.setdefault(r["model"], []).append(r)
    for model, rs in by.items():
        okc = sum(1 for r in rs if r["summary_produced"])
        clean = sum(1 for r in rs if r["failure_mode"] == "ok")
        print(f"\n== {model}: {len(rs)} runs, summary produced {okc}/{len(rs)}, clean exit+summary {clean}")
        modes = {}
        for r in rs:
            modes[r["failure_mode"]] = modes.get(r["failure_mode"], 0) + 1
            for fl in r["flags"]:
                k = "flag:" + fl.split(":")[0]
                modes[k] = modes.get(k, 0) + 1
        print("   modes:", modes)
        for role in ALL_ROLES:
            x = [r for r in rs if r["role"] == role]
            if not x:
                continue
            print(f"   {role:12s} n={len(x)} median wall {statistics.median(r['wall_s'] for r in x)/60:5.1f} min"
                  f"  max {max(r['wall_s'] for r in x)/60:5.1f}  median req {statistics.median(r['requests'] for r in x):5.1f}"
                  f"  largest prompt {max(r['max_prompt_tokens'] for r in x):7d}"
                  f"  summaries {sum(1 for r in x if r['summary_produced'])}/{len(x)}")


def timing(model_filter=None):
    """Prefix-reuse evidence: time to first output delta against prompt size and against new tokens."""
    base = RUNS
    for model in sorted(os.listdir(base)):
        if model_filter and model != model_filter:
            continue
        pts = []
        for d, _, fs in os.walk(os.path.join(base, model)):
            if "requests.jsonl" not in fs:
                continue
            rows, _ = read_jsonl(os.path.join(d, "requests.jsonl"))
            prev = None
            for n, r in enumerate(rows):
                u = r.get("usage") or {}
                if r.get("status") != 200 or not u or "t_first_delta" not in r:
                    prev = None
                    continue
                it, ot = u.get("input_tokens") or 0, u.get("output_tokens") or 0
                ttft = r["t_first_delta"] - r["t_start"]
                gen = r["t_end"] - r["t_first_delta"]
                kind = "first" if n == 0 else ("intact" if r.get("prefix_intact") else "changed")
                new = max(it - prev[0], 0) if prev else it
                pts.append({"kind": kind, "prompt": it, "new": new, "ttft": ttft, "out": ot, "gen": gen})
                prev = (it, ot)
        if not pts:
            continue
        print(f"\n== {model}: {len(pts)} requests")
        for kind in ("first", "intact", "changed"):
            x = [p for p in pts if p["kind"] == kind]
            if not x:
                continue
            print(f"  {kind:8s} n={len(x):4d} median prompt {statistics.median(p['prompt'] for p in x):8.0f} tok"
                  f"  median TTFT {statistics.median(p['ttft'] for p in x):6.2f}s  max TTFT {max(p['ttft'] for p in x):6.2f}s")
        x = [p for p in pts if p["kind"] == "intact"]
        for lo, hi in ((0, 20000), (20000, 40000), (40000, 60000), (60000, 80000), (80000, 100000), (100000, 10**9)):
            b = [p for p in x if lo <= p["prompt"] < hi]
            if b:
                med = statistics.median(p["ttft"] for p in b)
                mp = statistics.median(p["prompt"] for p in b)
                mn = statistics.median(p["new"] for p in b)
                print(f"  intact, prompt {lo//1000:3d}-{min(hi,999000)//1000:3d}K: n={len(b):4d} median TTFT {med:6.2f}s "
                      f"(full re-read would mean {mp/max(med,1e-6):8.0f} tok/s; median new tokens {mn:6.0f} "
                      f"-> {mn/max(med,1e-6):6.0f} tok/s)")
        g = [p for p in pts if p["out"] >= 100 and p["gen"] > 0.5]
        if g:
            print(f"  generation speed: median {statistics.median(p['out']/p['gen'] for p in g):5.1f} tok/s (n={len(g)})")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--corpus", default="corpus", help="corpus | corpus2 | seeded | absolute replay dir")
    ap.add_argument("--pipeline", default="45b8da1d", help="pipeline-<name> snapshot under agentic/, or a dir")
    ap.add_argument("--salvage-final-message", action="store_true",
                    help="no summary comment but the final message is a review: save it as the review")
    sub = ap.add_subparsers(dest="cmd", required=True)
    r = sub.add_parser("run")
    r.add_argument("--model", required=True)
    r.add_argument("--pr", required=True, help="replay point: a corpus point id (e.g. round-01) or a seeded id (e.g. p02)")
    r.add_argument("--role", required=True, choices=ALL_ROLES)
    r.add_argument("--rep", type=int, default=1)
    r.add_argument("--keep-work", action="store_true")
    r.add_argument("--no-record", action="store_true", help="do not append to metrics.jsonl")
    mx = sub.add_parser("matrix")
    mx.add_argument("--models", required=True)
    mx.add_argument("--prs", required=True, help="comma list of replay points, or 'all'")
    mx.add_argument("--roles", default=",".join(ROLES))
    mx.add_argument("--rep", type=int, default=1)
    rm = sub.add_parser("remetric", help="recompute metrics from saved runs -> metrics.recomputed.jsonl")
    rm.add_argument("--inplace", action="store_true", help="rewrite metrics.jsonl too (only when no matrix runs)")
    sm = sub.add_parser("summary")
    sm.add_argument("--file", default=None)
    tm = sub.add_parser("timing")
    tm.add_argument("--model")
    pp = sub.add_parser("prepare")
    pp.add_argument("--pr", required=True)
    pp.add_argument("--role", required=True)
    pp.add_argument("--model", default=None, help="fills CODEX_MODEL (snapshots with @include prompts)")
    a = ap.parse_args()
    configure(a.corpus, a.pipeline, a.salvage_final_message)
    if a.cmd == "run":
        m = run_cell(a.model, a.pr, a.role, a.rep, a.keep_work)
        if not a.no_record and not m["infra_error"]:
            append_metrics(m)
        log(brief(m))
    elif a.cmd == "matrix":
        matrix(a.models.split(","), all_points() if a.prs == "all" else a.prs.split(","), a.roles.split(","),
               a.rep)
    elif a.cmd == "prepare":
        ws, rp = prepare(load_meta(a.pr), a.role, os.path.join(A, "work", f"prepare__{a.pr}__{a.role}"),
                          a.model)
        print(ws, rp)
    elif a.cmd == "summary":
        summary(a.file)
    elif a.cmd == "timing":
        timing(a.model)
    elif a.cmd == "remetric":
        out = []
        base = RUNS
        for model in sorted(os.listdir(base)):
            for pr in sorted(os.listdir(os.path.join(base, model))):
                for role in sorted(os.listdir(os.path.join(base, model, pr))):
                    for rep in sorted(os.listdir(os.path.join(base, model, pr, role))):
                        rd = os.path.join(base, model, pr, role, rep)
                        old = os.path.join(rd, "metrics.json")
                        if not os.path.exists(old):
                            continue
                        o = json.load(open(old))
                        m = metrics(rd, model, o.get("pr", pr), role, int(rep[1:]), o.get("wall_s"), o.get("docker_rc"),
                                    o.get("outer", "ok"))
                        m["finished"] = o.get("finished")
                        if a.inplace:
                            json.dump(m, open(old, "w"), indent=1)
                        out.append(m)
        out.sort(key=lambda m: m.get("finished") or 0)
        target = METRICS if a.inplace else METRICS.replace(".jsonl", ".recomputed.jsonl")
        with open(target, "w") as f:
            for m in out:
                f.write(json.dumps(m) + "\n")
        print(f"wrote {target} with {len(out)} rows")


if __name__ == "__main__":
    main()
