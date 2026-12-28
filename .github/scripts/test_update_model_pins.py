"""Tests for update_model_pins.py. All model lists here are canned."""

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import update_model_pins as pins

SCRIPT = Path(pins.__file__)
CLAUDE = ["claude-opus-7", "claude-opus-7-2", "claude-opus-7-10", "claude-sonnet-8", "claude-haiku-6-20300101"]
GPT = ["gpt-9.2-sol", "gpt-9.10-sol", "gpt-10-terra", "gpt-9.10-sol-fast", "gpt-11", "gpt-11-sol-preview",
       "gpt-sol-latest", "gpt-realtime-12", "other-99-sol"]


class NewestTest(unittest.TestCase):
    def check(self, pin, available, expected):
        with self.subTest(pin=pin, available=available):
            self.assertEqual(pins.newest(pin, available), expected)

    def test_highest_version_of_the_same_tier(self):
        self.check("gpt-9.2-sol", GPT, "gpt-9.10-sol")  # 10 > 2, not a text comparison
        self.check("claude-opus-7", CLAUDE, "claude-opus-7-10")
        self.check("gpt-9.1-terra", GPT, "gpt-10-terra")
        self.check("gpt-9", GPT, "gpt-11")  # no tier stays without a tier

    def test_no_newer_version_keeps_the_pin(self):
        self.check("claude-sonnet-8", CLAUDE, "claude-sonnet-8")
        self.check("claude-sonnet-9", CLAUDE, "claude-sonnet-9")  # never a downgrade
        self.check("gpt-9.2-luna", GPT, "gpt-9.2-luna")
        self.check("gpt-5-sol", ["gpt-5.0-sol"], "gpt-5-sol")

    def test_dated_names(self):
        self.check("claude-haiku-5", CLAUDE, "claude-haiku-6-20300101")
        self.check("claude-opus-7-20300101", ["claude-opus-7-20300202"], "claude-opus-7-20300101")
        self.check("gpt-9-sol", ["gpt-9.1-sol-2030-02-02", "gpt-9.1-sol", "gpt-9.1-sol-2030-03-03"], "gpt-9.1-sol")
        self.check("gpt-9-sol", ["gpt-9.1-sol-2030-03-03", "gpt-9.1-sol-2030-02-02"], "gpt-9.1-sol-2030-03-03")

    def test_previews_only_for_a_preview_pin(self):
        self.check("gpt-9.10-sol", GPT, "gpt-9.10-sol")
        self.check("gpt-9.10-sol-preview", GPT, "gpt-11-sol-preview")
        self.check("gpt-9.10-sol-preview", ["gpt-9.10-sol"], "gpt-9.10-sol")

    def test_names_without_a_clear_version_are_not_understood(self):
        for name in ("claude-opus-latest", "gpt-sol-latest", "gpt-5-latest", "gpt-4o", "claude-3-5-sonnet-20241022",
                     "claude-opus-5-fast", "gpt-realtime-2"):
            with self.subTest(name=name):
                self.assertIsNone(pins.parse(name))


class ScriptTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.put("claude.json", json.dumps({"data": [{"id": n} for n in CLAUDE], "has_more": False}))
        self.put("gpt.json", json.dumps({"data": [{"id": n} for n in GPT]}))

    def put(self, path, text):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)
        return file

    def run_script(self, *args):
        return subprocess.run(
            [sys.executable, SCRIPT, "--root", self.root, "--claude-list", self.root / "claude.json",
             "--gpt-list", self.root / "gpt.json", *args], capture_output=True, text=True)

    def test_rewrites_every_pin_shape_in_any_file_and_nothing_else(self):
        flow = self.put(".github/workflows/a.yml", "# since gpt-9.2-sol\n  CODEX_MODEL=gpt-9.2-sol\n  OTHER=gpt-9.2-sol\n")
        action = self.put(".github/actions/new/action.yml", 'DESIGN_REVIEW_MODEL: "claude-opus-7-2"\n')
        shell = self.put(".devcontainer/run.sh", '--model "${CLAUDE_MODEL:-claude-opus-7}" "$PROMPT"\n')
        prose = self.put(".github/ci/README.md", "CODEX_MODEL=gpt-9.2-sol\n")
        doc = self.put(pins.DOC, "| `gpt-9.2-sol` | `CODEX_MODEL=gpt-9.2-sol` | `claude-sonnet-8` |\n")
        body = self.root / "body.md"
        result = self.run_script("--write", "--body", body)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(flow.read_text(), "# since gpt-9.2-sol\n  CODEX_MODEL=gpt-9.10-sol\n  OTHER=gpt-9.2-sol\n")
        self.assertEqual(action.read_text(), 'DESIGN_REVIEW_MODEL: "claude-opus-7-10"\n')
        self.assertEqual(shell.read_text(), '--model "${CLAUDE_MODEL:-claude-opus-7-10}" "$PROMPT"\n')
        self.assertEqual(prose.read_text(), "CODEX_MODEL=gpt-9.2-sol\n")
        self.assertEqual(doc.read_text(), "| `gpt-9.10-sol` | `CODEX_MODEL=gpt-9.2-sol` | `claude-sonnet-8` |\n")
        self.assertIn("| `CODEX_MODEL` | `gpt-9.2-sol` | `gpt-9.10-sol` | .github/workflows/a.yml (1x) |", body.read_text())
        self.assertIn("| `DESIGN_REVIEW_MODEL` | `claude-opus-7-2` | `claude-opus-7-10` |", body.read_text())

    def test_dry_run_changes_no_file(self):
        flow = self.put(".github/a.yml", "CODEX_MODEL=gpt-9.2-sol\n")
        self.assertIn("UPDATE  CODEX_MODEL: gpt-9.2-sol -> gpt-9.10-sol", self.run_script().stdout)
        self.assertEqual(flow.read_text(), "CODEX_MODEL=gpt-9.2-sol\n")

    def test_pin_that_cannot_be_checked_gives_a_warning(self):
        self.put(".github/a.yml", "A_MODEL=claude-opus-latest\nB_MODEL=gpt-9-luna\n")
        out = self.run_script().stdout
        self.assertIn("A_MODEL=claude-opus-latest: cannot read a version", out)
        self.assertIn("B_MODEL=gpt-9-luna: the gateway does not list", out)

    def test_bad_list_or_no_pins_fails_instead_of_reporting_up_to_date(self):
        self.assertNotEqual(self.run_script().returncode, 0)  # no pins
        self.put(".github/a.yml", "CODEX_MODEL=gpt-9.2-sol\n")
        self.assertEqual(self.run_script().returncode, 0)
        for bad in ('{"data": []}', '{"error": "no"}', '{"data": [{"id": "claude-opus-7"}], "has_more": true}'):
            with self.subTest(bad=bad):
                self.put("claude.json", bad)
                self.assertNotEqual(self.run_script().returncode, 0)


class RepositoryPinsTest(unittest.TestCase):
    def test_every_pin_in_this_repository_is_understood(self):
        found = pins.find_pins(SCRIPT.parents[2])
        self.assertLessEqual({"CODEX_MODEL", "CLAUDE_MODEL"}, {variable for variable, _ in found})
        for variable, name in found:
            with self.subTest(variable=variable, name=name):
                self.assertIsNotNone(pins.parse(name))


if __name__ == "__main__":
    unittest.main()
