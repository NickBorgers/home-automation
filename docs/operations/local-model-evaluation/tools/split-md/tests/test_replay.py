"""The model steps of replay.py with a fake model. No gateway call. Run from split-md/: python3 -m unittest"""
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

CODE = "package tv\n\nfunc apply() {\n\tdata[\"brightness_pct\"] = pct\n\tsend(data)\n}\n"
DIFF = "diff --git a/homeautomation-go/internal/plugins/tv/b.go b/homeautomation-go/internal/plugins/tv/b.go\n" \
       "+++ b/homeautomation-go/internal/plugins/tv/b.go\n+\tdata[\"brightness_pct\"] = pct\n"


class FakeHead:
    tree = ["homeautomation-go/internal/plugins/tv/b.go"]
    ok = True

    def show(self, p):
        return CODE if p == self.tree[0] else None

    def resolve(self, name):
        name = (name or "").strip("`")
        return next((p for p in self.tree if p == name or p.endswith("/" + name)), None)

    def grep(self, ident):
        return ""


def answers(*objs):
    seq = list(objs)

    def chat(messages, model, **kw):
        o = seq.pop(0)
        return {"model": model, "content": o if isinstance(o, str) else json.dumps(o), "reasoning": "", "usage": None,
                "finish_reason": "stop", "ttft_s": 0.1, "total_s": 1.0, "error": None, "request_chars": 1}
    return chat, seq


FINDING = {"id": "code-1", "role": "code", "format": "number",
           "text": "1. `b.go:4` writes `brightness` on the 0-255 scale with a 0-100 value."}
QUOTE = '\tdata["brightness_pct"] = pct'


class TestProcessFinding(unittest.TestCase):
    def run_with(self, *objs, cloud=None):
        chat, seq = answers(*objs)
        old = llm.chat
        llm.chat = chat
        try:
            opts = types.SimpleNamespace(force=True, dry_run=False, model="qwen4-4bit", cloud_model=cloud,
                                         max_tokens=100, temperature=None)
            with tempfile.TemporaryDirectory() as d:
                rec = replay.process_finding({"head": FakeHead(), "diff": DIFF}, FINDING, opts, f"{d}/f.json")
        finally:
            llm.chat = old
        self.assertEqual(seq, [], "every scripted answer used")
        return rec

    def test_true_blocking_category_is_upheld(self):
        r = self.run_with({"verdict": "true", "category": "runtime-wrong", "extra_conditions": []})
        self.assertEqual((r["final"], r["final_step"]), (smd.FINAL_UPHELD, "judge"))

    def test_false_without_valid_quote_is_upheld(self):
        r = self.run_with({"verdict": "false", "category": "runtime-wrong", "extra_conditions": [],
                           "disproof": {"file": "b.go", "quote": "data[\"brightness\"] = pct * 255 / 100"}})
        self.assertEqual((r["final"], r["final_step"]), (smd.FINAL_UPHELD, "quote"))

    def test_proof_then_advocate_fails_is_rejected_local(self):
        r = self.run_with({"verdict": "false", "category": "runtime-wrong", "extra_conditions": [],
                           "disproof": {"file": "b.go", "quote": QUOTE}},
                          {"case_made": False, "category": "runtime-wrong", "extra_conditions": [],
                           "evidence": {"file": "", "quote": ""}, "story": ""})
        self.assertEqual(r["final"], smd.FINAL_REJECTED_LOCAL)
        self.assertTrue(r["steps"]["cloud"]["would_escalate"])

    def test_advocate_with_valid_evidence_upholds(self):
        r = self.run_with({"verdict": "true", "category": "doc-gap", "extra_conditions": []},
                          {"case_made": True, "category": "runtime-wrong", "extra_conditions": [],
                           "evidence": {"file": "homeautomation-go/internal/plugins/tv/b.go", "quote": QUOTE},
                           "story": "s"})
        self.assertEqual((r["final"], r["final_step"], r["rejected_how"]), (smd.FINAL_UPHELD, "advocate", "table"))

    def test_advocate_with_bad_quote_stays_rejected(self):
        r = self.run_with({"verdict": "true", "category": "doc-gap", "extra_conditions": []},
                          {"case_made": True, "category": "runtime-wrong", "extra_conditions": [],
                           "evidence": {"file": "b.go", "quote": "this line is not in the file at all"},
                           "story": "s"})
        self.assertEqual(r["final"], smd.FINAL_REJECTED_LOCAL)

    def test_malformed_twice_is_error(self):
        r = self.run_with("no json here", "still none")
        self.assertEqual(r["final"], smd.FINAL_ERROR)
        self.assertEqual(len(r["steps"]["judge"]["tries"]), 2)

    def test_malformed_then_ok(self):
        r = self.run_with("oops", {"verdict": "cannot-tell", "category": "test-cannot-fail", "extra_conditions": []})
        self.assertEqual(r["final"], smd.FINAL_UPHELD)

    def test_cloud_step_when_on(self):
        r = self.run_with({"verdict": "false", "category": "runtime-wrong", "extra_conditions": [],
                           "disproof": {"file": "b.go", "quote": QUOTE}},
                          {"case_made": False, "category": "other", "extra_conditions": [],
                           "evidence": {}, "story": ""},
                          {"verdict": "false", "category": "runtime-wrong", "extra_conditions": [],
                           "disproof": {"file": "b.go", "quote": QUOTE}}, cloud="some-cloud-model")
        self.assertEqual((r["final"], r["final_step"]), (smd.FINAL_REJECTED_CLOUD, "cloud"))


class TestGuards(unittest.TestCase):
    def test_other_local_model_refused(self):
        with self.assertRaises(ValueError):
            llm.chat([{"role": "user", "content": "x"}], "qwen4-full")

    def test_hold(self):
        with self.assertRaises(llm.HoldActive):
            llm.check_hold("2999-01-01T00:00:00Z")


if __name__ == "__main__":
    unittest.main()
