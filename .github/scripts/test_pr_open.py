"""Tests for a review of a PR that is merged or closed: pr_open.sh and its wiring in agent-code-review.yml.

Run: make test-ai-pipeline
"""

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent
SCRIPT = ROOT / ".github/scripts/pr_open.sh"
JOBS = yaml.load((ROOT / ".github/workflows/agent-code-review.yml").read_text(), Loader=yaml.BaseLoader)["jobs"]
AGENT_JOBS = {"fix-test-failures", "combined-review", "design-review", "ai-review", "test-review",
              "concurrency-review", "docs-review", "resolve-merge-conflicts", "merge-decision", "implement-blockers"}
STILL_OPEN = "steps.pr-open.outputs.open != 'false'"
# An empty FAKE_STATE is an API failure. FAKE_DOWNLOAD=fail breaks the download of the script.
GH = """#!/usr/bin/env bash
echo "$*" >> "$STUB/calls"
case "$*" in
  *"/contents/.github/scripts/pr_open.sh?ref=sha1") [ "$FAKE_DOWNLOAD" != fail ] || exit 1; cat "$REAL_SCRIPT" ;;
  "api repos/o/r/pulls/7 --jq "*) [ -n "$FAKE_STATE" ] || exit 1; echo "$FAKE_STATE" ;;
  *) exit 9 ;;
esac
"""


def step(job, name):
    (found,) = [s for s in JOBS[job]["steps"] if s.get("name") == name]
    return found


class PrOpenTest(unittest.TestCase):
    def run_bash(self, script, state, **env):
        with tempfile.TemporaryDirectory() as tmp:
            for name, text in (("gh", GH), ("sleep", "#!/bin/sh\n")):
                Path(tmp, name).write_text(text)
                Path(tmp, name).chmod(0o755)
            out = Path(tmp, "out")
            out.write_text("")
            full = {**os.environ, "PATH": f"{tmp}:{os.environ['PATH']}", "STUB": tmp, "RUNNER_TEMP": tmp,
                    "GITHUB_OUTPUT": str(out), "GITHUB_REPOSITORY": "o/r", "PR_NUMBER": "7", "FAKE_STATE": state,
                    "REAL_SCRIPT": str(SCRIPT), "FAKE_DOWNLOAD": "", "PIPELINE_REPO": "p/q", "PIPELINE_SHA": "sha1", **env}
            result = subprocess.run(["bash", "-e", "-c", script], env=full, cwd=ROOT, capture_output=True, text=True,
                                    timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            calls = Path(tmp, "calls")
            return result, out.read_text(), calls.read_text() if calls.exists() else ""

    def test_only_a_clear_answer_stops_the_run(self):
        for state, answer in (("open", "true"), ("merged", "false"), ("closed", "false"), ("", "true"), ("?", "true")):
            with self.subTest(state=state):
                result, _, calls = self.run_bash(f'bash "{SCRIPT}"', state)
                self.assertEqual(result.stdout, f"open={answer}\n")
                self.assertEqual(calls.count("\n"), 3 if state in ("", "?") else 1)

    def test_job_step_loads_the_script_from_the_pipeline_revision(self):
        script = step("merge-decision", "Check the PR is still open")["run"]
        for state, answer in (("open", "true"), ("merged", "false")):
            with self.subTest(state=state):
                _, output, calls = self.run_bash(script, state)
                self.assertEqual(output, f"open={answer}\n")
                self.assertIn("repos/p/q/contents/", calls)
        # An open PR must not lose its review because the download failed.
        self.assertEqual(self.run_bash(script, "merged", FAKE_DOWNLOAD="fail")[1], "open=true\n")

    def test_gate_is_neutral_when_an_earlier_job_saw_the_pr_closed(self):
        # Also when the PR is open again: a reviewer skipped its work in this run.
        gate = step("all-reviews-passed", "Check the PR is still open")
        self.assertEqual(gate["env"]["STOPPED"], "${{ contains(needs.*.outputs.pr_open, 'false') }}")
        for stopped, state, answer in (("true", "open", "false"), ("false", "open", "true"),
                                       ("false", "merged", "false"), ("false", "", "true")):
            with self.subTest(stopped=stopped, state=state):
                self.assertEqual(self.run_bash(gate["run"], state, STOPPED=stopped)[1], f"open={answer}\n")


class WiringTest(unittest.TestCase):
    def test_every_agent_job_checks_first_and_publishes_the_answer(self):
        with_agent = {name for name, job in JOBS.items()
                      if any("/run-" in s.get("uses", "") for s in job["steps"])}
        self.assertEqual(with_agent, AGENT_JOBS)
        for name in AGENT_JOBS:
            with self.subTest(name):
                self.assertEqual(JOBS[name]["steps"][0]["id"], "pr-open")
                self.assertIn("steps.pr-open.outputs.open }}", JOBS[name]["outputs"]["pr_open"])
                self.assertIn(name, JOBS["all-reviews-passed"]["needs"])

    def test_no_step_works_on_a_closed_pr(self):
        # Outputs that only a step behind the check can set.
        behind = ("steps.verify-tests.outputs.verified == 'true'", "steps.head-check.outputs.proceed == 'true'",
                  "steps.push-fix.outputs.pushed == 'true'", "steps.parse-decision.outputs.current == 'true'")
        for name in AGENT_JOBS:
            for item in JOBS[name]["steps"][1:]:
                with self.subTest(job=name, step=item["name"]):
                    if item["name"] == "Remove ai-resolving label":
                        continue  # cleanup
                    condition = item.get("if", "")
                    self.assertTrue(STILL_OPEN in condition or any(b in condition for b in behind), condition)

    def test_gate_writes_nothing_for_a_closed_pr(self):
        steps = JOBS["all-reviews-passed"]["steps"]
        names = [s["name"] for s in steps]
        self.assertEqual(names[:3], ["Checkout pipeline scripts", "Check the PR is still open", "Check review results"])
        for item in steps[2:]:
            with self.subTest(item["name"]):
                # A skipped "Check review results" sets no output, so its readers are skipped too.
                self.assertTrue(STILL_OPEN in item["if"] or
                                any(f"steps.check-results.outputs.{o} == 'true'" in item["if"]
                                    for o in ("reviews_passed", "carried_over", "is_draft")), item["if"])

    def test_no_verdict_when_the_agent_did_not_run(self):
        steps = JOBS["merge-decision"]["steps"]
        self.assertEqual(step("merge-decision", "Make merge decision")["id"], "decide")
        self.assertIn("steps.decide.outcome != 'skipped'",
                      step("merge-decision", "Parse merge decision from PR comments")["if"])
        self.assertLess([s.get("id") for s in steps].index("decide"),
                        [s.get("id") for s in steps].index("parse-decision"))


@unittest.skipUnless(shutil.which("node"), "node is not installed")
class GetPrTest(unittest.TestCase):
    """The real github-script code of get-context."""

    def pr_number(self, event, state, merged=False):
        pr = {"number": 7, "title": "t", "body": "", "state": state, "merged": merged, "draft": False,
              # GitHub gives no head repository after the fork was deleted.
              "head": {"ref": "b", "repo": {"full_name": "o/r"} if state == "open" else None}}
        run = {"head_branch": "b", "head_repository": {"full_name": "o/r"}}
        code = """
          const pr = %s, out = {};
          const core = {setOutput: (k, v) => { out[k] = v; }, notice: () => {}};
          const context = {eventName: %s, repo: {owner: 'o', repo: 'r'},
                           payload: {inputs: {head_ref: 'b', head_repo: 'o/r', pr_number: '7'}, workflow_run: %s}};
          const github = {rest: {pulls: {get: async () => ({data: pr}), list: async () => ({data: [pr]})}}};
          console.log = () => {};
          (async () => { %s })().then(() => process.stdout.write(JSON.stringify(out)));
        """ % (json.dumps(pr), json.dumps(event), json.dumps(run),
               step("get-context", "Get PR from workflow run or dispatch inputs")["with"]["script"])
        result = subprocess.run(["node", "-e", code], capture_output=True, text=True, timeout=30, env=dict(
            os.environ, REVIEW_VALID="true", REVIEW_PR_NUMBER="7", REVIEW_HEAD_REF="b", REVIEW_HEAD_REPO="o/r"))
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)["pr_number"]

    def test_only_an_open_pr_gets_a_review(self):
        for event in ("issue_comment", "workflow_dispatch", "workflow_run"):
            with self.subTest(event):
                self.assertEqual(self.pr_number(event, "open"), 7)
                self.assertEqual(self.pr_number(event, "closed", merged=True), "")
                self.assertEqual(self.pr_number(event, "closed"), "")


if __name__ == "__main__":
    unittest.main()
