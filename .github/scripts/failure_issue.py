#!/usr/bin/env python3
"""
Decide what happens after a failed workflow run, and file the issue.

ai-diagnose-workflow-failure.yml runs three commands from this file:

    failure_issue.py triage
        Before the agent. Is there an open issue for this run already?
        Who owns a test or config failure of this run?
    failure_issue.py verdict <file>
        After the agent. Checks the JSON verdict and picks the action.
    failure_issue.py file
        Files the issue from $VERDICT, with the token in GH_TOKEN.

The agent only classifies and describes the failure. This script decides whether
an issue is filed and whether it starts the issue agent. The token decides the
start: GitHub starts no workflow for an issue that github.token creates. An
issue from a personal token fires issues.opened, and ai-assistant.yml acts on it.

`triage` and `verdict` print KEY=VALUE lines for GITHUB_OUTPUT. A failed `gh`
call stops the script with an error, so nothing is filed on an unchecked state.
"""

import json
import os
import re
import subprocess
import sys
import time

# The label that failure issues already carry. The duplicate check lists by it.
FAILURE_LABEL = "github-actions"
LABELS = f"bug,{FAILURE_LABEL}"
OWNED_FAILURES = ("TEST_FAILURE", "CONFIG_FAILURE")
CATEGORIES = OWNED_FAILURES + ("ACTIONS_FAILURE", "INFRASTRUCTURE_FAILURE")
TEXT_LIMITS = {"summary": 100, "analysis": 6000, "suggested_fix": 3000}
RETRY_SECONDS = 5


def gh(*args: str) -> str:
    """Run a read-only gh command, with three attempts."""
    for attempt in range(3):
        if attempt:
            time.sleep(RETRY_SECONDS * attempt)
        result = subprocess.run(["gh", *args], capture_output=True, text=True)
        if result.returncode == 0:
            return result.stdout
    sys.exit(f"::error::gh {args[0]} {args[1]} failed: {result.stderr.strip()}")


def title_prefix(workflow: str) -> str:
    return f"Workflow Failure: {workflow} "


def open_issue(repo: str, workflow: str, run_id: str, category: str = ""):
    """Find an open issue for this run or the same test or config category in this workflow."""
    # List, do not search: the search index can miss an issue filed a moment ago.
    fields = "number,title,body" if category in OWNED_FAILURES else "number,title"
    issues = json.loads(gh("issue", "list", "--repo", repo, "--state", "open", "--label", FAILURE_LABEL,
                           "--limit", "200", "--json", fields))
    title = re.compile(rf"{re.escape(title_prefix(workflow))}(?:\(.*?\) )?run #([0-9]+) - ", re.IGNORECASE)
    for issue in issues:
        match = title.match(issue["title"])
        if not match:
            continue
        if match.group(1) == run_id:
            return issue["number"]
        if category in OWNED_FAILURES:
            metadata = issue["body"].partition("\n### Failure Analysis\n")[0]
            if f"- **Category**: `{category}`" in metadata.splitlines():
                return issue["number"]
    return None


def test_failure_owner(repo: str, workflow: str, head_repo: str, branch: str) -> str:
    """Return who follows a test or config failure of this run, or "" when nobody does."""
    if head_repo != repo:
        # Also a safety rule: text from a fork must never reach the issue agent.
        return "the author of the fork"
    if workflow != "PR Tests":
        return ""
    # --head also matches a fork's branch with the same name. That PR is not this run's PR.
    prs = json.loads(gh("pr", "list", "--repo", repo, "--state", "open", "--head", branch,
                        "--json", "number,isCrossRepository"))
    number = next((p["number"] for p in prs if not p["isCrossRepository"]), None)
    return f"the fix-test-failures job, on PR #{number}" if number else ""


def action_for(category: str, workflow: str, owner: str) -> str:
    """Return none, track (file an issue only) or start (file an issue that starts the agent)."""
    if category == "ACTIONS_FAILURE":
        return "track"
    if category in OWNED_FAILURES and not owner:
        # Loop guard: a failed agent run must never start another agent run.
        # Every agent workflow has a name that starts with "AI ".
        return "track" if not workflow or workflow.upper().startswith("AI ") else "start"
    return "none"


def parse_verdict(text: str) -> dict:
    """Check the agent's verdict. Exits when a field is missing or wrong."""
    try:
        data = json.loads(text)
    except ValueError as err:
        sys.exit(f"::error::the verdict is not valid JSON: {err}")
    if not isinstance(data, dict) or data.get("category") not in CATEGORIES:
        sys.exit(f"::error::the verdict needs a category from {', '.join(CATEGORIES)}")
    verdict = {"category": data["category"]}
    for field, limit in TEXT_LIMITS.items():
        value = data.get(field, "")
        if not isinstance(value, str):
            sys.exit(f"::error::the verdict field {field} is not text")
        verdict[field] = value.strip()[:limit]
    # The summary goes into the title, so it must be one line.
    verdict["summary"] = " ".join(verdict["summary"].split())
    return verdict


def require_text(verdict: dict) -> None:
    for field in ("summary", "analysis"):
        if not verdict[field]:
            sys.exit(f"::error::a verdict that files an issue needs the field {field}")


def issue_text(verdict: dict, env) -> tuple[str, str]:
    title = f"{title_prefix(env['WORKFLOW_NAME'])}run #{env['RUN_ID']} - {verdict['summary']}"
    body = f"""## Workflow Failure Report

- **Workflow**: {env['WORKFLOW_NAME']}
- **Run**: [{env['RUN_ID']}]({env['RUN_URL']})
- **Event**: {env['RUN_EVENT']}
- **Branch**: `{env['HEAD_BRANCH']}`
- **Commit**: {env['HEAD_SHA']}
- **Category**: `{verdict['category']}`

### Failure Analysis

{verdict['analysis']}

### Suggested Fix

{verdict['suggested_fix'] or 'The diagnosis suggests no fix.'}

An AI agent wrote the analysis and the suggested fix. Check both against the logs of the linked run.

---
🤖 Generated by the AI Workflow Diagnostician
"""
    return title, body


def triage(env) -> None:
    repo, workflow = env["GITHUB_REPOSITORY"], env["WORKFLOW_NAME"]
    existing = open_issue(repo, workflow, env["RUN_ID"])
    if existing:
        print(f"Issue #{existing} is already open for run #{env['RUN_ID']}: no diagnosis", file=sys.stderr)
        print("should_diagnose=false")
        return
    owner = test_failure_owner(repo, workflow, env["HEAD_REPO"], env["HEAD_BRANCH"])
    print(f"Owner of a test or config failure: {owner or 'nobody, so it is filed'}", file=sys.stderr)
    print("should_diagnose=true")
    print(f"test_failure_owner={owner}")


def verdict_outputs(path: str, env) -> None:
    try:
        with open(path, encoding="utf-8") as file:
            verdict = parse_verdict(file.read())
    except OSError as err:
        sys.exit(f"::error::the agent wrote no verdict: {err.strerror}")
    action = action_for(verdict["category"], env["WORKFLOW_NAME"], env["TEST_FAILURE_OWNER"])
    print(f"{verdict['category']}: action={action}", file=sys.stderr)
    print(f"action={action}")
    if action != "none":
        require_text(verdict)
        # json.dumps escapes newlines, so the text cannot add another output.
        print(f"verdict={json.dumps(verdict)}")


def file_issue(env) -> None:
    verdict = parse_verdict(env["VERDICT"])
    require_text(verdict)
    # The verdict comes from a job that ran the agent. Work out the action again here,
    # so that job cannot pick the token.
    action = action_for(verdict["category"], env["WORKFLOW_NAME"], env["TEST_FAILURE_OWNER"])
    if action != env["EXPECTED_ACTION"]:
        sys.exit(f"::error::this step files for action={env['EXPECTED_ACTION']}, but the verdict means {action}")
    repo = env["GITHUB_REPOSITORY"]
    existing = open_issue(repo, env["WORKFLOW_NAME"], env["RUN_ID"], verdict["category"])
    if existing:
        print(f"Issue #{existing} already tracks this run or failure category: nothing to file")
        return
    title, body = issue_text(verdict, env)
    # One attempt: a retry after a lost answer could file a second issue.
    subprocess.run(["gh", "issue", "create", "--repo", repo, "--title", title, "--label", LABELS,
                    "--body-file", "-"], input=body, text=True, check=True)


def main() -> int:
    args = sys.argv[1:]
    if args == ["triage"]:
        triage(os.environ)
    elif len(args) == 2 and args[0] == "verdict":
        verdict_outputs(args[1], os.environ)
    elif args == ["file"]:
        file_issue(os.environ)
    else:
        print(__doc__.strip(), file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
