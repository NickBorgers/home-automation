"""Table test for review_tier.py: any doubt gives the full review."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import review_tier
from test_ai_code_review import SHA_A, SHA_B, SHA_C, fake_bin, job_block, read_outputs, step_run_block, workflow_step

PLUGIN = "homeautomation-go/internal/plugins/tv/manager.go"
SCENARIO = "homeautomation-go/test/integration/scenario_tv_test.go"


def change(path, added=("x := 1",), removed=()):
    lines = [f"diff --git a/{path} b/{path}", f"--- a/{path}", f"+++ b/{path}",
             f"@@ -1,{len(removed) + 1} +1,{len(added) + 1} @@ func f() {{", " context"]
    return "\n".join([*lines, *("-" + line for line in removed), *("+" + line for line in added)]) + "\n"


def many(count):
    return ["x := 1"] * count


class ReviewTierTest(unittest.TestCase):
    def check(self, tier, *changes, **options):
        self.assertEqual(review_tier.decide("".join(changes), **options)[0], tier,
                         review_tier.decide("".join(changes), **options)[1])

    def test_small(self):
        cases = {
            "one plugin with test, doc and config": (
                change(PLUGIN), change(SCENARIO, many(80)), change("docs/flows/TV.md"), change("configs/tv.yaml")),
            "two files and a subdirectory of one plugin": (
                change(PLUGIN), change("homeautomation-go/internal/plugins/tv/sub/a.go")),
            "tests only": (change(PLUGIN.replace(".go", "_test.go"), many(100)),),
            "docs only": (change("README.md"),),
            "at both limits": (change(PLUGIN, many(60)), change(SCENARIO, many(190))),
            "routine test code": (
                change(PLUGIN), change(SCENARIO, ["m := tv.NewManager(context.Background(), c)", "h.mu.Lock()"])),
            "comment that names a lock": (change(PLUGIN, ["// hold mu.Lock() here"]),),
        }
        for name, changes in cases.items():
            with self.subTest(name):
                self.check("small", *changes)

    def test_size_limits_count_removed_lines(self):
        self.check("full", change(PLUGIN, many(61)))
        self.check("full", change(PLUGIN, many(30), many(31)))
        self.check("full", change(PLUGIN, many(1)), change(SCENARIO, many(250)))
        self.check("full", change("configs/tv.yaml", many(61)))

    def test_paths_outside_one_plugin_are_full(self):
        go = "homeautomation-go/"
        for path in ("internal/plugins/music/manager.go", "internal/state/manager.go", "internal/ha/client.go",
                     "internal/shadowstate/types.go", "internal/config/loader.go", "pkg/plugin/plugin.go",
                     "cmd/app/run.go", "internal/plugins/registry.go", "go.mod", "Dockerfile"):
            with self.subTest(path):
                self.check("full", change(PLUGIN), change(go + path))
        for path in (".github/workflows/a.yml", ".github/ci/prompts/a.md", ".githooks/pre-push",
                     ".devcontainer/Dockerfile", "Makefile", "scripts/a.sh", "AGENTS.md", "CLAUDE.md",
                     "homeautomation-go/Makefile"):
            with self.subTest(path):
                self.check("full", change(path))

    def test_concurrency_in_production_code_is_full_also_when_removed(self):
        for line in ("go m.apply()", "go func() {", "m.mu.Lock()", "defer m.mu.RUnlock()", "mu sync.RWMutex",
                     "ch := make(chan int)", "case <-done:", "select {", "time.AfterFunc(d, f)", "<-time.After(d)",
                     "time.Sleep(d)", "ctx, cancel := context.WithTimeout(ctx, d)", '"sync"', '"context"',
                     "n atomic.Int64", "atomic.AddInt64(&n, 1)", "t := m.clock.NewTimer(d)"):
            with self.subTest(line):
                self.check("full", change(PLUGIN, [line]))
                self.check("full", change(PLUGIN, ["x := 1"], [line]))

    def test_new_concurrent_work_in_a_test_is_full(self):
        for line in ("go func() {", "var wg sync.WaitGroup", "done := make(chan struct{})"):
            with self.subTest(line):
                self.check("full", change(PLUGIN), change(SCENARIO, [line]))

    def test_doubt_is_full(self):
        rename = f"diff --git a/homeautomation-go/internal/state/a.go b/{PLUGIN}\nsimilarity index 100%\n"
        cases = {
            "empty diff": "", "error text": "HTTP 406\n", "move out of shared code": rename,
            "binary file": "diff --git a/docs/a.png b/docs/a.png\nBinary files a/docs/a.png and b/docs/a.png differ\n",
            "quoted file name": change(PLUGIN) + 'diff --git "a/docs/\\303.md" "b/docs/\\303.md"\n',
            "cut off": change(PLUGIN, many(5)).rsplit("+", 2)[0],
        }
        for name, diff in cases.items():
            with self.subTest(name):
                self.check("full", diff)

    def test_merge_commit_is_full(self):
        self.check("full", change(PLUGIN), merge_commit=True)

    def test_diff_text_in_the_content_is_not_read_as_a_header(self):
        # The hunk counts decide where a file ends, so content cannot hide a file or invent one.
        self.check("small", change("docs/a.md", ["++ b/Makefile", "diff --git a/Makefile b/Makefile"],
                                   ["-- a/Makefile"]))
        self.check("full", change("docs/a.md", ["@@ -1,500 +1,500 @@"]), change("Makefile"))


class TierStepTest(unittest.TestCase):
    """The get-context step gives the script the whole PR diff and falls back to full."""

    GH = """case "$*" in
  "pr diff 7 --repo o/r") cat "$DIFF" ;;
  "api --paginate repos/o/r/pulls/7/commits?per_page=100 --jq "*) printf '%b' "$COMMITS" ;;
esac
"""

    def run_step(self, diff=None, commits=f"{SHA_A} 1\\n", last="", gh=GH):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "diff").write_text(change(PLUGIN) if diff is None else diff)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{fake_bin(tmp, gh)}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output),
                       GITHUB_REPOSITORY="o/r", PR_NUMBER="7", RUNNER_TEMP=tmp, DIFF=str(Path(tmp, "diff")),
                       COMMITS=commits, LAST_SHA=last)
            result = subprocess.run(["bash", "-e", "-c", step_run_block("Decide the review tier")],
                                    cwd=review_tier.__file__.split("/.github/")[0], env=env,
                                    capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            return read_outputs(output)

    def test_small_and_full(self):
        self.assertEqual(self.run_step()["tier"], "small")
        outputs = self.run_step(change("Makefile"))
        self.assertEqual(outputs, {"tier": "full", "reason": "Makefile is outside a plugin directory"})

    def test_only_a_merge_commit_after_the_last_round_counts(self):
        commits = f"{SHA_A} 1\\n{SHA_B} 2\\n{SHA_C} 1\\n"
        self.assertEqual(self.run_step(commits=commits, last=SHA_A)["tier"], "full")
        self.assertEqual(self.run_step(commits=commits)["tier"], "full")
        self.assertEqual(self.run_step(commits=commits, last=SHA_B)["tier"], "small")

    def test_any_failure_gives_full(self):
        for name, gh in (("diff", "exit 1\n"), ("commits", '[ "$1" = pr ] && cat "$DIFF" || exit 1\n')):
            with self.subTest(name):
                self.assertEqual(self.run_step(gh=gh)["tier"], "full")

    def test_wiring(self):
        step = workflow_step("Decide the review tier")
        self.assertIn("steps.classify-files.outputs.config_only != 'true'", step)
        self.assertIn("LAST_SHA: ${{ steps.review-round.outputs.last_sha }}", step)
        self.assertIn("review_tier: ${{ steps.review-tier.outputs.tier }}", job_block("get-context"))
        # The script comes from the pipeline revision, for every event.
        self.assertNotIn("if:", workflow_step("Checkout pipeline scripts for the context"))


class ScriptOutputTest(unittest.TestCase):
    def test_two_safe_lines(self):
        diff = change("evil\x07\u2028tier=small/x.go")
        out = subprocess.run([sys.executable, review_tier.__file__], input=diff.encode(), capture_output=True).stdout
        lines = out.decode().splitlines()
        self.assertEqual(len(lines), 2, json.dumps(lines))
        self.assertEqual(lines[0], "tier=full")


if __name__ == "__main__":
    unittest.main()
