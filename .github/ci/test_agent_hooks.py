#!/usr/bin/env python3
"""Guard tests: every CI agent that can commit gets the git hooks in its own container.

Run: make test-ci-agent-hooks

What this protects:
  * Each live `run-ci-agent` call site whose prompt commits or pushes installs the
    hooks in its `pre_script`. The agent container has Go, so the hooks work there.
  * No workflow `run:` step commits or pushes. The runner container has no Go, so a
    hook that needs Go must never run on the runner.
  * The committing prompts tell the agent how to push with the hooks active.
  * `.githooks/install-hooks.sh` really makes `git commit` and `git push` run the hooks.
"""

import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
WORKFLOWS = os.path.join(ROOT, ".github", "workflows")
PROMPTS = os.path.join(ROOT, ".github", "ci", "prompts")

# Prompts whose agent can commit or push.
COMMITTING_PROMPTS = {
    "resolve-issue.md",
    "resolve-pr-conflicts.md",
    "merge-decision.md",
    "fix-test-failures.md",
}
# Prompts whose agent only reads and comments. A new call site must be listed in
# one of the two sets, so a new agent cannot skip the hook decision by accident.
READ_ONLY_PROMPTS = {
    "deprecation-check.md",
    "review-code.md",
    "review-concurrency.md",
    "review-design.md",
    "review-docs.md",
    "review-test.md",
}
INSTALL_CMD = ".githooks/install-hooks.sh"


# `git push` or `git commit`, with global options (-C <dir>, -c k=v, --opt) in between.
GIT_WRITE = re.compile(r"\bgit(\s+(-[cC]\s+\S+|-\S+))*\s+(push|commit)\b")


def read(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


def agent_steps():
    """Yield (workflow file, prompt file name, step text) for each run-ci-agent step."""
    for name in sorted(os.listdir(WORKFLOWS)):
        if not name.endswith((".yml", ".yaml")):
            continue
        text = read(os.path.join(WORKFLOWS, name))
        # A step starts at a line "      - " (named or not) and ends at the next one.
        for step in re.split(r"(?m)^      - ", text)[1:]:
            if "uses: ./.github/actions/run-ci-agent" not in step:
                continue
            m = re.search(r"prompt_file:\s*\S*/prompts/(\S+\.md)\s*$", step, re.M)
            if not m:
                raise AssertionError(f"{name}: cannot read a literal prompt_file path in a run-ci-agent step")
            yield name, m.group(1), step


def pre_script(step):
    m = re.search(r"(?m)^( +)pre_script: \|\n((?:\1 +.*\n|\n)*)", step)
    return m.group(2) if m else ""


def has_install(script):
    """True if the script runs the installer on a line that is not a comment."""
    for line in script.splitlines():
        code = line.strip()
        if not code.startswith("#") and re.match(r"(bash|sh)\s+" + re.escape(INSTALL_CMD) + r"(\s|$)", code):
            return True
    return False


class CallSites(unittest.TestCase):
    def test_every_committing_prompt_has_a_call_site(self):
        used = {p for _, p, _ in agent_steps()}
        self.assertEqual(COMMITTING_PROMPTS - used, set(), "prompt list is stale")

    def test_every_call_site_is_classified(self):
        for wf, prompt, _ in agent_steps():
            with self.subTest(workflow=wf, prompt=prompt):
                self.assertIn(prompt, COMMITTING_PROMPTS | READ_ONLY_PROMPTS,
                              "add the prompt to COMMITTING_PROMPTS or READ_ONLY_PROMPTS")

    def test_committing_agents_install_hooks(self):
        for wf, prompt, step in agent_steps():
            if prompt not in COMMITTING_PROMPTS:
                continue
            with self.subTest(workflow=wf, prompt=prompt):
                self.assertTrue(has_install(pre_script(step)))

    def test_installed_before_the_prompt_runs(self):
        # The action sources pre_script before it expands the prompt, so a
        # pre_script that installs the hooks runs before the agent starts.
        action = read(os.path.join(ROOT, ".github", "actions", "run-ci-agent", "action.yml"))
        self.assertLess(action.index("source /tmp/ci-agent-pre-script.sh"), action.index("| envsubst"))

    def test_runner_never_commits_or_pushes(self):
        for name in sorted(os.listdir(WORKFLOWS)):
            if not name.endswith((".yml", ".yaml")):
                continue
            text = read(os.path.join(WORKFLOWS, name))
            scripts = [m.group(2) for m in re.finditer(r"(?m)^( +)run: \|[-+]?\n((?:\1 +.*\n|\n)*)", text)]
            scripts += re.findall(r"(?m)^ *(?:- )?run: (?![|>])(.+)$", text)
            for script in scripts:
                for line in script.splitlines():
                    code = line.split("#", 1)[0].strip()
                    if code.startswith(("echo ", "printf ")) and not re.search(r"[;&|]", code):
                        continue
                    with self.subTest(workflow=name, line=line):
                        self.assertIsNone(GIT_WRITE.search(code), line)


class Matchers(unittest.TestCase):
    def test_commented_install_does_not_count(self):
        self.assertFalse(has_install("# bash .githooks/install-hooks.sh\n"))
        self.assertFalse(has_install("echo bash .githooks/install-hooks.sh\n"))
        self.assertTrue(has_install("x=1\nbash .githooks/install-hooks.sh >/dev/null\n"))


    def test_git_write_matcher(self):
        for hit in ('git push', 'git -C "$W" push origin x', "git -c a=b commit -m x", "git --no-pager push"):
            self.assertTrue(GIT_WRITE.search(hit), hit)
        for miss in ("git show --format=oneline HEAD -- commit", "git log", 'echo "no git here" push'):
            self.assertFalse(GIT_WRITE.search(miss), miss)


class Prompts(unittest.TestCase):
    def test_committing_prompts_require_clean_tree_and_forbid_no_verify(self):
        for prompt in sorted(COMMITTING_PROMPTS):
            with self.subTest(prompt=prompt):
                text = read(os.path.join(PROMPTS, prompt))
                self.assertIn("git status --porcelain", text)
                self.assertIn("final\n  hook run", text)
                self.assertIn("--no-verify", text)
                self.assertIn("bash .githooks/install-hooks.sh", text)

    def test_conflict_prompt_runs_pre_commit_and_merges_without_force(self):
        # A merge keeps the reviewed commits, so an approval can carry over. A rebase cannot.
        text = read(os.path.join(PROMPTS, "resolve-pr-conflicts.md"))
        self.assertIn("make pre-commit", text)
        self.assertIn("git merge --no-commit --no-ff origin/${BASE_REF}", text)
        self.assertIn("git push origin ${HEAD_REF}", text)
        self.assertNotIn("--force", text)
        self.assertNotRegex(text, r"(?m)^\s+git rebase")

    def test_fix_prompt_matches_hook_coverage_threshold(self):
        makefile = read(os.path.join(ROOT, "Makefile"))
        text = read(os.path.join(PROMPTS, "fix-test-failures.md"))
        self.assertIn(">=65%", makefile)
        self.assertIn("coverage < 65%", text)


class InstallScript(unittest.TestCase):
    """install-hooks.sh must make git run the hooks on commit and on push."""

    def git(self, cwd, *args, check=True):
        env = dict(os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
        return subprocess.run(
            ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", *args],
            cwd=cwd, env=env, text=True, capture_output=True, check=check,
        )

    def test_hooks_run_after_install(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = os.path.join(tmp, "repo")
            bare = os.path.join(tmp, "bare.git")
            os.makedirs(os.path.join(repo, ".githooks"))
            self.git(tmp, "init", "-q", "--bare", bare)
            self.git(tmp, "init", "-q", repo)
            shutil.copy(os.path.join(ROOT, ".githooks", "install-hooks.sh"),
                        os.path.join(repo, ".githooks"))
            for name in ("pre-commit", "pre-push"):
                with open(os.path.join(repo, ".githooks", name), "w") as f:
                    f.write(f'#!/bin/bash\necho ran >> "{tmp}/{name}.log"\n')
            with open(os.path.join(repo, ".githooks", "test-cache.sh"), "w") as f:
                f.write("#!/bin/bash\n")
            subprocess.run(["bash", ".githooks/install-hooks.sh"], cwd=repo,
                           check=True, capture_output=True)
            self.git(repo, "remote", "add", "origin", bare)
            with open(os.path.join(repo, "a.txt"), "w") as f:
                f.write("a\n")
            self.git(repo, "add", "a.txt")
            self.git(repo, "commit", "-q", "-m", "x")
            self.git(repo, "push", "-q", "origin", "HEAD:refs/heads/main")
            for name in ("pre-commit", "pre-push"):
                self.assertTrue(os.path.exists(os.path.join(tmp, f"{name}.log")), name)


if __name__ == "__main__":
    sys.exit(0 if unittest.main(exit=False).result.wasSuccessful() else 1)
