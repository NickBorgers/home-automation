"""Tests for the switch that moves an agent activity to a local model.

See "Local Models" in docs/operations/AI_GHA_PIPELINES.md. The container side
(slot, start check, fallback) is tested in test_shared_pipeline.py.
"""

import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent
WORKFLOWS = ROOT / ".github/workflows"
ACTION_TEXT = (ROOT / ".github/actions/run-ci-agent/action.yml").read_text()
ACTION = yaml.load(ACTION_TEXT, Loader=yaml.BaseLoader)
REVIEWER = yaml.load((ROOT / ".github/actions/run-reviewer/action.yml").read_text(), Loader=yaml.BaseLoader)

# activity variable -> (workflow, job) of every agent job that it moves
SWITCHES = {
    "CI_LOCAL_REVIEWERS": [("agent-code-review.yml", job) for job in (
        "combined-review", "ai-review", "design-review", "test-review", "concurrency-review", "docs-review")],
    "CI_LOCAL_FIX_TESTS": [("agent-code-review.yml", "fix-test-failures")],
    "CI_LOCAL_CONFLICTS": [("agent-code-review.yml", "resolve-merge-conflicts"),
                           ("agent-assistant.yml", "resolve-pr-conflicts")],
    "CI_LOCAL_RESOLVE_ISSUE": [("agent-assistant.yml", "resolve-issue")],
    "CI_LOCAL_MERGE_DECISION": [("agent-code-review.yml", "merge-decision")],
    "CI_LOCAL_IMPLEMENT_BLOCKERS": [("agent-code-review.yml", "implement-blockers")],
}

FAKE_DOCKER = """#!/usr/bin/env bash
printf '%s\\n' "$@" > "$STUB/docker-args"
echo "resume_cap=$CI_AGENT_HOOK_RESUME_CAP_MINUTES" > "$STUB/docker-env"
for arg in "$@"; do
  case "$arg" in CI_AGENT_MODEL_NOTE_FILE=*) [ -z "$FAKE_NOTE" ] || printf '%b' "$FAKE_NOTE" > "${arg#*=}" ;; esac
done
"""


def default(name):
    return int(ACTION["inputs"][name]["default"])


class SwitchWiringTest(unittest.TestCase):
    """Each agent job reads its own variable. No variable means the cloud model."""

    def agent_jobs(self):
        for name in ("agent-code-review.yml", "agent-assistant.yml"):
            jobs = yaml.load((WORKFLOWS / name).read_text(), Loader=yaml.BaseLoader)["jobs"]
            for job_name, job in jobs.items():
                steps = [s for s in job["steps"] if re.search("run-(ci-agent|reviewer)$", s.get("uses", ""))]
                if steps:
                    (step,) = steps
                    yield (name, job_name), job, step

    def test_every_agent_job_has_exactly_one_switch(self):
        switched = sorted(pair for pairs in SWITCHES.values() for pair in pairs)
        self.assertEqual(sorted(key for key, _, _ in self.agent_jobs()), switched)

    def test_job_gives_the_one_local_model_only_when_its_variable_is_true(self):
        variable = {pair: var for var, pairs in SWITCHES.items() for pair in pairs}
        for key, job, step in self.agent_jobs():
            with self.subTest(key):
                var = variable[key]
                # One model name for every activity: two local models can never be asked for.
                self.assertEqual(step["with"]["local_model"],
                                 "${{ vars.%s == 'true' && vars.CI_LOCAL_MODEL || '' }}" % var)
                # The switch only adds an input. The cloud model of the job stays in its env.
                env = step["with"].get("env", "") if step["uses"].endswith("run-ci-agent") \
                    else REVIEWER["runs"]["steps"][0]["with"]["env"]
                self.assertRegex(env, r"(?m)^AI_TOOL=codex$")
                self.assertRegex(env, r"(?m)^CODEX_MODEL=gpt-")

    def test_local_job_timeout_covers_the_longer_agent_deadline_the_slot_wait_and_the_start_check(self):
        extra_factor = default("local_timeout_multiplier") - 1
        before_agent = default("local_slot_wait_minutes") + 2 * default("local_preflight_seconds") / 60
        variable = {pair: var for var, pairs in SWITCHES.items() for pair in pairs}
        for key, job, step in self.agent_jobs():
            with self.subTest(key):
                match = re.fullmatch(r"\$\{\{ vars\.(\w+) == 'true' && (\d+) \|\| (\d+) \}\}", job["timeout-minutes"])
                self.assertTrue(match, job["timeout-minutes"])
                self.assertEqual(match[1], variable[key])
                local, cloud = int(match[2]), int(match[3])
                agent = int(step["with"]["timeout_minutes"])
                self.assertGreater(cloud, agent)
                self.assertGreaterEqual(local, cloud + agent * extra_factor + before_agent)

    def test_reviewer_action_hands_the_local_model_on(self):
        self.assertEqual(REVIEWER["runs"]["steps"][0]["with"]["local_model"], "${{ inputs.local_model }}")
        self.assertEqual(REVIEWER["inputs"]["local_model"]["default"], "")

    def test_local_model_is_off_by_default(self):
        self.assertEqual(ACTION["inputs"]["local_model"]["default"], "")


class TranscriptTest(unittest.TestCase):
    def test_transcript_upload_requires_opt_in_and_a_private_repository(self):
        (step,) = [s for s in ACTION["runs"]["steps"] if s.get("uses", "").startswith("actions/upload-artifact@")]
        self.assertEqual(default("transcript_retention_days"), 0)
        self.assertEqual(
            step["if"],
            "always() && inputs.transcript_retention_days != '0' && github.event.repository.private == true",
        )
        self.assertEqual(step["with"]["retention-days"], "${{ inputs.transcript_retention_days }}")
        self.assertIn("${{ inputs.output_file }}", step["with"]["path"])


class HostStepTest(unittest.TestCase):
    """Runs the action's `Run agent` step with a fake docker."""

    def run_step(self, note="", **env):
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp, True)
        (tmp / "bin").mkdir()
        docker = tmp / "bin/docker"
        docker.write_text(FAKE_DOCKER)
        docker.chmod(0o755)
        step = ACTION_TEXT.split("    - name: Run agent\n", 1)[1].split("    - name: Upload agent transcript\n", 1)[0]
        script = "\n".join(line[8:] for line in step.split("      run: |\n", 1)[1].splitlines())
        script = script.replace("${{ github.workspace }}", str(tmp))
        self.assertNotIn("${{", script)
        for name in ("out", "summary"):
            (tmp / name).write_text("")
        full_env = dict(
            os.environ, PATH=f"{tmp}/bin:{os.environ['PATH']}", STUB=str(tmp), RUNNER_TEMP=str(tmp), FAKE_NOTE=note,
            GITHUB_OUTPUT=str(tmp / "out"), GITHUB_STEP_SUMMARY=str(tmp / "summary"), GITHUB_JOB="some-job",
            CI_AGENT_IMAGE="image", CI_AGENT_TOOLS_DIR=str(tmp), SETUP_COMMAND="", CI_AGENT_SETUP_REQUIRED="true",
            CI_AGENT_OUTPUT_FILE=str(tmp / "log.jsonl"), CI_AGENT_ENV_FILE=str(tmp / "env"),
            CI_AGENT_PRE_SCRIPT_FILE=str(tmp / "pre"), CI_AGENT_VAR_NAMES="", CI_AGENT_TIMEOUT_MINUTES="90",
            CI_AGENT_CONTAINER_NAME="c", CI_AGENT_HOOK_GATE="false", CI_AGENT_HOOK_OLD_SHA="",
            CI_AGENT_HOOK_DEST_REF="", CI_AGENT_HOOK_REPAIR_TURNS="2", CI_AGENT_HOOK_RUN_CAP_MINUTES="15",
            CI_AGENT_HOOK_RESUME_CAP_MINUTES="10", CI_AGENT_LOCAL_MODEL="", CI_AGENT_LOCAL_TIMEOUT_MULTIPLIER="2",
            CI_AGENT_LOCAL_MAX_PARALLEL="4", CI_AGENT_LOCAL_SLOT_WAIT_MINUTES="20",
            CI_AGENT_LOCAL_PREFLIGHT_SECONDS="180")
        full_env.update(env)
        proc = subprocess.run(["bash", "-c", script], env=full_env, capture_output=True, text=True, timeout=30)
        args = (tmp / "docker-args").read_text().splitlines() if (tmp / "docker-args").exists() else []
        outputs = dict(line.split("=", 1) for line in (tmp / "out").read_text().splitlines())
        resume_cap = (tmp / "docker-env").read_text().strip() if (tmp / "docker-env").exists() else ""
        return proc, args, outputs, (tmp / "summary").read_text(), resume_cap

    def test_cloud_run_has_the_usual_deadlines_and_no_slot_mounts(self):
        proc, args, outputs, summary, resume_cap = self.run_step()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("CI_AGENT_TIMEOUT_MINUTES=90", args)
        self.assertEqual(resume_cap, "resume_cap=10")
        self.assertFalse([a for a in args if "local-model-slot" in a])
        self.assertNotIn("model_backend", outputs)
        self.assertEqual(summary, "")

    def test_local_run_gets_longer_deadlines_and_one_shared_volume_for_each_slot(self):
        proc, args, outputs, summary, resume_cap = self.run_step(
            note="local\\n", CI_AGENT_LOCAL_MODEL="m")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("CI_AGENT_TIMEOUT_MINUTES=180", args)
        self.assertEqual(resume_cap, "resume_cap=20")
        # Named volumes: every agent container on the Docker host gets the same four directories.
        self.assertEqual([a for a in args if "local-model-slot" in a],
                         [f"ci-agent-local-model-slot-{n}:/tmp/ci-agent-local-slots/{n}:ro" for n in (1, 2, 3, 4)])
        self.assertIn("CI_AGENT_LOCAL_SLOTS_DIR=/tmp/ci-agent-local-slots", args)
        self.assertEqual(outputs["model_backend"], "local")
        self.assertEqual(summary, "**Model (some-job):** This agent used the local model.\n")
        self.assertNotIn("::warning", proc.stdout)

    def test_fallback_is_in_the_job_summary_and_a_warning(self):
        sentence = "The local model did not pass the start check (HTTP 503). This agent used the cloud model."
        proc, args, outputs, summary, _ = self.run_step(note="start-check-503\\n", CI_AGENT_LOCAL_MODEL="m")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(outputs["model_backend"], "cloud")
        self.assertIn(sentence, summary)
        self.assertIn(f"::warning title=Local model fallback::{sentence}", proc.stdout)

    def test_text_that_the_agent_wrote_into_the_record_never_reaches_the_public_log(self):
        # The agent can write to the record file. A transcript line or a workflow command must not get out.
        for note in ("local SECRET\\n", "start-check-503 SECRET\\n", "SECRET\\n::error::SECRET\\n"):
            with self.subTest(note):
                proc, args, outputs, summary, _ = self.run_step(note=note, CI_AGENT_LOCAL_MODEL="m")
                self.assertEqual(outputs["model_backend"], "cloud")
                self.assertNotIn("SECRET", proc.stdout + proc.stderr + summary)
                self.assertIn("no valid record", summary)

    def test_bad_local_numbers_stop_the_step_before_the_container(self):
        for name in ("CI_AGENT_LOCAL_TIMEOUT_MULTIPLIER", "CI_AGENT_LOCAL_MAX_PARALLEL"):
            for value in ("0", "1.5", "", "x"):
                with self.subTest(name=name, value=value):
                    proc, args, *_ = self.run_step(CI_AGENT_LOCAL_MODEL="m", **{name: value})
                    self.assertEqual(proc.returncode, 1)
                    self.assertEqual(args, [])


if __name__ == "__main__":
    unittest.main()
