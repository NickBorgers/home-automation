"""Tests for the boundary of the shared agent pipeline.

The shared workflows run in the calling repository. They must take prompts,
scripts and the run-ci-agent action from their own revision, and must not
assume anything about the caller that is not an input.
"""

import os
from pathlib import Path
import re
import shutil
import subprocess
import fcntl
import tempfile
import tomllib
import unittest

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent
WORKFLOWS = ROOT / ".github/workflows"
ACTION_DIR = ROOT / ".github/actions/run-ci-agent"
ACTION = (ACTION_DIR / "action.yml").read_text()
REVIEWER_ACTION = ROOT / ".github/actions/run-reviewer/action.yml"
PIPELINE = "./.git/ci-pipeline/.github/actions/"
# caller -> shared workflow
CALLS = {"ai-code-review.yml": "agent-code-review.yml", "ai-assistant.yml": "agent-assistant.yml"}
LEVELS = {"none": 0, "read": 1, "write": 2}


def load(name):
    # BaseLoader keeps `on` a string and every scalar as written.
    return yaml.load((WORKFLOWS / name).read_text(), Loader=yaml.BaseLoader)


class CallerContractTest(unittest.TestCase):
    """A mismatch here is a startup failure on GitHub: no job runs and no review happens."""

    def test_caller_grants_every_permission_that_a_called_job_asks_for(self):
        for caller, shared in CALLS.items():
            (job,) = load(caller)["jobs"].values()
            self.assertEqual(job["uses"], f"./.github/workflows/{shared}")
            for name, called in load(shared)["jobs"].items():
                for scope, level in called.get("permissions", {}).items():
                    with self.subTest(caller=caller, job=name, scope=scope):
                        self.assertGreaterEqual(LEVELS[job["permissions"].get(scope, "none")], LEVELS[level])

    def test_caller_passes_the_required_inputs_and_secrets_and_no_unknown_ones(self):
        for caller, shared in CALLS.items():
            (job,) = load(caller)["jobs"].values()
            call = load(shared)["on"]["workflow_call"]
            for kind, given in (("inputs", job["with"]), ("secrets", job["secrets"])):
                with self.subTest(caller=caller, kind=kind):
                    required = {k for k, v in call[kind].items() if v.get("required") == "true"}
                    self.assertLessEqual(required, set(given))
                    self.assertLessEqual(set(given), set(call[kind]))

    def test_review_caller_keeps_the_names_that_the_shared_workflow_uses(self):
        self.assertEqual(load("ai-code-review.yml")["name"], "AI Code Review")
        text = (WORKFLOWS / "agent-code-review.yml").read_text()
        self.assertIn('gh workflow run "AI Code Review"', text)
        self.assertIn('".github/workflows/ai-code-review.yml"', text)

    def test_dispatch_inputs_come_from_the_event(self):
        # In a called workflow `inputs` holds the workflow_call inputs, not the dispatch inputs.
        call = load("agent-code-review.yml")["on"]["workflow_call"]["inputs"]
        used = set(re.findall(r"(?<![\w.])inputs\.(\w+)", "\n".join(
            re.findall(r"\$\{\{.*?\}\}", (WORKFLOWS / "agent-code-review.yml").read_text(), re.S))))
        self.assertLessEqual(used, set(call))
        self.assertLessEqual(set(re.findall(r"github\.event\.inputs\.(\w+)",
                                            (WORKFLOWS / "agent-code-review.yml").read_text())),
                             set(load("ai-code-review.yml")["on"]["workflow_dispatch"]["inputs"]))


class PipelineRevisionTest(unittest.TestCase):
    """Everything the shared workflows load comes from their own repository and commit."""

    def steps(self):
        for shared in CALLS.values():
            for name, job in load(shared)["jobs"].items():
                yield shared, name, job["steps"]

    def test_agent_steps_use_the_checked_out_pipeline(self):
        agents = 0
        for shared, name, steps in self.steps():
            for index, step in enumerate(steps):
                if not re.search("run-(ci-agent|reviewer)", step.get("uses", "")):
                    self.assertFalse(step.get("uses", "").startswith("./"), step)
                    continue
                agents += 1
                with self.subTest(workflow=shared, job=name):
                    self.assertIn(step["uses"], (PIPELINE + "run-ci-agent", PIPELINE + "run-reviewer"))
                    prompt = step["with"]["prompt_file"]
                    self.assertTrue(prompt.startswith(".git/ci-pipeline/"))
                    self.assertTrue((ROOT / prompt.removeprefix(".git/ci-pipeline/")).is_file(), prompt)
                    # The PR checkout comes first: it would clean the pipeline files away.
                    checkouts = [s for s in steps[:index] if s.get("uses", "").startswith("actions/checkout")]
                    last = checkouts[-1]["with"]
                    self.assertEqual(last["path"], ".git/ci-pipeline")
                    self.assertRegex(last["repository"], r"needs\.[\w-]+\.outputs\.pipeline_repo")
                    self.assertRegex(last["ref"], r"needs\.[\w-]+\.outputs\.pipeline_sha")
                    # The caller may have no copy, so the checkout must bring every action that runs.
                    paths = last["sparse-checkout"].split()
                    self.assertIn(step["uses"].removeprefix("./.git/ci-pipeline/"), paths)
                    self.assertIn(".github/actions/run-ci-agent", paths)
                    self.assertIn(".github/ci/prompts", paths)
        self.assertEqual(agents, 12)

    def test_reviewer_action_uses_the_checked_out_agent_action(self):
        steps = yaml.load(REVIEWER_ACTION.read_text(), Loader=yaml.BaseLoader)["runs"]["steps"]
        self.assertEqual([s["uses"] for s in steps if "uses" in s], [PIPELINE + "run-ci-agent"])

    def test_revision_is_the_called_workflow_not_the_caller(self):
        for shared in CALLS.values():
            with self.subTest(shared):
                text = (WORKFLOWS / shared).read_text()
                self.assertIn("PIPELINE_SHA: ${{ job.workflow_sha }}", text)
                # github.workflow_sha is the caller's commit, in the caller's repository.
                self.assertNotIn("github.workflow_sha", text)

    def test_missing_revision_stops_the_run(self):
        text = (WORKFLOWS / "agent-code-review.yml").read_text()
        step = text.split("      - name: Identify the pipeline revision\n", 1)[1].split("\n      - name: ", 1)[0]
        script = "\n".join(line[10:] for line in step.split("        run: |\n", 1)[1].splitlines())
        for repo, sha, code in (("o/r", "a" * 40, 0), ("", "", 1), ("o/r", "main", 1)):
            with self.subTest(repo=repo, sha=sha), tempfile.NamedTemporaryFile() as out:
                result = subprocess.run(["bash", "-e", "-c", script], capture_output=True, text=True, env=dict(
                    os.environ, PIPELINE_REPO=repo, PIPELINE_SHA=sha, GITHUB_OUTPUT=out.name))
                self.assertEqual(result.returncode, code)

    def test_shared_files_name_no_repository(self):
        shared = [WORKFLOWS / name for name in CALLS.values()] + [REVIEWER_ACTION]
        shared += [p for p in (ROOT / ".github/ci/prompts").glob("*.md")]
        for path in shared:
            with self.subTest(path.name):
                self.assertNotRegex(path.read_text(), r"(?i)nickborgers/")


FAKE_CODEX = """#!/usr/bin/env bash
if [ "$1 $2" = "exec --json" ]; then printf '%s' "${@: -1}" > "$STUB/prompt"; echo "key=$OPENAI_API_KEY" > "$STUB/key"; fi
if [ "$1 $2" = "exec --json" ]; then echo "${*:1:$#-1}" > "$STUB/args"; fi
echo '{"type":"thread.started","thread_id":"t1"}'
"""


NEEDS_FLOCK = unittest.skipUnless(shutil.which("flock"), "flock is not installed")

# The start check of a local model: records the request and answers with $CURL_CODE.
FAKE_CURL = """#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$STUB/curl"
printf '%s' "${CURL_CODE:-200}"
exit "${CURL_EXIT_STATUS:-0}"
"""


@unittest.skipUnless(shutil.which("envsubst"), "envsubst is not installed")
class ContainerScriptTest(unittest.TestCase):
    """Runs the action's staging step and its container script, with a fake codex and no Docker."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.work = self.tmp / "work"
        self.stub = self.tmp / "stub"
        self.home = self.tmp / "home"
        for path in (self.work, self.stub, self.home, self.tmp / "bin", self.tmp / "slots/1", self.tmp / "slots/2"):
            path.mkdir(parents=True)
        curl = self.tmp / "bin/curl"
        curl.write_text(FAKE_CURL)
        curl.chmod(0o755)
        codex = self.tmp / "bin/codex"
        codex.write_text(FAKE_CODEX)
        codex.chmod(0o755)
        subprocess.run(["git", "init", "-q", "-b", "main"], cwd=self.work, check=True)
        (self.work / "prompt.md").write_text(
            'PR ${PR_NUMBER} ${DERIVED} "$CURRENT_HEAD" ${UNKNOWN} setup=${SETUP_COMMAND}\n')
        (self.work / ".github/ci").mkdir(parents=True)
        (self.work / ".github/ci/repo-rules.md").write_text("RULES FROM THE WORKSPACE\n")

    def stage(self, prompt_file="prompt.md", pre_script="export DERIVED=derived"):
        step = ACTION.split("    - name: Stage env + pre-script files\n", 1)[1].split("    - name: Run agent\n", 1)[0]
        stage = "\n".join(line[8:] for line in step.split("      run: |\n", 1)[1].splitlines())
        out = self.tmp / "out"
        out.write_text("")
        # An agent container that runs on a local model exports these. A test sets the ones it needs.
        inherited = {k: v for k, v in os.environ.items()
                     if not k.startswith("CI_AGENT_LOCAL_") and k != "CODEX_LOCAL_MODEL"}
        env = dict(inherited, PATH=f"{self.tmp}/bin:{os.environ['PATH']}", HOME=str(self.home), STUB=str(self.stub),
                   RUNNER_TEMP=str(self.tmp), GITHUB_OUTPUT=str(out), GITHUB_ACTION_PATH=str(ACTION_DIR),
                   GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="1", GITHUB_JOB="j", DEFAULT_BRANCH="main",
                   ENV_INPUT="PR_NUMBER=7\nAI_TOOL=codex", PRE_SCRIPT_INPUT=pre_script,
                   PROMPT_FILE=str(prompt_file), RULES_FILE=".github/ci/repo-rules.md")
        result = subprocess.run(["bash", "-c", stage], cwd=self.work, env=env, capture_output=True, text=True)
        return result, env, dict(line.split("=", 1) for line in out.read_text().splitlines())

    def run_action(self, setup="true", required="true", pre_script="export DERIVED=derived", **more_env):
        result, env, outputs = self.stage(pre_script=pre_script)
        self.assertEqual(result.returncode, 0, result.stderr)
        script = ACTION.split("          -lc '\n", 1)[1].split("\n          ' 2>&1", 1)[0]
        self.assertNotIn("'", script, "a quote ends the container script early")
        # The mounts of `docker run`, as plain paths.
        script = script.replace("/tmp/ci-agent-tools", outputs["tools_dir"])
        script = script.replace("/tmp/ci-agent-pre-script.sh", outputs["pre_script_file"])
        script = script.replace("/tmp/ci-agent-vars-before", str(self.tmp / "vars"))
        env.update(PR_NUMBER="7", AI_TOOL="codex", AI_API_KEY="k", CI_AGENT_VAR_NAMES=outputs["var_names"],
                   CI_AGENT_TIMEOUT_MINUTES="1", CI_AGENT_HOOK_GATE="false", CI_AGENT_OUTPUT_FILE=str(self.tmp / "log"),
                   SETUP_COMMAND=setup, CI_AGENT_SETUP_REQUIRED=required, GIT_CONFIG_GLOBAL=str(self.tmp / "gitconfig"),
                   CI_AGENT_LOCAL_SLOTS_DIR=str(self.tmp / "slots"), CI_AGENT_LOCAL_MAX_PARALLEL="2",
                   CI_AGENT_LOCAL_SLOT_WAIT_MINUTES="0", CI_AGENT_LOCAL_PREFLIGHT_SECONDS="5",
                   CI_AGENT_MODEL_NOTE_FILE=str(self.tmp / "model-note"), LOCAL_PREFLIGHT_RETRY_SECONDS="0",
                   CODEX_MODEL="gpt-1-cloud", **more_env)
        return subprocess.run(["bash", "-c", script], cwd=self.work, env=env, capture_output=True, text=True,
                              timeout=60)

    def prompt(self):
        return (self.stub / "prompt").read_text()

    def test_prompt_ignores_workspace_rules_and_only_expands_known_variables(self):
        result = self.run_action()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        prompt = self.prompt()
        self.assertTrue(prompt.startswith("PRODUCTION EVIDENCE TOOLS"))
        self.assertNotIn("RULES FROM THE WORKSPACE", prompt)
        self.assertIn('PR 7 derived "$CURRENT_HEAD" ${UNKNOWN} setup=true', prompt)
        self.assertEqual((self.stub / "key").read_text(), "key=k\n")

    def test_prompt_include_is_replaced_by_the_file_next_to_the_prompt(self):
        (self.work / "prompt.md").write_text("before\n@include _rules.md\nafter @include _rules.md\n")
        (self.work / "_rules.md").write_text("shared rule for PR ${PR_NUMBER}\n\nlast \\n rule\n")
        self.run_action()
        self.assertTrue(self.prompt().endswith(
            "before\nshared rule for PR 7\n\nlast \\n rule\nafter @include _rules.md"), self.prompt())

    def test_missing_prompt_include_fails_the_step(self):
        (self.work / "prompt.md").write_text("@include _gone.md\n")
        result, _, outputs = self.stage()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("cannot read the prompt include ./_gone.md", result.stderr)
        self.assertNotIn("tools_dir", outputs)

    def test_every_shared_prompt_stages_without_a_leftover_include(self):
        prompts = ROOT / ".github/ci/prompts"
        included = set()
        for path in sorted(prompts.glob("[!_]*.md")):
            with self.subTest(path.name):
                names = re.findall(r"(?m)^@include (\S+)$", path.read_text())
                included |= set(names)
                result, _, outputs = self.stage(prompt_file=path)
                self.assertEqual(result.returncode, 0, result.stderr)
                staged = Path(outputs["tools_dir"], "prompt.md").read_text()
                self.assertNotIn("@include", staged)
                for name in names:
                    self.assertIn((prompts / name).read_text(), staged)
        self.assertEqual({p.name for p in prompts.glob("_*.md")}, included | {"_preamble.md"})

    def test_preamble_sets_the_writing_style_for_every_agent(self):
        # Every agent gets the preamble, so the style rules live there and nowhere else.
        preamble = (ROOT / ".github/ci/prompts/_preamble.md").read_text()
        self.assertIn("WRITING STYLE (all CI agents):", preamble)
        self.assertIn("WORKING NOTES use caveman style", preamble)
        self.assertIn("PUBLISHED TEXT uses PlainTech style", preamble)
        # The workflow parses markers and verdict lines, so no style may reword them.
        self.assertIn("Copy the fixed parts of a comment template exactly", preamble)
        # envsubst fills prompt variables. A stray "$" in the preamble could be read as one.
        self.assertNotIn("$", preamble.split("WRITING STYLE (all CI agents):")[1])

    def test_conversation_goes_to_the_output_file_and_not_to_the_job_log(self):
        # The job log of a public repository is public. The conversation can quote production logs.
        result = self.run_action(setup="echo setup says hello")
        self.assertIn("thread.started", (self.tmp / "log").read_text())
        self.assertNotIn("thread.started", result.stdout + result.stderr)
        # Setup output stays visible, so a failed setup can be diagnosed.
        self.assertIn("setup says hello", result.stdout)

    def test_rules_come_from_the_default_branch_when_it_has_them(self):
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.com"]
        rules = self.work / ".github/ci/repo-rules.md"
        rules.write_text("RULES FROM THE DEFAULT BRANCH\n")
        subprocess.run([*git, "add", "."], cwd=self.work, check=True)
        subprocess.run([*git, "commit", "-qm", "x"], cwd=self.work, check=True)
        subprocess.run(["git", "update-ref", "refs/remotes/origin/main", "HEAD"], cwd=self.work, check=True)
        rules.write_text("RULES THAT THIS PR CHANGED\n")
        self.run_action()
        self.assertIn("RULES FROM THE DEFAULT BRANCH", self.prompt())
        self.assertNotIn("RULES THAT THIS PR CHANGED", self.prompt())

    def test_failed_setup_stops_the_agent_unless_the_job_repairs_branches(self):
        result = self.run_action(setup="echo boom; exit 3")
        self.assertEqual(result.returncode, 1)
        self.assertIn("ERROR: the setup command failed", result.stdout)
        self.assertFalse((self.stub / "prompt").exists())

        result = self.run_action(setup="exit 3", required="false")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.stub / "prompt").exists())
        hooks = subprocess.run(["git", "config", "core.hooksPath"], cwd=self.work, capture_output=True, text=True)
        self.assertEqual(hooks.stdout.strip(), ".githooks")

    def test_pre_script_that_exits_zero_skips_the_agent(self):
        # The conflict resolver uses this when the PR head moved.
        result = self.run_action(pre_script="exit 0", CI_AGENT_LOCAL_MODEL="local-1")
        self.assertEqual(result.returncode, 0)
        self.assertFalse((self.stub / "prompt").exists())
        # No agent, so no request to the local model either.
        self.assertFalse((self.stub / "curl").exists())

    def codex_config(self):
        return (self.home / ".codex/config.toml").read_text()

    def model_note(self):
        return (self.tmp / "model-note").read_text()

    def test_no_local_model_keeps_the_cloud_model_and_asks_nothing(self):
        result = self.run_action()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.codex_config().count("\n"), len(self.codex_config().splitlines()))
        self.assertIn('model = "gpt-1-cloud"', self.codex_config())
        config = tomllib.loads(self.codex_config())
        # The non-default local profile may name a window; the default run must not.
        self.assertNotIn("model_context_window", config)
        self.assertEqual(config["model_provider"], "litellm")
        self.assertFalse((self.stub / "curl").exists())
        self.assertFalse((self.tmp / "model-note").exists())
        self.assertIn("exec --json --dangerously-bypass-approvals-and-sandbox --model gpt-1-cloud",
                      (self.stub / "args").read_text())

    @NEEDS_FLOCK
    def test_local_model_that_answers_runs_the_agent_with_the_local_config(self):
        result = self.run_action(CI_AGENT_LOCAL_MODEL="local-1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        config = tomllib.loads(self.codex_config())
        self.assertEqual(config["model"], "local-1")
        self.assertEqual((config["model_reasoning_summary"], config["web_search"]), ("none", "disabled"))
        self.assertLess(config["model_auto_compact_token_limit"], config["model_context_window"])
        self.assertEqual(config["model_context_window"], 327680)
        provider = config["model_providers"]["litellm"]
        self.assertEqual(provider["wire_api"], "responses")
        self.assertGreaterEqual(provider["stream_idle_timeout_ms"], 600000)
        # The start check asked the gateway of the pipeline for the local model, with the pipeline key.
        request = (self.stub / "curl").read_text()
        self.assertIn('"model":"local-1"', request)
        self.assertIn("Authorization: Bearer k", request)
        self.assertRegex(request, r"(?m)^https://\S+/v1/responses$")
        self.assertEqual(self.model_note(), "local\n")
        self.assertIn("--model local-1", (self.stub / "args").read_text())
        self.assertTrue((self.stub / "prompt").exists())

    @NEEDS_FLOCK
    def test_local_model_that_fails_the_start_check_falls_back_to_the_cloud_model(self):
        for code, exit_status in (("503", "0"), ("404", "0"), ("000", "1"), ("200", "28")):
            with self.subTest(code=code, exit_status=exit_status):
                (self.stub / "prompt").unlink(missing_ok=True)
                (self.stub / "curl").unlink(missing_ok=True)
                result = self.run_action(CI_AGENT_LOCAL_MODEL="local-1", CURL_CODE=code, CURL_EXIT_STATUS=exit_status)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                config = tomllib.loads(self.codex_config())
                self.assertEqual(config["model"], "gpt-1-cloud")
                self.assertNotIn("model_context_window", config)
                self.assertEqual(self.model_note(), f"start-check-{code}\n")
                # Two attempts, then the agent runs on the cloud model.
                self.assertEqual((self.stub / "curl").read_text().count('"model":"local-1"'), 2)
                self.assertIn("--model gpt-1-cloud", (self.stub / "args").read_text())
                # The slot is free again for the next agent.
                self.assertEqual(self.run_action(CI_AGENT_LOCAL_MODEL="local-1").returncode, 0)
                self.assertEqual(self.model_note(), "local\n")

    @NEEDS_FLOCK
    def test_local_model_waits_for_a_slot_and_falls_back_when_none_gets_free(self):
        # Two other agents hold both slots.
        holders = [os.open(self.tmp / "slots" / slot, os.O_RDONLY) for slot in ("1", "2")]
        for holder in holders:
            self.addCleanup(os.close, holder)
            fcntl.flock(holder, fcntl.LOCK_EX)
        result = self.run_action(CI_AGENT_LOCAL_MODEL="local-1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.model_note(), "no-slot\n")
        # No request reaches the model host from an agent without a slot.
        self.assertFalse((self.stub / "curl").exists())
        self.assertIn("--model gpt-1-cloud", (self.stub / "args").read_text())

        fcntl.flock(holders[1], fcntl.LOCK_UN)
        result = self.run_action(CI_AGENT_LOCAL_MODEL="local-1")
        self.assertEqual(self.model_note(), "local\n")
        self.assertIn("slot 2 of 2", result.stdout)

    def test_local_model_name_must_be_a_plain_name_and_not_a_claude_model(self):
        for env in (dict(CI_AGENT_LOCAL_MODEL="claude-local-1"), dict(CI_AGENT_LOCAL_MODEL="a b"),
                    dict(CI_AGENT_LOCAL_MODEL="x\"y")):
            with self.subTest(env):
                result = self.run_action(**env)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(self.model_note(), "bad-name\n")
                self.assertFalse((self.stub / "curl").exists())
                self.assertIn("--model gpt-1-cloud", (self.stub / "args").read_text())


if __name__ == "__main__":
    unittest.main()
