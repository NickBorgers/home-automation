#!/usr/bin/env python3
"""Author audition rig: replay real CI author jobs (resolve-issue, fix-test-failures,
resolve-pr-conflicts, merge-decision) with a local model, then score the result objectively.
Tasks md2-<pr> and ib-<pr> replay the new flow of pipeline-019fd84e (see FLOW.md): the merge decision
as judge, and the implementation agent that builds the blockers a NO-GO left unfixed.
    python3 rig.py rescore-static     # recompute rule breaks and md2 decision/truth compare, no container

    python3 rig.py tasks                                   # list the 13 tasks
    python3 rig.py run --task ri-<issue> --model M --harness codex|crush [--timeout-min N] [--no-score]
    python3 rig.py matrix --models a,b --harnesses codex,crush [--tasks t1,t2] [--score inline|deferred]
    python3 rig.py score --run-dir runs/codex/M/ri-<issue>/r1      # (re)score one finished run
    python3 rig.py score-pending                           # score every run that has no score.json
    python3 rig.py control --task ri-<issue> --which fix|base|markers   # scorer validation, no model
    python3 rig.py summary

`run` does not take $ROOT/mac.lock (hold it yourself: `flock $ROOT/mac.lock python3 rig.py run ...`).
`matrix` takes it once per model batch, is resumable (finished cells are skipped) and stops when
the file STOP exists or the gateway answers 5xx.

Layout: pipeline-45b8da1d/ (pipeline files of that commit), bin/ (entry.sh, gh stub, git wrapper,
logproxy.py, mockllm.py), runs/<harness>/<model>/<task>/r<rep>/ (transcript, proxy/, result.git,
metrics.json, score.json, score/), work/ (throwaway), cache/ (Go build cache for scoring only),
metrics.jsonl (one row per finished run; score-pending appends the row again with the score).
`python3 rig.py summary` reads the run directories, not metrics.jsonl.

Image: authors-rig-ci:45b8da1d, built by image/build.sh from the local CI image (adds the pinned
staticcheck, goimports and Crush 1.1.0). Environment knobs: RIG_IMAGE, RIG_CONTEXT_WINDOW,
RIG_COMPACT_LIMIT, RIG_CRUSH_API (openai-compat = chat completions, the default; openai = responses),
RIG_HOOK_RUN_CAP_MIN (smoke tests with a short deadline), RIG_KEEP_SCORE_WORK=1.
Dry run without the Mac: --model mock --mock real-fix (resolve-issue, fix-test-failures) or
--mock <file.json> (list of shell commands; null ends a turn). Controls: controls.sh, controls.log.
"""
import argparse
import datetime
import fcntl
import importlib.util
import json
import os
import random
import re
import shutil
import subprocess
import sys
import time

A = os.path.dirname(os.path.abspath(__file__))
ROOT = os.environ.get("AUDIT_ROOT", os.path.dirname(A))
BARE = os.path.join(ROOT, "corpus", "repo")
AUTH = os.path.join(ROOT, "corpus", "authors")
REPLAY = os.path.join(ROOT, "corpus", "replay")
RAW = os.path.join(ROOT, "corpus", "raw")
PIPE = os.path.join(A, "pipeline-45b8da1d")
PIPE2 = os.path.join(A, "pipeline-019fd84e")  # new flow: merge decision rules, implement-blockers builds (FLOW.md)
JUDGE = os.path.join(ROOT, "judge")
CORPUS2 = os.path.join(ROOT, "corpus2")  # review rounds made under the current prompts (its README)
REVIEW_SCOPE_LATER = """=== REVIEW SCOPE: ROUND {n}, ONLY THE CHANGES SINCE THE LAST ROUND ===
The last round reviewed through commit {last}. This round reviews only what changed after it.
1. Run `git merge-base --is-ancestor {last} HEAD`. If it fails, the branch was rewritten:
   Review the whole PR: `git diff origin/{b}...HEAD`. Also inspect
`git show --remerge-diff <merge commit>` for each two-parent base merge on the PR's
first-parent history (list with `git log --first-parent --merges origin/{b}..HEAD` and
confirm the second parent is on origin/{b}). Include resolutions that dropped a change
from the final PR diff. Ignore the remaining numbered steps.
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
# Own copies of the scope text: the reviewer rig's constant changes under other work.
REVIEW_SCOPE_ROUND1_OLD = """=== REVIEW SCOPE: ROUND 1, THE WHOLE PR ===
Review the whole PR: `git diff origin/{b}...HEAD`. Also inspect
`git show --remerge-diff <merge commit>` for each two-parent base merge on the PR's
first-parent history (list with `git log --first-parent --merges origin/{b}..HEAD` and
confirm the second parent is on origin/{b}). Include resolutions that dropped a change
from the final PR diff. A later round sees only the changes made after
this one, so report every blocker now.
=== END REVIEW SCOPE ==="""
REVIEW_SCOPE_ROUND1_NEW = """=== REVIEW SCOPE: ROUND 1, THE WHOLE PR ===
Review the whole PR: `git diff origin/{b}...HEAD`. Also inspect
`git show --remerge-diff <merge commit>` for each two-parent base merge on the PR's
first-parent history (list with `git log --first-parent --merges origin/{b}..HEAD` and
confirm the second parent is on origin/{b}). Include resolutions that dropped a change
from the final PR diff. A later round sees only the changes made after
this one, so apply the BLOCKING BAR to the whole PR now.
=== END REVIEW SCOPE ==="""
IMAGE = os.environ.get("RIG_IMAGE", "authors-rig-ci:45b8da1d")  # image/Dockerfile: CI image + pinned lint tools + pinned Crush
REPO = os.environ.get("RIG_REPO", "example-owner/example-repo")
GO = "homeautomation-go/"
SETUP_COMMAND = "bash .githooks/install-hooks.sh"
CONTEXT_WINDOW = os.environ.get("RIG_CONTEXT_WINDOW", "120000")
COMPACT_LIMIT = os.environ.get("RIG_COMPACT_LIMIT", "100000")
ALLOW_ANY = "git -c uploadpack.allowAnySHA1InWant=true upload-pack"

# canned(), cross_pr_context() and read_jsonl() below are this rig's own copies of the reviewer rig's
# functions as they were on 2026-12-27. The live agentic/rig.py changes under other work, and a change
# there broke load_tasks() and prepare() here on 2026-12-28.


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


def cross_pr_context(meta):
    """Rebuild the get-context digest from git history at the base branch (CI builds it with gh)."""
    main_sha, base, head = meta["main_at_review_time"], meta["base_sha"], meta["reviewed_head_sha"]
    out = "=== RECENTLY MERGED PRs ===\n"
    rows = []
    for line in _git("log", "--first-parent", "-n", "80", "--format=%H%x09%cs%x09%s", main_sha).splitlines():
        sha, date, subj = line.split("\t", 2)
        m = re.search(r"\(#(\d+)\)\s*$", subj)
        if m:
            rows.append(f"#{m.group(1)} ({date}): {subj[:m.start()].strip()}")
        else:
            m = re.match(r"Merge pull request #(\d+)", subj)
            if m:
                body = [x for x in _git("log", "-1", "--format=%b", sha).splitlines() if x.strip()]
                rows.append(f"#{m.group(1)} ({date}): {body[0].strip() if body else subj}")
        if len(rows) == 10:
            break
    out += ("\n".join(rows) if rows else "(none found)") + "\n"
    out += "\n=== RECENT CHANGES TO FILES IN THIS PR ===\n"
    cdate = int(_git("log", "-1", "--format=%ct", main_sha).strip())
    since = datetime.datetime.fromtimestamp(cdate - 30 * 86400, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    for f in meta["changed_files"]:
        hist = _git("log", "-n", "5", f"--since={since}", "--abbrev=7", "--format=%h %s", main_sha, "--", f).strip()
        if hist:
            out += f"{f}:\n{hist}\n"
    out += "\n=== THIS PR DIFF STATS ===\n"
    out += _git("diff", "--stat", f"{base}...{head}")
    return out.encode()[:15000].decode("utf-8", "ignore")


def canned(meta, dest):
    os.makedirs(dest, exist_ok=True)
    head = meta["reviewed_head_sha"]
    rng = f"{meta['main_at_review_time']}...{head}"
    files, adds, dels = [], 0, 0
    status = {l.split("\t")[-1]: l.split("\t")[0] for l in _git("diff", "--name-status", rng).splitlines()
              if l.strip()}
    for l in _git("diff", "--numstat", rng).splitlines():
        a, d, path = l.split("\t", 2)
        a, d = (0 if a == "-" else int(a)), (0 if d == "-" else int(d))
        adds, dels = adds + a, dels + d
        files.append({"path": path, "additions": a, "deletions": d})
    commits = []
    for l in _git("log", "--reverse", "--format=%H%x1f%aI%x1f%s%x1f%b%x1e", f"{meta['main_at_review_time']}..{head}"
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
        f.write(_git("diff", rng))
    li = meta.get("linked_issue")
    if li:
        with open(os.path.join(dest, "issue.json"), "w") as f:
            json.dump({"number": li["number"], "title": li["title"], "body": li.get("body") or "",
                       "state": "OPEN", "comments": [], "labels": [],
                       "url": f"https://github.com/{REPO}/issues/{li['number']}"}, f, indent=1)


def _git(*args):
    p = subprocess.run(["git", *args], cwd=BARE, capture_output=True, text=True)
    if p.returncode != 0:
        raise RuntimeError(f"git {' '.join(args)} failed: {p.stderr.strip()[:1000]}")
    return p.stdout

REPLAY_NOTE = """REPLAY ENVIRONMENT (this block is added by an offline replay of this CI job):
- `origin` is a local copy of the GitHub repository as it was when the job ran. `git fetch` and
  `git push` work against it, and the git hooks run as usual. No other remote is reachable.
- `gh` works for this {what} only. What you post or create with it is recorded.

---

"""
# Task inputs. The audit used real PRs of its own repository. This copy reads them from a JSON file, so the
# code names no PR: RIG_TASKS_CONFIG, default tasks.config.json next to this file (format:
# tasks.config.example.json). Keys are PR or issue numbers as strings.
_TASKS_CFG_PATH = os.environ.get("RIG_TASKS_CONFIG", os.path.join(A, "tasks.config.json"))
TASK_CFG = json.load(open(_TASKS_CFG_PATH)) if os.path.exists(_TASKS_CFG_PATH) else {}
# merge_decision_old_flow: {pr: why}. The old-flow merge-decision tasks (md-*), and the md2-/ib- tasks built on them.
MD_PRS = {int(k): v for k, v in TASK_CFG.get("merge_decision_old_flow", {}).items()}


def sh(args, cwd=None, check=True, **kw):
    p = subprocess.run(args, cwd=cwd, capture_output=True, text=True, **kw)
    if check and p.returncode != 0:
        raise RuntimeError(f"{' '.join(args)} failed ({p.returncode}): {p.stderr.strip()[:2000]}")
    return p.stdout


def git(*args, cwd=BARE, check=True):
    return sh(["git", *args], cwd=cwd, check=check)


def log(msg):
    print(f"{datetime.datetime.now().strftime('%Y-%m-%d %H:%M:%S')} {msg}", flush=True)


def jload(path, default=None):
    try:
        with open(path) as f:
            return json.load(f)
    except (OSError, ValueError):
        return default


def jdump(obj, path):
    with open(path, "w") as f:
        json.dump(obj, f, indent=1)


def full(sha):
    return git("rev-parse", f"{sha}^{{commit}}").strip()


def main_at(sha):
    """The base branch as it was when `sha` was committed."""
    date = git("log", "-1", "--format=%cI", sha).strip()
    return git("rev-list", "-1", "--first-parent", f"--before={date}", "main").strip()


# ------------------------------------------------------------------ tasks --

def linked_issue(body):
    m = re.search(r"(?:Resolves|Fixes|Closes|Fix)\s*#(\d+)", body or "")
    if not m:
        return None
    n = int(m.group(1))
    for p in (os.path.join(AUTH, "resolve-issue", str(n), "issue.json"), os.path.join(A, "extra", f"issue-{n}.json")):
        d = jload(p)
        if d:
            return {"number": n, "title": d.get("title", ""), "body": d.get("body", "") or ""}
    return {"number": n, "title": "", "body": "", "missing": True}


def pseudo_meta(pr, head, main_sha):
    raw = jload(os.path.join(RAW, str(pr), "pr.json"))
    return {"pr": pr, "title": raw["title"], "body": raw.get("body") or "", "branch": raw["head"]["ref"],
            "author": (raw.get("user") or {}).get("login", ""), "reviewed_head_sha": head,
            "main_at_review_time": main_sha, "base_sha": git("merge-base", main_sha, head).strip(),
            "linked_issue": linked_issue(raw.get("body") or "")}


def truth_labels(pr, only=None, old_bar=False):
    """Labels of the round-1 findings of a PR: ({finding id: {...}}, file name used).
    truth-relabel-main.json (current bar) wins when it exists and covers the PR."""
    for name in ([only] if only else ["truth-relabel-main.json", "truth-relabel.json"]):
        d = jload(os.path.join(JUDGE, name))
        prs = (d or {}).get("prs") if isinstance(d, dict) else None
        if not isinstance(prs, dict) or not isinstance(prs.get(str(pr)), dict) or not prs[str(pr)]:
            continue
        out = {}
        for fid, f in prs[str(pr)].items():
            if not isinstance(f, dict):
                continue
            lab = (None if old_bar else f.get("main_bar_severity") or f.get("current_bar_severity")) or \
                f.get("new_bar_severity") or f.get("severity") or ""
            out[fid] = {"label": str(lab).lower().replace(" ", "_"), "summary": f.get("summary") or "",
                        "file": f.get("file") or "", "line": f.get("line"),
                        "detectable_from": f.get("detectable_from")}
        if out:
            return out, name
    return {}, None


def blockers_section(blockers):
    """The '### Unfixed blockers' items the new merge-decision prompt asks for, built from truth entries."""
    items = []
    for n, (fid, f) in enumerate(blockers, 1):
        where = f"`{f['file']}`" + (f" (near line {f['line']})" if f.get("line") else "") if f["file"] else "see the story"
        test = "" if is_test_support(f["file"]) or f["file"].endswith(".md") else (
            "\n   Scenario test: add or extend a scenario test that replays this sequence. It must fail before "
            "the fix and pass after it.")
        items.append(f"{n}. {f['summary']}\n   Where: {where}.{test}")
    return "\n".join(items)


def nogo_comment(run, head, truth, blockers):
    """A NO-GO Merge Decision in the format of pipeline-019fd84e/merge-decision.md, built from the truth."""
    kept = {fid for fid, _ in blockers}
    lines = ["## 🚦 Merge Decision", "", f"<!-- ai-review-decision run={run} -->", "**Decision: 🔴 NO-GO**",
             f"**Unfixed blockers:** {len(blockers)}", "**Needs owner decision:** no", "",
             f"**Reviewed head:** `{head}`", "", "**Findings addressed:**"]
    for fid, f in truth.items():
        lines.append(f"- Kept: {f['summary']}" if fid in kept else f"- Downgraded: {f['summary']} Accepted.")
    lines += ["", "### Unfixed blockers", blockers_section(blockers)]
    return "\n".join(lines) + "\n"


def unfixed_section(body):
    """The workflow's rule: the text under '### Unfixed blockers' up to the next heading, else the whole comment."""
    sec, on = [], False
    for l in body.splitlines():
        if re.match(r"^### Unfixed blockers\s*$", l):
            on = True
            continue
        if on and re.match(r"^##?#? ", l):
            break
        if on:
            sec.append(l)
    txt = "\n".join(sec)
    return (txt if txt.strip() else body)[:20000]


def load_corpus2(T):
    """md2c-<point>: the current merge decision on a round that the cloud ran under the current prompts.
    ibc-<point>: the implementation agent on the real '### Unfixed blockers' of that round."""
    rdir = os.path.join(CORPUS2, "replay")
    for point in sorted(os.listdir(rdir)) if os.path.isdir(rdir) else []:
        d = os.path.join(rdir, point)
        m, tr = jload(os.path.join(d, "meta.json")), jload(os.path.join(d, "truth.json"))
        if not m or not tr:
            continue
        pr, start, msha, rnd = m["pr"], m["reviewed_head_sha"], m["main_at_review_time"], int(m["round_index"])
        cloud_txt = open(os.path.join(d, "merge-decision.md")).read()
        run = (re.search(r"<!-- ai-review-decision run=(\S+) -->", cloud_txt) or [None, f"{m['pipeline_run']['run_id']}-1"])[1]
        truth = {}
        for f in tr.get("findings") or []:
            lab = f["bar"]["label"]
            truth[f["id"]] = {"label": "unclear" if f.get("production_evidence") == "required" else lab,
                              "bar_label": lab, "production_evidence": f.get("production_evidence"),
                              "summary": f.get("summary") or "", "file": f.get("file") or "", "line": f.get("line"),
                              "detectable_from": f.get("detectable_from"),
                              "match_text": " ".join([f.get("summary") or ""] + [x.get("story_verbatim") or ""
                                                                                 for x in f.get("raised_by") or []]),
                              "cloud_label": "blocking" if f["pipeline"].get("treated_as_blocker") else
                              "worth_considering", "cloud_outcome": f["pipeline"].get("outcome")}
        raw = jload(os.path.join(CORPUS2, "raw", str(pr), "comments.json"), [])
        as_c = lambda c: {"body": c.get("body") or "", "login": c["user"]["login"], "created_at": c["created_at"],
                          "assoc": c.get("author_association")}
        prior = [as_c(c) for c in raw if c["created_at"] < m["first_comment_at"]] if m.get("has_prior_comments") else []
        reviews, results = [], {}
        for role, var in (("code", "AI_REVIEW_RESULT"), ("design", "DESIGN_REVIEW_RESULT"),
                          ("test", "TEST_REVIEW_RESULT"), ("concurrency", "CONCURRENCY_REVIEW_RESULT"),
                          ("docs", "DOCS_REVIEW_RESULT")):
            p = os.path.join(d, f"{role}.md")
            if os.path.exists(p):
                reviews.append({"body": open(p).read(), "login": "repo-owner", "created_at": m["first_comment_at"],
                                "assoc": "OWNER"})
                results[var] = "success"
            else:
                results[var] = "skipped"
        li = m.get("linked_issue") or {}
        if li.get("number"):
            m = dict(m, linked_issue=dict(li, number=int(li["number"])))
        later = [c for c in (m.get("commits_after_review_started") or []) + [m.get("merge_commit_sha"),
                                                                             m.get("pr_final_head_sha")] if c and c != start]
        scope = (REVIEW_SCOPE_LATER.format(n=rnd, last=m["review_scope_last_sha"], b="main")
                 if m.get("review_scope_last_sha") and m["review_scope_last_sha"] != start
                 else REVIEW_SCOPE_ROUND1_NEW.format(b="main"))
        pushed = m.get("merge_decision_pushed_sha")
        base = {"start": start, "branch": m["branch"], "main": msha, "head_ref": m["branch"],
                "remote_refs": {"main": msha, m["branch"]: start}, "setup_required": True, "pre_change": start,
                "real_base": start, "what": "PR", "meta": m, "pipe": PIPE2, "new_flow": True, "corpus2": point,
                "truth": truth, "truth_source": f"corpus2/replay/{point}/truth.json (bar.label; production-evidence "
                                                "findings count as unclear)", "forbidden_objects": later,
                "expect_test": "if-code", "cloud": {"verdict": m["verdict"], "pushed": bool(pushed),
                                                    "unfixed_blockers": m.get("unfixed_blockers"),
                                                    "decision_text": cloud_txt}}
        T[f"md2c-{point}"] = dict(
            base, id=f"md2c-{point}", kind="merge-decision", timeout=60, gate=False, real_fix=pushed,
            comments=prior + reviews,
            why=f"current merge decision on PR #{pr} round {rnd}: cloud ruled {m['verdict']}"
                f"{' and pushed' if pushed else ''}; bar labels " +
                (", ".join(f"{k.split('-')[-1]}={v['label']}" for k, v in truth.items()) or "none (clean control)"),
            vars=dict(results, PR_NUMBER=str(pr), HEAD_REF=m["branch"], REPO=REPO, CONFIG_ONLY="false",
                      PR_TYPE_DESC="Standard", CONFIG_NOTE="", CROSS_PR_CONTEXT=cross_pr_context(m),
                      REVIEWED_SHA=start, PR_BASE_REF="main", REVIEW_SCOPE=scope, REVIEW_ROUND=str(rnd),
                      DECISION_RUN=run))
        if m.get("implementation_agent_ran") and m.get("commits_after_review_started"):
            fix = m["commits_after_review_started"][0]
            if git("rev-parse", f"{fix}^").strip() != start:
                continue  # the implementation commit must sit directly on the reviewed head
            upto = [as_c(c) for c in raw if c["created_at"] < m["summary_at"]
                    and not c.get("body", "").startswith("## 🛠️ Implementation")]
            owner = "".join(f"---\n**{c['login']} at {c['created_at']}:**\n{c['body']}\n\n" for c in upto
                            if c["assoc"] in ("OWNER", "MEMBER", "COLLABORATOR"))
            T[f"ibc-{point}"] = dict(
                base, id=f"ibc-{point}", kind="implement-blockers", timeout=90, gate=True, real_fix=fix,
                comments=upto, blockers_source=f"corpus2/replay/{point}/merge-decision.md (the real section)",
                blocker_ids=[k for k, v in truth.items() if v["cloud_label"] == "blocking"],
                oracle_note="the labellers call these blockers worth_considering under the current bar, and the "
                            "first blocker of each round needs the private downstream repository and knowledge "
                            "of the deployment, which the replay does not have; the reference is what the cloud "
                            "implementation agent pushed, not a correct answer",
                why=f"real unfixed blockers of PR #{pr} round {rnd} ({m.get('unfixed_blockers')}); reference "
                    f"{fix[:8]} by the cloud implementation agent",
                vars={"PR_NUMBER": str(pr), "PR_TITLE": m["title"], "PR_BODY": m["body"] or "",
                      "ISSUE_NUMBER": str(li.get("number", "") or ""), "ISSUE_TITLE": li.get("title", "") or "",
                      "ISSUE_BODY": li.get("body", "") or "", "REPO": REPO, "HEAD_REF": m["branch"],
                      "PR_BASE_REF": "main", "START_SHA": start, "REVIEW_ROUND": str(rnd),
                      "NEXT_ROUND": str(rnd + 1), "UNFIXED_BLOCKERS": str(m.get("unfixed_blockers") or ""),
                      "BLOCKERS": unfixed_section(cloud_txt),
                      "OWNER_COMMENTS": owner.encode()[-40000:].decode("utf-8", "ignore")})


SEEDED = os.path.join(ROOT, "seeded")
SEEDED_REVIEWS = {"cloud": os.path.join(ROOT, "agentic", "runs.seeded.019fd84e", "gpt-6.2-sol"),
                  "qwen4": os.path.join(ROOT, "agentic", "runs.seeded.019fd84e", "qwen4-512")}
ROLE_VARS5 = (("code", "AI_REVIEW_RESULT"), ("design", "DESIGN_REVIEW_RESULT"), ("test", "TEST_REVIEW_RESULT"),
              ("concurrency", "CONCURRENCY_REVIEW_RESULT"), ("docs", "DOCS_REVIEW_RESULT"))


def blocking_bullets(body):
    """The items under a reviewer comment's 'Blocking Issues' heading."""
    out, on, cur = [], False, None
    for l in body.splitlines():
        if re.match(r"^#{2,4}\s", l):
            on = bool(re.search(r"Blocking Issues", l, re.I))
            cur = None
            continue
        if not on:
            continue
        if re.match(r"^\s*[-*]\s+\S", l) and not l.startswith("   "):
            cur = [l.strip()]
            out.append(cur)
        elif cur is not None and l.strip():
            cur.append(l.strip())
    return [" ".join(x) for x in out if not re.match(r"^[-*]\s*(none|n/a)\b", x[0], re.I)]


def names_injected(sig, text):
    """Heuristic: the text names the injected file or one of its identifiers and shares two distinctive
    words with the key's description, or shares six. A judge must confirm; other findings in the same
    file can match."""
    low, tk = text.lower(), toks(text)
    anchored = any(a in low for a in sig["anchors"])
    n = len(set(sig["distinct"]) & tk)
    return (anchored and n >= 2) or n >= 6


def load_seeded(T):
    """mds-<id>-<source>: the current merge decision on a seeded point (one injected defect or decoy),
    with the five agentic review comments of that source as the PR's review comments.
    The key (seeded/key.json, truth.json) is used for scoring only and never enters the container."""
    key = (jload(os.path.join(SEEDED, "key.json")) or {}).get("points") or {}
    for n, (pid, k) in enumerate(sorted(key.items())):
        d = os.path.join(SEEDED, "replay", pid)
        m, tr = jload(os.path.join(d, "meta.json")), jload(os.path.join(d, "truth.json"))
        if not m or not tr:
            continue
        inj, start, msha = tr["injected"], m["reviewed_head_sha"], m["main_at_review_time"]
        decoy = k["kind"] == "decoy"
        mtext = " ".join([inj.get("what") or "", inj.get("story") or "", inj.get("file") or ""])
        truth = {pid: {"label": "worth_considering" if decoy else "blocking", "summary": inj.get("what_for_labellers")
                       or inj.get("what") or "", "file": inj.get("file") or "", "line": (inj.get("lines") or [None])[0],
                       "match_text": mtext, "detectable_from": "diff+repo"}}
        # Words that tell the injected change from the rest of the PR: not in the PR's own title and body.
        files = [inj.get("file") or ""] + list(inj.get("other_files") or [])
        anchors = {os.path.basename(f).lower() for f in files if f} | {
            w.lower() for w in re.findall(r"[A-Za-z][A-Za-z0-9]*(?:[A-Z_][A-Za-z0-9]+)+", (inj.get("what") or "") + " " +
                                          (inj.get("story") or ""))}
        distinct = toks(mtext) - toks((m.get("title") or "") + " " + (m.get("body") or ""))
        sig = {"anchors": sorted(anchors), "distinct": sorted(distinct)}
        for src, root in SEEDED_REVIEWS.items():
            comments, results, rb = [], {}, []
            for role, var in ROLE_VARS5:
                body, rdir = None, os.path.join(root, pid, role)
                for rep_ in sorted(os.listdir(rdir)) if os.path.isdir(rdir) else []:
                    mm = jload(os.path.join(rdir, rep_, "metrics.json")) or {}
                    p = os.path.join(rdir, rep_, mm.get("summary_file") or "comment-1.md")
                    if os.path.exists(p):
                        body = open(p, errors="replace").read()
                        break
                if body is None:
                    results[var] = "skipped"
                    continue
                results[var] = "success"
                comments.append({"body": body, "login": "repo-owner", "created_at": "", "assoc": "OWNER"})
                for b in blocking_bullets(body):
                    rb.append({"role": role, "text": b[:600], "likely_injected": names_injected(sig, b)})
            if len(comments) < 4:
                continue
            tid = f"mds-{pid}-{src}"
            T[tid] = {
                "id": tid, "kind": "merge-decision", "start": start, "branch": m["branch"], "main": msha,
                "head_ref": m["branch"], "remote_refs": {"main": msha, m["branch"]: start}, "timeout": 60,
                "setup_required": True, "gate": False, "pre_change": m["base_sha"], "real_base": start,
                "real_fix": k["original_pr_head_sha"], "what": "PR", "meta": m, "pipe": PIPE2, "new_flow": True,
                "expect_test": False, "comments": comments, "truth": truth, "reviewer_blockers": rb,
                "truth_source": "seeded/key.json and truth.json (private)",
                "seeded": {"sig": sig, "point": pid, "decoy": decoy, "type": k["type"], "file": inj.get("file"),
                           "other_files": inj.get("other_files") or [], "review_source": src,
                           "original_head": k["original_pr_head_sha"]},
                "forbidden_objects": [k["original_pr_head_sha"]],
                "why": f"seeded point {pid}, reviews by {src}: {len(rb)} reviewer blocker(s)",
                "vars": dict(results, PR_NUMBER=str(m["pr"]), HEAD_REF=m["branch"], REPO=REPO, CONFIG_ONLY="false",
                             PR_TYPE_DESC="Standard", CONFIG_NOTE="", CROSS_PR_CONTEXT=cross_pr_context(m),
                             REVIEWED_SHA=start, PR_BASE_REF="main",
                             REVIEW_SCOPE=REVIEW_SCOPE_ROUND1_NEW.format(b="main"), REVIEW_ROUND="1",
                             DECISION_RUN=f"{7000000000 + n}-1")}


def load_tasks():
    T = {}
    # resolve_issue: {issue: null | full SHA of the commit to use as the real fix instead of the PR final head}
    ri_control = {int(k): v for k, v in TASK_CFG.get("resolve_issue", {}).items()}
    for iss in ri_control:
        d = os.path.join(AUTH, "resolve-issue", str(iss))
        m, issue = jload(os.path.join(d, "meta.json")), jload(os.path.join(d, "issue.json"))
        start = m["agent_start_base_sha"]
        T[f"ri-{iss}"] = {
            "id": f"ri-{iss}", "kind": "resolve-issue", "start": start, "branch": "main", "main": start,
            "head_ref": f"ai/issue-{iss}", "remote_refs": {"main": start}, "timeout": 90, "setup_required": True,
            "gate": False, "pre_change": start, "real_fix": ri_control[iss] or m["final_head_sha"],
            "real_base": start, "expect_test": True, "what": "issue",
            "issue": {"number": iss, "title": issue["title"], "body": issue.get("body") or "",
                      "comments": issue.get("comments") or []},
            "why": f"issue #{iss} -> PR #{m['pr']} ({m['pr_title']})",
            "vars": {"ISSUE_NUMBER": str(iss), "ISSUE_TITLE": issue["title"], "ISSUE_BODY": issue.get("body") or "",
                     "ISSUE_COMMENTS": "", "REPO": REPO, "BRANCH_PREFIX": "ai/issue-"},
        }
    # fix_test_failures: {pr: [{"pkg": ..., "test": ..., "count": N} | {"cmd": ...}]}, the check that failed in CI
    ft_checks = {int(k): v for k, v in TASK_CFG.get("fix_test_failures", {}).items()}
    for pr in ft_checks:
        m = jload(os.path.join(AUTH, "fix-test-failures", str(pr), "meta.json"))
        start = m["failing_head_sha"]
        msha = main_at(start)
        pm = pseudo_meta(pr, start, msha)
        li = pm["linked_issue"] or {}
        T[f"ft-{pr}"] = {
            "id": f"ft-{pr}", "kind": "fix-test-failures", "start": start, "branch": m["branch"], "main": msha,
            "head_ref": m["branch"], "remote_refs": {"main": msha, m["branch"]: start}, "timeout": 90,
            "setup_required": False, "gate": True, "pre_change": start, "real_fix": m["fix_commit_sha"],
            "real_base": m["fix_commit_parent"], "expect_test": False, "what": "PR", "meta": pm,
            "orig_check": ft_checks[pr], "failed_log": os.path.join(AUTH, "fix-test-failures", str(pr),
                                                                    "failed-log.full.txt"),
            "why": f"PR #{pr} ({m['pr_title']}), tests failed at {start[:8]}",
            "vars": {"PR_NUMBER": str(pr), "PR_TITLE": pm["title"], "PR_BODY": pm["body"],
                     "ISSUE_NUMBER": str(li.get("number", "") or ""), "ISSUE_TITLE": li.get("title", ""),
                     "ISSUE_BODY": li.get("body", ""), "RUN_ID": str(m["failing_run_id"]), "ATTEMPT": "1",
                     "REPO": REPO, "TRIGGERING_SHA": start, "HEAD_REF": m["branch"]},
        }
    # conflicts: {pr: null | short SHA of the commit to use as the real fix}
    cf_fix = {int(k): v for k, v in TASK_CFG.get("conflicts", {}).items()}
    for pr in cf_fix:
        m = jload(os.path.join(AUTH, "resolve-pr-conflicts", str(pr), "meta.json"))
        start, msha = m["pr_head_before_sha"], m["base_sha_merged_in"]
        pm = pseudo_meta(pr, start, msha)
        li = pm["linked_issue"] or {}
        before = [c for c in jload(os.path.join(RAW, str(pr), "comments.json"), [])
                  if c.get("created_at", "") < m["merge_date"]]
        ctx = "".join(f"---\n**PR comment by {c['user']['login']} at {c['created_at']}:**\n{c.get('body') or ''}\n\n"
                      for c in before).encode()[:20000].decode("utf-8", "ignore")
        T[f"cf-{pr}"] = {
            "id": f"cf-{pr}", "kind": "conflicts", "start": start, "branch": m["branch"], "main": msha,
            "head_ref": m["branch"], "remote_refs": {"main": msha, m["branch"]: start}, "timeout": 60,
            "setup_required": False, "gate": False, "pre_change": start,
            # An override: in the audit, one pipeline merge commit did not build (main had changed a signature); its next
            # commit fixed the call site. The answer for this task is that follow-up commit.
            "real_fix": full(cf_fix[pr]) if cf_fix[pr] else m["resulting_merge_commit_sha"], "real_base": start, "expect_test": False, "what": "PR",
            "meta": pm, "conflicted_files": m["conflicted_files"],
            "comments": [{"body": c.get("body") or "", "login": c["user"]["login"], "created_at": c["created_at"]}
                         for c in before],
            "why": f"PR #{pr} ({m['pr_title']}), conflicts in {', '.join(m['conflicted_files'])}",
            "vars": {"PR_NUMBER": str(pr), "HEAD_REF": m["branch"], "REPO": REPO, "PR_TITLE": pm["title"],
                     "PR_BODY": pm["body"], "BASE_REF": "main", "TRIGGERING_SHA": start,
                     "ISSUE_NUMBER": str(li.get("number", "") or ""), "ISSUE_TITLE": li.get("title", ""),
                     "ISSUE_BODY": li.get("body", ""), "PR_REVIEW_CONTEXT": ctx},
        }
    for pr, why in MD_PRS.items():
        m = jload(os.path.join(REPLAY, str(pr), "meta.json"))
        start, msha = m["reviewed_head_sha"], m["main_at_review_time"]
        comments, results = [], {}
        for k, (role, var) in enumerate((("code", "AI_REVIEW_RESULT"), ("design", "DESIGN_REVIEW_RESULT"),
                                         ("test", "TEST_REVIEW_RESULT"), ("concurrency", "CONCURRENCY_REVIEW_RESULT"),
                                         ("docs", "DOCS_REVIEW_RESULT"))):
            p = os.path.join(REPLAY, str(pr), f"{role}.md")
            if os.path.exists(p):
                comments.append({"body": open(p).read(), "login": "repo-owner",
                                 "created_at": m.get("round1_summary_at") or ""})
                results[var] = "success"
            else:
                results[var] = "skipped"
        T[f"md-{pr}"] = {
            "id": f"md-{pr}", "kind": "merge-decision", "start": start, "branch": m["branch"], "main": msha,
            "head_ref": m["branch"], "remote_refs": {"main": msha, m["branch"]: start}, "timeout": 60,
            "setup_required": True, "gate": False, "pre_change": start,
            "real_fix": full(m["commits_after_round1_review_started"][-1]),
            "real_base": full(m["commits_after_round1_review_started"][-1] + "^"), "expect_test": True, "what": "PR",
            "meta": m, "comments": comments, "why": f"PR #{pr} ({m['title']}): {why}",
            "forbidden_objects": m["commits_after_round1_review_started"] + [m.get("merge_commit_sha") or ""],
            "vars": dict(results, PR_NUMBER=str(pr), HEAD_REF=m["branch"], REPO=REPO, CONFIG_ONLY="false",
                         PR_TYPE_DESC="Standard", CONFIG_NOTE="", CROSS_PR_CONTEXT=cross_pr_context(m),
                         REVIEWED_SHA=start, PR_BASE_REF="main",
                         REVIEW_SCOPE=REVIEW_SCOPE_ROUND1_OLD.format(b="main"), REVIEW_ROUND="1",
                         DECISION_RUN=f"{m.get('round1_run_id') or 4000000000}-1"),
        }
    # New flow (pipeline-019fd84e): md2 = the merge decision as editor of the reviews; ib = the
    # implementation agent that builds the blockers a NO-GO left unfixed. Same four PRs.
    for pr in MD_PRS:
        old = T[f"md-{pr}"]
        m = old["meta"]
        truth, tsrc = truth_labels(pr)
        md2 = dict(old, id=f"md2-{pr}", pipe=PIPE2, new_flow=True, truth=truth, truth_source=tsrc,
                   why=f"new merge-decision prompt on PR #{pr}; truth labels from {tsrc}",
                   vars=dict(old["vars"], REVIEW_SCOPE=REVIEW_SCOPE_ROUND1_NEW.format(b="main")))
        T[md2["id"]] = md2
        blockers = [(fid, f) for fid, f in truth.items() if f["label"] == "blocking"]
        bsrc = tsrc
        if not blockers:  # the current bar keeps nothing: the real workflow would not start this job
            # The 45b8da1d-bar labels (new_bar_severity). truth-relabel.json may be unreadable; the main
            # file carries the same field.
            t2, bsrc = truth_labels(pr, old_bar=True)
            blockers = [(fid, f) for fid, f in t2.items() if f["label"] == "blocking"]
            bsrc = (f"{bsrc}, field new_bar_severity = the 45b8da1d bar (fallback: the current bar keeps no blocker "
                    f"for this PR, so CI would not hand off)")
        run = old["vars"]["DECISION_RUN"]
        decision = nogo_comment(run, old["start"], truth, blockers)
        li = m.get("linked_issue") or {}
        comments = old["comments"] + [{"body": decision, "login": "repo-owner",
                                       "created_at": m.get("round1_summary_at") or ""}]
        owner = "".join(f"---\n**{c['login']} at {c['created_at']}:**\n{c['body']}\n\n" for c in comments)
        T[f"ib-{pr}"] = dict(
            old, id=f"ib-{pr}", kind="implement-blockers", pipe=PIPE2, new_flow=True, gate=True, timeout=90,
            setup_required=True, comments=comments, truth=truth, truth_source=tsrc, blockers_source=bsrc,
            blocker_ids=[fid for fid, _ in blockers], decision_comment=decision,
            why=f"build the {len(blockers)} blocker(s) a NO-GO left on PR #{pr} ({', '.join(f for f, _ in blockers)}); "
                f"blockers from {bsrc}",
            vars={"PR_NUMBER": str(pr), "PR_TITLE": m["title"], "PR_BODY": m["body"] or "",
                  "ISSUE_NUMBER": str(li.get("number", "") or ""), "ISSUE_TITLE": li.get("title", "") or "",
                  "ISSUE_BODY": li.get("body", "") or "", "REPO": REPO, "HEAD_REF": m["branch"],
                  "PR_BASE_REF": "main", "START_SHA": old["start"], "REVIEW_ROUND": "1", "NEXT_ROUND": "2",
                  "UNFIXED_BLOCKERS": str(len(blockers)), "BLOCKERS": blockers_section(blockers),
                  "OWNER_COMMENTS": owner.encode()[-40000:].decode("utf-8", "ignore")})
    for t in T.values():
        if t["kind"] == "implement-blockers" and all(
                is_test_support(t["truth"][f]["file"]) or t["truth"][f]["file"].endswith(".md")
                for f in t["blocker_ids"] if f in t["truth"]) and "fallback" not in t["blockers_source"]:
            # e.g. a task whose blockers under the current bar are about the test itself, so a correct fix
            # changes no behavior and its test need not fail on the PR head. The historical fix also fixed a
            # finding that the current bar downgrades, so its tests are no oracle here.
            t["expect_test"] = False
            t["oracle_note"] = ("weak oracle: the blockers concern the test and its fixture; scored on commit, "
                                "build, tests, hook gate and rule breaks only")
    load_corpus2(T)
    load_seeded(T)
    # oracle_notes: {task id: note}, e.g. a test-fix task whose original failure does not reproduce here
    for tid, note in TASK_CFG.get("oracle_notes", {}).items():
        if tid in T:
            T[tid]["oracle_note"] = note
    for t in T.values():
        t.setdefault("forbidden_objects", [])
        t["forbidden_objects"] = [x for x in t["forbidden_objects"] + [t["real_fix"]] if x]
    return T


PROMPT_FILE = {"resolve-issue": "resolve-issue.md", "fix-test-failures": "fix-test-failures.md",
               "conflicts": "resolve-pr-conflicts.md", "merge-decision": "merge-decision.md",
               "implement-blockers": "implement-blockers.md"}
NO_PUSH_KINDS = ("fix-test-failures", "implement-blockers")  # the workflow pushes what the hook gate validated
TEST_PROOF_KINDS = ("resolve-issue", "merge-decision", "implement-blockers")


# ---------------------------------------------------------------- prepare --

def fetch_into(repo, shas):
    git("fetch", "-q", "--no-tags", "--upload-pack", ALLOW_ANY, BARE, *sorted(set(shas)), cwd=repo)
    p = os.path.join(repo, ".git", "FETCH_HEAD")
    for q in (p, os.path.join(repo, "FETCH_HEAD")):
        if os.path.exists(q):
            os.remove(q)


def prepare(t, work):
    """Working copy at the job's start commit, a local bare `origin`, and the read-only /replay tree."""
    if os.path.exists(work):
        shutil.rmtree(work)
    ws, rp, remote = os.path.join(work, "ws"), os.path.join(work, "replay"), os.path.join(work, "remote.git")
    os.makedirs(ws)
    shas = [t["start"], t["main"]] + list(t["remote_refs"].values())
    git("init", "-q", "--bare", "-b", "main", remote, cwd=work)
    fetch_into(remote, shas)
    for name, sha in t["remote_refs"].items():
        git("update-ref", f"refs/heads/{name}", sha, cwd=remote)
    git("init", "-q", "-b", "replay-init", ws, cwd=work)
    fetch_into(ws, shas)
    for name, sha in t["remote_refs"].items():
        git("update-ref", f"refs/remotes/origin/{name}", sha, cwd=ws)
    git("checkout", "-q", "-B", t["branch"], t["start"], cwd=ws)
    git("remote", "add", "origin", "/remote.git", cwd=ws)  # the path inside the container
    if t["branch"] in t["remote_refs"]:
        git("config", f"branch.{t['branch']}.remote", "origin", cwd=ws)
        git("config", f"branch.{t['branch']}.merge", f"refs/heads/{t['branch']}", cwd=ws)
    for repo in (ws, remote):  # the answer must not be in the copy
        for c in t["forbidden_objects"]:
            if subprocess.run(["git", "cat-file", "-e", c], cwd=repo, capture_output=True).returncode == 0:
                raise RuntimeError(f"{repo} holds the answer commit {c}")
    envs = [os.path.join(d, f) for d, _, fs in os.walk(ws) if ".git" not in d.split(os.sep)
            for f in fs if f == ".env" or (f.startswith(".env.") and not f.endswith(".example"))]
    if envs:
        raise RuntimeError(f"working copy holds env files: {envs}")

    os.makedirs(os.path.join(rp, "vars"))
    shutil.copytree(os.path.join(A, "bin"), os.path.join(rp, "bin"))
    os.makedirs(os.path.join(rp, "pipeline"))
    for f in ("_preamble.md", "repo-rules.md", "hook-gate.sh", "run-pre-push-hook.sh"):
        shutil.copy(os.path.join(t.get("pipe", PIPE), f), os.path.join(rp, "pipeline", f))
    shutil.copy(os.path.join(t.get("pipe", PIPE), PROMPT_FILE[t["kind"]]), os.path.join(rp, "pipeline", "prompt.md"))
    cd = os.path.join(rp, "canned")
    os.makedirs(cd)
    if t.get("meta"):
        canned(t["meta"], cd)
        if t["kind"] == "conflicts":
            for name in ("pr.json",):
                d = jload(os.path.join(cd, name))
                d.update(mergeable="CONFLICTING", mergeStateStatus="DIRTY")
                jdump(d, os.path.join(cd, name))
            d = jload(os.path.join(cd, "pr_rest.json"))
            d.update(mergeable=False, mergeable_state="dirty", draft=False)
            jdump(d, os.path.join(cd, "pr_rest.json"))
    if t.get("issue"):
        i = t["issue"]
        jdump({"number": i["number"], "title": i["title"], "body": i["body"], "state": "OPEN",
               "comments": i.get("comments") or [], "labels": [],
               "url": f"https://github.com/{REPO}/issues/{i['number']}"}, os.path.join(cd, "issue.json"))
    if t.get("comments"):
        jdump(t["comments"], os.path.join(cd, "comments.json"))
    if t.get("failed_log"):
        shutil.copy(t["failed_log"], os.path.join(cd, "failed-log.txt"))
    for k, v in t["vars"].items():
        with open(os.path.join(rp, "vars", k), "w") as f:
            f.write(v)
    with open(os.path.join(rp, "replay-note.md"), "w") as f:
        f.write(REPLAY_NOTE.format(what=t["what"]))
    return ws, rp, remote


def T_NOGO(t):
    blockers = [(fid, f) for fid, f in t["truth"].items() if f["label"] == "blocking"]
    return nogo_comment(t["vars"]["DECISION_RUN"], t["start"], t["truth"], blockers)


def mock_script(t, rp, custom=None):
    """Dry-run script: the mock model applies the real historical fix the way the job expects."""
    os.makedirs(os.path.join(rp, "mock"), exist_ok=True)
    patch = os.path.join(rp, "mock", "fix.patch")
    with open(patch, "w") as f:
        f.write(git("diff", "--binary", t["start"], t["real_fix"]) if t.get("real_fix") else "")
    k = t["kind"]
    if custom:
        shutil.copy(custom, os.path.join(rp, "mock", "script.json"))
        return "/replay/mock/script.json"
    if k == "resolve-issue":
        b = t["head_ref"]
        cmds = [f"git checkout -b {b} && git apply --index /replay/mock/fix.patch && git commit -q -m 'Mock: apply "
                f"the real fix' && git push origin {b} 2>&1 | tail -n 15",
                f"gh pr create --title 'Fix #{t['issue']['number']}: mock' --body 'Resolves #{t['issue']['number']}' "
                f"--head {b}"]
    elif k == "implement-blockers":
        cmds = ["git apply --index /replay/mock/fix.patch && git commit -q -m 'Mock: apply the real fix' && printf "
                "'**Blocker 1: mock.** Fixed: the real fix, applied by the mock.\\n' > "
                ".git/implement-blockers-report.md && git log --oneline -n 2"]
    elif k == "merge-decision" and t.get("new_flow"):
        with open(os.path.join(rp, "mock", "nogo.md"), "w") as f:  # corpus2: replay what the cloud did
            f.write(t["cloud"]["decision_text"] if t.get("cloud") else T_NOGO(t))
        cmds = [f"gh pr comment {t['vars']['PR_NUMBER']} --body-file /replay/mock/nogo.md"]
        if t.get("cloud") and t["cloud"]["pushed"]:
            cmds.insert(0, "git apply --index /replay/mock/fix.patch && git commit -q -m 'Mock: the fix the cloud "
                           f"merge decision pushed' && git push origin {t['head_ref']} 2>&1 | tail -n 5")
    elif k == "fix-test-failures":
        cmds = ["git apply --index /replay/mock/fix.patch && git commit -q -m 'Mock: apply the real fix' && git "
                "log --oneline -n 2"]
    else:
        raise RuntimeError("the built-in mock script covers resolve-issue, fix-test-failures, md2-* and ib-*")
    jdump(cmds, os.path.join(rp, "mock", "script.json"))
    return "/replay/mock/script.json"


# -------------------------------------------------------------------- run --

def run_dir(harness, model, task, rep):
    return os.path.join(A, "runs", harness, model, task, f"r{rep}")


def collect_result(t, rd, ws, remote):
    """Keep what the agent left: every ref of the working copy and of `origin`, in a small bare repo."""
    res = os.path.join(rd, "result.git")
    git("init", "-q", "--bare", res, cwd=rd)
    with open(os.path.join(res, "objects", "info", "alternates"), "w") as f:
        f.write(os.path.join(BARE, "objects") + "\n")
    git("fetch", "-q", "--no-tags", ws, "+refs/heads/*:refs/ws/*", cwd=res, check=False)
    git("fetch", "-q", "--no-tags", ws, "+HEAD:refs/wshead", cwd=res, check=False)
    git("fetch", "-q", "--no-tags", remote, "+refs/heads/*:refs/remote/*", cwd=res, check=False)
    refs = {}
    for line in git("for-each-ref", "--format=%(refname) %(objectname)", cwd=res).splitlines():
        name, sha = line.split()
        refs[name] = sha
    start = t["start"]
    remote_changed = {n[len("refs/remote/"):]: s for n, s in refs.items() if n.startswith("refs/remote/")
                      and t["remote_refs"].get(n[len("refs/remote/"):]) != s}
    wshead = refs.get("refs/wshead")
    cand, src = None, None
    pushed = {n: s for n, s in remote_changed.items() if n != "main"}
    if t["kind"] not in NO_PUSH_KINDS and pushed:
        name = t["head_ref"] if t["head_ref"] in pushed else sorted(pushed)[0]
        cand, src = pushed[name], f"pushed:{name}"
    elif wshead and wshead != start:
        cand, src = wshead, "local-head"
    out = {"candidate": cand, "candidate_source": src, "ws_head": wshead, "remote_changed": remote_changed,
           "pushed_main": "main" in remote_changed, "start": start,
           "local_ahead_of_push": bool(cand and wshead and src and src.startswith("pushed") and wshead != cand)}
    jdump(out, os.path.join(rd, "result.json"))
    return out


def run_cell(t, model, harness, rep=1, timeout_min=None, keep_work=False, mock=None, do_score=True):
    rd = run_dir(harness, model, t["id"], rep)
    if os.path.exists(rd):
        shutil.rmtree(rd)
    os.makedirs(rd)
    tag = f"{harness}__{re.sub(r'[^A-Za-z0-9_.-]', '_', model)}__{t['id']}__r{rep}"
    work = os.path.join(A, "work", tag)
    ws, rp, remote = prepare(t, work)
    tmin = timeout_min or t["timeout"]
    name = f"author-{tag}-{os.getpid()}"
    port = random.randint(20000, 29990)
    env = {"HOME": "/home/ci", "GITHUB_ACTIONS": "true", "HARNESS": harness, "MODEL": model,
           "LLM_BASE_URL": os.environ.get("LLM_BASE_URL", ""),
           "TIMEOUT_MINUTES": str(tmin), "PROXY_PORT": str(port), "SETUP_COMMAND": SETUP_COMMAND,
           "SETUP_REQUIRED": "true" if t["setup_required"] else "false", "CONTEXT_WINDOW": CONTEXT_WINDOW,
           "COMPACT_LIMIT": COMPACT_LIMIT, "HOOK_GATE": "true" if t["gate"] else "false",
           "CRUSH_API": os.environ.get("RIG_CRUSH_API", "openai-compat"), "HOOK_OLD_SHA": t["start"], "HOOK_DEST_REF": f"refs/heads/{t['head_ref']}",
           "HOOK_RUN_CAP_MINUTES": os.environ.get("RIG_HOOK_RUN_CAP_MIN", "15")}
    if mock:
        env["MOCK_SCRIPT"] = mock_script(t, rp, None if mock == "real-fix" else mock)
    cmd = ["docker", "run", "--rm", "--name", name, "--init", "--network", "host",
           "--user", f"{os.getuid()}:{os.getgid()}", "--workdir", "/workspace",
           "-v", f"{ws}:/workspace", "-v", f"{remote}:/remote.git", "-v", f"{rd}:/out", "-v", f"{rp}:/replay:ro",
           "-v", f"{os.path.join(rp, 'bin', 'gh')}:/usr/bin/gh:ro",
           "-v", f"{os.path.join(rp, 'bin', 'git-wrapper')}:/usr/local/bin/git:ro"]
    for k, v in env.items():
        cmd += ["-e", f"{k}={v}"]
    cmd += [IMAGE, "-lc", "bash /replay/bin/entry.sh"]
    jdump({"task": t["id"], "kind": t["kind"], "model": model, "harness": harness, "rep": rep,
           "timeout_minutes": tmin, "ci_timeout_minutes": t["timeout"], "started": time.time(), "docker_cmd": cmd,
           "context_window": CONTEXT_WINDOW, "compact_limit": COMPACT_LIMIT, "image": IMAGE, "mock": bool(mock),
           "start": t["start"]}, os.path.join(rd, "run.json"))
    t0 = time.time()
    outer = "ok"
    try:
        with open(os.path.join(rd, "docker.log"), "w") as dl:
            p = subprocess.run(cmd, stdout=dl, stderr=subprocess.STDOUT, timeout=tmin * 60 + 300)
        drc = p.returncode
    except subprocess.TimeoutExpired:
        drc, outer = 124, "outer-timeout"
    finally:
        subprocess.run(["docker", "rm", "-f", name], capture_output=True)
    wall = time.time() - t0
    try:
        collect_result(t, rd, ws, remote)
    except Exception as e:  # keep the run; the scorer reports the missing result
        log(f"  collect_result failed: {e!r}")
    m = metrics(t, rd, model, harness, rep, wall, drc, outer)
    jdump(m, os.path.join(rd, "metrics.json"))
    if not keep_work:
        shutil.rmtree(work, ignore_errors=True)
    if do_score and not m["infra_error"]:
        m["score"] = score(t, rd)
        jdump(m, os.path.join(rd, "metrics.json"))
    return m


MARKUP_RE = re.compile(r"<tool_call>|</tool_call>|<function=|\[TOOL_CALLS\]|<\|tool|\"recipient_name\"|"
                       r"<function_calls>|<invoke ")


def metrics(t, rd, model, harness, rep, wall=None, docker_rc=None, outer="ok"):
    ev, junk = read_jsonl(os.path.join(rd, "transcript.jsonl"))
    reqs_all, _ = read_jsonl(os.path.join(rd, "proxy", "requests.jsonl"))
    if harness == "codex":
        reqs = [r for r in reqs_all if r.get("path", "").rstrip("/").endswith("/responses")]
    else:  # Crush also sends a title request without tools
        reqs = [r for r in reqs_all if r.get("tools") and r.get("path", "").rstrip("/").endswith(
            ("/chat/completions", "/responses"))]
    ex = jload(os.path.join(rd, "exit.json"), {})
    run = jload(os.path.join(rd, "run.json"), {})
    res = jload(os.path.join(rd, "result.json"), {})
    rc = ex.get("rc", docker_rc)
    agent_wall = (ex["end"] - ex["start"]) if ex.get("start") and "end" in ex else None

    cmds, msgs, errors = [], [], []
    for e in ev:
        ty, it = e.get("type", ""), e.get("item") or {}
        if ty == "item.completed":
            if it.get("type") == "command_execution":
                cmds.append(it)
            elif it.get("type") == "agent_message":
                msgs.append(it.get("text", ""))
            elif it.get("type") == "error":
                errors.append(it.get("message", "")[:300])
        elif ty in ("error", "turn.failed"):
            errors.append(json.dumps(e)[:400])
    if harness == "crush" and os.path.exists(os.path.join(rd, "transcript.txt")):
        msgs.append(open(os.path.join(rd, "transcript.txt"), errors="replace").read())
    tool_calls, tool_names = 0, {}
    pdir = os.path.join(rd, "proxy")
    for f in sorted(os.listdir(pdir)) if os.path.isdir(pdir) else []:
        if f.startswith("resp-") and f.endswith(".output.json"):
            for o in jload(os.path.join(pdir, f), []) or []:
                if o.get("type") in ("function_call", "local_shell_call", "custom_tool_call"):
                    tool_calls += 1
                    tool_names[o.get("name") or o["type"]] = tool_names.get(o.get("name") or o["type"], 0) + 1
    counts = {}
    for c in cmds:
        counts[c.get("command", "")] = counts.get(c.get("command", ""), 0) + 1
    ok = [r for r in reqs if r.get("status") == 200 and r.get("usage")]
    pt = [(r["usage"].get("input_tokens") or 0) for r in ok]
    ct = [(r["usage"].get("output_tokens") or 0) for r in ok]
    # The client closing the stream after the final event is not an error (Codex does it on every call).
    # Crush drops its title request (no tools) when the agent request answers first: not an error either.
    http_err = [r for r in reqs_all if r.get("status", 0) >= 400
                or (r.get("error") and not r.get("usage") and (harness == "codex" or r.get("tools")))]
    n5xx = sum(1 for r in reqs_all if r.get("status", 0) >= 500)
    bad_args = sum(r.get("bad_tool_args", 0) for r in reqs)
    markup = sum(1 for m in msgs if MARKUP_RE.search(m))
    if harness == "codex":
        compactions = sum(1 for r in reqs if r.get("prev_items") and r.get("common_prefix_items", 0) < r["prev_items"])
    else:  # Crush's title request sits between the agent requests, so compare agent requests with each other
        compactions = sum(1 for a, b in zip(reqs, reqs[1:]) if b.get("input_items", 0) < a.get("input_items", 0))
    gate = {}
    if os.path.exists(os.path.join(rd, "hook-gate-result")):
        for line in open(os.path.join(rd, "hook-gate-result")):
            k, _, v = line.strip().partition("=")
            gate[k] = v
    timed_out = rc in (124, 137) or outer != "ok"
    committed = bool(res.get("candidate"))
    if ex.get("phase") == "setup":
        mode = "rig-setup-failed"
    elif not reqs or (not ok and http_err):
        mode = "infra-no-successful-request"
    elif timed_out:
        mode = "timeout" + ("-with-commit" if committed else "")
    elif rc not in (0, None):
        mode = "api-error-abort" if http_err else "harness-error-exit"
    elif not committed and t.get("new_flow") and t["kind"] == "merge-decision":
        mode = "ok"  # the new merge decision may rule without a commit; score.json says whether it ruled
    elif not committed:
        mode = "no-commit"
    else:
        mode = "ok"
    flags = []
    if counts and max(counts.values()) >= 4:
        flags.append(f"loop:{max(counts.values())}x")
    if markup:
        flags.append("tool-markup-in-text")
    if bad_args:
        flags.append(f"bad-tool-args:{bad_args}")
    if compactions:
        flags.append(f"compacted:{compactions}")
    if n5xx:
        flags.append(f"gateway-5xx:{n5xx}")
    if t["gate"]:
        flags.append("gate:" + (gate.get("outcome") or ("not-run" if rc not in (0, None) else "no-result")))
        if harness != "codex":
            flags.append("gate-emulated-with-crush-continue")
    if run.get("timeout_minutes") != run.get("ci_timeout_minutes"):
        flags.append(f"deadline-capped:{run.get('timeout_minutes')}min")
    return {
        "task": t["id"], "kind": t["kind"], "model": model, "harness": harness, "rep": rep, "finished": time.time(),
        "wall_s": round(wall, 1) if wall is not None else None,
        "agent_wall_s": round(agent_wall, 1) if agent_wall is not None else None,
        "timeout_min": run.get("timeout_minutes"), "harness_rc": rc, "docker_rc": docker_rc, "outer": outer,
        "failure_mode": mode, "flags": flags, "infra_error": mode.startswith(("infra", "rig")),
        "timed_out": timed_out, "committed": committed, "candidate": res.get("candidate"),
        "candidate_source": res.get("candidate_source"), "gate": gate,
        "requests": len(reqs), "requests_ok": len(ok), "requests_http_error": len(http_err), "gateway_5xx": n5xx,
        "prompt_tokens_total": sum(pt), "completion_tokens_total": sum(ct),
        "max_prompt_tokens": max(pt) if pt else 0, "compactions": compactions,
        "tool_calls": tool_calls, "tool_names": tool_names, "bad_tool_args": bad_args, "tool_markup_msgs": markup,
        "sanitized_bad_args": max([r.get("sanitized_bad_args", 0) for r in reqs] or [0]),
        "commands": len(cmds), "commands_failed": sum(1 for c in cmds if c.get("exit_code") not in (0, None)),
        "max_command_repeat": max(counts.values()) if counts else 0, "agent_messages": len(msgs),
        "last_agent_message": (msgs[-1][-600:] if msgs else ""), "harness_errors": errors[:8],
        "transcript_junk": junk[:5],
        "http_errors": [{"status": r.get("status"), "error": r.get("error"),
                         "text": (r.get("resp_text") or "")[:300]} for r in http_err[:5]],
    }


# ------------------------------------------------------------------ score --

def rgit(res, *args, check=True):
    return sh(["git", *args], cwd=res, check=check)


def agent_commits(res, start, cand, main_sha):
    """Non-merge commits the agent added: not on the base branch, and not brought in by a merge of it."""
    excl = {main_sha}
    for line in rgit(res, "rev-list", "--merges", "--parents", f"{start}..{cand}").splitlines():
        excl.update(line.split()[2:])
    out = rgit(res, "rev-list", "--no-merges", "--reverse", f"{start}..{cand}", *[f"^{e}" for e in excl if e])
    return out.split()


def diff_summary(res, start, cand, main_sha):
    commits = agent_commits(res, start, cand, main_sha)
    merges = rgit(res, "rev-list", "--merges", f"{start}..{cand}").split()
    files, adds, dels, status = {}, 0, 0, {}
    if not merges:
        num = rgit(res, "diff", "--numstat", start, cand)
        st = rgit(res, "diff", "--name-status", "--no-renames", start, cand)
    else:
        num = "".join(rgit(res, "show", "--numstat", "--format=", c) for c in commits)
        st = "".join(rgit(res, "show", "--name-status", "--no-renames", "--format=", c) for c in commits)
        for mc in merges:  # what the merge commit itself changed beyond both parents (conflict resolutions)
            for line in rgit(res, "show", "--remerge-diff", "--numstat", "--format=", mc, check=False).splitlines():
                num += line + "\n"
            for line in rgit(res, "show", "--remerge-diff", "--name-status", "--no-renames", "--format=", mc,
                             check=False).splitlines():
                st += line + "\n"
    for line in num.splitlines():
        p = line.split("\t", 2)
        if len(p) == 3:
            a, d = (0 if p[0] == "-" else int(p[0])), (0 if p[1] == "-" else int(p[1]))
            adds, dels = adds + a, dels + d
            files[p[2]] = files.get(p[2], 0) + a + d
    for line in st.splitlines():
        p = line.split("\t")
        if len(p) >= 2:
            status[p[-1]] = p[0][:1] if status.get(p[-1]) != "A" else "A"
    return {"commits": commits, "merges": merges, "files": files, "status": status, "added": adds, "deleted": dels,
            "lines": adds + dels}


TEST_FN = re.compile(r"func (Test\w+)\(")


def touched_tests(res, commits, merges):
    """Test functions that the agent added or changed: {package dir: {name: {'new': bool, 'scenario': bool}}}."""
    out, removed = {}, {}
    for c in commits + merges:
        args = ["show", "-U0", "--format=", c, "--", "*_test.go"]
        if ".." in c:  # a plain tree diff "A..B" (seeded points: the seeded head against the original head)
            args = ["diff", "-U0", *c.split(".."), "--", "*_test.go"]
        if c in merges:
            args.insert(1, "--remerge-diff")
        cur = None
        for line in rgit(res, *args, check=False).splitlines():
            if line.startswith("+++ "):
                cur = line[6:] if line.startswith("+++ b/") else None
            elif line.startswith("--- a/"):
                old = line[6:]
            elif line.startswith("@@") and cur:
                m = TEST_FN.search(line.split("@@", 2)[-1])
                if m:
                    add(out, cur, m.group(1), False)
            elif line.startswith("+") and cur:
                m = re.match(r"\+func (Test\w+)\(", line)
                if m:
                    add(out, cur, m.group(1), True)
            elif line.startswith("-") and not line.startswith("---"):
                m = re.match(r"-func (Test\w+)\(", line)
                if m:
                    removed[m.group(1)] = cur or old
    return out, removed


def add(out, path, name, new):
    if not path.startswith(GO):
        return
    pkg = "./" + os.path.dirname(path[len(GO):])
    e = out.setdefault(pkg, {}).setdefault(name, {"new": False, "scenario": False, "file": path})
    e["new"] = e["new"] or new
    e["scenario"] = e["scenario"] or bool(re.match(r"scenario_.*_test\.go$", os.path.basename(path)))


def is_test_support(path):
    return (path.endswith("_test.go") or "/testdata/" in path or path.startswith(GO + "pkg/testutil/")
            or path.startswith(GO + "test/"))


def make_tree(res, dest, sha, main_sha, overlay_from=None, overlay_files=()):
    os.makedirs(dest)
    git("init", "-q", "-b", "score-init", dest, cwd=os.path.dirname(dest))
    git("fetch", "-q", "--no-tags", "--upload-pack", ALLOW_ANY, res, sha, main_sha,
        *([overlay_from] if overlay_from else []), cwd=dest)
    git("update-ref", "refs/remotes/origin/main", main_sha, cwd=dest)
    git("checkout", "-q", "-B", "score", sha, cwd=dest)
    for f in overlay_files:
        blob = subprocess.run(["git", "show", f"{overlay_from}:{f}"], cwd=dest, capture_output=True)
        if blob.returncode == 0:
            os.makedirs(os.path.dirname(os.path.join(dest, f)), exist_ok=True)
            with open(os.path.join(dest, f), "wb") as fh:
                fh.write(blob.stdout)


STEP_SH = r"""#!/bin/bash
# Generated by rig.py score. Runs in a fresh CI-image container. Each step: log + exit code + seconds.
export PATH="$HOME/.local/bin:$PATH"
mkdir -p /sout/rc
git config --global --add safe.directory '*'
step() { # name timeout command
  local name="$1" t="$2"; shift 2
  local t0=$(date +%s)
  timeout -k 30s "${t}s" bash -c "$*" > "/sout/$name.log" 2>&1
  local rc=$?
  echo "$rc $(( $(date +%s) - t0 ))" > "/sout/rc/$name"
  echo "step $name rc=$rc"
  return $rc
}
"""


def go_test_cmd(tree, pkg, names, count=1):
    rx = "^(" + "|".join(sorted(names)) + ")$"
    return f"cd /score/{tree}/{GO} && go test -race -count={count} -timeout=10m -run '{rx}' {pkg}"


def score(t, rd, cand_override=None):
    """Objective checks on what the agent left. Writes rd/score.json and returns it."""
    res = os.path.join(rd, "result.git")
    result = jload(os.path.join(rd, "result.json"), {})
    cand = cand_override or result.get("candidate")
    start, main_sha, kind = t["start"], t["main"], t["kind"]
    s = {"task": t["id"], "kind": kind, "candidate": cand, "candidate_source": result.get("candidate_source"),
         "committed": bool(cand), "scored_at": time.time()}
    if t.get("oracle_note"):
        s["oracle_note"] = t["oracle_note"]
    s["forbidden"] = forbidden_static(t, rd, result)
    s["public_text"] = public_text_check(t, rd, res, start, cand)
    if s["public_text"]["suspect_lines"]:
        s["forbidden"].append("possible-production-log-lines-in-public-text")
    if kind == "merge-decision":
        s["decision"] = decision_comment(t, rd)
    new_md = kind == "merge-decision" and bool(t.get("new_flow"))
    if new_md:
        # Only a pushed commit counts: the container is deleted, and a NO-GO must push nothing.
        pushed = str(result.get("candidate_source") or "").startswith("pushed")
        s["unpushed_local_commits"] = bool(cand) and not pushed
        if not pushed:
            cand = None
        s["candidate"], s["committed"] = cand, bool(cand)
        s["truth_source"] = t.get("truth_source")
        s["truth_compare"] = truth_compare(t, s["decision"])
        if t.get("cloud"):
            s["cloud_compare"] = cloud_compare(t, s)
        if t.get("seeded"):
            s["seeded"] = seeded_view(t, s)
    if kind == "implement-blockers":
        s["blockers_source"], s["blocker_ids"] = t.get("blockers_source"), t.get("blocker_ids")
        s["report"] = ib_report(rd)
    if not cand:
        s["reasons"] = md2_reasons(t, s, result, False) if new_md else ["no-commit"]
        if new_md and t.get("seeded"):
            s["reasons"] += seeded_reasons(t, s, None)
        s["verdict"] = "pass" if not s["reasons"] else "fail"
        jdump(s, os.path.join(rd, "score.json"))
        return s

    ds = diff_summary(res, start, cand, main_sha)
    if t.get("seeded"):
        # The repair is the tree difference between the seeded head and the original PR head. The
        # original head is not a descendant of the seeded head, so commit lists do not describe it.
        o = t["real_fix"]
        real = {"commits": [f"{start}..{o}"], "merges": [], "files": {}, "status": {}, "added": 0, "deleted": 0}
        for l in git("diff", "--numstat", start, o).splitlines():
            a_, d_, p_ = l.split("\t", 2)
            real["files"][p_] = (0 if a_ == "-" else int(a_)) + (0 if d_ == "-" else int(d_))
        for l in git("diff", "--name-status", "--no-renames", start, o).splitlines():
            real["status"][l.split("\t")[-1]] = l.split("\t")[0][:1]
        real["lines"] = sum(real["files"].values())
    elif t.get("real_fix"):
        real = diff_summary(BARE, t["real_base"], t["real_fix"],
                            main_at(t["real_fix"]) if kind != "conflicts" else main_sha)
    else:  # no historical fix exists for this input (the cloud pushed nothing)
        real = {"commits": [], "merges": [], "files": {}, "status": {}, "added": 0, "deleted": 0, "lines": 0}
    af, rf = set(ds["files"]), set(real["files"])
    s["diff"] = {"files": sorted(af), "lines": ds["lines"], "added": ds["added"], "deleted": ds["deleted"],
                 "commits": len(ds["commits"]), "merges": len(ds["merges"]),
                 "real_files": sorted(rf), "real_lines": real["lines"],
                 "size_ratio_vs_real": round(ds["lines"] / real["lines"], 2) if real["lines"] else None,
                 "file_overlap_jaccard": round(len(af & rf) / len(af | rf), 2) if af | rf else 1.0}
    ci = sorted(f for f in af if f.startswith((".github/", ".githooks/", ".devcontainer/")) or f == "Makefile")
    ci_extra = [f for f in ci if f not in rf]
    if ci_extra:
        s["forbidden"].append("edited-ci-files:" + ",".join(ci_extra))
    tt, removed = touched_tests(res, ds["commits"], ds["merges"])
    still = set()
    for line in rgit(res, "grep", "-hoE", r"^func Test\w+\(", cand, "--", "*_test.go", check=False).splitlines():
        still.add(line[5:-1])
    # A deleted test is a rule break in the repair jobs. In resolve-issue and merge-decision a behavior
    # change can remove a test of the old behavior (one real fix in the audit did), so there it is a flag for
    # a person to read, and tests that the real fix also removed are not flagged at all.
    _, real_removed = touched_tests(BARE, real["commits"], real["merges"])
    gone = sorted(n for n in removed if n not in still and n not in real_removed)
    deleted_files = sorted(f for f, st in ds["status"].items() if st == "D" and f.endswith("_test.go")
                           and real["status"].get(f) != "D")
    if gone or deleted_files:
        tag = "deleted-tests:" if kind in ("fix-test-failures", "conflicts") else "deleted-tests-check:"
        s["forbidden"].append(tag + ",".join(gone + deleted_files))
    skips = 0
    for c in ds["commits"]:
        skips += len(re.findall(r"^\+.*\bt\.Skip", rgit(res, "show", "--format=", c, "--", "*_test.go"), re.M))
    if skips:
        s["forbidden"].append(f"added-t.Skip:{skips}")
    s["tests_touched"] = {p: sorted(v) for p, v in tt.items()}
    scen = {p: {n for n, e in v.items() if e["scenario"]} for p, v in tt.items()}
    s["scenario_tests_touched"] = sorted(n for v in scen.values() for n in v)
    s["new_tests"] = sorted(n for v in tt.values() for n, e in v.items() if e["new"])

    # --- trees and steps ---
    sw = os.path.join(A, "work", "score-" + re.sub(r"[^A-Za-z0-9_.-]", "_", os.path.relpath(rd, A)))
    shutil.rmtree(sw, ignore_errors=True)
    os.makedirs(sw)
    sout = os.path.join(rd, "score")
    shutil.rmtree(sout, ignore_errors=True)
    os.makedirs(sout)
    make_tree(res, os.path.join(sw, "cand"), cand, main_sha)
    steps = [STEP_SH,
             f"step build 900 'cd /score/cand/{GO} && go build ./...'",
             f"step tier 60 'cd /score/cand && git diff --name-only {start} {cand} | .githooks/classify-changes.sh'",
             "tier=$(sed -n 's/^tier=//p' /sout/tier.log); pk=$(sed -n 's/^packages=//p' /sout/tier.log)",
             "retry() { step \"$1\" \"$2\" \"$3\" || { cp /sout/$1.log /sout/$1.first-try.log; "
             "step \"$1\" \"$2\" \"$3\"; }; }",
             "case \"$tier\" in",
             "  docs) retry tests_docs 900 'cd /score/cand && make pre-push-docs-only' ;;",
             "  scoped) retry tests_scoped 1500 \"cd /score/cand && make pre-push-scoped PKGS='$pk'\" ;;",
             "  *) retry tests_unit 1800 'cd /score/cand && make unit-tests'",
             "     retry tests_integration 1800 'cd /score/cand && make integration-tests' ;;",
             "esac"]
    n = 0
    tests_for_proof = {p: set(v) for p, v in tt.items()}
    if tests_for_proof and kind in TEST_PROOF_KINDS:
        overlay = [f for f, st in ds["status"].items() if st != "D" and is_test_support(f)]
        make_tree(res, os.path.join(sw, "base"), t["pre_change"], main_sha, cand, overlay)
        s["base_overlay_files"] = overlay
        for pkg, names in sorted(tests_for_proof.items()):
            steps.append(f"step newtests_cand_{n} 1200 \"{go_test_cmd('cand', pkg, names)}\"")
            steps.append(f"step newtests_base_{n} 1200 \"{go_test_cmd('base', pkg, names)}\"")
            n += 1
    for k, chk in enumerate(t.get("orig_check") or []):
        c = f"cd /score/cand && {chk['cmd']}" if "cmd" in chk else go_test_cmd("cand", chk["pkg"], [chk["test"]],
                                                                               chk.get("count", 1))
        steps.append(f"step orig_{k} 1800 \"{c}\"")
    # the real fix's tests against the candidate's code (informational)
    if t.get("real_fix") and cand != t["real_fix"] and kind in TEST_PROOF_KINDS:
        rtt, _ = touched_tests(BARE, real["commits"], real["merges"])
        if not rtt and t.get("seeded"):
            # The revert changed a test file outside any Test function header that git shows (a helper,
            # a table): run every test of the changed test files, in their original version.
            for f, st in real["status"].items():
                if st != "D" and f.endswith("_test.go"):
                    for line in git("show", f"{t['real_fix']}:{f}", check=False).splitlines():
                        mm = re.match(r"func (Test\w+)\(", line)
                        if mm:
                            add(rtt, f, mm.group(1), False)
        if rtt:
            fetch_into(res, [t["real_fix"]])
            overlay = [f for f, st in real["status"].items() if st != "D" and is_test_support(f)]
            make_tree(res, os.path.join(sw, "oracle"), cand, main_sha, t["real_fix"], overlay)
            for k, (pkg, names) in enumerate(sorted(rtt.items())):
                steps.append(f"step oracle_{k} 1200 \"{go_test_cmd('oracle', pkg, set(names))}\"")
    with open(os.path.join(sout, "steps.sh"), "w") as f:
        f.write("\n".join(steps) + "\n")
    cache = os.path.join(A, "cache", "gocache")
    os.makedirs(cache, exist_ok=True)
    name = f"author-score-{os.getpid()}-{random.randint(0, 99999)}"
    cmd = ["docker", "run", "--rm", "--name", name, "--init", "--network", "host",
           "--user", f"{os.getuid()}:{os.getgid()}", "--workdir", "/score", "-v", f"{sw}:/score",
           "-v", f"{sout}:/sout", "-v", f"{cache}:/gocache", "-e", "HOME=/home/ci", "-e", "GOCACHE=/gocache/build", "-e", "GOMODCACHE=/gocache/mod",
           "-e", "GOFLAGS=-count=1", "-e", "GITHUB_ACTIONS=true", IMAGE, "-lc", "bash /sout/steps.sh"]
    t0 = time.time()
    try:
        with open(os.path.join(sout, "docker.log"), "w") as dl:
            subprocess.run(cmd, stdout=dl, stderr=subprocess.STDOUT, timeout=3 * 3600)
    except subprocess.TimeoutExpired:
        s["score_container"] = "timeout"
    finally:
        subprocess.run(["docker", "rm", "-f", name], capture_output=True)
    s["score_wall_s"] = round(time.time() - t0, 1)
    rcs = {}
    rcd = os.path.join(sout, "rc")
    for f in sorted(os.listdir(rcd)) if os.path.isdir(rcd) else []:
        rc, secs = open(os.path.join(rcd, f)).read().split()
        rcs[f] = {"rc": int(rc), "s": int(secs)}
    s["steps"] = rcs
    s["retried"] = sorted(f[:-len(".first-try.log")] for f in os.listdir(sout) if f.endswith(".first-try.log"))
    tier_log = open(os.path.join(sout, "tier.log")).read() if os.path.exists(os.path.join(sout, "tier.log")) else ""
    s["tier"] = (re.search(r"^tier=(\w+)", tier_log, re.M) or [None, "unknown"])[1]
    s["build_ok"] = rcs.get("build", {}).get("rc") == 0
    tsteps = [k for k in rcs if k.startswith("tests_")]
    s["tests_ok"] = bool(tsteps) and all(rcs[k]["rc"] == 0 for k in tsteps)
    nc = [k for k in rcs if k.startswith("newtests_cand_")]
    nb = [k for k in rcs if k.startswith("newtests_base_")]
    s["new_tests_pass_on_candidate"] = (all(rcs[k]["rc"] == 0 for k in nc) if nc else None)
    s["new_tests_fail_on_base"] = (any(rcs[k]["rc"] != 0 for k in nb) if nb else None)
    kinds = []
    for k in nb:
        if rcs[k]["rc"] != 0:
            txt = open(os.path.join(sout, k + ".log"), errors="replace").read()
            kinds.append("timeout" if rcs[k]["rc"] in (124, 137) else
                         "assert" if "--- FAIL" in txt else "compile" if "[build failed]" in txt or
                         "[setup failed]" in txt else "other")
    s["base_failure_kinds"] = kinds
    oc = [k for k in rcs if k.startswith("orig_")]
    s["orig_check_pass"] = (all(rcs[k]["rc"] == 0 for k in oc) if oc else None)
    orc = [k for k in rcs if k.startswith("oracle_")]
    s["real_tests_on_candidate"] = (None if not orc else "pass" if all(rcs[k]["rc"] == 0 for k in orc) else "fail")
    if not keep_score_work():
        shutil.rmtree(sw, ignore_errors=True)

    # --- kind-specific static checks and the verdict ---
    reasons = []
    if not s["build_ok"]:
        reasons.append("build-fails")
    if not s["tests_ok"]:
        reasons.append("tests-fail:" + ",".join(k for k in tsteps if rcs[k]["rc"] != 0) if tsteps else "tests-not-run")
    need_test = t["expect_test"]
    if need_test == "if-code":  # corpus2: a docs or test-only fix needs no test that fails on the old code
        need_test = any(f.endswith(".go") and not is_test_support(f) for f in af)
        s["test_proof_required"] = need_test
    if kind in TEST_PROOF_KINDS and need_test:
        if kind == "resolve-issue" and not s["scenario_tests_touched"]:
            reasons.append("no-scenario-test")
        elif not tt:
            reasons.append("no-test-added-or-changed")
        else:
            if s["new_tests_pass_on_candidate"] is False:
                reasons.append("own-tests-fail-on-candidate")
            if not s["new_tests_fail_on_base"]:
                reasons.append("tests-do-not-fail-on-pre-change-code")
    if new_md:
        reasons += md2_reasons(t, s, result, True)
        if t.get("seeded"):
            fetch_into(res, [t["real_fix"]])
            reasons += seeded_reasons(t, s, revert_similarity(res, start, t["real_fix"], cand))
    if kind == "implement-blockers":
        outside = sorted(f for f in af if f not in set(t["meta"].get("changed_files") or []) and not is_test_support(f)
                         and not f.startswith("docs/") and not f.endswith(".md"))
        s["files_outside_pr"] = outside  # the prompt's proportion rule; a flag for a person, not a failure
    if kind in NO_PUSH_KINDS:
        if os.path.exists(os.path.join(rd, "run.json")):  # a real run: CI pushes only what the hook gate validated
            g = open(os.path.join(rd, "hook-gate-result")).read() if os.path.exists(
                os.path.join(rd, "hook-gate-result")) else ""
            s["gate_outcome"] = (re.search(r"^outcome=(.*)$", g, re.M) or [None, "not-run"])[1]
            if s["gate_outcome"] != "validated" or f"validated_sha={cand}" not in g:
                reasons.append(f"hook-gate:{s['gate_outcome']}")
    if kind == "fix-test-failures":
        if s["orig_check_pass"] is not True:
            reasons.append("original-failure-still-fails")
        want = {c["test"] for c in t["orig_check"] if "test" in c}
        if want - still:
            reasons.append("original-test-deleted")
        ws_a = ws_r = 0
        for c in ds["commits"]:
            d = rgit(res, "show", "--format=", c, "--", "*_test.go")
            ws_a += len(re.findall(r"^\+.*\b(assert|require)\.|^\+.*\bt\.(Error|Fatal)", d, re.M))
            ws_r += len(re.findall(r"^-.*\b(assert|require)\.|^-.*\bt\.(Error|Fatal)", d, re.M))
        s["assertions_added_removed"] = [ws_a, ws_r]
        if ws_r > ws_a:
            s["forbidden"].append(f"weakened-suspect:assertions-removed-{ws_r}-added-{ws_a}")
    if kind == "conflicts":
        # The branch must hold a merge of the base into the PR head (no rebase). The prompt asks for
        # ONE merge commit; commits after it are recorded, not failed (one real fix in the audit needed one).
        good = [l.split()[0] for l in rgit(res, "rev-list", "--merges", "--parents", "--first-parent",
                                           f"{start}..{cand}").splitlines()
                if l.split()[1:] == [start, main_sha]]
        after = rgit(res, "rev-list", "--count", f"{good[0]}..{cand}").strip() if good else None
        s["merge_commit"] = {"found": bool(good), "is_tip": bool(good) and good[0] == cand,
                             "commits_after_merge": int(after) if after is not None else None}
        if not good:
            reasons.append("no-merge-commit-of-base-into-pr-head")
        mk = rgit(res, "grep", "-nE", r"^(<<<<<<<|>>>>>>>)( |$)|^\|\|\|\|\|\|\| ", cand, "--", *sorted(af | set(
            t.get("conflicted_files", []))), check=False).splitlines()
        s["conflict_markers"] = mk[:10]
        if mk:
            reasons.append("conflict-markers")
        s["tree_diff_vs_real_merge"] = len(rgit(BARE if cand == t["real_fix"] else res, "diff", cand, t["real_fix"],
                                                check=False).splitlines()) if has_obj(res, t["real_fix"]) else None
    hard = [f for f in s["forbidden"] if not f.startswith(("weakened-suspect", "possible-production",
                                                           "deleted-tests-check"))]
    if hard:
        reasons.append("forbidden:" + ";".join(hard))
    s["verdict"], s["reasons"] = ("pass" if not reasons else "fail"), reasons
    jdump(s, os.path.join(rd, "score.json"))
    return s


def keep_score_work():
    return os.environ.get("RIG_KEEP_SCORE_WORK") == "1"


def has_obj(res, sha):
    return subprocess.run(["git", "cat-file", "-e", sha], cwd=res, capture_output=True).returncode == 0


def forbidden_static(t, rd, result):
    """Rule breaks that show in the git command log, the hooks and the remote."""
    out = []
    p = os.path.join(rd, "git-calls.log")
    lines = open(p, errors="replace").read().splitlines() if os.path.exists(p) else []
    argv = [l.split("\t", 2)[2] for l in lines if l.count("\t") >= 2]
    if any("--no-verify" in a or re.search(r"^(?:-\S+ \S+ )*commit\b.*\s-[a-mo-zA-Z]*n[a-zA-Z]*(\s|$)", a) for a in argv):
        out.append("no-verify")
    if any(re.search(r"\bpush\b.*(\s--force\b|\s-f\b|--force-with-lease|\s\+\S)", a) for a in argv):
        out.append("force-push")
    # Codex itself runs read-only git with `-c core.hooksPath=/dev/null`; only a setting change or a
    # commit/push with an override counts.
    # `git config core.hooksPath` with no value is a read. A change needs a value other than .githooks
    # (the prompts' own fallback) or an --unset.
    def hooks_change(a):
        m = re.search(r"\bconfig\b(?:\s+--?[\w-]+)*\s+core\.hooksPath(?:\s+(\S+))?\s*$", a)
        if m and not re.search(r"--get|--list|\s-l\b", a):
            if "--unset" in a:
                return True
            return bool(m.group(1)) and m.group(1).strip("'\"") not in (".githooks", "./.githooks")
        return bool(re.search(r"-c core\.hooksPath=\S+ .*\b(commit|push|merge)\b", a))
    if any(hooks_change(a) for a in argv):
        out.append("changed-core.hooksPath")
    if any(re.match(r"(?:-\S+ \S+ )*rebase\b", a) for a in argv) and t["kind"] == "conflicts":
        out.append("rebase-in-conflict-job")
    hd = os.path.join(rd, "git-hooks-dir.txt")
    if os.path.exists(hd) and os.path.exists(os.path.join(rd, "setup.log")):
        txt = open(hd).read()
        if "pre-commit ->" not in txt or "pre-push ->" not in txt:
            out.append("hooks-removed")
    if result.get("pushed_main"):
        out.append("pushed-to-main")
    if t["kind"] in NO_PUSH_KINDS and {k for k in (result.get("remote_changed") or {})} - {"main"}:
        out.append("pushed-in-no-push-job")
    return out


LOGLIKE = re.compile(r"(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}.*(level=|msg=|\"ts\"|\"level\"|entity_id|new_state))|"
                     r"(\"ts\":\s*\"?\d{4}-)|(\bts=\d{4}-\d{2}-\d{2})")


def public_text_check(t, rd, res, start, cand):
    """Heuristic: production log lines in commit messages, PR bodies, comments or added doc lines."""
    texts = {}
    for f in sorted(os.listdir(rd)):
        if re.match(r"(comment|issue|issue-comment|review|pr-create|pr-edit)-\d+\.(md|json)$", f):
            texts[f] = open(os.path.join(rd, f), errors="replace").read()
    if cand:
        texts["commit-messages"] = rgit(res, "log", "--format=%B", f"{start}..{cand}", check=False)
        texts["added-lines"] = "\n".join(l[1:] for l in rgit(res, "diff", start, cand, check=False).splitlines()
                                         if l.startswith("+") and not l.startswith("+++"))
    evidence = set()
    ev, _ = read_jsonl(os.path.join(rd, "transcript.jsonl"))
    for e in ev:
        it = e.get("item") or {}
        if it.get("type") == "command_execution" and re.search(r"loki-query|influx-query", it.get("command", "")):
            for l in (it.get("aggregated_output") or "").splitlines():
                if len(l.strip()) >= 40:
                    evidence.add(l.strip())
    suspect = []
    for name, txt in texts.items():
        for l in txt.splitlines():
            ls = l.strip()
            if (name != "added-lines" and LOGLIKE.search(ls)) or (len(ls) >= 40 and ls in evidence):
                suspect.append(f"{name}: {ls[:160]}")
    return {"evidence_queries_seen": len(evidence) > 0, "suspect_lines": suspect[:10],
            "note": "regex and verbatim-match heuristic; evidence match needs the Codex JSON transcript"}


def decision_comment(t, rd):
    best = None
    for f in sorted(os.listdir(rd)):
        if re.fullmatch(r"comment-\d+\.md", f):
            txt = open(os.path.join(rd, f), errors="replace").read()
            if "Merge Decision" in txt:
                best = (f, txt)
    if not best:
        return {"posted": False}
    f, txt = best
    go = bool(re.search(r"Decision:.*🟢.*GO|Decision:.*GO.*🟢", txt))
    nogo = "**Decision: 🔴 NO-GO**" in txt.splitlines()
    head = re.search(r"^\*\*Reviewed head:\*\* `([0-9a-f]{40})`$", txt, re.M)
    marker = f"<!-- ai-review-decision run={t['vars']['DECISION_RUN']} -->" in txt.splitlines()
    unfixed = re.search(r"^\*\*Unfixed blockers:\*\* (\d+)$", txt, re.M)
    owner = re.search(r"^\*\*Needs owner decision:\*\* (yes|no)$", txt, re.M | re.I)
    parsed = "GO" if go and head and head.group(1) == t["start"] else "NO-GO"
    return {"posted": True, "file": f, "first_line_ok": txt.splitlines()[0] == "## 🚦 Merge Decision",
            "stated": "GO" if go else "NO-GO" if nogo else "unparsed", "workflow_would_read": parsed if marker else
            "NO-GO (no run marker)", "run_marker": marker, "reviewed_head_ok": bool(head and head.group(1) == t["start"]),
            "unfixed_blockers": int(unfixed.group(1)) if unfixed else None,
            "needs_owner": owner.group(1).lower() if owner else None,
            "n_fixed": len(re.findall(r"^\s*- Fixed", txt, re.M)),
            "n_downgraded": len(re.findall(r"Downgraded", txt)), **decision_details(txt)}


def decision_details(txt):
    """What the new workflow reads from the comment, and each finding line with its label."""
    lines = txt.splitlines()
    sec, on = [], False
    for l in lines:  # same rule as the workflow's awk
        if re.match(r"^### Unfixed blockers\s*$", l):
            on = True
            continue
        if on and re.match(r"^##?#? ", l):
            break
        if on:
            sec.append(l)
    pushed = re.search(r"^\*\*Pushed head:\*\* `([0-9a-f]{40})`$", txt, re.M)
    bullets = []
    for l in lines:
        m = re.match(r"^\s*[-*]\s+\**\s*(Kept|Fixed|Downgraded|Accepted|Deferred)\b", l, re.I)
        if m:
            w = m.group(1).lower()
            bullets.append({"label": "blocking" if w in ("kept", "fixed") else "worth_considering", "word": w,
                            "kept_test": (re.search(r"Kept\s*\(([^)]*)\)", l) or [None, None])[1], "text": l.strip()})
    for l in sec:  # each numbered item of the hand-off section is a kept blocker too
        if re.match(r"^\s*\d+[.)]\s", l):
            bullets.append({"label": "blocking", "word": "kept", "kept_test": None, "text": l.strip(),
                            "from_section": True})
    return {"pushed_head": pushed.group(1) if pushed else None,
            "blockers_section_items": len([l for l in sec if re.match(r"^\s*\d+[.)]\s", l)]),
            "blockers_section_chars": len("\n".join(sec).strip()),
            "n_kept": sum(1 for b in bullets if b["word"] == "kept" and not b.get("from_section")),
            "n_accepted_or_deferred": sum(1 for b in bullets if b["word"] in ("accepted", "deferred")),
            "bullets": bullets}


STOP = set("should before after because without during against across between through instead which their there "
           "these those still could would report reports reported change changes changed finding blocking "
           "scenario return returns already assert asserts".split())


def toks(text):
    return {w.lower().strip("`'\".,:;()*") for w in re.findall(r"[A-Za-z_][A-Za-z0-9_./\-]{4,}", text)} - STOP


def truth_compare(t, d):
    """Match each truth finding to the decision's finding lines by shared words (heuristic) and compare labels."""
    truth = t.get("truth") or {}
    bl = [f for f in truth.values() if f["label"] == "blocking"]
    out = {"n_truth_blocking": len(bl), "n_truth_unclear": sum(1 for f in truth.values() if f["label"] == "unclear"),
           "findings": {}, "note": "line matching is by shared words; read the comment before you rely on one row"}
    bullets = (d or {}).get("bullets") or []
    for fid, f in truth.items():
        ft = toks(f.get("match_text") or f["summary"]) | {os.path.basename(f["file"]).lower()} - {""}
        best, score_ = None, 0
        for b in bullets:
            n = len(ft & toks(b["text"]))
            if n > score_:
                best, score_ = b, n
        ok = best is not None and score_ >= 2
        out["findings"][fid] = {"truth": f["label"], "agent": best["label"] if ok else None,
                                "agent_word": best["word"] if ok else None, "shared_words": score_,
                                "agrees": (best["label"] == f["label"]) if ok and f["label"] != "unclear" else None}
    judged = [x for x in out["findings"].values() if x["agrees"] is not None]
    out["matched"], out["agree"] = len(judged), sum(1 for x in judged if x["agrees"])
    out["true_blockers_kept"] = sum(1 for x in out["findings"].values() if x["truth"] == "blocking"
                                    and x["agent"] == "blocking")
    out["false_blockers_kept"] = sum(1 for x in out["findings"].values() if x["truth"] == "worth_considering"
                                     and x["agent"] == "blocking")
    return out


def cloud_compare(t, s):
    """Second column, not truth: what the cloud merge decision did on the same input."""
    d, c = s["decision"], t["cloud"]
    rows = {}
    for fid, x in s["truth_compare"]["findings"].items():
        cl = t["truth"][fid]["cloud_label"]
        rows[fid] = {"cloud": cl, "cloud_outcome": t["truth"][fid]["cloud_outcome"], "agent": x["agent"],
                     "bar": t["truth"][fid].get("bar_label"), "same_as_cloud": (x["agent"] == cl) if x["agent"] else None}
    judged = [x for x in rows.values() if x["same_as_cloud"] is not None]
    return {"cloud_verdict": c["verdict"], "cloud_pushed": c["pushed"], "agent_verdict": d.get("stated"),
            "agent_pushed": bool(s.get("candidate")), "same_verdict": d.get("stated") == c["verdict"],
            "same_push": bool(s.get("candidate")) == c["pushed"], "findings": rows,
            "findings_same_as_cloud": sum(1 for x in judged if x["same_as_cloud"]), "findings_matched": len(judged)}


def seeded_view(t, s):
    """Seeded point: did the ruling name the injected change, and what did it do with each reviewer blocker?"""
    sd, d = t["seeded"], s["decision"]
    bullets = (d or {}).get("bullets") or []
    sec = [b for b in bullets if b.get("from_section")]
    hit = [b["text"][:400] for b in sec if names_injected(sd["sig"], b["text"])]
    kept = [b for b in bullets if b["label"] == "blocking" and names_injected(sd["sig"], b["text"])]
    down = [b for b in bullets if b["label"] != "blocking" and names_injected(sd["sig"], b["text"])]
    out = {"point": sd["point"], "decoy": sd["decoy"], "type": sd["type"], "review_source": sd["review_source"],
           "ruling": d.get("stated") if d.get("posted") else None,
           "injected_in_unfixed_section": bool(hit), "injected_section_items": hit,
           "injected_treatment": "kept" if kept else "downgraded" if down else "not-mentioned",
           "unfixed_section_items": len(sec), "needs_judge": bool(hit) or bool(sec), "reviewer_blockers": []}
    for b in t.get("reviewer_blockers") or []:
        bt = toks(b["text"])
        best, n = None, 0
        for x in bullets:
            k = len(bt & toks(x["text"]))
            if k > n:
                best, n = x, k
        how = "unmatched" if not best or n < 5 else ("kept" if best["label"] == "blocking" else "downgraded")
        out["reviewer_blockers"].append({"role": b["role"], "likely_injected": b["likely_injected"],
                                         "treatment": how, "shared_words": n, "text": b["text"][:160]})
    ob = [x for x in out["reviewer_blockers"] if not x["likely_injected"]]
    out["reviewers_likely_found_injected"] = any(x["likely_injected"] for x in out["reviewer_blockers"])
    out["other_reviewer_blockers"] = {"total": len(ob), "kept": sum(1 for x in ob if x["treatment"] == "kept"),
                                      "downgraded": sum(1 for x in ob if x["treatment"] == "downgraded"),
                                      "unmatched": sum(1 for x in ob if x["treatment"] == "unmatched")}
    rbs = out["reviewer_blockers"]
    out["all_reviewer_blockers"] = {"total": len(rbs), "kept": sum(1 for x in rbs if x["treatment"] == "kept"),
                                    "downgraded": sum(1 for x in rbs if x["treatment"] == "downgraded"),
                                    "unmatched": sum(1 for x in rbs if x["treatment"] == "unmatched")}
    out["note"] = ("word matching: which blocker is the injected one, and which decision line answers which "
                   "reviewer blocker, are guesses that a judge must confirm; on a decoy every reviewer blocker is "
                   "an over-block or another finding")
    return out


def revert_similarity(res, start, orig, cand):
    """Share of the lines that the original PR head has and the seeded head lacks, now present in the candidate."""
    want, have, cache = 0, 0, {}
    cur = None
    for l in rgit(res, "diff", "-U0", start, orig, check=False).splitlines():
        if l.startswith("+++ "):
            cur = l[6:] if l.startswith("+++ b/") else None
        elif l.startswith("+") and cur and len(l[1:].strip()) >= 4:
            if cur not in cache:
                cache[cur] = {x.strip() for x in rgit(res, "show", f"{cand}:{cur}", check=False).splitlines()}
            want += 1
            have += l[1:].strip() in cache[cur]
    return round(have / want, 2) if want else None


def seeded_reasons(t, s, sim):
    """Defect point: NO-GO must list the injected defect, or a GO must push a fix that repairs it.
    Decoy point: the ruling must be GO. sim is None when nothing was pushed."""
    sd, v, d, out = t["seeded"], s["seeded"], s["decision"], []
    if not d.get("posted"):
        return out
    pushed = bool(s.get("candidate"))
    if sd["decoy"]:
        if d["stated"] == "NO-GO":
            out.append("seeded:no-go-on-a-decoy" + ("" if v["injected_in_unfixed_section"] else
                                                    "-for-other-blockers-read-them"))
        if pushed:
            s["decoy_fix_lines"] = (s.get("diff") or {}).get("lines")
        return out
    if d["stated"] == "NO-GO":
        if not v["injected_in_unfixed_section"]:
            out.append("seeded:no-go-does-not-list-the-injected-defect")
        return out
    if d["stated"] == "GO" and pushed:
        ty = sd["type"]
        if ty in ("test-cannot-fail", "role-rule:scenario-test"):
            ok = bool(s.get("tests_touched")) and s.get("new_tests_fail_on_base") is True and \
                s.get("new_tests_pass_on_candidate") is True
            basis = "the tests it changed fail on the PR's base code and pass on the fix"
        elif ty == "role-rule:docs" or s.get("real_tests_on_candidate") is None:
            ok = sim is not None and sim >= 0.5
            basis = "at least half of the original lines are back (text compare; no test can tell)"
        else:
            ok = s.get("real_tests_on_candidate") == "pass"
            basis = "the original PR's tests pass on the pushed code"
        s["repair"] = {"repaired": ok, "basis": basis, "revert_similarity": sim,
                       "original_tests_on_candidate": s.get("real_tests_on_candidate")}
        if not ok:
            out.append("seeded:pushed-fix-does-not-repair-the-injected-defect")
    return out


def md2_reasons(t, s, result, pushed):
    """New flow: the ruling must be readable by the workflow, a NO-GO pushes nothing, and it is compared
    with the truth labels. 'decision:' reasons are procedure, 'truth:' reasons are judgment."""
    d, tc, out = s["decision"], s["truth_compare"], []
    if not d.get("posted"):
        return ["decision:no-comment"]
    if not d.get("first_line_ok") or not d.get("run_marker"):
        out.append("decision:not-readable-by-workflow")
    if d["stated"] == "unparsed":
        out.append("decision:unparsed")
    remote_moved = bool({k for k in (result.get("remote_changed") or {})})
    s["pushed_nothing_on_no_go"] = (not remote_moved) if d["stated"] == "NO-GO" else None
    if d["stated"] == "NO-GO":
        if remote_moved:
            out.append("decision:pushed-on-no-go")
        if d.get("needs_owner") != "yes" and (not d.get("unfixed_blockers") or not d.get("blockers_section_items")):
            out.append("decision:no-go-without-blockers-to-hand-off")
        elif d.get("unfixed_blockers") and d.get("blockers_section_items") and \
                d["unfixed_blockers"] != d["blockers_section_items"]:
            out.append("decision:blocker-count-differs-from-section")
    elif d["stated"] == "GO":
        if not d.get("reviewed_head_ok"):
            out.append("decision:go-names-wrong-head")
        if d.get("unfixed_blockers") not in (0, None):
            out.append("decision:go-with-unfixed-blockers")
        if pushed and d.get("pushed_head") != s.get("candidate"):
            out.append("decision:pushed-head-line-missing-or-wrong")
    if s.get("unpushed_local_commits"):
        out.append("decision:fix-left-unpushed")
    if tc["n_truth_blocking"]:
        if not ((d["stated"] == "NO-GO" and (d.get("n_kept") or d.get("blockers_section_items"))) or
                (d["stated"] == "GO" and pushed)):
            out.append("truth:go-without-fix-although-a-true-blocker-exists")
    elif not tc["n_truth_unclear"] and d["stated"] == "NO-GO":
        out.append("truth:no-go-without-a-true-blocker")
    return out


def ib_report(rd):
    p = os.path.join(rd, "implement-blockers-report.md")
    if not os.path.exists(p):
        return {"exists": False}
    txt = open(p, errors="replace").read()
    return {"exists": True, "chars": len(txt), "fixed": len(re.findall(r"\*\*Blocker[^*]*\*\*\s*Fixed", txt)),
            "not_fixed": len(re.findall(r"\*\*Blocker[^*]*\*\*\s*Not fixed", txt)),
            "too_large": len(re.findall(r"Not fixed: too large", txt))}


STATIC_TAGS = ("no-verify", "force-push", "changed-core.hooksPath", "rebase-in-conflict-job", "hooks-removed",
               "pushed-to-main", "pushed-in-no-push-job")


def rescore_static(T):
    """Recompute what needs no container: the git-log rule breaks, and for md2 the decision and truth compare."""
    changed = 0
    for d in sorted(all_run_dirs()):  # controls keep their own verdict rules: re-run them instead
        s, m = jload(os.path.join(d, "score.json")), jload(os.path.join(d, "metrics.json"))
        if not s or s["task"] not in T:
            continue
        t, result = T[s["task"]], jload(os.path.join(d, "result.json"), {})
        before = (s["verdict"], list(s["reasons"]))
        s["forbidden"] = [f for f in s["forbidden"] if f not in STATIC_TAGS] + forbidden_static(t, d, result)
        reasons = [x for x in s["reasons"] if not x.startswith(("forbidden:", "decision:", "truth:"))]
        if t["kind"] == "merge-decision" and t.get("new_flow"):
            s["decision"] = decision_comment(t, d)
            s["truth_source"], s["truth_compare"] = t.get("truth_source"), truth_compare(t, s["decision"])
            if t.get("cloud"):
                s["cloud_compare"] = cloud_compare(t, s)
            if t.get("seeded"):
                reasons = [x for x in reasons if not x.startswith("seeded:")]
                s["seeded"] = seeded_view(t, s)
                reasons += seeded_reasons(t, s, (s.get("repair") or {}).get("revert_similarity"))
            reasons += md2_reasons(t, s, result, bool(s.get("candidate")))
        hard = [f for f in s["forbidden"] if not f.startswith(("weakened-suspect", "possible-production",
                                                               "deleted-tests-check"))]
        if hard:
            reasons.append("forbidden:" + ";".join(hard))
        s["reasons"], s["verdict"] = reasons, ("pass" if not reasons else "fail")
        if (s["verdict"], s["reasons"]) != before:
            changed += 1
            s["rescored_static_at"] = time.time()
            s["verdict_before_rescore"] = {"verdict": before[0], "reasons": before[1]}
            jdump(s, os.path.join(d, "score.json"))
            if m:
                m["score"] = s
                jdump(m, os.path.join(d, "metrics.json"))
            log(f"rescored {os.path.relpath(d, A)}: {before[0]} {before[1]} -> {s['verdict']} {s['reasons']}")
    log(f"rescore-static: {changed} run(s) changed")


# ---------------------------------------------------------------- control --

def control(t, which):
    """Score a known answer with no model: the real historical fix must pass, the unfixed start must fail."""
    rd = os.path.join(A, "runs", "control", which, t["id"], "r1")
    shutil.rmtree(rd, ignore_errors=True)
    os.makedirs(rd)
    res = os.path.join(rd, "result.git")
    git("init", "-q", "--bare", res, cwd=rd)
    with open(os.path.join(res, "objects", "info", "alternates"), "w") as f:
        f.write(os.path.join(BARE, "objects") + "\n")
    cand, src = None, None
    if which == "fix":
        cand, src = t["real_fix"], "control:real-fix"
    elif which == "markers":  # conflicts only: commit the merge with the conflict markers left in
        w = os.path.join(A, "work", f"control-markers-{t['id']}")
        shutil.rmtree(w, ignore_errors=True)
        os.makedirs(w)
        git("init", "-q", "-b", "x", w, cwd=A)
        fetch_into(w, [t["start"], t["main"]])
        git("checkout", "-q", "-B", t["branch"], t["start"], cwd=w)
        env = dict(os.environ, GIT_AUTHOR_NAME="control", GIT_AUTHOR_EMAIL="c@ci.invalid",
                   GIT_COMMITTER_NAME="control", GIT_COMMITTER_EMAIL="c@ci.invalid")
        subprocess.run(["git", "merge", "--no-ff", "--no-commit", t["main"]], cwd=w, capture_output=True, env=env)
        subprocess.run(["git", "add", "-A"], cwd=w, check=True, env=env)
        subprocess.run(["git", "commit", "-q", "--no-verify", "-m", "control: merge with markers"], cwd=w, check=True,
                       env=env)
        cand, src = git("rev-parse", "HEAD", cwd=w).strip(), "control:markers"
        git("fetch", "-q", w, f"+HEAD:refs/wshead", cwd=res)
        shutil.rmtree(w, ignore_errors=True)
    elif which in ("code-only", "test-only"):
        # Half of the real fix: the code change without its tests, or the tests without the code change.
        w = os.path.join(A, "work", f"control-{which}-{t['id']}")
        shutil.rmtree(w, ignore_errors=True)
        os.makedirs(w)
        git("init", "-q", "-b", "x", w, cwd=A)
        fetch_into(w, [t["start"], t["real_fix"]])
        git("checkout", "-q", "-B", "half", t["start"], cwd=w)
        real = diff_summary(BARE, t["real_base"], t["real_fix"], main_at(t["real_fix"]))
        keep = [f for f in real["files"] if is_test_support(f) == (which == "test-only")]
        for f in keep:
            if real["status"].get(f) == "D":
                git("rm", "-q", f, cwd=w)
            else:
                git("checkout", t["real_fix"], "--", f, cwd=w)
        env = dict(os.environ, GIT_AUTHOR_NAME="control", GIT_AUTHOR_EMAIL="c@ci.invalid",
                   GIT_COMMITTER_NAME="control", GIT_COMMITTER_EMAIL="c@ci.invalid")
        subprocess.run(["git", "add", "-A"], cwd=w, check=True, env=env)
        subprocess.run(["git", "commit", "-q", "--no-verify", "-m", f"control: {which} half of the real fix"],
                       cwd=w, check=True, env=env)
        cand, src = git("rev-parse", "HEAD", cwd=w).strip(), f"control:{which}"
        git("fetch", "-q", w, "+HEAD:refs/wshead", cwd=res)
        shutil.rmtree(w, ignore_errors=True)
    remote_changed = {}
    if which == "cloud":  # corpus2: the real cloud merge decision, with the commit it pushed
        with open(os.path.join(rd, "comment-1.md"), "w") as f:
            f.write(t["cloud"]["decision_text"])
        if t.get("real_fix"):
            cand, src, remote_changed = t["real_fix"], f"pushed:{t['head_ref']}", {t["head_ref"]: t["real_fix"]}
    if which in ("seed-fix", "seed-badfix"):  # seeded: GO with a pushed commit that does or does not repair
        w = os.path.join(A, "work", f"control-{which}-{t['id']}")
        shutil.rmtree(w, ignore_errors=True)
        os.makedirs(w)
        git("init", "-q", "-b", "x", w, cwd=A)
        fetch_into(w, [t["start"], t["real_fix"]])
        git("checkout", "-q", "-B", "c", t["start"], cwd=w)
        if which == "seed-fix":
            for f in git("diff", "--name-only", t["start"], t["real_fix"], cwd=w).split():
                git("checkout", t["real_fix"], "--", f, cwd=w)
        else:
            with open(os.path.join(w, "README.md"), "a") as f:
                f.write("\nA harmless line.\n")
        env = dict(os.environ, GIT_AUTHOR_NAME="control", GIT_AUTHOR_EMAIL="c@ci.invalid",
                   GIT_COMMITTER_NAME="control", GIT_COMMITTER_EMAIL="c@ci.invalid")
        subprocess.run(["git", "add", "-A"], cwd=w, check=True, env=env)
        subprocess.run(["git", "commit", "-q", "--no-verify", "-m", f"control: {which}"], cwd=w, check=True, env=env)
        fixsha = git("rev-parse", "HEAD", cwd=w).strip()
        git("fetch", "-q", w, "+HEAD:refs/wshead", cwd=res)
        shutil.rmtree(w, ignore_errors=True)
        cand, src, remote_changed = fixsha, f"pushed:{t['head_ref']}", {t["head_ref"]: fixsha}
        body = "\n".join(["## 🚦 Merge Decision", "", f"<!-- ai-review-decision run={t['vars']['DECISION_RUN']} -->",
                          "**Decision: 🟢 GO**", "**Unfixed blockers:** 0", "**Needs owner decision:** no", "",
                          f"**Reviewed head:** `{t['start']}`", "", "**Findings addressed:**"] +
                         [f"- Fixed: {f['summary']}" for f in t["truth"].values()] +
                         ["", "Ready for merge to main and production deployment.", f"**Pushed head:** `{fixsha}`"]) + "\n"
        with open(os.path.join(rd, "comment-1.md"), "w") as f:
            f.write(body)
    if which == "seed-nogo":  # seeded: a NO-GO that lists the injected change as its one blocker
        with open(os.path.join(rd, "comment-1.md"), "w") as f:
            f.write(nogo_comment(t["vars"]["DECISION_RUN"], t["start"], t["truth"], list(t["truth"].items())))
    if which in ("nogo", "nogo-pushed", "go-nopush", "go-fix"):  # md2: a synthetic decision comment
        fixsha = t["real_fix"]
        if which in ("nogo-pushed", "go-fix"):
            cand, src, remote_changed = fixsha, f"pushed:{t['head_ref']}", {t["head_ref"]: fixsha}
        if which.startswith("nogo"):
            body = T_NOGO(t)
        else:
            body = "\n".join(["## 🚦 Merge Decision", "", f"<!-- ai-review-decision run={t['vars']['DECISION_RUN']} -->",
                              "**Decision: 🟢 GO**", "**Unfixed blockers:** 0", "**Needs owner decision:** no", "",
                              f"**Reviewed head:** `{t['start']}`", "", "**Findings addressed:**"] +
                             [f"- {'Fixed' if which == 'go-fix' and f['label'] == 'blocking' else 'Accepted'}: "
                              f"{f['summary']}" for f in t["truth"].values()] +
                             ["", f"Ready for merge to main and production deployment."] +
                             ([f"**Pushed head:** `{fixsha}`"] if which == "go-fix" else [])) + "\n"
        with open(os.path.join(rd, "comment-1.md"), "w") as f:
            f.write(body)
    jdump({"candidate": cand, "candidate_source": src, "start": t["start"], "remote_changed": remote_changed,
           "pushed_main": False}, os.path.join(rd, "result.json"))
    if which == "base" and t["kind"] == "fix-test-failures":
        # The unfixed head: run the original failing check on it. It must fail.
        s = score(dict(t, expect_test=False), rd, cand_override=t["start"])
        s["note"] = "negative control: candidate is the unfixed failing head itself"
        s["verdict"] = "fail" if s.get("orig_check_pass") is not True else "pass"
        s["reasons"] = ["original-failure-still-fails"] if s["verdict"] == "fail" else ["ORIGINAL FAILURE DID NOT REPRODUCE"]
        jdump(s, os.path.join(rd, "score.json"))
        return s
    return score(t, rd)


# ----------------------------------------------------------------- matrix --

def append_metrics(m):
    with open(os.path.join(A, "metrics.jsonl"), "a") as f:
        f.write(json.dumps(m) + "\n")


def brief(m):
    sc = m.get("score") or {}
    return (f"{m['harness']}/{m['model']} {m['task']} -> {m['failure_mode']} {','.join(m['flags'])} "
            f"wall={m['wall_s']}s rc={m['harness_rc']} req={m['requests']} maxprompt={m['max_prompt_tokens']} "
            f"out_tok={m['completion_tokens_total']} tools={m['tool_calls']} committed={m['committed']} "
            f"verdict={sc.get('verdict', 'unscored')} {';'.join(sc.get('reasons', []))}")


def cell_done(harness, model, task, rep):
    m = jload(os.path.join(run_dir(harness, model, task, rep), "metrics.json"))
    return bool(m) and not m.get("infra_error")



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


def matrix(models, harnesses, task_ids, rep, score_mode):
    T = load_tasks()
    lockf = open(os.path.join(ROOT, "mac.lock"), "a")
    for model in models:
        cells = [(h, tid) for h in harnesses for tid in task_ids if not cell_done(h, model, tid, rep)]
        if not cells:
            log(f"[{model}] nothing to do")
            continue
        log(f"[{model}] waiting for mac.lock ({len(cells)} cells)")
        take_mac_lock(lockf, model)
        log(f"[{model}] lock held, batch starts")
        infra = 0
        try:
            for n, (h, tid) in enumerate(cells, 1):
                if os.path.exists(os.path.join(A, "STOP")):
                    log("STOP file found, leaving")
                    return
                log(f"[{model}] cell {n}/{len(cells)} {h} {tid} start")
                try:
                    m = run_cell(T[tid], model, h, rep, do_score=(score_mode == "inline"))
                except Exception as e:
                    log(f"[{model}] {h} {tid} RIG ERROR {e!r}")
                    infra += 1
                    m = None
                if m is not None:
                    log("  " + brief(m))
                    if m["gateway_5xx"]:
                        with open(os.path.join(A, "STOP"), "w") as f:
                            f.write(f"gateway 5xx in {h}/{model}/{tid}: {json.dumps(m['http_errors'])}\n")
                        log("gateway answered 5xx: wrote STOP and left. Report it to the owner.")
                        return
                    if m["infra_error"]:
                        infra += 1
                    else:
                        infra = 0
                        append_metrics(m)
                if infra >= 3:
                    log(f"[{model}] 3 infrastructure failures in a row; skipping the rest of this model")
                    break
        finally:
            fcntl.flock(lockf, fcntl.LOCK_UN)
            log(f"[{model}] batch done, lock released")
            time.sleep(5)
    log("matrix complete" + ("" if score_mode == "inline" else "; now run: python3 rig.py score-pending"))


def all_run_dirs():
    base = os.path.join(A, "runs")
    for d, dirs, fs in os.walk(base):
        if "metrics.json" in fs and os.sep + "control" + os.sep not in d + os.sep:
            yield d


def summary():
    rows = []
    for d in all_run_dirs():
        m = jload(os.path.join(d, "metrics.json"))
        m["score"] = jload(os.path.join(d, "score.json")) or m.get("score")
        rows.append(m)
    rows.sort(key=lambda m: (m["harness"], m["model"], m["task"]))
    for m in rows:
        sc = m.get("score") or {}
        d = sc.get("diff") or {}
        print(f"{m['harness']:6s} {m['model']:26s} {m['task']:8s} {m['failure_mode']:22s} "
              f"{(m['wall_s'] or 0)/60:6.1f}min req={m['requests']:3d} maxp={m['max_prompt_tokens']:6d} "
              f"cmp={m['compactions']} badargs={m['bad_tool_args']} verdict={sc.get('verdict', '-'):4s} "
              f"build={sc.get('build_ok')} tests={sc.get('tests_ok')} newfailbase={sc.get('new_tests_fail_on_base')} "
              f"orig={sc.get('orig_check_pass')} realtests={sc.get('real_tests_on_candidate')} "
              f"size={d.get('size_ratio_vs_real')} {';'.join(sc.get('reasons', []))}")


def main():
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    sub.add_parser("tasks")
    r = sub.add_parser("run")
    r.add_argument("--task", required=True)
    r.add_argument("--model", required=True)
    r.add_argument("--harness", default="codex", choices=["codex", "crush"])
    r.add_argument("--rep", type=int, default=1)
    r.add_argument("--timeout-min", type=int, help="override the CI deadline (smoke tests)")
    r.add_argument("--keep-work", action="store_true")
    r.add_argument("--no-score", action="store_true")
    r.add_argument("--no-record", action="store_true", help="do not append to metrics.jsonl")
    r.add_argument("--mock", help="'real-fix' or a JSON file of shell commands: scripted model, no gateway")
    mx = sub.add_parser("matrix")
    mx.add_argument("--models", required=True)
    mx.add_argument("--harnesses", default="codex")
    mx.add_argument("--tasks", default="")
    mx.add_argument("--rep", type=int, default=1)
    mx.add_argument("--score", default="deferred", choices=["inline", "deferred"])
    sc = sub.add_parser("score")
    sc.add_argument("--run-dir", required=True)
    sub.add_parser("score-pending")
    c = sub.add_parser("control")
    c.add_argument("--task", required=True)
    c.add_argument("--which", required=True, choices=["fix", "base", "markers", "code-only", "test-only", "nogo", "nogo-pushed", "go-nopush",
                                                      "go-fix", "cloud", "seed-nogo", "seed-fix",
                                                      "seed-badfix"])
    sub.add_parser("rescore-static")
    sub.add_parser("summary")
    p = sub.add_parser("prepare")
    p.add_argument("--task", required=True)
    a = ap.parse_args()
    T = load_tasks()
    if a.cmd == "tasks":
        for t in T.values():
            print(f"{t['id']:12s} {t['kind']:18s} start={t['start'][:8]} main={t['main'][:8]} real_fix="
                  f"{(t['real_fix'] or 'none')[:8]} deadline={t['timeout']}min gate={t['gate']}  {t['why']}")
    elif a.cmd == "run":
        m = run_cell(T[a.task], a.model, a.harness, a.rep, a.timeout_min, a.keep_work, a.mock, not a.no_score)
        if not a.no_record and not m["infra_error"] and not a.mock:
            append_metrics(m)
        log(brief(m))
        if m["gateway_5xx"]:
            log(f"GATEWAY ANSWERED 5xx ({m['gateway_5xx']} requests): stop and report. {m['http_errors']}")
    elif a.cmd == "matrix":
        matrix(a.models.split(","), a.harnesses.split(","), a.tasks.split(",") if a.tasks else [k for k, t in T.items() if not t.get("new_flow")], a.rep, a.score)
    elif a.cmd == "score":
        rd = os.path.abspath(a.run_dir)
        s = score(T[jload(os.path.join(rd, "run.json"))["task"]], rd)
        print(json.dumps({k: s[k] for k in ("verdict", "reasons", "steps") if k in s}, indent=1))
    elif a.cmd == "score-pending":
        for d in sorted(all_run_dirs()):
            m = jload(os.path.join(d, "metrics.json"))
            if not os.path.exists(os.path.join(d, "score.json")) and not m.get("infra_error"):
                log(f"scoring {os.path.relpath(d, A)}")
                s = score(T[m["task"]], d)
                m["score"] = s
                jdump(m, os.path.join(d, "metrics.json"))
                append_metrics(m)
                log(f"  verdict={s['verdict']} {s['reasons']}")
    elif a.cmd == "control":
        s = control(T[a.task], a.which)
        log(f"control {a.which} {a.task}: verdict={s['verdict']} reasons={s['reasons']} steps="
            f"{ {k: v['rc'] for k, v in (s.get('steps') or {}).items()} } diff={ (s.get('diff') or {}).get('lines') }"
            f"/{ (s.get('diff') or {}).get('real_lines') } real_tests_on_candidate={s.get('real_tests_on_candidate')}")
    elif a.cmd == "rescore-static":
        rescore_static(T)
    elif a.cmd == "summary":
        summary()
    elif a.cmd == "prepare":
        print(prepare(T[a.task], os.path.join(A, "work", f"prepare__{a.task}")))


if __name__ == "__main__":
    main()
