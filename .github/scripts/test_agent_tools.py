#!/usr/bin/env python3
"""Guard tests: both container images install and check the shared tool list.

Run: make test-ai-pipeline
"""

import os
import subprocess
import tempfile
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))


def read(path):
    with open(os.path.join(ROOT, path), encoding="utf-8") as handle:
        return handle.read()


class AgentToolsTest(unittest.TestCase):
    def test_both_images_install_and_check_the_list(self):
        for dockerfile in (".devcontainer/Dockerfile", ".github/ci/Dockerfile"):
            text = read(dockerfile)
            for mode in ("install", "check"):
                line = f"\nRUN bash /opt/agent-tools/install-agent-tools.sh {mode}\n"
                self.assertIn(line, text, f"{dockerfile} does not run the {mode} step")

    def test_ci_image_rebuilds_when_the_list_changes(self):
        workflow = read(".github/workflows/ci-image.yml")
        for name in ("agent-tools.txt", "install-agent-tools.sh"):
            self.assertIn(f"'.devcontainer/{name}'", workflow)

    def test_both_modes_fail_without_a_readable_tool_list(self):
        # A missing or empty list must not look like "nothing to install" or "all tools present".
        script = os.path.join(ROOT, ".devcontainer/install-agent-tools.sh")
        with tempfile.TemporaryDirectory() as tmp:
            empty = os.path.join(tmp, "empty.txt")
            with open(empty, "w", encoding="utf-8") as handle:
                handle.write("# only a comment\n\n")
            for name, path in (("missing", os.path.join(tmp, "gone.txt")), ("empty", empty)):
                for mode in ("install", "check"):
                    with self.subTest(list=name, mode=mode):
                        result = subprocess.run(["bash", script, mode], env={**os.environ, "AGENT_TOOLS_LIST": path},
                                                capture_output=True, text=True, check=False)
                        self.assertEqual(result.returncode, 1, result.stderr)
                        self.assertIn("cannot read a tool list", result.stderr)

    def test_both_modes_reject_a_partial_tool_list(self):
        script = os.path.join(ROOT, ".devcontainer/install-agent-tools.sh")
        with tempfile.TemporaryDirectory() as tmp:
            for name, body in (("sed", "echo 'bash bash'\nexit 1\n"),
                               ("apt-get", "echo 'unexpected apt-get call' >&2\nexit 99\n")):
                path = os.path.join(tmp, name)
                with open(path, "w", encoding="utf-8") as handle:
                    handle.write("#!/bin/bash\n" + body)
                os.chmod(path, 0o755)
            env = {**os.environ, "PATH": f"{tmp}:{os.environ['PATH']}",
                   "AGENT_TOOLS_LIST": os.path.join(ROOT, ".devcontainer/agent-tools.txt")}
            for mode in ("install", "check"):
                with self.subTest(mode=mode):
                    result = subprocess.run(["bash", script, mode], env=env,
                                            capture_output=True, text=True, check=False)
                    self.assertNotIn("unexpected apt-get call", result.stderr)
                    self.assertEqual(result.stdout, "")
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn("cannot read a tool list", result.stderr)

    def test_check_passes_with_a_list_whose_tools_exist(self):
        script = os.path.join(ROOT, ".devcontainer/install-agent-tools.sh")
        with tempfile.NamedTemporaryFile("w", suffix=".txt") as handle:
            handle.write("bash bash\n")
            handle.flush()
            result = subprocess.run(["bash", script, "check"], env={**os.environ, "AGENT_TOOLS_LIST": handle.name},
                                    capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)


if __name__ == "__main__":
    unittest.main()
