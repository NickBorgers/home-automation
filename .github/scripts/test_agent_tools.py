#!/usr/bin/env python3
"""Guard tests: both container images install and check the shared tool list.

Run: make test-ai-pipeline
"""

import os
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


if __name__ == "__main__":
    unittest.main()
