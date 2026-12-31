"""--promote-wc: Worth Considering parser, promotion rule, ruling. No model call. Run: python3 -m unittest"""
import json
import os
import sys
import tempfile
import types
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import llm  # noqa: E402
import replay  # noqa: E402
import smd  # noqa: E402
from tests.test_replay import DIFF, FakeHead, answers  # noqa: E402

REVIEW = """## Docs Review

### Blocking Issues
None.

### Worth Considering

- `docs/human/VISUAL_ARCHITECTURE.md` has no node for the new sensor.
- **A bold one.** with text
  and a continuation line.

### Conclusion
✅ Approved
"""


class TestWcParser(unittest.TestCase):
    def test_items(self):
        p = smd.parse_wc(REVIEW, "docs")
        self.assertEqual([f["id"] for f in p["findings"]], ["docs-wc1", "docs-wc2"])
        self.assertIn("continuation", p["findings"][1]["text"])
        self.assertEqual(p["failures"], [])

    def test_none_and_missing(self):
        self.assertEqual(smd.parse_wc("### Worth Considering\n- None.\n", "x")["findings"], [])
        self.assertEqual(smd.parse_wc("## Code Review\n✅ Approved\n", "x")["findings"], [])
        self.assertTrue(smd.parse_wc("worth considering: x\n", "x")["failures"])

    def test_bold_heading_and_bold_item(self):
        body = "**Worth Considering:**\n\n**1. Something wrong.**\nmore text\n\n### Conclusion\nok\n"
        p = smd.parse_wc(body, "code")
        self.assertEqual(len(p["findings"]), 1)

    def test_blocking_parser_unchanged(self):
        self.assertEqual(smd.parse_review(REVIEW, "docs")["findings"], [])

    def test_collect_wc_never_fails_round(self):
        c = smd.collect_wc({"docs": {"body": REVIEW}, "code": {"body": None}}, ["docs", "code"])
        self.assertEqual(len(c["findings"]), 2)
        self.assertEqual(c["failures"], [])


class TestPromotion(unittest.TestCase):
    def test_rule(self):
        self.assertTrue(smd.promote({"verdict": "true", "category": "doc-false", "extra_conditions": []}, [])[0])
        self.assertTrue(smd.promote({"verdict": "true", "category": "runtime-wrong", "extra_conditions": []},
                                    ["x.go"])[0])
        for j in ({"verdict": "true", "category": "doc-gap"}, {"verdict": "cannot-tell", "category": "doc-false"},
                  {"verdict": "false", "category": "doc-false"}, {"verdict": "true", "category": "made-up"},
                  {"verdict": "true", "category": "runtime-wrong", "extra_conditions": ["bad-input"]}, None):
            self.assertFalse(smd.promote(j, ["homeautomation-go/x.go"])[0], j)

    def test_ruling(self):
        base = {"tier": {"tier": "standard"}, "findings": [], "checks": [], "collect": {"failures": []}, "errors": []}
        self.assertEqual(smd.rule(dict(base, wc_findings=[{"id": "docs-wc1", "final": "promoted"}]))["ruling"], "NO-GO")
        self.assertEqual(smd.rule(dict(base, wc_findings=[{"id": "docs-wc1", "final": "dropped"}]))["ruling"], "GO")


class TestProcessWc(unittest.TestCase):
    def run_with(self, *objs):
        chat, seq = answers(*objs)
        old = llm.chat
        llm.chat = chat
        try:
            opts = types.SimpleNamespace(force=True, dry_run=False, model="qwen4-4bit", max_tokens=100,
                                         temperature=None)
            f = {"id": "code-wc1", "role": "code", "format": "bullet", "text": "- `b.go:4` sends the wrong field."}
            with tempfile.TemporaryDirectory() as d:
                return replay.process_wc_finding({"head": FakeHead(), "diff": DIFF}, f, opts, f"{d}/f.json")
        finally:
            llm.chat = old

    def test_promoted(self):
        r = self.run_with({"verdict": "true", "category": "test-cannot-fail", "extra_conditions": []})
        self.assertEqual(r["final"], smd.FINAL_PROMOTED)

    def test_dropped_without_advocate(self):
        r = self.run_with({"verdict": "true", "category": "doc-gap", "extra_conditions": []})
        self.assertEqual(r["final"], smd.FINAL_DROPPED)
        self.assertNotIn("advocate", r["steps"])

    def test_malformed_is_dropped(self):
        r = self.run_with("x", "y")
        self.assertEqual(r["final"], smd.FINAL_DROPPED)

    def test_label_only_in_variant(self):
        self.assertIn("one blocking finding from a reviewer", replay.judge_prompt("d", "f", "c"))
        self.assertIn("CLAIM (one finding from a reviewer;", replay.judge_prompt("d", "f", "c", label=replay.WC_LABEL))


if __name__ == "__main__":
    unittest.main()
