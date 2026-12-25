#!/usr/bin/env python3
"""Guard tests: a draft PR never gets a passing "All Required Agent Reviews" status.

Run: make test-ci-draft-review-status

The ruleset requires only the `All Required Agent Reviews` commit status. While a PR
is a draft every review job is skipped, so the status must not be `success`. Marking
the PR ready must start a new test and review cycle.
"""

import os
import re
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
WORKFLOWS = os.path.join(ROOT, ".github", "workflows")


def read(name):
    with open(os.path.join(WORKFLOWS, name), encoding="utf-8") as f:
        return f.read()


def steps_of_job(text, job):
    """Return {step name: step text} for one job of a workflow file."""
    m = re.search(r"^  %s:\n(.*?)(?=^  [A-Za-z0-9_-]+:\n|\Z)" % re.escape(job), text, re.S | re.M)
    assert m, "job %s not found" % job
    parts = re.split(r"^      - name: ", m.group(1), flags=re.M)[1:]
    return {p.split("\n", 1)[0].strip(): p for p in parts}


class DraftReviewStatus(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.steps = steps_of_job(read("agent-code-review.yml"), "all-reviews-passed")
        cls.check = cls.steps["Check review results"]
        cls.success = cls.steps["Create commit status for reviews"]

    def test_success_status_is_skipped_for_drafts(self):
        condition = self.success.split("env:", 1)[0]
        self.assertIn("steps.check-results.outputs.reviews_passed == 'true'", condition)
        self.assertIn("steps.check-results.outputs.carried_over == 'true'", condition)
        # The PR can become a draft while the agents run.
        self.assertIn('IS_DRAFT_NOW" = "true"', self.success)

    def test_draft_check_runs_before_the_carried_over_go(self):
        # A PR with a GO can be converted back to a draft.
        draft = self.check.index('IS_DRAFT="${{ needs.get-context.outputs.is_draft }}"')
        passed = self.check.index("GO_CARRIED_OVER=")
        self.assertLess(draft, passed)

    def test_draft_gets_pending_status(self):
        pending = [t for n, t in self.steps.items() if 'state="pending"' in t]
        self.assertEqual(len(pending), 1)
        self.assertIn("steps.check-results.outputs.is_draft == 'true'", pending[0])
        self.assertIn('context="All Required Agent Reviews"', pending[0])
        self.assertNotIn('state="success"', pending[0])
        # Re-checks the live draft flag.
        self.assertIn('IS_DRAFT_NOW" != "true"', pending[0])

    def test_pass_signals_cannot_fire_for_drafts(self):
        # Both success signals are only set after the draft early exit.
        draft = self.check.index('echo "is_draft=true"')
        for signal in ('echo "reviews_passed=true"', 'echo "carried_over=true"'):
            self.assertLess(draft, self.check.index(signal))


class ReadyForReviewTrigger(unittest.TestCase):
    def test_pr_tests_runs_on_ready_for_review(self):
        text = read("pr-tests.yml")
        m = re.search(r"^  pull_request:\n(.*?)(?=^  \w)", text, re.S | re.M)
        self.assertIsNotNone(m)
        types = re.search(r"types:\s*\[([^\]]*)\]", m.group(1))
        self.assertIsNotNone(types, "pull_request needs an explicit types list")
        listed = {t.strip() for t in types.group(1).split(",")}
        self.assertTrue({"opened", "synchronize", "reopened", "ready_for_review"} <= listed)
        self.assertIn("branches:", m.group(1))

    def test_get_context_reads_draft_from_api(self):
        text = read("agent-code-review.yml")
        self.assertIn("core.setOutput('is_draft', pr.draft ? 'true' : 'false')", text)
        self.assertIn("github.rest.pulls.get", text)


    def test_cancelled_same_sha_test_run_cannot_dispatch_review_or_repair(self):
        # Marking ready cancels the in-flight draft test run for the same SHA.
        text = read("agent-code-review.yml")
        context = text.split("  get-context:\n", 1)[1].split("    outputs:", 1)[0]
        self.assertIn("github.event_name != 'workflow_run' || github.event.workflow_run.conclusion != 'cancelled'", context)

    def test_old_approval_needs_a_verified_status_not_a_label(self):
        text = read("agent-code-review.yml")
        self.assertNotIn("agent-reviews-passed", text)
        step = steps_of_job(text, "get-context")["Find the latest Merge Decision"]
        self.assertIn('.context == "All Required Agent Reviews"', step)
        self.assertIn('.creator.login == "github-actions[bot]"', step)


if __name__ == "__main__":
    unittest.main()
