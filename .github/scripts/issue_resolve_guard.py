#!/usr/bin/env python3
"""
Decide whether the issue-resolution agent may start work on an issue.

The agent must not start when:
  - the issue is closed;
  - the issue carries a "started" label (ai-started, or the older
    claude-started), because an agent already took it;
  - an open or merged PR already exists on the agent's branch for the issue
    (<branch-prefix><N>, for example ai/issue-12).

A closed, unmerged PR does not block: the owner may want another attempt.

Usage:
    issue_resolve_guard.py <issue-number> <branch-prefix> [owner/repo]

Prints "skip=true" or "skip=false", then "reason=<text>". Needs `gh` with a
token in GH_TOKEN. Exits non-zero when `gh` fails, so the caller stops instead
of starting an agent on an issue it could not check.
"""

import json
import os
import subprocess
import sys

STARTED_LABELS = ("ai-started", "claude-started")


def skip_reason(issue: dict, branch_prs: list[dict]) -> str:
    """Return why the agent must not start, or "" when it may."""
    if issue.get("state", "").upper() != "OPEN":
        return "issue is closed"
    labels = {label["name"] for label in issue.get("labels", [])}
    for name in STARTED_LABELS:
        if name in labels:
            return f"issue already has the {name} label"
    for pr in branch_prs:
        state = pr.get("state", "").upper()
        if state in ("OPEN", "MERGED"):
            return f"PR #{pr['number']} for this issue is already {state.lower()}"
    return ""


def gh_json(*args: str):
    result = subprocess.run(["gh", *args], check=True, capture_output=True, text=True)
    return json.loads(result.stdout)


def main() -> int:
    if len(sys.argv) not in (3, 4) or not sys.argv[1].isdigit():
        print(__doc__.strip(), file=sys.stderr)
        return 2
    number = sys.argv[1]
    prefix = sys.argv[2]
    repo = sys.argv[3] if len(sys.argv) == 4 else os.environ.get("GITHUB_REPOSITORY", "")
    if not repo:
        print("issue_resolve_guard.py: no repo given and GITHUB_REPOSITORY is unset", file=sys.stderr)
        return 2
    try:
        issue = gh_json("issue", "view", number, "--repo", repo, "--json", "state,labels")
        branch_prs = gh_json(
            "pr", "list", "--repo", repo, "--head", f"{prefix}{number}",
            "--state", "all", "--json", "number,state",
        )
    except subprocess.CalledProcessError as err:
        print(f"issue_resolve_guard.py: gh failed: {err.stderr.strip()}", file=sys.stderr)
        return 1
    reason = skip_reason(issue, branch_prs)
    print(f"skip={'true' if reason else 'false'}")
    print(f"reason={reason or 'issue is open and unclaimed'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
