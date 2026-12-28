"""Tests for the CI hook gate (hook-gate.sh, run-pre-push-hook.sh) and its wiring.

The gate tests run the real hook-gate.sh in a temporary git repository with a
fake `codex` and a fake hook helper, so each outcome is checked end to end.
"""

import os
from pathlib import Path
import shutil
import stat
import subprocess
import tempfile
import textwrap
import unittest

ROOT = Path(__file__).resolve().parent.parent.parent
ACTION_DIR = ROOT / ".github/actions/run-ci-agent"
GATE = ACTION_DIR / "hook-gate.sh"
HELPER = ACTION_DIR / "run-pre-push-hook.sh"
ACTION = (ACTION_DIR / "action.yml").read_text()
REVIEW = (ROOT / ".github/workflows/agent-code-review.yml").read_text()
ASSISTANT = (ROOT / ".github/workflows/agent-assistant.yml").read_text()

# macOS has no `timeout`. This stand-in has the same exit code (124).
TIMEOUT_SHIM = '''#!/usr/bin/env python3
import subprocess, sys, os, signal
args = sys.argv[1:]
while args and args[0].startswith("-"):
    args = args[2:] if args[0] == "-k" else args[1:]
secs = float(args[0].rstrip("s"))
proc = subprocess.Popen(args[1:], start_new_session=True)
try:
    sys.exit(proc.wait(timeout=secs))
except subprocess.TimeoutExpired:
    os.killpg(proc.pid, signal.SIGKILL)
    proc.wait()
    sys.exit(124)
'''

FAKE_CODEX = r'''#!/usr/bin/env bash
# Fake `codex exec resume`: runs $STUB/turn<N>.sh, then writes its final message.
n=$(( $(cat "$STUB/codex.count" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$STUB/codex.count"
printf '%s\n' "$@" > "$STUB/codex.args.$n"
out=""
while [ $# -gt 0 ]; do
  case "$1" in -o) out="$2"; shift ;; esac
  shift
done
echo '{"type":"turn.started"}'
rc=0
if [ -f "$STUB/turn$n.sh" ]; then bash "$STUB/turn$n.sh"; rc=$?; fi
if [ -f "$STUB/turn$n.msg" ] && [ -n "$out" ]; then cp "$STUB/turn$n.msg" "$out"; fi
echo '{"type":"turn.completed"}'
exit "$rc"
'''

FAKE_HELPER = r'''#!/usr/bin/env bash
# Fake hook helper: runs $STUB/hook<N>.sh (default: pass).
echo "$*" >> "$STUB/hook.calls"
n=$(wc -l < "$STUB/hook.calls" | tr -d ' ')
echo "hook run $n"
if [ -f "$STUB/hook$n.sh" ]; then bash "$STUB/hook$n.sh"; fi
'''


def git(cwd, *args):
    return subprocess.run(
        ["git", "-c", "user.email=t@example.com", "-c", "user.name=t", *args],
        cwd=cwd, check=True, capture_output=True, text=True,
    ).stdout.strip()


def executable(path, text):
    path.write_text(text)
    path.chmod(path.stat().st_mode | stat.S_IXUSR)


class GateHarness(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.stub = self.tmp / "stub"
        self.stub.mkdir()
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        executable(self.bin / "codex", FAKE_CODEX)
        if not shutil.which("timeout"):
            executable(self.bin / "timeout", TIMEOUT_SHIM)
        executable(self.tmp / "helper.sh", FAKE_HELPER)
        self.work = self.tmp / "work"
        self.work.mkdir()
        git(self.work, "init", "-q", "-b", "main")
        (self.work / "f").write_text("base\n")
        git(self.work, "add", "f")
        git(self.work, "commit", "-qm", "base")
        self.old = git(self.work, "rev-parse", "HEAD")
        self.output = self.tmp / "output.jsonl"
        self.output.write_text('{"type":"thread.started","thread_id":"thread-1"}\n')
        self.result = self.tmp / "result"
        self.log = self.tmp / "gate.log"

    def commit(self, text="fix\n", name="f"):
        (self.work / name).write_text(text)
        git(self.work, "add", name)
        git(self.work, "commit", "-qm", f"change {text.strip()}")
        return git(self.work, "rev-parse", "HEAD")

    def hook(self, n, script):
        (self.stub / f"hook{n}.sh").write_text(script)

    def turn(self, n, script="", msg="GATE: retry\n"):
        (self.stub / f"turn{n}.sh").write_text(script)
        (self.stub / f"turn{n}.msg").write_text(msg)

    def run_gate(self, repair_turns=2, run_cap=20, resume_cap=20, deadline=3600, gate=GATE, **extra):
        import time
        env = dict(
            os.environ,
            PATH=f"{self.bin}:{os.environ['PATH']}",
            STUB=str(self.stub),
            HOOK_EXPECTED_OLD_SHA=self.old,
            HOOK_DEST_REF="refs/heads/br",
            HOOK_REPAIR_TURNS=str(repair_turns),
            HOOK_DEADLINE_EPOCH=str(int(time.time()) + deadline),
            HOOK_RESERVE_SECONDS="0",
            HOOK_MIN_SECONDS="1",
            HOOK_KILL_AFTER="1s",
            HOOK_RUN_CAP_SECONDS=str(run_cap),
            HOOK_RESUME_CAP_SECONDS=str(resume_cap),
            HOOK_HELPER=str(self.tmp / "helper.sh"),
            HOOK_RESULT_FILE=str(self.result),
            HOOK_LOG_FILE=str(self.log),
            CI_AGENT_OUTPUT_FILE=str(self.output),
            GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.com",
            GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@example.com",
        )
        env.update(extra)
        proc = subprocess.run(["bash", str(gate)], cwd=self.work, env=env,
                              capture_output=True, text=True, timeout=120)
        result = {}
        if self.result.exists():
            result = dict(line.split("=", 1) for line in self.result.read_text().splitlines())
        return proc, result

    def hook_runs(self):
        path = self.stub / "hook.calls"
        return len(path.read_text().splitlines()) if path.exists() else 0

    def codex_runs(self):
        path = self.stub / "codex.count"
        return int(path.read_text()) if path.exists() else 0


class HookGateOutcomeTest(GateHarness):
    def test_gate_validates_a_checkout_that_has_no_gate_files(self):
        # The action copies the gate and its helper side by side out of its own revision.
        tools = self.tmp / "tools"
        tools.mkdir()
        for source in (GATE, HELPER):
            shutil.copyfile(source, tools / source.name)
        hooks = self.work / ".githooks"
        hooks.mkdir()
        executable(hooks / "pre-push", "#!/bin/sh\nread local_ref local_sha dest old\n"
                   'test "$local_sha" = "$(git rev-parse HEAD)"\n')
        git(self.work, "add", ".githooks/pre-push")
        head = self.commit()
        git(self.work, "remote", "add", "origin", str(self.tmp / "remote.git"))
        proc, result = self.run_gate(gate=tools / GATE.name, HOOK_HELPER="")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result, {"outcome": "validated", "validated_sha": head})
        self.assertEqual(git(self.work, "status", "--porcelain"), "")

    def test_passing_hook_validates_the_head(self):
        head = self.commit()
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result, {"outcome": "validated", "validated_sha": head})
        self.assertEqual(self.codex_runs(), 0)
        # The helper gets the expected old SHA, the candidate and the destination ref.
        self.assertEqual((self.stub / "hook.calls").read_text().strip(),
                         f"{self.old} {head} refs/heads/br")

    def test_failing_hook_gets_a_repair_turn_then_validates(self):
        self.commit("bad\n")
        self.hook(1, 'echo "ERROR: coverage 60% is below required 65%"; exit 1')
        self.turn(1, 'echo good > f; git add f; git commit -qm "raise coverage"')
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result["outcome"], "validated")
        self.assertEqual(result["validated_sha"], git(self.work, "rev-parse", "HEAD"))
        self.assertEqual(self.hook_runs(), 2)
        args = (self.stub / "codex.args.1").read_text()
        self.assertIn("exec\nresume\n", args)
        self.assertIn("thread-1", args)
        self.assertIn("ERROR: coverage 60% is below required 65%", args)
        self.assertIn("GATE: abandon", args)
        # The resume turn's JSONL joins the first turn's output.
        self.assertIn('"turn.completed"', self.output.read_text())
        self.assertNotIn('"turn.completed"', proc.stdout + proc.stderr)

    def test_hook_that_keeps_failing_ends_after_all_repair_turns(self):
        self.commit("bad\n")
        for n in (1, 2, 3):
            self.hook(n, 'echo "FAIL: TestX"; exit 1')
        self.turn(1, 'echo a > f; git commit -qam one')
        self.turn(2, 'echo b > f; git commit -qam two')
        proc, result = self.run_gate(repair_turns=2)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "hook-failed")
        self.assertEqual(result["validated_sha"], "")
        self.assertEqual(self.hook_runs(), 3)
        self.assertEqual(self.codex_runs(), 2)
        self.assertIn("hook-gate failed (hook-failed)", proc.stderr)

    def test_dirty_tree_gets_a_repair_turn_before_the_hook_runs(self):
        self.commit()
        (self.work / "stray.txt").write_text("left over\n")
        self.turn(1, 'git add stray.txt; git commit -qm "add stray"')
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result["outcome"], "validated")
        self.assertEqual(self.hook_runs(), 1)
        self.assertIn("stray.txt", (self.stub / "codex.args.1").read_text())

    def test_ignored_files_do_not_make_the_tree_dirty(self):
        (self.work / ".gitignore").write_text("go.work\n")
        git(self.work, "add", ".gitignore")
        git(self.work, "commit", "-qm", "ignore")
        self.old = git(self.work, "rev-parse", "HEAD")
        head = self.commit()
        (self.work / "go.work").write_text("setup output\n")
        proc, result = self.run_gate()
        self.assertEqual(result, {"outcome": "validated", "validated_sha": head}, proc.stderr)

    def test_no_new_commit_is_not_a_candidate(self):
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result, {"outcome": "no-candidate", "validated_sha": ""})
        self.assertEqual(self.hook_runs(), 0)

    def test_uncommitted_tracked_change_with_no_commit_gets_a_repair_turn(self):
        # The agent's commit was rejected by pre-commit and its fix stayed in the tree.
        (self.work / "f").write_text("fixed but not committed\n")
        self.turn(1, 'git commit -qam "commit the fix"')
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result["outcome"], "validated")
        self.assertEqual(self.codex_runs(), 1)

    def test_staged_change_hidden_by_a_restored_worktree_is_still_a_change(self):
        (self.work / "f").write_text("staged edit\n")
        git(self.work, "add", "f")
        (self.work / "f").write_text("base\n")
        self.turn(1, "git reset -q")
        proc, result = self.run_gate()
        self.assertEqual(result["outcome"], "no-candidate", proc.stderr)
        self.assertEqual(self.codex_runs(), 1)

    def test_repair_turn_needs_time_left_to_run_the_hook_again(self):
        self.commit()
        self.hook(1, "echo FAIL; exit 1")
        proc, result = self.run_gate(run_cap=5, resume_cap=20, deadline=4)
        self.assertEqual(result["outcome"], "deadline", proc.stderr)
        self.assertEqual(self.codex_runs(), 0)

    def test_repair_prompt_names_the_full_hook_output_and_first_error(self):
        self.commit()
        self.hook(1, 'echo "ERROR: first problem"; exit 1')
        self.turn(1, 'echo x > f; git commit -qam retry')
        self.run_gate()
        args = (self.stub / "codex.args.1").read_text()
        self.assertIn("First error line: ERROR: first problem", args)
        self.assertIn("the whole output is in", args)

    def test_untracked_files_alone_do_not_stop_a_no_candidate_pass(self):
        (self.work / "scratch.txt").write_text("notes\n")
        proc, result = self.run_gate()
        self.assertEqual(result["outcome"], "no-candidate", proc.stderr)
        self.assertEqual(self.codex_runs(), 0)

    def test_repair_that_returns_to_the_original_sha_is_not_a_candidate(self):
        self.commit("bad\n")
        self.hook(1, "exit 1")
        self.turn(1, f"git reset -q --hard {self.old}")
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result["outcome"], "no-candidate")
        self.assertEqual(self.hook_runs(), 1)

    def test_head_that_does_not_descend_from_the_old_sha_is_refused(self):
        git(self.work, "checkout", "-q", "--orphan", "other")
        git(self.work, "commit", "-qm", "unrelated", "--allow-empty")
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "not-descendant")
        self.assertEqual(self.hook_runs(), 0)

    def test_hook_that_dirties_the_tree_is_repaired_then_validated(self):
        self.commit()
        self.hook(1, 'echo generated > generated.txt')
        self.turn(1, 'git add generated.txt; git commit -qm "commit generated file"')
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(result["outcome"], "validated")
        self.assertEqual(self.hook_runs(), 2)

    def test_hook_that_dirties_the_tree_without_repair_turns_fails(self):
        self.commit()
        self.hook(1, 'echo generated > generated.txt')
        proc, result = self.run_gate(repair_turns=0)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "hook-dirtied-tree")

    def test_hook_that_moves_head_is_terminal(self):
        self.commit()
        self.hook(1, 'git commit -q --allow-empty -m "hook commit"')
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "hook-moved-head")
        self.assertEqual(self.codex_runs(), 0)

    def test_abandon_is_terminal(self):
        self.commit()
        self.hook(1, 'echo "ERROR: dial tcp: network is unreachable"; exit 1')
        self.turn(1, "", "I cannot fix a network fault.\nGATE: abandon the runner has no network\n")
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "abandoned")
        self.assertIn("hook-gate failed (abandoned)", proc.stderr)
        self.assertNotIn("the runner has no network", proc.stdout + proc.stderr + self.log.read_text())
        self.assertEqual(self.hook_runs(), 1)

    def test_resume_that_changes_nothing_is_terminal(self):
        self.commit()
        self.hook(1, "echo FAIL; exit 1")
        self.turn(1, "")
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "resume-no-change")
        self.assertEqual(self.hook_runs(), 1)

    def test_resume_that_only_edits_an_untracked_file_counts_as_a_change(self):
        # The content hash sees an edit that `git status` would show identically.
        self.commit()
        (self.work / "stray.txt").write_text("one\n")
        self.turn(1, 'echo two > stray.txt')
        self.turn(2, 'git add stray.txt; git commit -qm stray')
        proc, result = self.run_gate()
        self.assertEqual(result["outcome"], "validated", proc.stderr)
        self.assertEqual(self.codex_runs(), 2)

    def test_missing_session_id_cannot_resume(self):
        self.output.write_text('{"type":"turn.started"}\n')
        self.commit()
        self.hook(1, "echo FAIL; exit 1")
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "resume-failed")
        self.assertEqual(self.codex_runs(), 0)

    def test_failed_resume_is_terminal(self):
        self.commit()
        self.hook(1, "echo FAIL; exit 1")
        self.turn(1, "exit 3")
        proc, result = self.run_gate()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "resume-failed")

    def test_timeout_during_the_hook_is_terminal(self):
        self.commit()
        self.hook(1, "sleep 30")
        proc, result = self.run_gate(run_cap=1)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "hook-timeout")

    def test_hook_that_ignores_sigterm_is_still_stopped(self):
        self.commit()
        self.hook(1, 'trap "" TERM; sleep 60')
        proc, result = self.run_gate(run_cap=1)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "hook-timeout")

    def test_hook_output_cannot_act_as_a_workflow_command(self):
        self.commit()
        self.hook(1, 'echo "::error::forged"; echo "::set-output name=x::y"')
        proc, result = self.run_gate()
        self.assertEqual(result["outcome"], "validated")
        lines = proc.stdout.splitlines() + proc.stderr.splitlines()
        # The runner trims leading spaces before it parses a workflow command.
        self.assertFalse([l for l in lines if l.lstrip().startswith("::")])
        self.assertNotIn("::error::forged", self.log.read_text())

    def test_timeout_during_a_resume_is_terminal(self):
        self.commit()
        self.hook(1, "echo FAIL; exit 1")
        self.turn(1, "sleep 30")
        proc, result = self.run_gate(resume_cap=1)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "resume-timeout")

    def test_spent_deadline_ends_before_the_hook_runs(self):
        self.commit()
        proc, result = self.run_gate(deadline=-5)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(result["outcome"], "deadline")
        self.assertEqual(self.hook_runs(), 0)

    def test_hook_output_stays_out_of_public_logs(self):
        self.commit()
        self.hook(1, 'echo "warming up"; echo "ERROR: go vet failed"; exit 1')
        proc, result = self.run_gate(repair_turns=0)
        self.assertNotIn("go vet failed", proc.stdout + proc.stderr + self.log.read_text())
        self.assertIn("hook-gate failed (hook-failed)", proc.stderr)


class PrePushHelperTest(unittest.TestCase):
    """run-pre-push-hook.sh hands the hook what git hands it on `git push <sha>:<ref>`."""

    def test_arguments_and_stdin_match_a_real_push(self):
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp, True)
        remote = tmp / "remote.git"
        subprocess.run(["git", "init", "-q", "--bare", str(remote)], check=True)
        work = tmp / "work"
        subprocess.run(["git", "init", "-q", "-b", "main", str(work)], check=True)
        git(work, "remote", "add", "origin", str(remote))
        (work / ".githooks").mkdir()
        record = tmp / "record"
        executable(work / ".githooks/pre-push", textwrap.dedent(f"""\
            #!/bin/sh
            {{ echo "ARGV: $*"; cat; }} > "{record}"
            """))
        git(work, "config", "core.hooksPath", ".githooks")
        git(work, "commit", "-q", "--allow-empty", "-m", "base")
        git(work, "push", "-q", "origin", "HEAD:refs/heads/br")
        old = git(work, "rev-parse", "HEAD")
        git(work, "commit", "-q", "--allow-empty", "-m", "fix")
        new = git(work, "rev-parse", "HEAD")

        git(work, "push", "-q", "origin", f"{new}:refs/heads/br")
        real = record.read_text()
        record.unlink()
        subprocess.run(["bash", str(HELPER), old, new, "refs/heads/br"],
                       cwd=work, check=True, capture_output=True)
        self.assertEqual(record.read_text(), real)
        self.assertIn(f"{new} {new} refs/heads/br {old}", real)


class PrePushRenameTest(unittest.TestCase):
    """A rename must not hide the removal of a file that needs the full suite."""

    def test_code_moved_into_docs_runs_the_full_suite(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, stub = Path(tmp, "repo"), Path(tmp, "stub")
            repo.mkdir()
            stub.mkdir()
            shutil.copytree(ROOT / ".githooks", repo / ".githooks")
            executable(stub / "make", '#!/bin/sh\necho "$1" >> "$STUB/targets"\n')
            git(repo, "init", "-q")
            (repo / "tool.go").write_text("package tool\n\n// Text that stays the same.\n")
            git(repo, "add", ".")
            git(repo, "commit", "-q", "-m", "initial")
            old = git(repo, "rev-parse", "HEAD")
            (repo / "docs").mkdir()
            git(repo, "mv", "tool.go", "docs/tool.md")
            git(repo, "commit", "-q", "-m", "move")
            new = git(repo, "rev-parse", "HEAD")
            subprocess.run(
                [str(repo / ".githooks/pre-push"), "origin", "url"], cwd=repo, check=True, capture_output=True,
                input=f"refs/heads/x {new} refs/heads/x {old}\n", text=True,
                env={**os.environ, "PATH": f"{stub}:{os.environ['PATH']}", "STUB": str(stub)},
            )
            self.assertEqual((stub / "targets").read_text().split(), ["pre-push"])

    def test_ci_classifies_both_sides_of_a_rename(self):
        workflow = (ROOT / ".github/workflows/pr-tests.yml").read_text()
        self.assertIn('git diff --no-renames --name-only "$BASE_SHA...$HEAD_SHA"', workflow)


class ActionResultHandoffTest(unittest.TestCase):
    """The Run agent step reads the gate result only from a container that exited 0."""

    snippet = ACTION.split("        # Read the gate result only", 1)[1].split("        # Copy the staged output", 1)[0]
    snippet = "# Read the gate result only" + snippet

    def run_snippet(self, docker_exit, result_text, gate="true"):
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp, True)
        result = tmp / "result"
        if result_text is not None:
            result.write_text(result_text)
        out = tmp / "out"
        out.write_text("")
        script = f'DOCKER_EXIT={docker_exit}\n{self.snippet}\necho "exit=$DOCKER_EXIT"\n'
        proc = subprocess.run(
            ["bash", "-c", script],
            env=dict(os.environ, CI_AGENT_HOOK_GATE=gate, HOOK_RESULT_FILE=str(result),
                     GITHUB_OUTPUT=str(out)),
            capture_output=True, text=True,
        )
        outputs = dict(line.split("=", 1) for line in out.read_text().splitlines())
        return proc, outputs

    def test_validated_result_is_exposed(self):
        sha = "a" * 40
        proc, outputs = self.run_snippet(0, f"outcome=validated\nvalidated_sha={sha}\n")
        self.assertEqual(outputs, {"gate_outcome": "validated", "validated_sha": sha})
        self.assertIn("exit=0", proc.stdout)

    def test_no_candidate_exposes_no_sha(self):
        proc, outputs = self.run_snippet(0, "outcome=no-candidate\nvalidated_sha=\n")
        self.assertEqual(outputs, {"gate_outcome": "no-candidate", "validated_sha": ""})

    def test_failed_container_with_a_result_file_exposes_nothing(self):
        proc, outputs = self.run_snippet(1, f"outcome=validated\nvalidated_sha={'a' * 40}\n")
        self.assertEqual(outputs, {"gate_outcome": "", "validated_sha": ""})
        self.assertIn("exit=1", proc.stdout)

    def test_missing_or_bad_result_fails_the_step(self):
        for text in (None, "outcome=validated\nvalidated_sha=nothex\n", "outcome=hook-failed\nvalidated_sha=\n"):
            with self.subTest(text=text):
                proc, outputs = self.run_snippet(0, text)
                self.assertEqual(outputs, {"gate_outcome": "", "validated_sha": ""})
                self.assertIn("exit=1", proc.stdout)

    def test_gate_off_exposes_nothing_and_keeps_the_exit_code(self):
        proc, outputs = self.run_snippet(0, None, gate="false")
        self.assertEqual(outputs, {"gate_outcome": "", "validated_sha": ""})
        self.assertIn("exit=0", proc.stdout)


def job_text(workflow, name):
    """The text of one job: from its header to the next top-level job."""
    body = workflow.split(f"\n  {name}:\n", 1)[1]
    import re
    return re.split(r"\n  [a-z][a-z0-9-]*:\n", body, maxsplit=1)[0]


class CommittingJobsWiringTest(unittest.TestCase):
    JOBS = (
        (ASSISTANT, "resolve-issue"),
        (ASSISTANT, "resolve-pr-conflicts"),
        (REVIEW, "resolve-merge-conflicts"),
        (REVIEW, "fix-test-failures"),
        (REVIEW, "implement-blockers"),
    )

    def test_every_committing_agent_job_runs_the_setup_command(self):
        for workflow, name in self.JOBS:
            with self.subTest(name):
                self.assertIn("setup_command: ${{ inputs.setup_command }}", job_text(workflow, name))

    def test_only_repair_jobs_start_after_a_failed_setup(self):
        repair = {"resolve-pr-conflicts", "resolve-merge-conflicts", "fix-test-failures"}
        for workflow, name in self.JOBS:
            with self.subTest(name):
                self.assertEqual("setup_required: 'false'" in job_text(workflow, name), name in repair)

    def test_fix_job_gates_the_agent_commit_and_publishes_the_validated_sha(self):
        job = job_text(REVIEW, "fix-test-failures")
        agent = job.split("- name: Run agent to fix test failures", 1)[1].split("- name: Push fix", 1)[0]
        self.assertIn("hook_gate: 'true'", agent)
        self.assertIn("hook_expected_old_sha: ${{ needs.get-context.outputs.triggering_sha }}", agent)
        self.assertIn("hook_dest_ref: refs/heads/${{ needs.get-context.outputs.head_ref }}", agent)
        push = job.split("- name: Push fix if PR head has not moved", 1)[1].split("- name: Trigger PR Tests", 1)[0]
        self.assertIn("VALIDATED_SHA: ${{ steps.ai-fix.outputs.validated_sha }}", push)
        self.assertIn("-c core.hooksPath=/dev/null", push)
        self.assertIn('--force-with-lease="refs/heads/$HEAD_REF:$TRIGGERING_SHA"', push)
        self.assertIn('origin "$VALIDATED_SHA:refs/heads/$HEAD_REF"', push)
        self.assertNotIn('push origin "$LOCAL_HEAD', push)

    def test_implementation_job_gates_the_agent_commit_and_publishes_the_validated_sha(self):
        job = job_text(REVIEW, "implement-blockers")
        agent = job.split("- name: Run agent to implement the unfixed blockers", 1)[1].split("- name: Push", 1)[0]
        self.assertIn("hook_gate: 'true'", agent)
        self.assertIn("hook_expected_old_sha: ${{ steps.head-check.outputs.start_sha }}", agent)
        self.assertIn("hook_dest_ref: refs/heads/${{ needs.get-context.outputs.head_ref }}", agent)
        self.assertIn("AI_TOOL=codex", agent)
        push = job.split("- name: Push the implementation if the PR head has not moved", 1)[1]
        push = push.split("- name: Post the implementation report", 1)[0]
        self.assertIn("VALIDATED_SHA: ${{ steps.implement.outputs.validated_sha }}", push)
        self.assertIn("-c core.hooksPath=/dev/null", push)
        self.assertIn('--force-with-lease="refs/heads/$HEAD_REF:$START_SHA"', push)
        self.assertIn('origin "$VALIDATED_SHA:refs/heads/$HEAD_REF"', push)

    def test_runner_never_runs_the_hooks_for_the_fix_push(self):
        # No runner step of a gated job calls the hook or sets the hooks path on.
        for name in ("fix-test-failures", "implement-blockers"):
            with self.subTest(name):
                job = job_text(REVIEW, name)
                self.assertNotIn(".githooks/pre-push", job)
                self.assertNotIn("run-pre-push-hook", job)

    def test_agent_cannot_edit_the_gate_that_judges_it(self):
        self.assertIn('-v "$CI_AGENT_TOOLS_DIR:/tmp/ci-agent-tools:ro"', ACTION)
        self.assertIn('bash "$TOOLS/hook-gate.sh"', ACTION)
        self.assertIn('HOOK_HELPER="$TOOLS/run-pre-push-hook.sh"', ACTION)

    def test_direct_push_prompts_require_clean_tree_and_final_hook_run(self):
        prompts = ROOT / ".github/ci/prompts"
        for name in ("resolve-issue", "resolve-pr-conflicts"):
            with self.subTest(name):
                text = (prompts / f"{name}.md").read_text()
                self.assertIn("git status --porcelain", text)
                self.assertIn("make pre-commit", text)
        conflicts = (prompts / "resolve-pr-conflicts.md").read_text()
        # A merge keeps the reviewed commits, so a GO can carry over. A rebase cannot.
        self.assertIn("git merge --no-commit --no-ff origin/${BASE_REF}", conflicts)
        self.assertIn("git push origin ${HEAD_REF}", conflicts)
        self.assertNotIn("--force", conflicts)
        self.assertNotRegex(conflicts, r"(?m)^\s+git rebase")

    def test_agents_get_the_hook_coverage_threshold(self):
        text = (ROOT / ".github/ci/prompts/fix-test-failures.md").read_text()
        self.assertIn("coverage below the minimum in REPOSITORY RULES", text)
        self.assertIn("minimum test coverage is 65%", (ROOT / ".github/ci/repo-rules.md").read_text())
        self.assertIn(">=65%", (ROOT / "Makefile").read_text())


class CiImageCodexSurfaceTest(unittest.TestCase):
    """The pinned CI image's codex has the resume flags the gate uses.

    Runs only when docker and the image are present (set CI_IMAGE_SMOKE_IMAGE
    to use another tag). A real model turn and resume need the LiteLLM gateway,
    so they are not part of the unit tests.
    """

    IMAGE = os.environ.get("CI_IMAGE_SMOKE_IMAGE", "ghcr.io/nickborgers/home-automation-ci:latest")

    def test_resume_accepts_json_output_file_and_bypass_flags(self):
        if not shutil.which("docker"):
            self.skipTest("no docker")
        have = subprocess.run(["docker", "image", "inspect", self.IMAGE], capture_output=True)
        if have.returncode != 0:
            self.skipTest(f"{self.IMAGE} is not present")
        help_text = subprocess.run(
            ["docker", "run", "--rm", "--entrypoint", "codex", self.IMAGE, "exec", "resume", "--help"],
            capture_output=True, text=True, timeout=300,
        ).stdout
        for flag in ("--json", "--output-last-message", "--dangerously-bypass-approvals-and-sandbox"):
            self.assertIn(flag, help_text)


if __name__ == "__main__":
    unittest.main()
