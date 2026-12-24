"""Tests for shell steps of .github/workflows/ai-code-review.yml.

Each test extracts a step's `run: |` block, fills its ${{ }} expressions, and
runs it with a fake `gh` on PATH. Run: make test-ai-pipeline
"""

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent.parent
REVIEW_WORKFLOW = (ROOT / ".github/workflows/ai-code-review.yml").read_text()
SHA_A = "a" * 40
SHA_B = "b" * 40
NEW = "2999-01-01T00:00:00Z"  # after any dispatch in a test run
OLD = "2000-01-01T00:00:00Z"  # before any dispatch in a test run


def workflow_step(name):
    """Return the text of the ai-code-review.yml step called name, up to the next step."""
    step = REVIEW_WORKFLOW.split(f"      - name: {name}\n", 1)[1]
    return step.split("\n      - name: ", 1)[0].split("\n  # ", 1)[0]


def step_run_block(name, values=None):
    """Return the dedented `run: |` block of a step, with ${{ }} expressions filled from values."""
    body = workflow_step(name).split("        run: |\n", 1)[1]
    lines = []
    for line in body.splitlines():
        if line.strip() and not line.startswith(" " * 10):
            break
        lines.append(line[10:])
    script = "\n".join(lines) + "\n"
    return re.sub(r"\$\{\{\s*(.*?)\s*\}\}", lambda m: (values or {}).get(m.group(1), ""), script)


def fake_bin(tmp, gh_script):
    """A bin dir with a fake gh and a sleep that returns at once."""
    bin_dir = Path(tmp) / "bin"
    bin_dir.mkdir()
    (bin_dir / "gh").write_text("#!/usr/bin/env bash\n" + gh_script)
    (bin_dir / "sleep").write_text("#!/bin/sh\n")
    for name in ("gh", "sleep"):
        (bin_dir / name).chmod(0o755)
    return bin_dir


def read_outputs(path):
    text = path.read_text() if path.exists() else ""
    return dict(line.split("=", 1) for line in text.splitlines() if "=" in line)


def run_json(run_id, sha, created, status="completed", repo="o/r", branch="feature", head_repo="o/r"):
    return {"id": run_id, "head_sha": sha, "created_at": created, "event": "pull_request", "status": status,
            "conclusion": "failure", "head_branch": branch, "repository": {"full_name": repo},
            "head_repository": {"full_name": head_repo}}


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class ReviewCommandRunIdTest(unittest.TestCase):
    """/review passes on the PR Tests run for the PR head, not the newest run on the branch."""

    GH = """case "$*" in
  "api repos/o/r/pulls/7") printf '{"head":{"ref":"feature","repo":{"full_name":"o/r"},"sha":"%s"},"draft":false}\\n' "$FAKE_HEAD" ;;
  "api repos/o/r/commits/"*) echo failure ;;
  "api --method GET repos/o/r/actions/workflows/pr-tests.yml/runs -f head_sha=$FAKE_HEAD "*) printf '%s\\n' "$FAKE_RUNS" ;;
esac
"""

    def run_step(self, runs):
        script = step_run_block("Validate /review command", {
            "github.event.issue.pull_request.url": "https://api.github.com/repos/o/r/pulls/7",
            "github.event.comment.author_association": "OWNER",
            "github.event.issue.number": "7",
            "github.repository": "o/r",
        })
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output),
                       GH_TOKEN="x", COMMENT_BODY="/review", FAKE_HEAD=SHA_A,
                       FAKE_RUNS=json.dumps({"workflow_runs": runs}))
            result = subprocess.run(["bash", "-e", "-c", script], cwd=ROOT, env=env, capture_output=True,
                                    text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            return read_outputs(output)

    def test_newest_completed_run_for_the_head_sha_is_used(self):
        runs = [
            run_json(60, SHA_B, NEW),                         # another commit, newest on the branch
            run_json(59, SHA_A, NEW, branch="other"),         # same commit, another branch
            run_json(58, SHA_A, NEW, head_repo="fork/r"),     # same commit, another head repository
            run_json(57, SHA_A, NEW, status="in_progress"),
            run_json(55, SHA_A, OLD),
            run_json(50, SHA_A, NEW, repo="x/y"),
        ]
        outputs = self.run_step(runs)
        self.assertEqual(outputs["run_id"], "55")
        self.assertEqual(outputs["head_sha"], SHA_A)

    def test_no_run_for_the_head_sha_gives_no_run_id(self):
        self.assertEqual(self.run_step([run_json(60, SHA_B, NEW)])["run_id"], "")


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class FixPrTestsRunTest(unittest.TestCase):
    """After a fix push, only the run this dispatch created counts, and only for the tested SHA."""

    GH = """echo "$*" >> "$CALLS"
case "$*" in
  "api --method POST repos/o/r/actions/workflows/pr-tests.yml/dispatches -F return_run_details=true "*) printf '%s' "$FAKE_DISPATCH_ID" ;;
  "api repos/o/r/actions/runs/"*) printf '%s\\n' "$FAKE_RUN" ;;
esac
"""

    @staticmethod
    def run_json(sha, conclusion="success", head_repo="o/r"):
        return {"id": 55, "head_sha": sha, "event": "workflow_dispatch", "status": "completed",
                "conclusion": conclusion, "repository": {"full_name": "o/r"},
                "head_repository": {"full_name": head_repo}}

    def run_step(self, run=None, head_repo="o/r", dispatch_id="55"):
        script = step_run_block("Trigger PR Tests and reviews after fix", {
            "github.repository": "o/r",
            "needs.get-context.outputs.head_ref": "feature",
            "needs.get-context.outputs.head_repo": head_repo,
            "needs.get-context.outputs.pr_number": "7",
            "needs.get-context.outputs.triggering_sha": SHA_B,
        })
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            # The step fetches the PR branch; a fake git reports the fix commit as its head.
            (bin_dir / "git").write_text(f"#!/bin/sh\n[ \"$1\" = rev-parse ] && echo {SHA_A}\nexit 0\n")
            (bin_dir / "git").chmod(0o755)
            calls = Path(tmp, "calls")
            calls.touch()
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", CALLS=str(calls),
                       GITHUB_REPOSITORY="o/r", GH_TOKEN="x", FIX_ATTEMPTS="0", HEAD_REPO=head_repo,
                       FAKE_RUN=json.dumps(run or {}), FAKE_DISPATCH_ID=dispatch_id)
            result = subprocess.run(["bash", "-e", "-c", script], env=env, capture_output=True, text=True,
                                    timeout=30)
            return result, calls.read_text()

    def test_uses_the_run_id_returned_by_the_dispatch(self):
        for conclusion, passed in (("success", "true"), ("failure", "false")):
            with self.subTest(conclusion):
                result, calls = self.run_step(self.run_json(SHA_A, conclusion))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertIn("pr-tests.yml/dispatches -F return_run_details=true -f ref=feature", calls)
                self.assertIn("-f run_id=55", calls)
                self.assertIn(f"-f tests_passed={passed}", calls)
                self.assertEqual(f"repos/o/r/statuses/{SHA_A}" in calls, passed == "true")
                self.assertNotIn("run list", calls)
                self.assertNotIn("--method GET", calls)

    def test_no_run_id_from_the_dispatch_fails_and_reports_nothing(self):
        result, calls = self.run_step(self.run_json(SHA_A), dispatch_id="")
        self.assertEqual(result.returncode, 1)
        self.assertIn("returned no run ID", result.stdout)
        self.assertEqual(calls.count("/dispatches"), 1)
        self.assertNotIn("actions/runs/", calls)
        self.assertNotIn("statuses", calls)
        self.assertNotIn("AI Code Review", calls)

    def test_run_for_another_sha_or_repository_is_not_reported(self):
        for run in (self.run_json(SHA_B), self.run_json(SHA_A, head_repo="fork/r")):
            with self.subTest(run["head_sha"][:1] + run["head_repository"]["full_name"]):
                result, calls = self.run_step(run)
                self.assertEqual(result.returncode, 1)
                self.assertIn("Nothing is reported", result.stdout)
                self.assertNotIn("statuses", calls)
                self.assertNotIn("AI Code Review", calls)

    def test_cancelled_run_reports_nothing_and_starts_no_fix(self):
        for conclusion in ("cancelled", "skipped"):
            with self.subTest(conclusion):
                result, calls = self.run_step(self.run_json(SHA_A, conclusion))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertNotIn("statuses", calls)
                self.assertNotIn("AI Code Review", calls)
                self.assertNotIn("pr comment", calls)
                self.assertIn(f"was {conclusion} - no result to report", result.stdout)

    def test_fix_pushed_to_another_repository_is_not_dispatched(self):
        result, calls = self.run_step(head_repo="fork/r")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(calls, "")


BOT = "github-actions[bot]"


def comment(body, login=BOT):
    return {"user": {"login": login}, "body": body}


def round_marker(number, sha=SHA_A, blockers=""):
    return comment(f"## Summary\n<!-- ai-review-round round={number} sha={sha} blockers={blockers} -->\n")


STOP_MARKER = "## Stopped\n<!-- ai-review-loop-stopped -->\n"


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class ReviewRoundStateTest(unittest.TestCase):
    """get-context reads the round, the last reviewed commit and the stop label from the PR."""

    GH = """case "$*" in
  "api repos/o/r/issues/7/labels "*) printf '%s\\n' "$FAKE_LABELS" ;;
  "api --paginate repos/o/r/issues/7/comments?per_page=100") printf '%s\\n' "$FAKE_COMMENTS" ;;
esac
"""

    def run_step(self, comments, labels="", event="workflow_run", action=""):
        script = step_run_block("Read review round state", {"github.repository": "o/r"})
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output),
                       GH_TOKEN="x", PR_NUMBER="7", EVENT_NAME=event, EVENT_ACTION=action,
                       FAKE_LABELS=labels, FAKE_COMMENTS=json.dumps(comments))
            result = subprocess.run(["bash", "-e", "-c", script], cwd=ROOT, env=env, capture_output=True,
                                    text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            outputs = read_outputs(output)
            outputs["scope"] = subprocess.run(["base64", "-d"], input=outputs["review_scope_b64"],
                                              capture_output=True, text=True).stdout
            return outputs

    def test_first_round_reviews_the_whole_pr(self):
        outputs = self.run_step([comment("## Code Review", "someone")])
        self.assertEqual(outputs["review_round"], "1")
        self.assertEqual(outputs["loop_stopped"], "false")
        self.assertIn("THE WHOLE PR", outputs["scope"])

    def test_later_round_reviews_only_changes_since_the_last_reviewed_commit(self):
        outputs = self.run_step([round_marker(1, SHA_B, 2), round_marker(2, SHA_A, 1)])
        self.assertEqual(outputs["review_round"], "3")
        self.assertEqual(outputs["prev_blockers"], "1")
        self.assertIn(f"git diff {SHA_A}..HEAD", outputs["scope"])
        self.assertNotIn(SHA_B, outputs["scope"])

    def test_marker_from_another_author_is_ignored(self):
        forged = comment(f"<!-- ai-review-round round=9 sha={SHA_B} blockers=0 -->", "someone")
        outputs = self.run_step([forged])
        self.assertEqual(outputs["review_round"], "1")
        self.assertNotIn(SHA_B, outputs["scope"])

    def test_marker_without_a_full_sha_gives_a_whole_pr_review(self):
        outputs = self.run_step([round_marker(1, "main; rm -rf x")])
        self.assertIn("THE WHOLE PR", outputs["scope"])
        self.assertNotIn("rm -rf", outputs["scope"])

    def test_stop_marker_resets_the_round_count(self):
        outputs = self.run_step([round_marker(1), round_marker(2), comment(STOP_MARKER)])
        self.assertEqual(outputs["review_round"], "1")
        self.assertIn("THE WHOLE PR", outputs["scope"])

    def test_restart_marker_resets_the_round_count_for_a_later_run(self):
        # Reopen, or /review with tests pending: the reviews run in a later workflow_run.
        restart = comment("Restarted\n<!-- ai-review-loop-restart -->\n")
        outputs = self.run_step([round_marker(1), round_marker(2), restart])
        self.assertEqual(outputs["review_round"], "1")
        self.assertIn("THE WHOLE PR", outputs["scope"])
        outputs = self.run_step([round_marker(2), restart, round_marker(1, SHA_B)])
        self.assertEqual(outputs["review_round"], "2")
        self.assertIn(SHA_B, outputs["scope"])

    def test_stop_label_stops_the_loop_on_a_push(self):
        outputs = self.run_step([round_marker(1), comment(STOP_MARKER)], labels="needs-owner-decision")
        self.assertEqual(outputs["loop_stopped"], "true")

    def test_review_command_and_reopen_restart_at_round_one(self):
        for event, action in (("issue_comment", "created"), ("pull_request", "reopened")):
            with self.subTest(event):
                outputs = self.run_step([round_marker(1), round_marker(2)], labels="needs-owner-decision",
                                        event=event, action=action)
                self.assertEqual(outputs["loop_stopped"], "false")
                self.assertEqual(outputs["review_round"], "1")


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class ParseMergeDecisionTest(unittest.TestCase):
    """Only a Merge Decision comment posted by this run feeds the round marker and the stop rule."""

    GH = 'printf \'%s\\n\' "$FAKE_COMMENTS"\n'
    BODY = "## 🚦 Merge Decision\n\n**Decision: 🔴 NO-GO**\n**Unfixed blockers:** 2\n**Needs owner decision:** yes\n"

    def run_step(self, comments):
        script = step_run_block("Parse merge decision from PR comments", {"github.repository": "o/r"})
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output),
                       GH_TOKEN="x", PR_NUMBER="7", STARTED="2026-01-01T10:00:00Z",
                       FAKE_COMMENTS=json.dumps(comments))
            result = subprocess.run(["bash", "-e", "-c", script], cwd=ROOT, env=env, capture_output=True,
                                    text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            return read_outputs(output)

    def test_decision_from_this_run_is_parsed(self):
        outputs = self.run_step([{"body": self.BODY, "created_at": "2026-01-01T10:05:00Z"}])
        self.assertEqual(outputs, {"current": "true", "decision": "NO-GO", "needs_owner": "true",
                                   "unfixed_blockers": "2"})

    def test_decision_from_an_earlier_run_fails_the_gate_but_feeds_no_stop(self):
        outputs = self.run_step([{"body": self.BODY, "created_at": "2026-01-01T09:00:00Z"}])
        self.assertEqual(outputs, {"current": "false", "decision": "NO-GO", "needs_owner": "false",
                                   "unfixed_blockers": ""})

    def test_no_decision_comment_fails_the_gate(self):
        outputs = self.run_step([{"body": "## Code Review", "created_at": "2026-01-01T10:05:00Z"}])
        self.assertEqual(outputs["current"], "false")
        self.assertEqual(outputs["decision"], "NO-GO")


class StopReviewLoopTest(unittest.TestCase):
    """A NO-GO that the agents cannot clear adds the stop label and starts no further round."""

    GH = 'echo "$*" >> "$CALLS"\ncat >> "$CALLS" 2>/dev/null || true\n'

    def run_step(self, round_number, needs_owner="false", unfixed="", previous=""):
        script = step_run_block("Stop the review loop")
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            calls = Path(tmp, "calls")
            calls.write_text("")
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", CALLS=str(calls), GH_TOKEN="x",
                       PR_NUMBER="7", REPO="o/r", NEEDS_OWNER=needs_owner, UNFIXED_BLOCKERS=unfixed,
                       PREV_BLOCKERS=previous, REVIEW_ROUND=str(round_number))
            result = subprocess.run(["bash", "-e", "-c", script], cwd=ROOT, env=env, capture_output=True,
                                    text=True, stdin=subprocess.DEVNULL, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            return calls.read_text()

    def assert_stopped(self, calls):
        self.assertIn("pr edit 7 --add-label needs-owner-decision", calls)
        self.assertIn("<!-- ai-review-loop-stopped -->", calls)

    def test_first_no_go_with_fixable_blockers_continues(self):
        self.assertEqual(self.run_step(1, unfixed="2"), "")

    def test_owner_decision_stops_in_round_one(self):
        self.assert_stopped(self.run_step(1, needs_owner="true", unfixed="1"))

    def test_blocker_count_that_does_not_fall_stops(self):
        self.assert_stopped(self.run_step(2, unfixed="1", previous="1"))

    def test_falling_blocker_count_continues(self):
        self.assertEqual(self.run_step(2, unfixed="1", previous="2"), "")

    def test_third_round_no_go_stops(self):
        self.assert_stopped(self.run_step(3, unfixed="1", previous="2"))


class ReviewLoopWiringTest(unittest.TestCase):
    """Every agent job honors the stop, and every review prompt carries the scope."""

    def test_every_agent_job_skips_a_stopped_loop(self):
        jobs = re.findall(r"^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:\n|\Z)", REVIEW_WORKFLOW, re.S | re.M)
        agent_jobs = [name for name, body in jobs if "uses: ./.github/actions/run-ci-agent" in body]
        self.assertGreaterEqual(len(agent_jobs), 8)
        for name, body in jobs:
            if name in agent_jobs:
                with self.subTest(name):
                    self.assertIn("needs.get-context.outputs.loop_stopped != 'true'", body.split("steps:", 1)[0])

    def test_review_prompts_carry_the_scope_and_get_it_from_the_workflow(self):
        prompts = ["review-code", "review-design", "review-test", "review-concurrency", "review-docs",
                   "merge-decision"]
        for name in prompts:
            with self.subTest(name):
                self.assertIn("${REVIEW_SCOPE}", (ROOT / f".github/ci/prompts/{name}.md").read_text())
                call = REVIEW_WORKFLOW.split(f"prompt_file: .github/ci/prompts/{name}.md", 1)[1]
                call = call.split("\n      - name: ", 1)[0]
                self.assertIn("REVIEW_SCOPE_B64=", call)
                self.assertIn("export REVIEW_SCOPE", call)

    def test_round_marker_and_stop_need_a_verdict_from_this_run(self):
        summary = workflow_step("Post review summary comment")
        marker = summary.index("<!-- ai-review-round")
        self.assertIn('if [ "$DECISION_CURRENT" = "true" ]; then', summary[:marker].splitlines()[-2])
        self.assertIn("needs.merge-decision.outputs.decision_current == 'true'",
                      workflow_step("Stop the review loop").split("env:", 1)[0])

    def test_restart_is_saved_before_the_summary_of_the_same_run(self):
        self.assertLess(REVIEW_WORKFLOW.index("- name: Restart the review loop"),
                        REVIEW_WORKFLOW.index("- name: Post review summary comment"))
        self.assertIn("<!-- ai-review-loop-restart -->", workflow_step("Restart the review loop"))

    def test_merge_decision_prompt_writes_the_lines_the_parser_reads(self):
        prompt = (ROOT / ".github/ci/prompts/merge-decision.md").read_text()
        parser = workflow_step("Parse merge decision from PR comments")
        for line in ("**Unfixed blockers:**", "**Needs owner decision:**"):
            self.assertIn(line, prompt)
            self.assertIn(line.replace("*", r"\*"), parser)


if __name__ == "__main__":
    unittest.main()
