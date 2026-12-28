"""Tests for the pre-review of a large change: the script, the subagent and the issue workflow."""

import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent
SCRIPT = ROOT / ".github/scripts/pre_review.sh"
WORKFLOW = ROOT / ".github/workflows/agent-assistant.yml"
PROMPTS = ROOT / ".github/ci/prompts"

# Records its arguments and token, and tries to change the checkout it runs in.
FAKE_CLI = """#!/usr/bin/env bash
tool="$(basename "$0")"
echo "$tool" >> "$STUB/calls"
printf '%s\\n' "$@" > "$STUB/args.$tool"
echo "token=${GH_TOKEN:-none}" > "$STUB/token"
[[ " $FAIL " != *" $tool "* ]] || exit 1
[[ " $HANG " != *" $tool "* ]] || exec sleep 60
echo changed > base.go
if [ "$tool" = claude ]; then printf '1. a.go:1 finding from claude\\n%s\\n' "$LAST"; exit; fi
echo '{"type":"item.completed","item":{"type":"agent_message","text":"thinking"}}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"finding from codex\\nFINDINGS: 0"}}'
"""


class PreReviewScriptTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        self.work = self.tmp / "work"
        self.bin = self.tmp / "home/.local/bin"
        for path in (self.work, self.bin):
            path.mkdir(parents=True)
        for tool in ("claude", "codex"):
            (self.bin / tool).write_text(FAKE_CLI)
            (self.bin / tool).chmod(0o755)
        self.git("init", "-q", "-b", "main")
        self.commit({"base.go": "original\n", ".github/ci/repo-rules.md": "THE RULES\n",
                     ".github/ci/critical-paths.txt": "x/internal/plugins/alarm/\n"})
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("checkout", "-qb", "feat/x")

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c",
                               "core.hooksPath=/dev/null", *args], cwd=self.work, check=True, capture_output=True,
                              text=True).stdout

    def commit(self, files):
        for name, text in files.items():
            path = self.work / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
        self.git("add", ".")
        self.git("commit", "-qm", "x")

    def large(self):
        self.commit({"x/internal/state/a.go": "package state\n"})

    def run_script(self, *args, fail="", hang="", last="FINDINGS: 1", **extra):
        env = {k: v for k, v in os.environ.items()
               if not k.startswith(("AI_", "CLAUDE", "CODEX", "DESIGN_REVIEW", "ISSUE_", "PRE_REVIEW"))}
        env.update(HOME=str(self.tmp / "home"), PATH=f"{self.bin}:{os.environ['PATH']}", STUB=str(self.tmp),
                   FAIL=fail, HANG=hang, LAST=last, GH_TOKEN="secret", **extra)
        return subprocess.run(["bash", str(SCRIPT), *args], cwd=self.work, env=env, capture_output=True, text=True,
                              timeout=60)

    def run_ci(self, **extra):
        return self.run_script(**{**dict(
            AI_API_KEY="k", AI_TOOL="codex", CODEX_MODEL="own-model", DESIGN_REVIEW_TOOL="claude",
            DESIGN_REVIEW_MODEL="other-model", ISSUE_NUMBER="7", ISSUE_TITLE="t", ISSUE_BODY="THE ISSUE"), **extra})

    def calls(self):
        path = self.tmp / "calls"
        return path.read_text().split() if path.exists() else []

    def record(self):
        return (self.work / ".git/pre-review/feat_x").read_text()

    def test_small_and_config_only_changes_skip_the_reviewer(self):
        for files, tier in (({"docs/a.md": "x\n"}, "small"),
                            ({"configs/a.yaml": "x: 1\n" * 100}, "config-only")):
            with self.subTest(tier):
                self.git("checkout", "-q", "-B", "feat/x", "origin/main")
                self.commit(files)
                result = self.run_script()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertTrue(result.stdout.startswith(f"Pre-review: skipped ({tier}: "), result.stdout)
                self.assertEqual(self.record(), result.stdout)
                self.assertEqual(self.calls(), [])

    def test_gate_uses_the_ci_classifier_with_critical_paths_and_merges(self):
        self.commit({"x/internal/plugins/tv/a.go": "package tv\n"})
        self.assertIn("tier=small", self.run_script("--tier").stdout)
        self.commit({"x/internal/plugins/alarm/a.go": "package alarm\n"})
        self.assertIn("critical path", self.run_script("--tier").stdout)

        self.git("checkout", "-qb", "side", "origin/main")
        self.commit({"docs/a.md": "x\n"})
        self.git("checkout", "-q", "-B", "feat/x", "origin/main")
        self.commit({"docs/b.md": "x\n"})
        self.git("merge", "-q", "--no-ff", "-m", "m", "side")
        self.assertIn("tier=full\nreason=a merge commit", self.run_script("--tier").stdout)
        self.assertEqual(self.calls(), [])

    def test_gate_ignores_a_personal_diff_format(self):
        self.commit({"docs/a.md": "x\n"})
        for key, value in (("diff.noprefix", "true"), ("color.diff", "always"), ("diff.external", "false")):
            self.git("config", key, value)
        self.assertIn("tier=small", self.run_script("--tier").stdout)

    def test_other_model_reviews_with_the_bar_the_rules_and_the_issue(self):
        self.large()
        result = self.run_ci()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertRegex(result.stdout, r"^Pre-review: 1 findings by claude other-model "
                                        r"\(not the implementer's model\) at [0-9a-f]+\n\n1\. a\.go:1 finding")
        self.assertEqual(self.record(), result.stdout)
        self.assertEqual(self.calls(), ["claude"])
        prompt = (self.tmp / "args.claude").read_text()
        for text in ("THE ISSUE", "THE RULES", "=== BLOCKING BAR", "git diff origin/main...HEAD", "other-model"):
            self.assertIn(text, prompt)
        self.assertNotRegex(prompt, r"(?m)^@include|\$\{(BASE|REQUEST)\}")
        self.assertEqual((self.tmp / "token").read_text(), "token=none\n")
        self.assertEqual((self.work / "base.go").read_text(), "original\n")
        self.assertEqual(len(self.git("worktree", "list").splitlines()), 1)

    def test_second_run_on_the_branch_repeats_the_first_answer(self):
        self.large()
        first = self.run_ci()
        self.commit({"x/internal/state/a.go": "package state // fixed\n"})
        second = self.run_ci()
        self.assertEqual(second.stdout, first.stdout)
        self.assertIn("already had its one pre-review", second.stderr)
        self.assertEqual(self.calls(), ["claude"])

    def test_failed_reviewer_falls_back_to_a_fresh_run_of_the_implementer(self):
        self.large()
        for case in ({"fail": "claude"}, {"last": "I stopped early"}):
            with self.subTest(case):
                (self.work / ".git/pre-review/feat_x").unlink(missing_ok=True)
                result = self.run_ci(**case)
                self.assertRegex(result.stdout, r"^Pre-review: 0 findings by codex own-model "
                                                r"\(the implementer's model, fresh context\)")
                self.assertNotIn("thinking", result.stdout)

    def test_fails_open_when_no_reviewer_answers(self):
        self.large()
        result = self.run_ci(fail="claude codex")
        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stdout,
                         "Pre-review: did not run (claude other-model failed; codex own-model failed)\n")
        self.assertEqual(self.record(), result.stdout)

    def test_timeout_covers_all_attempts_and_fails_open(self):
        self.large()
        result = self.run_ci(hang="claude codex", PRE_REVIEW_SECONDS="1")
        self.assertEqual(result.returncode, 0)
        self.assertIn("did not run (claude other-model timed out; no time left for codex own-model)", result.stdout)

    def test_missing_base_fails_open(self):
        self.large()
        result = self.run_script(PRE_REVIEW_BASE="origin/gone")
        self.assertEqual(result.returncode, 0)
        self.assertIn("did not run (no common commit with the base branch origin/gone)", result.stdout)

    def test_without_a_key_the_local_login_reviews_with_read_only_tools(self):
        self.large()
        (self.tmp / "request").write_text("THE REQUEST TEXT\n")
        result = self.run_script("--request", str(self.tmp / "request"))
        self.assertIn("by claude (local login, fresh context)", result.stdout)
        args = (self.tmp / "args.claude").read_text()
        self.assertIn("THE REQUEST TEXT", args)
        self.assertIn("--allowedTools", args)
        self.assertNotIn("dangerously", args)

        (self.work / ".git/pre-review/feat_x").unlink()
        self.assertIn("by codex", self.run_script(fail="claude").stdout)
        args = (self.tmp / "args.codex").read_text()
        self.assertIn("--sandbox\nread-only", args)
        self.assertNotIn("dangerously", args)

    def test_uncommitted_or_missing_changes_are_wrong_use(self):
        result = self.run_script()
        self.assertEqual(result.returncode, 2)
        self.assertIn("no committed change", result.stderr)
        (self.work / "base.go").write_text("edited\n")
        result = self.run_script()
        self.assertEqual(result.returncode, 2)
        self.assertIn("commit your changes first", result.stderr)


class WiringTest(unittest.TestCase):
    def test_subagent_is_read_only_and_points_at_the_shared_prompt(self):
        _, front, body = (ROOT / ".claude/agents/pre-pr-review.md").read_text().split("---\n", 2)
        meta = yaml.safe_load(front)
        self.assertEqual(meta["name"], "pre-pr-review")
        self.assertTrue(meta["description"])
        self.assertEqual({t.strip() for t in meta["tools"].split(",")}, {"Read", "Grep", "Glob", "Bash"})
        paths = re.findall(r"`(\.github/[\w./-]+)`", body)
        self.assertIn(".github/ci/prompts/pre-review.md", paths)
        self.assertIn(".github/ci/prompts/_blocking-bar.md", paths)
        for path in paths:
            self.assertTrue((ROOT / path).is_file(), path)

    def test_agents_md_and_the_doc_point_at_things_that_exist(self):
        agents = (ROOT / "AGENTS.md").read_text()
        section = agents.split("### Pre-Review of Large Changes", 1)[1].split("\n## ", 1)[0]
        self.assertIn("`pre-pr-review` subagent", section)
        for path in re.findall(r"\]\(\./(docs/agents/[\w.-]+)\)", agents):
            self.assertTrue((ROOT / path).is_file(), path)
        makefile = (ROOT / "Makefile").read_text()
        doc = (ROOT / "docs/agents/PRE_REVIEW.md").read_text()
        for target in set(re.findall(r"`make (pre-review[\w-]*)", section + doc)):
            self.assertIn(f"\n{target}: ##", makefile)
        self.assertLess(len(agents.encode()), 32768)

    def test_prompt_reviews_only_and_uses_the_shared_bar(self):
        prompt = (PROMPTS / "pre-review.md").read_text()
        self.assertIn("\n@include _blocking-bar.md\n", prompt)
        self.assertIn("Do not edit files, commit, push or post to GitHub", prompt)
        self.assertEqual(set(re.findall(r"\$\{(\w+)\}", prompt)), {"BASE", "REQUEST"})

    def test_issue_prompt_runs_the_script_before_the_pr_and_records_it(self):
        prompt = (PROMPTS / "resolve-issue.md").read_text()
        step, create = prompt.split("PR CREATION:", 1)
        self.assertIn("bash .git/ci-pipeline/.github/scripts/pre_review.sh", step)
        self.assertIn("Do not run the script again", step)
        self.assertIn("\n## Pre-review\n", create)

    def steps(self):
        return {s["name"]: s for s in yaml.safe_load(WORKFLOW.read_text())["jobs"]["resolve-issue"]["steps"]}

    def test_issue_job_starts_without_an_old_record(self):
        self.assertIn("rm -rf .git/pre-review", self.steps()["Resolve issue"]["with"]["pre_script"])

    def test_issue_job_warns_when_the_pr_does_not_carry_the_result(self):
        step = self.steps()["Check the pre-review record"]
        self.assertTrue(step["continue-on-error"])
        line = "Pre-review: skipped (small: 1 line)"
        for body, record, expected in (
                (f"x\r\n{line}\r\n", line, f"PR #5: {line}"), ("x", line, "does not quote the result"),
                ("x", None, "did not run pre_review.sh"), (None, line, "opened no PR")):
            with self.subTest(expected), tempfile.TemporaryDirectory() as tmp:
                gh = Path(tmp, "gh")
                gh.write_text("#!/bin/sh\nprintf '%s' \"$PR_TEXT\"\n")
                gh.chmod(0o755)
                if record:
                    Path(tmp, ".git/pre-review").mkdir(parents=True)
                    Path(tmp, ".git/pre-review/ai_issue-5").write_text(record + "\n\nmore\n")
                env = dict(os.environ, PATH=f"{tmp}:{os.environ['PATH']}", REPO="o/r", BRANCH="ai/issue-5",
                           PR_TEXT="" if body is None else f"PR #5\n{body}")
                result = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=tmp, env=env, capture_output=True,
                                        text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(expected, result.stdout)
                self.assertEqual("::warning" in result.stdout, "PR #5: Pre" not in expected and body is not None)


if __name__ == "__main__":
    unittest.main()
