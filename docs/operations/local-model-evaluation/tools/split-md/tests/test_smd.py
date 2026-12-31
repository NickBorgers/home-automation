"""Unit tests for the scripted steps. Run from split-md/: python3 -m unittest"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import smd  # noqa: E402


def mkdiff(files):
    """files: {path: [changed lines with +/- marker]}"""
    out = []
    for p, ls in files.items():
        out += [f"diff --git a/{p} b/{p}", f"--- a/{p}", f"+++ b/{p}", "@@ -1,1 +1,1 @@"] + ls
    return "\n".join(out) + "\n"


class TestTiers(unittest.TestCase):
    def test_gate_paths_go_to_cloud(self):
        for p in (".github/workflows/x.yml", ".github/ci/prompts/merge-decision.md", ".githooks/pre-push",
                  "AGENTS.md", ".claude/agents/x.md", "docs/agents/CI.md", "Makefile"):
            t = smd.risk_tier(mkdiff({p: ["+x"]}))
            self.assertEqual(t["tier"], "cloud", p)

    def test_size_limit(self):
        t = smd.risk_tier(mkdiff({"homeautomation-go/internal/plugins/tv/a.go": ["+x"] * 1001}))
        self.assertEqual(t["tier"], "cloud")
        t = smd.risk_tier(mkdiff({"homeautomation-go/internal/plugins/tv/a.go": ["+x"] * 1000}))
        self.assertEqual(t["tier"], "standard")

    def test_critical_and_standard(self):
        self.assertEqual(smd.risk_tier(mkdiff({"homeautomation-go/internal/plugins/tesla/c.go": ["+x"]}))["tier"],
                         "critical")
        self.assertEqual(smd.risk_tier(mkdiff({"docs/flows/X.md": ["+x"]}))["tier"], "standard")

    def test_empty_diff_fails_closed(self):
        self.assertEqual(smd.risk_tier("")["tier"], "cloud")

    def test_path_classes(self):
        self.assertEqual(smd.path_class("homeautomation-go/test/integration/scenario_tv_test.go"), "scenario")
        self.assertEqual(smd.path_class("homeautomation-go/internal/plugins/tesla/scenario_x_test.go"), "scenario")
        self.assertEqual(smd.path_class("homeautomation-go/internal/plugins/tv/manager_test.go"), "test")
        self.assertEqual(smd.path_class("homeautomation-go/internal/plugins/tv/manager.go"), "code")
        self.assertEqual(smd.path_class("configs/hue_config.yaml"), "config")
        self.assertEqual(smd.path_class("docs/flows/TV.md"), "docs")
        self.assertEqual(smd.path_class("README.md"), "docs")
        self.assertEqual(smd.path_class("scripts/loki-query.sh"), "tooling")
        self.assertEqual(smd.path_class("weird/file.bin"), "other")


class TestRoleRules(unittest.TestCase):
    def status(self, files):
        return {c["name"]: c["status"] for c in smd.role_rule_checks(mkdiff(files))}

    def test_code_without_scenario_or_docs(self):
        s = self.status({"homeautomation-go/internal/plugins/tv/m.go": ["+x := 1"]})
        self.assertEqual(s, {"scenario-test": "fail", "docs": "fail"})

    def test_code_with_scenario_and_docs(self):
        s = self.status({"homeautomation-go/internal/plugins/tv/m.go": ["+x := 1"],
                         "homeautomation-go/test/integration/scenario_tv_test.go": ["+t"],
                         "docs/flows/TV.md": ["+d"]})
        self.assertEqual(s, {"scenario-test": "pass", "docs": "pass"})

    def test_unit_test_is_not_a_scenario_test(self):
        s = self.status({"homeautomation-go/internal/plugins/tv/m.go": ["+x := 1"],
                         "homeautomation-go/internal/plugins/tv/m_test.go": ["+t"], "docs/a.md": ["+d"]})
        self.assertEqual(s["scenario-test"], "fail")

    def test_exceptions_from_path_classes(self):
        for files in ({"configs/hue_config.yaml": ["+a: 1"]},
                      {"docs/flows/TV.md": ["+d"]},
                      {"scripts/x.sh": ["+echo"]},
                      {"configs/a.yaml": ["+a"], "homeautomation-go/internal/plugins/tv/m_test.go": ["+t"]}):
            self.assertEqual(self.status(files), {"scenario-test": "pass", "docs": "pass"}, files)

    def test_comment_only_go_change(self):
        s = self.status({"homeautomation-go/internal/plugins/tv/m.go": ["+// new comment", "-// old", "+"]})
        self.assertEqual(s, {"scenario-test": "pass", "docs": "pass"})


REVIEW_NUMBERED = """## Test Review

### Blocking Issues

1. **The new scenario test cannot fail.** `homeautomation-go/test/integration/scenario_roompresence_test.go:687`
   says two people are home but never sets them.

   Smallest fix: call `twoPeopleHome`.

2. **Second issue.** `tracker.go:37` is wrong.

### Worth Considering

- something

### Conclusion

⚠️ Needs changes
"""

REVIEW_BULLETS = """## Code Review

### Blocking Issues
- `runner.go:1485` After an occupancy pause the robot never returns.
- `runner.go:1503` The retained deadline blocks a new wait.

Production logs corroborate the reported sequence.

### Conclusion
❌ Blocking issues
"""

REVIEW_BOLD = """## Documentation Review

### Blocking Issues

**`docs/flows/TV_BRIGHTNESS.md` documents the boost the PR removes.** The doc is stale.

- Line 21 reads `Boost[...]`.
- Line 34 ends with the old rule.

**The input-change trigger is documented as narrower.** It now re-applies on every input.

### Conclusion

⚠️ Needs changes
"""

REVIEW_NONE = """## Concurrency Review

### Blocking Issues
None. All state is under the mutex.

### Conclusion
✅ Approved
"""

REVIEW_APPROVED_ONLY = """## Code Review

✅ Approved — the fix targets the one comparison.

### Worth Considering
- a const

### Conclusion
✅ Approved"""

REVIEW_INCONSISTENT = """## Code Review

### Blocking Issues
None.

### Conclusion
⚠️ Needs changes — only the stale doc.
"""

REVIEW_UNMARKED = """## Documentation Review

### Blocking Issues

Update docs/flows/TV_BRIGHTNESS.md (diagram and holds). A maintainer would act wrongly.

Run `make validate-mermaid` after updating the flow diagram.

### Conclusion
⚠️ Needs changes
"""


class TestCollect(unittest.TestCase):
    def test_numbered_items_with_continuations(self):
        p = smd.parse_review(REVIEW_NUMBERED, "test")
        self.assertEqual(len(p["findings"]), 2)
        self.assertIn("Smallest fix", p["findings"][0]["text"])
        self.assertEqual(p["failures"], [])

    def test_bullets_and_trailing_note(self):
        p = smd.parse_review(REVIEW_BULLETS, "code")
        self.assertEqual(len(p["findings"]), 2)
        self.assertIn("corroborate", p["findings"][1]["text"])

    def test_bold_paragraph_items_keep_sub_bullets(self):
        p = smd.parse_review(REVIEW_BOLD, "docs")
        self.assertEqual(len(p["findings"]), 2)
        self.assertIn("Line 34", p["findings"][0]["text"])

    def test_none(self):
        p = smd.parse_review(REVIEW_NONE, "concurrency")
        self.assertEqual((p["findings"], p["failures"]), ([], []))

    def test_approved_without_section(self):
        p = smd.parse_review(REVIEW_APPROVED_ONLY, "code")
        self.assertEqual((p["findings"], p["failures"]), ([], []))

    def test_inconsistent_conclusion_fails(self):
        p = smd.parse_review(REVIEW_INCONSISTENT, "code")
        self.assertEqual(len(p["failures"]), 1)
        self.assertTrue(p["failures"][0].startswith("inconsistent"))

    def test_no_section_no_conclusion_fails(self):
        p = smd.parse_review("## Design Review\n\n**Alignment check:** PASS\n\n### Worth Considering\n- x\n", "design")
        self.assertTrue(p["failures"][0].startswith("unparsed"))

    def test_alignment_fail_without_items(self):
        p = smd.parse_review("## Design Review\n\n**Alignment check:** FAIL\n\n### Conclusion\n✅ Approved\n", "design")
        self.assertTrue(any("alignment" in f for f in p["failures"]))

    def test_unmarked_text_is_one_finding(self):
        p = smd.parse_review(REVIEW_UNMARKED, "docs")
        self.assertEqual(len(p["findings"]), 1)
        self.assertEqual(p["findings"][0]["format"], "unmarked")

    def test_round_missing_and_stale(self):
        c = smd.collect({"code": {"body": REVIEW_NONE, "head": "aaa"}, "test": {"body": None}},
                        ["code", "test", "docs"], "bbb")
        self.assertTrue(any("missing review: test" in f for f in c["failures"]))
        self.assertTrue(any("missing review: docs" in f for f in c["failures"]))
        self.assertTrue(any("stale review: code" in f for f in c["failures"]))

    def test_cited_files(self):
        changed = ["homeautomation-go/internal/plugins/roompresence/tracker.go"]
        tree = changed + ["homeautomation-go/test/integration/scenario_roompresence_test.go"]
        c = smd.cited_files("see `tracker.go:37` and `scenario_roompresence_test.go:687`", changed, tree)
        self.assertEqual(c, [(changed[0], 37), (tree[1], 687)])


class TestQuote(unittest.TestCase):
    FILE = "func f() {\n\tconst bedOffGrace = 5 * time.Minute\n\treturn x\n}\n"

    def test_exact_and_whitespace(self):
        self.assertTrue(smd.quote_check("const bedOffGrace = 5 * time.Minute", self.FILE)["ok"])
        self.assertTrue(smd.quote_check("const   bedOffGrace =\n 5 * time.Minute\n return x", self.FILE)["ok"])

    def test_line_number_prefix_and_fence(self):
        self.assertTrue(smd.quote_check("```go\n    2| \tconst bedOffGrace = 5 * time.Minute\n```", self.FILE)["ok"])
        self.assertTrue(smd.quote_check("+\tconst bedOffGrace = 5 * time.Minute", self.FILE)["ok"])

    def test_not_in_file(self):
        self.assertFalse(smd.quote_check("const bedOffGrace = 30 * time.Second", self.FILE)["ok"])

    def test_too_short_and_missing_file(self):
        self.assertFalse(smd.quote_check("return x", self.FILE)["ok"])
        self.assertFalse(smd.quote_check("const bedOffGrace = 5 * time.Minute", None)["ok"])

    def test_ellipsis(self):
        self.assertTrue(smd.quote_check("func f() { ... return x", self.FILE)["ok"])
        self.assertFalse(smd.quote_check("func f() { ... return y", self.FILE)["ok"])


class TestTable(unittest.TestCase):
    def test_categories(self):
        self.assertTrue(smd.blocks("test-cannot-fail", [], [])[0])
        self.assertFalse(smd.blocks("doc-gap", [], [])[0])
        self.assertTrue(smd.blocks("made-up", [], [])[0])            # unknown: fail closed
        self.assertTrue(smd.blocks("runtime-wrong", [], ["x.go"])[0])
        self.assertFalse(smd.blocks("runtime-wrong", ["restart-reconnect-outage"], ["homeautomation-go/x.go"])[0])
        self.assertTrue(smd.blocks("runtime-wrong", ["restart-reconnect-outage"],
                                   ["homeautomation-go/internal/plugins/tesla/charging.go"])[0])


class TestRuling(unittest.TestCase):
    def rec(self, tier="standard", findings=(), checks=(("scenario-test", "pass"), ("docs", "pass")), failures=()):
        return {"tier": {"tier": tier, "reasons": ["x"]}, "findings": list(findings),
                "checks": [{"name": n, "status": s} for n, s in checks], "collect": {"failures": list(failures)},
                "errors": []}

    def test_go_only_without_blockers(self):
        self.assertEqual(smd.rule(self.rec())["ruling"], "GO")

    def test_upheld_is_nogo(self):
        r = self.rec(findings=[{"id": "a", "final": "upheld"}, {"id": "b", "final": "error"}])
        self.assertEqual(smd.rule(r)["ruling"], "NO-GO")

    def test_failed_check_is_nogo_and_docs_warn(self):
        r = self.rec(checks=(("scenario-test", "pass"), ("docs", "fail")))
        self.assertEqual(smd.rule(r)["ruling"], "NO-GO")
        self.assertEqual(smd.rule(r, docs_mode="warn")["ruling"], "GO")

    def test_rejected_locally_escalates(self):
        r = self.rec(findings=[{"id": "a", "final": "rejected-local"}])
        self.assertEqual(smd.rule(r)["ruling"], "ESCALATE")

    def test_rejected_by_cloud_is_go(self):
        r = self.rec(findings=[{"id": "a", "final": "rejected-cloud"}])
        self.assertEqual(smd.rule(r)["ruling"], "GO")

    def test_fail_closed(self):
        self.assertEqual(smd.rule(self.rec(failures=["missing review: docs"]))["ruling"], "ESCALATE")
        self.assertEqual(smd.rule(self.rec(findings=[{"id": "a", "final": "error"}]))["ruling"], "ESCALATE")
        self.assertEqual(smd.rule(self.rec(findings=[{"id": "a", "final": None}]))["ruling"], "ESCALATE")
        r = self.rec(findings=[{"id": "a", "final": "rejected-cloud"}])
        r["errors"] = ["missing evidence: no diff"]
        self.assertEqual(smd.rule(r)["ruling"], "ESCALATE")

    def test_cloud_tier(self):
        self.assertEqual(smd.rule(self.rec(tier="cloud"))["ruling"], "ESCALATE")


class TestJson(unittest.TestCase):
    def test_extract_last_object(self):
        t = 'thinking {"x": 1} more\n```json\n{"verdict": "false", "category": "other", "extra_conditions": [], ' \
            '"disproof": {"file": "a.go", "quote": "q {"}}\n```'
        o = smd.extract_json(t)
        self.assertEqual(o["verdict"], "false")
        self.assertEqual(o["disproof"]["quote"], "q {")

    def test_validate(self):
        self.assertIsNone(smd.validate_judge({"verdict": "maybe"})[0])
        c, e = smd.validate_judge({"verdict": "Cannot tell", "category": "Other"})
        self.assertEqual((c["verdict"], c["category"], e), ("cannot-tell", "other", None))
        self.assertIsNone(smd.validate_advocate({"case_made": "perhaps"})[0])
        self.assertTrue(smd.validate_advocate({"case_made": "true"})[0]["case_made"])


if __name__ == "__main__":
    unittest.main()
