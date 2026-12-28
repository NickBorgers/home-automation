"""Tests for the design step of issue resolution: the size gate and the independent review of the note."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent
PROMPTS = ROOT / ".github/ci/prompts"
SCRIPT = ".github/scripts/review_design_note.sh"

# Records its model, prompt and token, and tries to change the checkout it runs in.
FAKE_CLI = """#!/usr/bin/env bash
tool="$(basename "$0")"
[[ " $FAIL " != *" $tool "* ]] || exit 1
while [ $# -gt 1 ]; do [ "$1" != --model ] || echo "$tool $2" >> "$STUB/models"; shift; done
printf '%s' "$1" > "$STUB/prompt"
echo "token=${GH_TOKEN:-none}" > "$STUB/token"
echo changed > file
if [ "$tool" = claude ]; then echo "finding from claude"; exit; fi
echo '{"type":"item.completed","item":{"type":"agent_message","text":"thinking"}}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"finding from codex"}}'
"""


class ReviewScriptTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        self.work = self.tmp / "work"
        for path in (self.work, self.tmp / "home/.local/bin"):
            path.mkdir(parents=True)
        # run-ai.sh puts ~/.local/bin first in PATH.
        for tool in ("claude", "codex"):
            cli = self.tmp / "home/.local/bin" / tool
            cli.write_text(FAKE_CLI)
            cli.chmod(0o755)
        (self.work / "file").write_text("original\n")
        (self.tmp / "note").write_text("THE NOTE\n")
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.hooksPath=/dev/null"]
        for args in (["init", "-q"], ["add", "."], ["commit", "-qm", "x"]):
            subprocess.run([*git, *args], cwd=self.work, check=True)

    def run_review(self, tool="claude", model="other-model", fail=""):
        env = dict(os.environ, HOME=str(self.tmp / "home"), STUB=str(self.tmp), FAIL=fail, GH_TOKEN="secret",
                   AI_API_KEY="k", AI_TOOL="codex", CODEX_MODEL="own-model", ISSUE_NUMBER="7", ISSUE_TITLE="t",
                   ISSUE_BODY="THE ISSUE", ISSUE_COMMENTS="", DESIGN_REVIEW_TOOL=tool, DESIGN_REVIEW_MODEL=model)
        return subprocess.run(["bash", str(ROOT / SCRIPT), str(self.tmp / "note")], cwd=self.work, env=env,
                              capture_output=True, text=True, timeout=60)

    def models(self):
        return (self.tmp / "models").read_text().splitlines()

    def test_other_model_reviews_the_note_without_touching_the_checkout(self):
        result = self.run_review()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith("Reviewer: claude other-model (not the implementer's model)"))
        self.assertIn("finding from claude", result.stdout)
        self.assertEqual(self.models(), ["claude other-model"])
        prompt = (self.tmp / "prompt").read_text()
        self.assertIn("THE NOTE", prompt)
        self.assertIn("THE ISSUE", prompt)
        self.assertEqual((self.tmp / "token").read_text(), "token=none\n")
        self.assertEqual((self.work / "file").read_text(), "original\n")
        trees = subprocess.run(["git", "worktree", "list"], cwd=self.work, capture_output=True, text=True).stdout
        self.assertEqual(len(trees.splitlines()), 1)

    def test_second_model_of_the_same_tool_can_review(self):
        result = self.run_review(tool="codex")
        self.assertTrue(result.stdout.startswith("Reviewer: codex other-model (not the implementer's model)"))
        self.assertIn("finding from codex", result.stdout)
        self.assertNotIn("thinking", result.stdout)
        self.assertEqual(self.models(), ["codex other-model"])

    def test_failed_or_missing_reviewer_falls_back_to_a_fresh_run_and_says_so(self):
        for args in ({"fail": "claude"}, {"tool": "", "model": ""}, {"tool": "codex", "model": "own-model"}):
            with self.subTest(args):
                (self.tmp / "models").unlink(missing_ok=True)
                result = self.run_review(**args)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertTrue(result.stdout.startswith(
                    "Reviewer: codex own-model (the implementer's model, fresh context)"), result.stdout)
                self.assertEqual(self.models(), ["codex own-model"])

    def test_no_answer_is_an_error(self):
        result = self.run_review(fail="claude codex")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout, "")


class WiringTest(unittest.TestCase):
    def test_issue_job_names_a_reviewer_that_is_not_the_implementer(self):
        jobs = yaml.safe_load((ROOT / ".github/workflows/agent-assistant.yml").read_text())["jobs"]
        steps = {step["name"]: step for step in jobs["resolve-issue"]["steps"]}
        env = dict(line.split("=", 1) for line in steps["Resolve issue"]["with"]["env"].splitlines()
                   if "=" in line and not line.startswith("#"))
        self.assertIn(env["DESIGN_REVIEW_TOOL"], ("claude", "codex"))
        self.assertTrue(env["DESIGN_REVIEW_MODEL"])
        self.assertNotEqual((env["DESIGN_REVIEW_TOOL"], env["DESIGN_REVIEW_MODEL"]),
                            (env["AI_TOOL"], env["CODEX_MODEL"]))
        # The files that the script and the prompt use are in the pipeline checkout.
        checkout = steps["Checkout pipeline files"]["with"]
        self.assertEqual(checkout["path"], ".git/ci-pipeline")
        for path in (".devcontainer", ".github/ci/prompts", ".github/scripts"):
            self.assertIn(path, checkout["sparse-checkout"].split())

    def test_issue_prompt_carries_the_gate_before_the_implementation_rules(self):
        prompt = (PROMPTS / "resolve-issue.md").read_text()
        gate = prompt.split("DESIGN STEP (before you write code):", 1)[1].split("SCENARIO TESTS FIRST", 1)[0]
        for text in ("more than one plugin", "state variable", "commands a device", "external signal", "300 lines",
                     "Design step: skipped (small change)", "Never run it a third time",
                     f".git/ci-pipeline/{SCRIPT}"):
            with self.subTest(text):
                self.assertIn(text, gate)
        self.assertIn("\n## Design\n", prompt.split("PR CREATION:", 1)[1])

    def test_issue_prompt_rechecks_signals_before_rereview_and_implementation(self):
        prompt = (PROMPTS / "resolve-issue.md").read_text()
        revisions = prompt.split("\nd. Check each finding.", 1)[1].split("\ne. Put the final note", 1)[0]
        self.assertRegex(revisions, r"Reapply step b to the\s+revised note before any second review")
        self.assertRegex(revisions, r"reapply step b to the final\s+design before writing any code")

    def test_design_reviewer_reads_the_note_and_the_one_list_of_criteria(self):
        prompt = (PROMPTS / "review-design.md").read_text()
        self.assertIn("under `## Design`", prompt)
        self.assertIn(".git/ci-pipeline/.github/ci/prompts/resolve-issue.md", prompt)


if __name__ == "__main__":
    unittest.main()
