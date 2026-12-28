"""Table test for review_tier.py: any doubt gives the full review."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import review_tier
import test_ai_code_review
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
            "test data and a diagram source": (
                change("homeautomation-go/internal/plugins/tv/testdata/a.json"), change("docs/a.mmd")),
            "comment that names a lock": (change(PLUGIN, ["// hold mu.Lock() here"]),),
            "one line of the Makefile": (change("Makefile", ["\tgo test ./..."], ["\tgo test ."]),),
            "low-risk files at both limits": (
                change("Makefile", many(10)), change("homeautomation-go/test/integration/mock.go", many(10))),
            "a plugin and the Makefile": (change(PLUGIN), change("Makefile")),
            "60 lines that add lock calls around existing code": (
                change(PLUGIN, ["m.mu.Lock()", "defer m.mu.Unlock()", *many(56), "m.mu.RLock()", "m.mu.RUnlock()"]),),
            "a lock call that only changes its indentation": (change(PLUGIN, ["\t\tm.mu.Lock()"], ["\tm.mu.Lock()"]),),
            "a new handler signature in an existing subscription": (
                change(PLUGIN, ['m.subHelper.SubscribeToState("a", func(_ string, old, new any) {'],
                       ['m.subHelper.SubscribeToState("a", func(_ string, _, new any) {']),),
            "ordinary calls that resemble concurrency": (
                change(PLUGIN, ["if a.LastChanged.After(b.LastChanged) {", "m.StartPlayback(ctx)",
                                "f(context.Background())"]),),
        }
        for name, changes in cases.items():
            with self.subTest(name):
                self.check("small", *changes)

    def test_size_limits_count_removed_lines(self):
        self.check("full", change(PLUGIN, many(61)))
        self.check("full", change(PLUGIN, many(30), many(31)))
        self.check("full", change(PLUGIN, many(1)), change(SCENARIO, many(250)))
        self.check("full", change("configs/tv.yaml", many(61)))

    def test_low_risk_files_have_their_own_limits(self):
        self.check("full", change("Makefile", many(21)))
        self.check("full", change(PLUGIN), change("Makefile", many(21)))
        self.check("full", *(change(f"{name}/Makefile") for name in "abc"))

    def test_fix_round(self):
        go = "homeautomation-go/"
        music = go + "internal/plugins/music/manager.go"
        critical = [go + "internal/plugins/security/"]
        small = {
            "a few lines": (change(PLUGIN, many(5)),),
            "more than one plugin": (change(PLUGIN), change(music)),
            "at both limits": (change(PLUGIN, many(100)), change(SCENARIO, many(200))),
        }
        for name, changes in small.items():
            with self.subTest(name):
                self.check("small", *changes, critical=critical, fix_round=True)
        full = {
            "production limit": (change(PLUGIN, many(101)),),
            "total limit": (change(SCENARIO, many(301)),),
            "critical path": (change(critical[0] + "a.go"),),
            "shared code": (change(go + "internal/state/manager.go"),),
            "pipeline": (change(".github/scripts/a.py"),),
            "new goroutine": (change(PLUGIN, ["go m.run()"]),),
            "lifecycle": (change(PLUGIN, ["m.timer.Stop()"]),),
            "empty delta": ("",),
        }
        for name, changes in full.items():
            with self.subTest(name):
                self.check("full", *changes, critical=critical, fix_round=True)
        self.check("full", change(PLUGIN), fix_round=True, merge_commit=True)

    def test_fix_round_with_only_prose_is_small_everywhere(self):
        go = "homeautomation-go/"
        security, state = go + "internal/plugins/security/", go + "internal/state/manager.go"
        critical = [security]
        comment = ["// hold mu.Lock() here", "//", "", "\t// go m.run()"]
        prose = {
            "doc": change("docs/flows/SECURITY.md", many(150)),
            "doc under a critical path": change(security + "README.md"),
            "comments under a critical path": change(security + "a.go", comment, ["\t// old text"]),
            "comments in shared code": change(state, comment),
            "comments in a test": change(security + "a_test.go", comment),
        }
        for name, diff in [*prose.items(), ("all of them", "".join(prose.values()))]:
            with self.subTest(name):
                self.check("small", diff, critical=critical, fix_round=True)
        self.assertEqual(review_tier.decide(change(state, comment), fix_round=True)[1],
                         "fix round, 4 changed lines, only docs and comments")
        # The exception is for fix rounds only.
        self.check("full", prose["comments under a critical path"], critical=critical)
        self.check("full", prose["comments in shared code"])
        rename = f"diff --git a/{state} b/{state.replace('manager', 'other')}\nsimilarity index 100%\n"
        mode = f"diff --git a/{state} b/{state}\nold mode 100644\nnew mode 100755\n"
        full = {
            "one code line": change(state, [*comment, "x := 1"]),
            "code that became a comment": change(state, ["// x := 1"], ["x := 1"]),
            "comment behind code": change(state, ["x := 1 // text"]),
            "block comment": change(state, ["/* text */"]),
            "prose with code elsewhere": prose["doc"] + change(state),
            "rename": rename, "mode change": mode, "prose and a rename": prose["doc"] + rename,
            "agent prompt": change(".github/ci/prompts/a.md"), "agent rules": change("AGENTS.md"),
            "workflow comment": change(".github/workflows/a.yml", ["# text"]),
            "script comment": change("scripts/a.sh", ["# text"]),
            "too long": change("docs/a.md", many(301)), "empty": "",
        }
        for line in ("//go:build linux", "//go:embed a.html", "//nolint:errcheck", "// +build linux", "// #cgo CFLAGS: -g",
                     "// Output: 1", "// Unordered output:"):
            full[line] = change(state, [line])
        for name, diff in full.items():
            with self.subTest(name):
                self.check("full", diff, critical=critical, fix_round=True)
        self.check("full", prose["doc"], fix_round=True, merge_commit=True)

    def test_reason_names_the_fix_round(self):
        self.assertEqual(review_tier.decide(change(PLUGIN, many(5)), fix_round=True),
                         ("small", "fix round, 5 changed lines, 5 of them production"))
        self.assertEqual(review_tier.decide(change(PLUGIN, many(101)), fix_round=True),
                         ("full", "fix round, 101 changed production lines, more than 100"))

    def test_paths_outside_one_plugin_are_full(self):
        go = "homeautomation-go/"
        for path in ("internal/plugins/music/manager.go", "internal/state/manager.go", "internal/ha/client.go",
                     "internal/shadowstate/types.go", "internal/config/loader.go", "pkg/plugin/plugin.go",
                     "cmd/app/run.go", "internal/plugins/registry.go", "go.mod", "Dockerfile"):
            with self.subTest(path):
                self.check("full", change(PLUGIN), change(go + path))
        for path in (".github/workflows/a.yml", ".github/ci/prompts/a.md", ".github/a_test.go", ".githooks/pre-push",
                     ".devcontainer/Dockerfile", ".github/Makefile", "scripts/a.sh", "AGENTS.md", "CLAUDE.md",
                     "homeautomation-go/internal/state/test/a.go", "package.json",
                     # The place does not make a file a doc, a test or a config.
                     "docs/run.sh", "docs/gen.py", "homeautomation-go/internal/state/testdata/a.go",
                     "homeautomation-go/internal/state/testdata/run.sh",
                     "homeautomation-go/test/integration/Dockerfile", "configs/run.sh"):
            with self.subTest(path):
                self.check("full", change(path))

    def test_removed_lock_call_and_changed_subscription_are_full(self):
        lock, subscribe = "m.mu.Lock()", 'm.subHelper.SubscribeToState("dayPhase", m.onPhase)'
        for name, added, removed in (
                ("lock removed", [], [lock]), ("weaker lock", ["m.mu.RLock()"], [lock]),
                ("other lock", ["m.other.Lock()"], [lock]),
                ("defer dropped", ["m.mu.Unlock()"], ["defer m.mu.Unlock()"]),
                ("two locks become one", [lock], [lock, lock]),
                ("subscription added", [subscribe], []), ("subscription removed", [], [subscribe]),
                ("other key", [subscribe.replace("dayPhase", "sunEvent")], [subscribe]),
                ("unsubscribe added", ["m.sub.Unsubscribe()"], [])):
            with self.subTest(name):
                self.check("full", change(PLUGIN, ["x := 1", *added], removed))

    def test_concurrent_structure_in_production_code_is_full_also_when_removed(self):
        for line in ("go m.apply()", "go func() {", "mu sync.RWMutex", "func (m *Manager) Start() error {",
                     "func (m *Manager) Stop() {", "if err := m.helper.Start(); err != nil {", "s.Shutdown(ctx)",
                     "cancel context.CancelFunc", "<-m.clock.After(d)", "t := time.NewTicker(d)",
                     "ch := make(chan int)", "case <-done:", "select {", "time.AfterFunc(d, f)", "<-time.After(d)",
                     "time.Sleep(d)", "ctx, cancel := context.WithTimeout(ctx, d)", '"sync"',
                     "n atomic.Int64", "atomic.AddInt64(&n, 1)", "t := m.clock.NewTimer(d)",
                     "m.wg.Wait()", "m.wg.Add(1)", "wg.Done()", "close(m.stopChan)", "m.last.Swap(x)",
                     "m.n.CompareAndSwap(1, 2)", "m.once.Do(f)",
                     "m.timer.Stop()", "m.timer.Reset(d)", "timer *time.Timer", "tick *time.Ticker", "m.cancel()",
                     "cancelPending()", "m.cancelHold(x)", "go handlers[i]()", "if x { go run() }",
                     "m.mu.TryLock()", "g.Go(run)", "v, ok := m.seen.LoadOrStore(k, 1)", "m.seen.LoadAndDelete(k)",
                     "m.cond.Broadcast()", "m.cond.Signal()"):
            with self.subTest(line):
                self.check("full", change(PLUGIN, [line]))
                self.check("full", change(PLUGIN, ["x := 1"], [line]))

    def test_edits_to_existing_atomic_accesses_are_full(self):
        lighting = "homeautomation-go/internal/plugins/lighting/luxcontrol.go"
        for old, new in (
                ("if m.luxSensorOffline.Load() {", "if !m.luxSensorOffline.Load() {"),
                ("m.luxSensorOffline.Store(false)", "m.luxSensorOffline.Store(true)")):
            for fix_round in (False, True):
                with self.subTest(line=new, fix_round=fix_round):
                    self.check("full", change(lighting, [new], [old]), fix_round=fix_round)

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

    def test_critical_path_is_full(self):
        critical = ["homeautomation-go/internal/plugins/tv/"]
        for path in (PLUGIN, PLUGIN.replace(".go", "_test.go")):
            self.check("full", change(path), critical=critical)
        self.check("small", change(PLUGIN.replace("/tv/", "/tvguide/")), critical=critical)

    def test_critical_paths_of_this_repository_exist(self):
        root = Path(review_tier.__file__).parents[2]
        lines = (root / ".github/ci/critical-paths.txt").read_text().splitlines()
        paths = [line for line in lines if line and not line.startswith("#")]
        self.assertTrue(paths)
        for path in paths:
            with self.subTest(path):
                self.assertTrue(path.endswith("/") and (root / path).is_dir())

    def test_merge_commit_is_full(self):
        self.check("full", change(PLUGIN), merge_commit=True)

    def test_diff_text_in_the_content_is_not_read_as_a_header(self):
        # The hunk counts decide where a file ends, so content cannot hide a file or invent one.
        self.check("small", change("docs/a.md", ["++ b/go.mod", "diff --git a/go.mod b/go.mod"],
                                   ["-- a/go.mod"]))
        self.check("full", change("docs/a.md", ["@@ -1,500 +1,500 @@"]), change("go.mod"))


class TierStepTest(unittest.TestCase):
    """The get-context step gives the script the diff of the round and falls back to full."""

    GH = """case "$*" in
  "pr diff 7 --repo o/r") cat "$DIFF" ;;
  "api repos/o/r/compare/$LAST_SHA...$HEAD_SHA --jq .status") echo "$COMPARE_STATUS" ;;
  "api -H Accept: application/vnd.github.diff repos/o/r/compare/$LAST_SHA...$HEAD_SHA") cat "$DELTA" ;;
  "api -H Accept: application/vnd.github.raw repos/o/r/contents/.github/ci/critical-paths.txt")
    [ -z "$CRITICAL_ERROR" ] || { echo "gh: $CRITICAL_ERROR" >&2; exit 1; }
    printf '%b' "$CRITICAL" ;;
  "api --paginate repos/o/r/pulls/7/commits?per_page=100 --jq "*) printf '%b' "$COMMITS" ;;
esac
"""

    def run_step(self, diff=None, commits=f"{SHA_A} 1\\n", last="", gh=GH, critical="", critical_error="",
                 review_round="1", delta="", status="ahead"):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "diff").write_text(change(PLUGIN) if diff is None else diff)
            Path(tmp, "delta").write_text(delta)
            output = Path(tmp, "out")
            env = dict(os.environ, PATH=f"{fake_bin(tmp, gh)}:{os.environ['PATH']}", GITHUB_OUTPUT=str(output),
                       GITHUB_REPOSITORY="o/r", PR_NUMBER="7", RUNNER_TEMP=tmp, DIFF=str(Path(tmp, "diff")),
                       COMMITS=commits, LAST_SHA=last, CRITICAL=critical, CRITICAL_ERROR=critical_error,
                       REVIEW_ROUND=review_round, HEAD_SHA=SHA_C, DELTA=str(Path(tmp, "delta")), COMPARE_STATUS=status)
            result = subprocess.run(["bash", "-e", "-c", step_run_block("Decide the review tier")],
                                    cwd=review_tier.__file__.split("/.github/")[0], env=env,
                                    capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            return read_outputs(output)

    def test_small_and_full(self):
        self.assertEqual(self.run_step()["tier"], "small")
        outputs = self.run_step(change("go.mod"))
        self.assertEqual(outputs, {"tier": "full", "reason": "go.mod is shared code"})

    def test_a_later_round_is_judged_by_the_changes_since_the_last_one(self):
        whole, delta = change("go.mod", many(500)), change(PLUGIN, many(3))
        fix = dict(diff=whole, delta=delta, last=SHA_A, review_round="2")
        self.assertEqual(self.run_step(**fix),
                         {"tier": "small", "reason": "fix round, 3 changed lines, 3 of them production"})
        critical = f"{PLUGIN.rsplit('/', 1)[0]}/\\n"
        for name, change_of in {
                "critical path in the delta": dict(critical=critical),
                "large delta": dict(delta=change(PLUGIN, many(101))),
                "rewritten branch": dict(status="diverged"), "empty delta": dict(delta=""),
                "merge commit": dict(commits=f"{SHA_A} 1\\n{SHA_B} 2\\n"),
                "push after a GO": dict(review_round="1"), "no last commit": dict(last=""),
                "status fails": dict(gh=self.GH.replace('echo "$COMPARE_STATUS"', "exit 1")),
                "delta fails": dict(gh=self.GH.replace('cat "$DELTA"', 'cat "$DELTA"; exit 1'))}.items():
            with self.subTest(name):
                self.assertEqual(self.run_step(**{**fix, **change_of})["tier"], "full")

    def test_prose_fix_on_a_critical_path_gets_the_small_tier(self):
        # Round 1 kept only documentation blockers. The stop rule hands them off, and the fix is prose.
        self.assertEqual(test_ai_code_review.StopReviewLoopTest().rule(1, unfixed="1")["hand_off"], "true")
        fix = dict(diff=change(PLUGIN, many(500)), delta=change("docs/flows/TV.md") + change(PLUGIN, ["// text"]),
                   last=SHA_A, critical=f"{PLUGIN.rsplit('/', 1)[0]}/\\n")
        self.assertEqual(self.run_step(**fix, review_round="2"),
                         {"tier": "small", "reason": "fix round, 2 changed lines, only docs and comments"})
        self.assertEqual(self.run_step(**fix, review_round="1")["tier"], "full")
        self.assertIn("change only docs and comments",
                      (Path(review_tier.__file__).parents[1] / "ci/prompts/implement-blockers.md").read_text())

    def test_only_a_merge_commit_after_the_last_round_counts(self):
        commits = f"{SHA_A} 1\\n{SHA_B} 2\\n{SHA_C} 1\\n"
        self.assertEqual(self.run_step(commits=commits, last=SHA_A)["tier"], "full")
        self.assertEqual(self.run_step(commits=commits)["tier"], "full")
        self.assertEqual(self.run_step(commits=commits, last=SHA_B)["tier"], "small")

    def test_critical_paths_come_from_the_repository_and_only_a_missing_file_means_none(self):
        listed = f"# why\\n\\n{PLUGIN.rsplit('/', 1)[0]}/\\n"
        self.assertEqual(self.run_step(critical=listed),
                         {"tier": "full", "reason": "a critical path of this repository changed"})
        self.assertEqual(self.run_step(critical="# only a comment\\n")["tier"], "small")
        self.assertEqual(self.run_step(critical_error="Not Found (HTTP 404)")["tier"], "small")
        self.assertEqual(self.run_step(critical_error="Server Error (HTTP 502)")["tier"], "full")

    def test_any_failure_gives_full(self):
        for name, gh in (("diff", "exit 1\n"), ("partial diff", self.GH.replace('cat "$DIFF"', 'cat "$DIFF"; exit 1')),
                         ("commits", '[ "$1" = pr ] && cat "$DIFF" || exit 1\n')):
            with self.subTest(name):
                self.assertEqual(self.run_step(gh=gh)["tier"], "full")

    def test_wiring(self):
        step = workflow_step("Decide the review tier")
        self.assertIn("steps.classify-files.outputs.config_only != 'true'", step)
        self.assertIn("LAST_SHA: ${{ steps.review-round.outputs.last_sha }}", step)
        self.assertIn("REVIEW_ROUND: ${{ steps.review-round.outputs.review_round }}", step)
        self.assertIn("HEAD_SHA: ${{ steps.pr-head.outputs.head_sha }}", step)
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
