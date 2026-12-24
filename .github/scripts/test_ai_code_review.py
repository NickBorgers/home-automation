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


def round_marker(number, sha=SHA_A, blockers="", verdict="nogo"):
    return comment(f"## Summary\n<!-- ai-review-round round={number} sha={sha} blockers={blockers} "
                   f"verdict={verdict} -->\n")


STOP_MARKER = "## Stopped\n<!-- ai-review-loop-stopped -->\n"


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class ReviewRoundStateTest(unittest.TestCase):
    """get-context reads the round, the last reviewed commit and the stop label from the PR."""

    GH = """case "$*" in
  "api repos/o/r/issues/7/labels "*) printf '%s\\n' "$FAKE_LABELS" ;;
  "api --paginate repos/o/r/issues/7/comments?per_page=100") printf '%s\\n' "$FAKE_COMMENTS" ;;
  "api repos/o/r/commits/$FAKE_APPROVED_SHA/status "*) echo success ;;
esac
"""

    def run_step(self, comments, labels="", event="workflow_run", action="", approved_sha=""):
        script = step_run_block("Read review round state", {"github.repository": "o/r"})
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output),
                       GH_TOKEN="x", PR_NUMBER="7", EVENT_NAME=event, EVENT_ACTION=action,
                       FAKE_LABELS=labels, FAKE_COMMENTS=json.dumps(comments), FAKE_APPROVED_SHA=approved_sha)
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

    def test_push_after_an_approval_starts_at_round_one_with_only_the_new_changes_in_scope(self):
        # For example a conflict resolution that the resolver pushed to an approved PR.
        outputs = self.run_step([round_marker(1, SHA_B, 1), round_marker(2, SHA_A, 0, verdict="go")])
        self.assertEqual(outputs["review_round"], "1")
        self.assertEqual(outputs["prev_blockers"], "")
        self.assertIn(f"git diff {SHA_A}..HEAD", outputs["scope"])
        self.assertIn("git show --remerge-diff", outputs["scope"])


    def test_legacy_marker_uses_review_status_of_its_sha(self):
        legacy = comment(f"<!-- ai-review-round round=2 sha={SHA_A} blockers=0 -->")
        approved = self.run_step([legacy], approved_sha=SHA_A)
        self.assertEqual(approved["review_round"], "1")
        self.assertEqual(approved["prev_blockers"], "")
        self.assertIn(f"git diff {SHA_A}..HEAD", approved["scope"])

        unapproved = self.run_step([legacy], approved_sha=SHA_B)
        self.assertEqual(unapproved["review_round"], "3")
        self.assertEqual(unapproved["prev_blockers"], "0")

    def test_base_side_resolution_is_in_scope_even_when_absent_from_pr_diff(self):
        with tempfile.TemporaryDirectory() as repo:
            self.assertEqual(git(repo, "init", "-q", "-b", "main").returncode, 0)
            commit_file(repo, "conflict.txt", "original\n", "original")
            git(repo, "checkout", "-q", "-b", "feature")
            commit_file(repo, "conflict.txt", "feature\n", "approved behavior")
            approved = commit_file(repo, "feature.txt", "separate change\n", "separate feature")
            git(repo, "checkout", "-q", "main")
            commit_file(repo, "conflict.txt", "base\n", "base change")
            git(repo, "checkout", "-q", "feature")
            self.assertEqual(git(repo, "merge", "--no-commit", "main").returncode, 1)
            git(repo, "checkout", "--theirs", "conflict.txt")
            git(repo, "add", "conflict.txt")
            self.assertEqual(git(repo, "commit", "-qm", "take base side").returncode, 0)
            self.assertEqual(git(repo, "diff", "--name-only", "main...HEAD").stdout.strip(), "feature.txt")
            self.assertIn("conflict.txt", git(repo, "show", "--remerge-diff", "HEAD").stdout)
            scope = self.run_step([round_marker(1, approved, 0, verdict="go")])["scope"]
            self.assertIn("Include every resolution shown there, even if it takes the base side", scope)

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
        self.assertIn('if [ "$DECISION_CURRENT" = "true" ]; then', summary[:marker].splitlines()[-4])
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


def git(repo, *args):
    env = dict(os.environ, GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.com", GIT_COMMITTER_NAME="t",
               GIT_COMMITTER_EMAIL="t@example.com")
    return subprocess.run(["git", "-C", str(repo), *args], env=env, capture_output=True, text=True)


def commit_file(repo, name, content, message):
    Path(repo, name).write_text(content)
    git(repo, "add", name)
    git(repo, "commit", "-q", "-m", message)
    return git(repo, "rev-parse", "HEAD").stdout.strip()


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class ApprovalCarryOverTest(unittest.TestCase):
    """An approved PR keeps its approval across clean merges from the base. Anything else gets a review."""

    GH = 'case "$*" in *"/commits/$APPROVED_SHA/status"*) echo success ;; *) echo "" ;; esac\n'

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.repo = Path(self.tmp.name, "repo")
        self.repo.mkdir()
        git(self.repo, "init", "-q", "-b", "main")
        commit_file(self.repo, "shared.txt", "base\n", "base")
        commit_file(self.repo, "other.txt", "base\n", "other")
        git(self.repo, "checkout", "-q", "-b", "feature")
        self.approved = commit_file(self.repo, "shared.txt", "feature\n", "feature change")
        git(self.repo, "checkout", "-q", "main")

    def merge_main(self, extra_edit=False):
        """Merge main into feature. A conflict in shared.txt is resolved; extra_edit also changes other.txt."""
        git(self.repo, "checkout", "-q", "feature")
        merged = git(self.repo, "merge", "--no-ff", "--no-commit", "main")
        if merged.returncode != 0:
            Path(self.repo, "shared.txt").write_text("feature and main\n")
        if extra_edit:
            Path(self.repo, "other.txt").write_text("edited in the merge\n")
        git(self.repo, "add", "-A")
        git(self.repo, "commit", "-q", "--no-edit")
        return git(self.repo, "rev-parse", "HEAD").stdout.strip()

    def run_step(self, head, approved=None):
        git(self.repo, "update-ref", "refs/remotes/origin/main", "refs/heads/main")
        script = step_run_block("Check whether the approval covers the current head", {"github.repository": "o/r"})
        bin_dir = Path(self.tmp.name, "bin")
        if not bin_dir.exists():
            fake_bin(self.tmp.name, self.GH)
        output = Path(self.tmp.name, "out")
        output.unlink(missing_ok=True)
        env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output), GH_TOKEN="x",
                   HEAD_SHA=head, BASE_REF="main", APPROVED_SHA=approved or self.approved)
        result = subprocess.run(["bash", "-c", script], cwd=self.repo, env=env, capture_output=True, text=True,
                                timeout=30)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return read_outputs(output)["carried_over"], result.stdout

    def test_conflict_resolution_gets_a_review(self):
        # The review is small: its scope is the resolution (see ReviewRoundStateTest).
        commit_file(self.repo, "shared.txt", "main\n", "main changes the same line")
        carried, out = self.run_step(self.merge_main())
        self.assertEqual(carried, "false")
        self.assertIn("is not a clean merge", out)

    def test_clean_merge_keeps_the_approval(self):
        commit_file(self.repo, "other.txt", "main\n", "main changes another file")
        carried, _ = self.run_step(self.merge_main())
        self.assertEqual(carried, "true")

    def test_two_merges_in_a_row_keep_the_approval(self):
        commit_file(self.repo, "other.txt", "main\n", "main changes another file")
        self.merge_main()
        git(self.repo, "checkout", "-q", "main")
        commit_file(self.repo, "other.txt", "main again\n", "main changes that file again")
        carried, _ = self.run_step(self.merge_main())
        self.assertEqual(carried, "true")

    def test_clean_merge_with_an_extra_edit_gets_a_review(self):
        commit_file(self.repo, "other.txt", "main\n", "main changes another file")
        carried, out = self.run_step(self.merge_main(extra_edit=True))
        self.assertEqual(carried, "false")
        self.assertIn("is not a clean merge", out)

    def test_commit_after_the_approval_gets_a_full_review(self):
        git(self.repo, "checkout", "-q", "feature")
        head = commit_file(self.repo, "shared.txt", "more\n", "unreviewed change")
        carried, out = self.run_step(head)
        self.assertEqual(carried, "false")
        self.assertIn("is not a merge of two parents", out)

    def test_merge_from_another_branch_gets_a_full_review(self):
        git(self.repo, "checkout", "-q", "-b", "side", "main")
        commit_file(self.repo, "other.txt", "side\n", "not on main")
        git(self.repo, "checkout", "-q", "feature")
        git(self.repo, "merge", "-q", "--no-ff", "--no-edit", "side")
        head = git(self.repo, "rev-parse", "HEAD").stdout.strip()
        carried, out = self.run_step(head)
        self.assertEqual(carried, "false")
        self.assertIn("not on main", out)

    def test_merge_on_an_unapproved_commit_gets_a_full_review(self):
        commit_file(self.repo, "other.txt", "main\n", "main changes another file")
        carried, _ = self.run_step(self.merge_main(), approved="0" * 40)
        self.assertEqual(carried, "false")


class ConflictResolverWiringTest(unittest.TestCase):
    def test_resolver_runs_when_an_upstream_job_was_skipped(self):
        # On a push, `authorize` is skipped. A job below it needs a status function, or GitHub skips it too.
        workflow = (ROOT / ".github/workflows/ai-assistant.yml").read_text()
        job = workflow.split("\n  resolve-pr-conflicts:\n", 1)[1].split("\n    strategy:", 1)[0]
        self.assertIn("always() &&", job)
        self.assertIn("needs.prepare-targets.result == 'success'", job)

    def test_carry_over_needs_the_label_and_passing_tests(self):
        step = workflow_step("Check whether the approval covers the current head").split("id:", 1)[0]
        self.assertIn("steps.check-existing-reviews.outputs.has_label == 'true'", step)
        self.assertIn("github.event.workflow_run.conclusion == 'success'", step)


    def test_carry_over_requires_tests_for_the_current_head(self):
        for name in (
            "Check out PR history for the approval check",
            "Check whether the approval covers the current head",
        ):
            with self.subTest(step=name):
                step = workflow_step(name)
                self.assertIn("steps.get-pr.outputs.head_sha == github.event.workflow_run.head_sha &&", step)
                self.assertIn("steps.verify-test-status.outputs.required_tests_passed == 'true'", step)

    def test_latest_required_test_failure_cannot_qualify_for_carry_over(self):
        script = step_run_block("Verify latest test status for commit")
        for conclusion in ("success", "failure"):
            with self.subTest(conclusion=conclusion), tempfile.TemporaryDirectory() as tmp:
                bin_dir = fake_bin(tmp, f"echo {conclusion}\n")
                output = Path(tmp, "out")
                env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output))
                subprocess.run(["bash", "-e", "-c", script], env=env, check=True, capture_output=True)
                self.assertEqual(read_outputs(output).get("required_tests_passed"),
                                 "true" if conclusion == "success" else None)

    def test_carry_over_publishes_only_to_the_verified_head(self):
        script = step_run_block("Create commit status for reviews", {
            "needs.get-context.outputs.approval_carried_over": "true",
            "needs.get-context.outputs.head_sha": SHA_A,
        })
        for draft, live_head in (("false", SHA_A), ("false", SHA_B), ("true", SHA_A)):
            with self.subTest(draft=draft, live_head=live_head), tempfile.TemporaryDirectory() as tmp:
                bin_dir = fake_bin(tmp, 'case "$*" in */pulls/*) echo "$DRAFT $LIVE_HEAD";; *) echo "$*";; esac\n')
                env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", DRAFT=draft, LIVE_HEAD=live_head)
                result = subprocess.run(["bash", "-e", "-c", script], env=env, check=True,
                                        capture_output=True, text=True)
                if draft == "false" and live_head == SHA_A:
                    self.assertIn(f"/statuses/{SHA_A}", result.stdout)
                else:
                    self.assertNotIn("/statuses/", result.stdout)


ASSISTANT_WORKFLOW = (ROOT / ".github/workflows/ai-assistant.yml").read_text()


@unittest.skipUnless(shutil.which("jq"), "jq is not installed")
class ResolverTargetsTest(unittest.TestCase):
    """After a push to the base, the resolver takes only conflicting PRs that the agents approved."""

    # PR 1: approved. PR 2: draft with an approved head. PR 3: no approval. PR 4: approved, no conflict.
    GH = """case "$*" in
  "api repos/o/r/pulls?state=open&per_page=100 "*)
    echo '[{"pr_number":1,"head_ref":"a","author_assoc":"OWNER","has_resolving":false},{"pr_number":2,"head_ref":"b","author_assoc":"OWNER","has_resolving":false},{"pr_number":3,"head_ref":"c","author_assoc":"OWNER","has_resolving":false},{"pr_number":4,"head_ref":"d","author_assoc":"OWNER","has_resolving":false}]' ;;
  "pr view 4 "*"mergeStateStatus"*) echo "MERGEABLE|CLEAN" ;;
  "pr view "*"mergeStateStatus"*) echo "CONFLICTING|DIRTY" ;;
  "pr view 2 "*"isDraft"*) echo "true|sha2" ;;
  "pr view "*"isDraft"*) echo "false|sha$3" ;;
  "api repos/o/r/commits/sha3/status "*) echo "failure" ;;
  "api repos/o/r/commits/"*"/status "*) echo "success" ;;
esac
"""

    def test_only_approved_ready_conflicting_prs_are_targets(self):
        block = ASSISTANT_WORKFLOW.split("      - name: Build resolve-pr-conflicts target matrix\n", 1)[1]
        body = block.split("        run: |\n", 1)[1]
        lines = []
        for line in body.splitlines():
            if line.strip() and not line.startswith(" " * 10):
                break
            lines.append(line[10:])
        script = "\n".join(lines) + "\n"
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = fake_bin(tmp, self.GH)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output), GH_TOKEN="x",
                       REPO="o/r", EVENT_NAME="push", COMMENT_PR_NUMBER="")
            result = subprocess.run(["bash", "-c", script], cwd=ROOT, env=env, capture_output=True, text=True,
                                    timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            targets = json.loads(read_outputs(output)["targets"])
        self.assertEqual(targets, [{"pr_number": 1, "head_ref": "a"}])
        self.assertIn("PR #3 conflicts but has no approval", result.stdout)

    def test_resolver_rechecks_the_approval_before_the_agent_runs(self):
        job = ASSISTANT_WORKFLOW.split("\n  resolve-pr-conflicts:\n", 1)[1]
        recheck = job.index("- name: Recheck that the PR is still approved")
        for step in ("- name: Add ai-resolving label\n", "- name: Resolve PR conflicts with AI assistant\n"):
            with self.subTest(step):
                at = job.index(step)
                self.assertLess(recheck, at)
                self.assertIn("if: steps.eligible.outputs.ok == 'true'", job[at:at + 200])

    def test_automatic_resolver_stops_when_head_changes(self):
        job = ASSISTANT_WORKFLOW.split("\n  resolve-pr-conflicts:\n", 1)[1]
        step = job.split("- name: Resolve PR conflicts with AI assistant", 1)[1]
        self.assertIn("APPROVED_SHA=${{ steps.eligible.outputs.approved_sha }}", step)
        self.assertIn('echo "approved_sha=${INFO#*|}" >> "$GITHUB_OUTPUT"', job)
        body = step.split("          pre_script: |\n", 1)[1].split("      - name:", 1)[0]
        # Execute the metadata and guard section without running the hook installer or the agent.
        metadata = body[body.index("            PR_JSON="):body.index("            ISSUE_NUMBER=")]
        script = metadata + '\nprintf "agent would run on %s" "$TRIGGERING_SHA"'
        with tempfile.TemporaryDirectory() as tmp:
            gh_script = """printf '{"draft":false,"head":{"sha":"%s"}}\\n' "$LIVE_SHA" """
            bin_dir = fake_bin(tmp, gh_script)
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", REPO="o/r", PR_NUMBER="7")
            for approved, live, expected in (
                (SHA_A, SHA_B, "skipping automatic resolution"),
                (SHA_A, SHA_A, f"agent would run on {SHA_A}"),
                ("", SHA_B, f"agent would run on {SHA_B}"),
            ):
                with self.subTest(approved=approved, live=live):
                    result = subprocess.run(["bash", "-eu", "-c", script],
                                            env=dict(env, APPROVED_SHA=approved, LIVE_SHA=live),
                                            capture_output=True, text=True, timeout=30)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn(expected, result.stdout)
                    if approved and approved != live:
                        self.assertNotIn("agent would run", result.stdout)


if __name__ == "__main__":
    unittest.main()
