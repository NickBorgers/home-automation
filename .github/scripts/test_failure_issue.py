"""Tests for failure_issue.py and its wiring in ai-diagnose-workflow-failure.yml.

Run: make test-ai-pipeline
"""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import failure_issue  # noqa: E402

ROOT = Path(__file__).resolve().parent.parent.parent
SCRIPT = ROOT / ".github/scripts/failure_issue.py"
IMAGE_BUILD = "Build and Push Docker Image"
# FAKE_GH=fail breaks every call. Each answer comes from an environment variable.
GH = """#!/usr/bin/env bash
echo "$*" >> "$STUB/calls"
[ "$FAKE_GH" != fail ] || exit 1
case "$1 $2" in
  "issue list") echo "$FAKE_ISSUES" ;;
  "pr list") echo "$FAKE_PRS" ;;
  "issue create") cat > "$STUB/body"; echo "$GH_TOKEN" > "$STUB/token" ;;
  *) exit 9 ;;
esac
"""


def load(name):
    return yaml.load((ROOT / ".github/workflows" / name).read_text(), Loader=yaml.BaseLoader)


WORKFLOW = load("ai-diagnose-workflow-failure.yml")


def verdict(category="TEST_FAILURE", **fields):
    return {"category": category, "summary": "TestX fails", "analysis": "Why.", "suggested_fix": "How.", **fields}


class ActionTest(unittest.TestCase):
    def test_action_for_each_category_and_owner(self):
        cases = [
            ("ACTIONS_FAILURE", IMAGE_BUILD, "", "track"),
            ("ACTIONS_FAILURE", "PR Tests", "a job", "track"),
            ("TEST_FAILURE", IMAGE_BUILD, "", "start"),
            ("CONFIG_FAILURE", "PR Tests", "", "start"),
            ("TEST_FAILURE", "PR Tests", "a job", "none"),
            ("CONFIG_FAILURE", "PR Tests", "a job", "none"),
            ("INFRASTRUCTURE_FAILURE", IMAGE_BUILD, "", "none"),
            # The loop guard. An unknown workflow counts as an AI workflow.
            ("TEST_FAILURE", "AI Assistant", "", "track"),
            ("CONFIG_FAILURE", "AI Code Review", "", "track"),
            ("TEST_FAILURE", "AI Diagnose Workflow Failure", "", "track"),
            ("TEST_FAILURE", "", "", "track"),
        ]
        for category, workflow, owner, action in cases:
            with self.subTest(category=category, workflow=workflow, owner=owner):
                self.assertEqual(failure_issue.action_for(category, workflow, owner), action)


class ScriptTest(unittest.TestCase):
    """Runs the real step scripts and failure_issue.py with a fake gh."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        (self.tmp / "gh").write_text(GH)
        (self.tmp / "gh").chmod(0o755)
        (self.tmp / "output").touch()
        # No waiting between the attempts.
        self.script = self.tmp / "failure_issue.py"
        self.script.write_text(SCRIPT.read_text().replace("RETRY_SECONDS = 5", "RETRY_SECONDS = 0"))

    def run_step(self, job, name, **env):
        (step,) = [s for s in WORKFLOW["jobs"][job]["steps"] if s.get("name") == name]
        script = step["run"].replace(".github/scripts/failure_issue.py", str(self.script))
        base = dict(os.environ, PATH=f"{self.tmp}:{os.environ['PATH']}", STUB=str(self.tmp), FAKE_GH="ok",
                    FAKE_ISSUES="[]", FAKE_PRS="[]", GITHUB_REPOSITORY="o/r", HEAD_REPO="o/r", HEAD_BRANCH="main",
                    WORKFLOW_NAME=IMAGE_BUILD, CONCLUSION="failure", TEST_FAILURE_OWNER="", RUN_ID="42",
                    RUN_URL="https://example.invalid/42", RUN_EVENT="push", HEAD_SHA="abc", GH_TOKEN="t",
                    RUNNER_TEMP=str(self.tmp), GITHUB_OUTPUT=str(self.tmp / "output"))
        return subprocess.run(["bash", "-e", "-c", script], cwd=self.tmp, capture_output=True, text=True,
                              env={**base, **env})

    def outputs(self):
        return dict(line.split("=", 1) for line in (self.tmp / "output").read_text().splitlines())

    def calls(self):
        path = self.tmp / "calls"
        return path.read_text() if path.exists() else ""

    def triage(self, **env):
        return self.run_step("check-failure", "Check if diagnosis is needed", **env)

    def test_run_on_main_has_no_owner(self):
        self.assertEqual(self.triage().returncode, 0)
        self.assertEqual(self.outputs(), {"should_diagnose": "true", "test_failure_owner": ""})

    def test_owner_of_a_pr_tests_run(self):
        own, fork = '{"number": 7, "isCrossRepository": false}', '{"number": 8, "isCrossRepository": true}'
        cases = [
            ("o/r", f"[{fork}, {own}]", "the fix-test-failures job, on PR #7"),
            ("o/r", f"[{fork}]", ""),
            ("o/r", "[]", ""),
            ("x/r", "[]", "the author of the fork"),
            ("", "[]", "the author of the fork"),
        ]
        for head_repo, prs, owner in cases:
            with self.subTest(head_repo=head_repo, prs=prs):
                (self.tmp / "output").write_text("")
                self.triage(WORKFLOW_NAME="PR Tests", HEAD_BRANCH="feat", HEAD_REPO=head_repo, FAKE_PRS=prs)
                self.assertEqual(self.outputs()["test_failure_owner"], owner)

    def test_only_an_open_issue_for_the_same_run_stops_the_diagnosis(self):
        cases = [
            (f"Workflow Failure: {IMAGE_BUILD} run #42 - x", IMAGE_BUILD, "false"),
            ("Workflow Failure: AI Code Review (some-branch) run #42 - x", "AI Code Review", "false"),
            (f"Workflow Failure: {IMAGE_BUILD} run #420 - x", IMAGE_BUILD, "true"),
            (f"Workflow Failure: {IMAGE_BUILD} run #1 - retry run #42 - x", IMAGE_BUILD, "true"),
            ("Workflow Failure: PR Tests run #42 - x", IMAGE_BUILD, "true"),
            (f"Improve {IMAGE_BUILD}", IMAGE_BUILD, "true"),
        ]
        for title, workflow, expected in cases:
            with self.subTest(title=title):
                (self.tmp / "output").write_text("")
                self.triage(WORKFLOW_NAME=workflow, FAKE_ISSUES=json.dumps([{"number": 3, "title": title}]))
                self.assertEqual(self.outputs()["should_diagnose"], expected)
        self.assertNotIn("--search", self.calls())

    def test_failed_lookup_stops_the_run(self):
        self.assertNotEqual(self.triage(FAKE_GH="fail").returncode, 0)
        self.assertEqual(self.outputs(), {})
        self.assertEqual(len(self.calls().splitlines()), 3)

    def test_the_diagnosis_workflow_is_never_diagnosed(self):
        self.triage(WORKFLOW_NAME="AI Diagnose Workflow Failure")
        self.assertEqual(self.outputs(), {"should_diagnose": "false"})

    def read_verdict(self, text, **env):
        (self.tmp / "diagnosis-verdict.json").write_text(text)
        return self.run_step("diagnose-failure", "Read the verdict", **env)

    def test_verdict_that_files_passes_its_text_on(self):
        self.assertEqual(self.read_verdict(json.dumps(verdict(analysis="a\naction=none"))).returncode, 0)
        self.assertEqual(self.outputs()["action"], "start")
        self.assertEqual(json.loads(self.outputs()["verdict"])["analysis"], "a\naction=none")

    def test_verdict_that_files_nothing_passes_no_text_on(self):
        self.read_verdict(json.dumps(verdict()), TEST_FAILURE_OWNER="a job", WORKFLOW_NAME="PR Tests")
        self.assertEqual(self.outputs(), {"action": "none"})

    def test_broken_verdict_files_nothing(self):
        for text in ("", "not json", "[]", "{}", json.dumps(verdict("OTHER")), json.dumps(verdict(summary=" ")),
                     json.dumps(verdict(analysis=["x"]))):
            with self.subTest(text=text):
                self.assertNotEqual(self.read_verdict(text).returncode, 0)
                self.assertNotIn("verdict", self.outputs())
                (self.tmp / "output").write_text("")
        (self.tmp / "diagnosis-verdict.json").unlink()
        self.assertNotEqual(self.run_step("diagnose-failure", "Read the verdict").returncode, 0)

    def file(self, action, data, **env):
        name = {"track": "File a tracking issue", "start": "File an issue that starts the issue agent"}[action]
        return self.run_step("file-issue", name, EXPECTED_ACTION=action, VERDICT=json.dumps(data), **env)

    def test_filed_issue_is_found_by_the_next_duplicate_check(self):
        self.assertEqual(self.file("start", verdict(summary="TestX\nfails")).returncode, 0)
        create = self.calls().splitlines()[-1]
        title = f"Workflow Failure: {IMAGE_BUILD} run #42 - TestX fails"
        self.assertIn(f"--title {title} --label bug,github-actions", create)
        self.assertTrue(title.startswith(failure_issue.title_prefix(IMAGE_BUILD)))
        self.assertIn(failure_issue.FAILURE_LABEL, failure_issue.LABELS.split(","))
        self.assertIn("https://example.invalid/42", (self.tmp / "body").read_text())

    def test_step_refuses_a_verdict_that_belongs_to_the_other_token(self):
        for action, data, workflow in (("start", verdict("ACTIONS_FAILURE"), IMAGE_BUILD),
                                       ("start", verdict(), "AI Assistant"),
                                       ("track", verdict(), IMAGE_BUILD)):
            with self.subTest(action=action, workflow=workflow):
                self.assertNotEqual(self.file(action, data, WORKFLOW_NAME=workflow).returncode, 0)
        self.assertNotIn("issue create", self.calls())

    def test_other_runs_only_block_filing_for_the_same_test_or_config_category(self):
        cases = [
            ("TEST_FAILURE", "ACTIONS_FAILURE", True),
            ("ACTIONS_FAILURE", "TEST_FAILURE", True),
            ("ACTIONS_FAILURE", "ACTIONS_FAILURE", True),
            ("TEST_FAILURE", "TEST_FAILURE", False),
            ("CONFIG_FAILURE", "CONFIG_FAILURE", False),
            ("TEST_FAILURE", "CONFIG_FAILURE", True),
        ]
        for first_category, next_category, creates in cases:
            with self.subTest(first=first_category, next=next_category):
                (self.tmp / "output").write_text("")
                first_action = "track" if first_category == "ACTIONS_FAILURE" else "start"
                self.assertEqual(self.file(first_action, verdict(first_category)).returncode, 0)
                issue = {"number": 3, "title": f"Workflow Failure: {IMAGE_BUILD} run #42 - TestX fails",
                         "body": (self.tmp / "body").read_text()}
                issues = json.dumps([issue])
                self.assertEqual(self.triage(RUN_ID="43", FAKE_ISSUES=issues).returncode, 0)
                self.assertEqual(self.outputs()["should_diagnose"], "true")
                self.assertEqual(self.read_verdict(json.dumps(verdict(next_category))).returncode, 0)
                action = "track" if next_category == "ACTIONS_FAILURE" else "start"
                self.assertEqual(self.outputs()["action"], action)
                create_count = self.calls().count("issue create")
                data = json.loads(self.outputs()["verdict"])
                self.assertEqual(self.file(action, data, RUN_ID="43", FAKE_ISSUES=issues).returncode, 0)
                self.assertEqual(self.calls().count("issue create"), create_count + creates)

    def test_issue_opened_for_the_same_run_during_diagnosis_stops_filing(self):
        issues = json.dumps([{"number": 3, "title": f"Workflow Failure: {IMAGE_BUILD} run #42 - x"}])
        for action, category in (("start", "TEST_FAILURE"), ("start", "CONFIG_FAILURE"),
                                 ("track", "ACTIONS_FAILURE")):
            with self.subTest(category=category):
                self.assertEqual(self.file(action, verdict(category), FAKE_ISSUES=issues).returncode, 0)
        self.assertNotIn("issue create", self.calls())


class WiringTest(unittest.TestCase):
    def test_triage_uses_the_failed_run_id(self):
        (step,) = [s for s in WORKFLOW["jobs"]["check-failure"]["steps"] if s.get("id") == "check"]
        self.assertEqual(step["env"].get("RUN_ID"), "${{ github.event.workflow_run.id }}")

    def test_only_the_starting_step_gets_the_personal_token(self):
        found = [(job, step["name"], step["env"]["EXPECTED_ACTION"], step["if"])
                 for job, body in WORKFLOW["jobs"].items() for step in body["steps"]
                 if "WORKFLOW_PAT" in json.dumps(step)]
        self.assertEqual(found, [("file-issue", "File an issue that starts the issue agent", "start",
                                  "needs.diagnose-failure.outputs.action == 'start'")])
        self.assertNotIn("WORKFLOW_PAT", json.dumps(WORKFLOW["jobs"]["file-issue"].get("env")))

    def test_the_agent_job_cannot_write(self):
        self.assertNotIn("write", WORKFLOW["jobs"]["diagnose-failure"]["permissions"].values())

    def test_an_issue_starts_the_agent_through_one_event_only(self):
        triggers = load("ai-assistant.yml")["on"]
        self.assertIn("opened", triggers["issues"]["types"])
        # Creating an issue with labels also fires `labeled`. That must not be a second start.
        self.assertNotIn("labeled", triggers["issues"]["types"])
        self.assertNotIn("repository_dispatch", triggers)
        self.assertNotIn("dispatches", json.dumps(WORKFLOW["jobs"]))

    def test_monitored_agent_workflows_have_a_name_that_the_loop_guard_knows(self):
        monitored = WORKFLOW["on"]["workflow_run"]["workflows"]
        for path in (ROOT / ".github/workflows").glob("*.yml"):
            text = path.read_text()
            if "/agent-" in text or "run-ci-agent" in text or "run-ai.sh" in text:
                name = load(path.name)["name"]
                with self.subTest(name):
                    self.assertTrue(name not in monitored or name.startswith("AI "))

    def test_the_stable_workflow_name_is_used(self):
        # workflow_run.name holds the run-name, which differs from run to run.
        self.assertNotIn("workflow_run.name", json.dumps(WORKFLOW))
        self.assertIn("workflow.name", WORKFLOW["concurrency"]["group"])
        self.assertEqual(WORKFLOW["concurrency"]["cancel-in-progress"], "false")

    def test_prompt_uses_only_variables_that_the_container_gets(self):
        prompt = (ROOT / ".github/ci/prompts/diagnose-workflow-failure.md").read_text()
        (step,) = [s for s in WORKFLOW["jobs"]["diagnose-failure"]["steps"] if "docker run" in s.get("run", "")]
        for name in set(re.findall(r"\$\{(\w+)\}", prompt)):
            with self.subTest(name):
                self.assertIn(name, step["env"])
                self.assertIn(f"-e {name} ", step["run"])


if __name__ == "__main__":
    unittest.main()
