"""Tests for the fix-test-failures push guard and the automation PR merge in agent-code-review.yml.

Each test runs the real step script from the workflow with a stub `gh`.
"""

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import textwrap
import unittest

ROOT = Path(__file__).resolve().parent.parent.parent
WORKFLOW = (ROOT / ".github/workflows/agent-code-review.yml").read_text()
BRANCH = "ai/issue-1"


def step_script(marker):
    """Return the dedented `run: |` block of the step whose header contains marker."""
    lines = WORKFLOW.splitlines()
    start = next(i for i, line in enumerate(lines) if line.strip() == marker)
    run = next(i for i in range(start, len(lines)) if lines[i].strip() == "run: |")
    indent = len(lines[run]) - len(lines[run].lstrip()) + 2
    body = []
    for line in lines[run + 1:]:
        if line.strip() and len(line) - len(line.lstrip()) < indent:
            break
        body.append(line)
    return textwrap.dedent("\n".join(body)) + "\n"


def job_text(name, next_name):
    return WORKFLOW.split(f"  {name}:\n", 1)[1].split(f"  {next_name}:\n", 1)[0]


GH_STUB = """#!/usr/bin/env bash
echo "gh $*" >> "$STUB_DIR/gh.log"
case "$*" in *.merged*) cat "$STUB_DIR/pr_state" 2>/dev/null || echo open; exit 0 ;; esac
case "$1 $2" in
  "api repos/"*/pulls/*)
    # The PR head as GitHub reports it.
    git --git-dir="$STUB_DIR/origin.git" rev-parse "refs/heads/$BRANCH"
    if [ -f "$STUB_DIR/author_pushes_after_read" ]; then
      rm "$STUB_DIR/author_pushes_after_read"
      bash "$STUB_DIR/author_push.sh"
    fi
    if [ -f "$STUB_DIR/branch_deleted_after_read" ]; then
      git --git-dir="$STUB_DIR/origin.git" update-ref -d "refs/heads/$BRANCH"
    fi ;;
  "pr comment")
    for a in "$@"; do [ -f "$a" ] && cat "$a" >> "$STUB_DIR/comments"; done
    echo "$*" >> "$STUB_DIR/comments" ;;
  "pr edit") echo "$*" >> "$STUB_DIR/labels" ;;
esac
exit 0
"""


def git(cwd, *args):
    return subprocess.run(
        ["git", "-c", "user.email=t@example.com", "-c", "user.name=t", *args],
        cwd=cwd, check=True, capture_output=True, text=True,
    ).stdout.strip()


class PushStepHarness(unittest.TestCase):
    """A bare origin with the PR branch at the tested commit, a clone, and an author who can push."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(subprocess.run, ["rm", "-rf", str(self.tmp)])
        (self.tmp / "bin").mkdir()
        gh = self.tmp / "bin/gh"
        gh.write_text(GH_STUB)
        gh.chmod(0o755)
        # The first step of the job puts the script here.
        shutil.copy(ROOT / ".github/scripts/pr_open.sh", self.tmp)
        self.origin = self.tmp / "origin.git"
        subprocess.run(["git", "init", "-q", "--bare", str(self.origin)], check=True)
        self.work = self.tmp / "work"
        subprocess.run(["git", "clone", "-q", str(self.origin), str(self.work)], check=True,
                       capture_output=True)
        git(self.work, "checkout", "-q", "-b", BRANCH)
        (self.work / "f").write_text("a\n")
        git(self.work, "add", "f")
        git(self.work, "commit", "-qm", "base")
        git(self.work, "push", "-q", "origin", BRANCH)
        self.tested = git(self.work, "rev-parse", "HEAD")
        (self.tmp / "author_push.sh").write_text(textwrap.dedent(f"""\
            set -e
            git clone -q "{self.origin}" "{self.tmp}/author" 2>/dev/null
            cd "{self.tmp}/author" && git checkout -q {BRANCH}
            git -c user.email=a@x -c user.name=a commit -q --allow-empty -m author
            git push -q origin {BRANCH} 2>/dev/null
            """))

    def agent_commits(self):
        (self.work / "f").write_text("fixed\n")
        git(self.work, "commit", "-qam", "Fix the failing test", "-m", "Explain the fix.")
        return git(self.work, "rev-parse", "HEAD")

    def remote_head(self):
        return git(self.work, "--git-dir", str(self.origin), "rev-parse", f"refs/heads/{BRANCH}")

    def read(self, name):
        path = self.tmp / name
        return path.read_text() if path.exists() else ""

    def assert_ends_cleanly_when_the_pr_is_over(self, before):
        """No failure and no push after a merge, a close, or a deleted branch. `before` holds the earlier outputs."""
        for case in ("merged", "closed", "branch deleted between the check and the push"):
            with self.subTest(case):
                self.setUp()
                if case in ("merged", "closed"):
                    (self.tmp / "pr_state").write_text(case)
                else:
                    (self.tmp / "branch_deleted_after_read").write_text("")
                self.agent_commits()
                result, outputs = self.run_step()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(outputs, {**before, "open": "false"})
                self.assertIn("This is not a failure.", result.stdout)
                self.assertEqual(self.read("labels") + self.read("comments"), "")
                refs = git(self.work, "--git-dir", str(self.origin), "for-each-ref", "--format=%(objectname)")
                self.assertEqual(refs, self.tested if case in ("merged", "closed") else "")


class PushFixStepTest(PushStepHarness):
    """The workflow, not the agent, pushes a fix, and only onto the tested commit."""

    script = step_script("- name: Push fix if PR head has not moved")

    def run_step(self, outcome=None, validated=None):
        """Run the push step. By default the gate saw what the checkout holds now."""
        head = git(self.work, "rev-parse", "HEAD")
        if outcome is None:
            outcome = "no-candidate" if head == self.tested else "validated"
        if validated is None:
            validated = head if outcome == "validated" else ""
        out = self.tmp / "out"
        out.write_text("")
        env = dict(
            os.environ,
            PATH=f"{self.tmp}/bin:{os.environ['PATH']}",
            STUB_DIR=str(self.tmp), BRANCH=BRANCH, HEAD_REF=BRANCH, PR_NUMBER="7",
            FIX_ATTEMPTS="0", TRIGGERING_SHA=self.tested, GH_TOKEN="x", PUSH_TOKEN="secret",
            GITHUB_REPOSITORY="o/r", GITHUB_OUTPUT=str(out), RUNNER_TEMP=str(self.tmp),
            GATE_OUTCOME=outcome, VALIDATED_SHA=validated,
            GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.com",
            GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@example.com",
        )
        result = subprocess.run(["bash", "-e", "-c", self.script], cwd=self.work, env=env,
                                capture_output=True, text=True, timeout=60)
        outputs = dict(line.split("=", 1) for line in out.read_text().splitlines())
        return result, outputs

    def test_no_agent_commit_pushes_nothing_and_uses_no_attempt(self):
        result, outputs = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(outputs["pushed"], "false")
        self.assertEqual(self.read("labels"), "")

    def test_fix_on_unmoved_head_is_pushed_labelled_and_reported(self):
        fix = self.agent_commits()
        result, outputs = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(outputs["pushed"], "true")
        self.assertEqual(outputs["pushed_sha"], fix)
        self.assertEqual(self.remote_head(), fix)
        self.assertIn("ai-fix-attempt-1", self.read("labels"))
        self.assertIn("## Fix Attempt 1/3", self.read("comments"))
        self.assertIn("Fix the failing test", self.read("comments"))

    def test_author_push_before_check_wins_and_uses_no_attempt(self):
        subprocess.run(["bash", str(self.tmp / "author_push.sh")], check=True)
        author = self.remote_head()
        self.agent_commits()
        result, outputs = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(outputs["pushed"], "false")
        self.assertEqual(self.remote_head(), author)
        self.assertEqual(self.read("labels"), "")
        self.assertIn("Skipped", self.read("comments"))

    def test_author_push_between_check_and_push_is_not_overwritten(self):
        (self.tmp / "author_pushes_after_read").write_text("")
        self.agent_commits()
        result, outputs = self.run_step()
        author = self.remote_head()
        self.assertEqual(result.returncode, 0, result.stderr)
        subject = git(self.work, "--git-dir", str(self.origin), "log", "-1", "--format=%s", author)
        self.assertEqual(subject, "author")
        self.assertEqual(outputs["pushed"], "false")
        self.assertEqual(self.read("labels"), "")

    def test_push_failure_on_unmoved_head_fails_the_job(self):
        self.agent_commits()
        git(self.work, "remote", "set-url", "origin", str(self.tmp / "missing.git"))
        result, outputs = self.run_step()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(outputs["pushed"], "false")
        self.assertEqual(self.read("labels"), "")


    def test_merged_or_closed_pr_gets_no_push_and_no_failure(self):
        self.assert_ends_cleanly_when_the_pr_is_over({"pushed": "false"})

    def install_failing_pre_push_hook(self):
        hooks = self.tmp / "hooks"
        hooks.mkdir()
        hook = hooks / "pre-push"
        hook.write_text("#!/bin/sh\necho hook ran >> \"%s/hook.ran\"\nexit 1\n" % self.tmp)
        hook.chmod(0o755)
        git(self.work, "config", "core.hooksPath", str(hooks))

    def test_push_publishes_the_validated_sha_without_running_hooks(self):
        # The hook ran in the agent container on this SHA. The runner has no Go.
        self.install_failing_pre_push_hook()
        fix = self.agent_commits()
        result, outputs = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(outputs["pushed_sha"], fix)
        self.assertEqual(self.remote_head(), fix)
        self.assertEqual(self.read("hook.ran"), "")

    def test_candidate_changed_after_validation_is_refused(self):
        validated = self.agent_commits()
        (self.work / "f").write_text("changed after the gate\n")
        git(self.work, "commit", "-qam", "Late edit")
        result, outputs = self.run_step(outcome="validated", validated=validated)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(outputs["pushed"], "false")
        self.assertEqual(self.remote_head(), self.tested)
        self.assertEqual(self.read("labels"), "")

    def test_validated_commit_that_does_not_build_on_the_tested_sha_is_refused(self):
        # The lease would match the remote head; the descendant check still refuses.
        git(self.work, "checkout", "-q", "--orphan", "other")
        (self.work / "f").write_text("unrelated\n")
        git(self.work, "add", "f")
        git(self.work, "commit", "-qm", "Unrelated history")
        other = git(self.work, "rev-parse", "HEAD")
        result, outputs = self.run_step(outcome="validated", validated=other)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(outputs["pushed"], "false")
        self.assertEqual(self.remote_head(), self.tested)

    def test_commit_without_a_validated_outcome_is_refused(self):
        self.agent_commits()
        for outcome in ("", "hook-failed"):
            with self.subTest(outcome=outcome):
                result, outputs = self.run_step(outcome=outcome, validated="")
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(outputs["pushed"], "false")
                self.assertEqual(self.remote_head(), self.tested)

    def test_no_candidate_outcome_with_a_moved_head_is_refused(self):
        self.agent_commits()
        result, outputs = self.run_step(outcome="no-candidate", validated="")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.remote_head(), self.tested)


class ImplementPushStepTest(PushStepHarness):
    """The implementation agent commits. The workflow pushes the validated commit, and an author's push wins."""

    script = step_script("- name: Push the implementation if the PR head has not moved")

    def run_step(self, outcome=None, validated=None):
        head = git(self.work, "rev-parse", "HEAD")
        if outcome is None:
            outcome = "no-candidate" if head == self.tested else "validated"
        if validated is None:
            validated = head if outcome == "validated" else ""
        out = self.tmp / "out"
        out.write_text("")
        env = dict(
            os.environ,
            PATH=f"{self.tmp}/bin:{os.environ['PATH']}",
            STUB_DIR=str(self.tmp), BRANCH=BRANCH, HEAD_REF=BRANCH, PR_NUMBER="7",
            START_SHA=self.tested, GH_TOKEN="x", PUSH_TOKEN="secret", RUNNER_TEMP=str(self.tmp),
            GITHUB_REPOSITORY="o/r", GITHUB_OUTPUT=str(out),
            GATE_OUTCOME=outcome, VALIDATED_SHA=validated,
        )
        result = subprocess.run(["bash", "-e", "-c", self.script], cwd=self.work, env=env,
                                capture_output=True, text=True, timeout=60)
        outputs = dict(line.split("=", 1) for line in out.read_text().splitlines())
        return result, outputs

    def test_no_agent_commit_pushes_nothing(self):
        # The stop step reads "nothing" and stops the loop with a label.
        result, outputs = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(outputs, {"outcome": "nothing"})
        self.assertEqual(self.remote_head(), self.tested)

    def test_validated_commit_on_unmoved_head_is_pushed(self):
        fix = self.agent_commits()
        result, outputs = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(outputs, {"outcome": "pushed", "pushed_sha": fix})
        self.assertEqual(self.remote_head(), fix)
        self.assertIn("gh api repos/o/r/pulls/7", self.read("gh.log"))

    def test_author_push_wins_before_and_during_the_push(self):
        for race in ("before", "during"):
            with self.subTest(race=race):
                self.setUp()
                if race == "before":
                    subprocess.run(["bash", str(self.tmp / "author_push.sh")], check=True)
                else:
                    (self.tmp / "author_pushes_after_read").write_text("")
                self.agent_commits()
                result, outputs = self.run_step()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(outputs, {"outcome": "head-moved"})
                subject = git(self.work, "--git-dir", str(self.origin), "log", "-1", "--format=%s",
                              self.remote_head())
                self.assertEqual(subject, "author")

    def test_merged_or_closed_pr_gets_no_push_and_no_failure(self):
        self.assert_ends_cleanly_when_the_pr_is_over({})
        report = WORKFLOW.split("- name: Post the implementation report", 1)[1].split("env:", 1)[0]
        self.assertEqual(report.strip(),
                         "if: always() && steps.head-check.outputs.proceed == 'true' && steps.push.outputs.open != 'false'")

    def test_missing_state_script_does_not_block_the_push(self):
        (self.tmp / "pr_open.sh").unlink()
        fix = self.agent_commits()
        self.assertEqual(self.run_step()[1], {"outcome": "pushed", "pushed_sha": fix})

    def test_unvalidated_or_changed_commits_are_refused(self):
        # A failed job has no outcome, and the stop step stops the loop.
        validated = self.agent_commits()
        for outcome, sha in (("", ""), ("hook-failed", ""), ("no-candidate", "")):
            with self.subTest(outcome=outcome):
                result, outputs = self.run_step(outcome=outcome, validated=sha)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(outputs, {})
                self.assertEqual(self.remote_head(), self.tested)
        (self.work / "f").write_text("changed after the gate\n")
        git(self.work, "commit", "-qam", "Late edit")
        result, outputs = self.run_step(outcome="validated", validated=validated)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.remote_head(), self.tested)

    def test_push_failure_on_unmoved_head_fails_the_job(self):
        self.agent_commits()
        git(self.work, "remote", "set-url", "origin", str(self.tmp / "missing.git"))
        result, outputs = self.run_step()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(outputs, {})


class FixJobOrderTest(unittest.TestCase):
    job = job_text("fix-test-failures", "ai-review")

    def test_attempt_label_is_added_only_after_push(self):
        before_push = self.job.split("- name: Push fix if PR head has not moved", 1)[0]
        self.assertNotIn("ai-fix-attempt", before_push)

    def test_agent_and_followups_depend_on_head_check_and_push(self):
        self.assertIn("persist-credentials: false", self.job)
        agent = self.job.split("- name: Run agent to fix test failures", 1)[1]
        self.assertIn("if: steps.head-check.outputs.proceed == 'true'", agent.split("uses:", 1)[0])
        trigger = self.job.split("- name: Trigger PR Tests and reviews after fix", 1)[1]
        self.assertIn("if: steps.push-fix.outputs.pushed == 'true'", trigger.split("run:", 1)[0])
        self.assertIn("id: test-followup", trigger.split("run:", 1)[0])
        self.assertIn("pr_open: ${{ steps.test-followup.outputs.open || steps.push-fix.outputs.open || "
                      "steps.pr-open.outputs.open }}", self.job)


MERGE_GH_STUB = """#!/usr/bin/env bash
case "$1 $2" in
  "pr view") echo "$FAKE_VIEW" ;;
  "pr merge") echo "$* token=$GH_TOKEN" >> "$STUB_DIR/merged" ;;
  "pr comment") echo "$*" >> "$STUB_DIR/comments" ;;
  "api --paginate")
    printf '{"created_at":"%s","body":"## 🚦 Merge Decision\\\\n\\\\n**Decision: %s**\\\\n\\\\n**Reviewed head:** `%s`"}\\n' \
      "$DECISION_AT" "$DECISION" "$REVIEWED_HEAD" ;;
  "api repos/"*/check-runs*) echo "$TESTS" ;;
  "api repos/"*/status) case "$*" in *"Agent Reviews"*) echo "$REVIEWS" ;; *) echo "" ;; esac ;;
  "api repos/"*) echo "$COMMIT_AT" ;;
esac
"""


class MergeAutomationPrTest(unittest.TestCase):
    """Automation fix PRs merge on GO under the same rules as owner PRs."""

    script = step_script("- name: Merge automation fix PR on GO")
    head = "a" * 40

    def run_step(self, head_ref="ai/issue-526", view=None, **overrides):
        pr_view = {
            "state": "OPEN", "isDraft": False, "headRefOid": self.head,
            "baseRefName": "main", "mergeStateStatus": "CLEAN",
        }
        if view is not None:
            pr_view.update(view)
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = Path(tmp) / "bin"
            bin_dir.mkdir()
            (bin_dir / "gh").write_text(MERGE_GH_STUB)
            (bin_dir / "sleep").write_text("#!/usr/bin/env bash\nexit 0\n")
            for name in ("gh", "sleep"):
                (bin_dir / name).chmod(0o755)
            env = dict(
                os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", STUB_DIR=tmp,
                GH_TOKEN="actions-token", MERGE_TOKEN="owner-pat", PR_NUMBER="528",
                HEAD_REF=head_ref, BRANCH_PREFIX="ai/issue-", DEFAULT_BRANCH="main", REPO="o/r",
                GITHUB_SERVER_URL="https://github.com", GITHUB_RUN_ID="1",
                FAKE_VIEW=json.dumps(pr_view),
                DECISION="🟢 GO", DECISION_AT="2026-12-12T18:54:05Z",
                REVIEWED_HEAD=self.head, TESTS="success", REVIEWS="success",
            )
            env.update(overrides)
            result = subprocess.run(["bash", "-e", "-c", self.script], env=env,
                                    capture_output=True, text=True, timeout=60)
            merged = Path(tmp, "merged")
            return result, merged.read_text() if merged.exists() else ""

    def test_go_for_exact_head_with_green_checks_squash_merges_as_owner(self):
        result, merged = self.run_step()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("--squash", merged)
        self.assertIn(f"--match-head-commit {self.head}", merged)
        self.assertIn("token=owner-pat", merged)

    def test_rules_that_block_the_merge(self):
        cases = {
            "not an automation branch": {"head_ref": "fix-docker-copy"},
            "prefix without a number": {"head_ref": "ai/issue-526-extra"},
            "no-go": {"DECISION": "🔴 NO-GO"},
            "go for another head": {"REVIEWED_HEAD": "b" * 40},
            "tests not passed": {"TESTS": "failure"},
            "reviews status missing": {"REVIEWS": ""},
            "merge state blocked": {"view": {"mergeStateStatus": "BLOCKED"}},
            "draft": {"view": {"isDraft": True}},
            "already merged": {"view": {"state": "MERGED", "mergeStateStatus": "UNKNOWN"}},
        }
        for name, overrides in cases.items():
            with self.subTest(name):
                result, merged = self.run_step(**overrides)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(merged, "")

    def test_only_a_pr_into_the_default_branch_merges(self):
        for base, default, merges in (
            ("main", "main", True),
            ("trunk", "trunk", True),
            ("release|stable", "release|stable", True),
            ("ai/issue-525", "main", False),
            ("main", "trunk", False),
            ("main", "", False),
            ("main|x", "main", False),
        ):
            with self.subTest(base=base, default=default):
                result, merged = self.run_step(view={"baseRefName": base}, DEFAULT_BRANCH=default)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(bool(merged), merges, result.stdout)
        result, _ = self.run_step(view={"baseRefName": "ai/issue-525"})
        self.assertIn("Not merging: PR targets ai/issue-525, not the default branch main", result.stdout)

    def test_base_is_read_at_merge_time_and_default_branch_comes_from_the_repository(self):
        step = WORKFLOW.split("- name: Merge automation fix PR on GO", 1)[1]
        self.assertIn("--json state,isDraft,headRefOid,baseRefName,mergeStateStatus", step)
        self.assertIn("BASE_REF=$(jq -r '.baseRefName' <<< \"$PR_STATE\")", step)
        self.assertIn("DEFAULT_BRANCH: ${{ github.event.repository.default_branch }}", step.split("run: |", 1)[0])

    def test_post_go_backdated_commit_cannot_inherit_stale_decision(self):
        # Commit timestamps are author-controlled. Even if a new head claims an
        # older timestamp, the GO names the previous SHA and cannot merge it.
        new_head = "b" * 40
        result, merged = self.run_step(
            view={"headRefOid": new_head},
            REVIEWED_HEAD=self.head,
            COMMIT_AT="2000-01-01T00:00:00Z",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(merged, "")

    def test_step_runs_only_when_the_caller_asks_and_for_same_repo_issue_branches(self):
        step = WORKFLOW.split("- name: Merge automation fix PR on GO", 1)[1].split("run: |", 1)[0]
        self.assertIn("inputs.merge_issue_prs_on_go &&", step)
        self.assertIn("needs.get-context.outputs.head_repo == github.repository", step)
        self.assertIn("startsWith(needs.get-context.outputs.head_ref, inputs.issue_branch_prefix)", step)
        permissions = WORKFLOW.split("  all-reviews-passed:\n", 1)[1].split("    steps:\n", 1)[0]
        self.assertIn("checks: read", permissions)


if __name__ == "__main__":
    unittest.main()
