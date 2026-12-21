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
        cls.steps = steps_of_job(read("ai-code-review.yml"), "all-reviews-passed")
        cls.check = cls.steps["Check review results"]
        cls.success = cls.steps["Create commit status for reviews"]

    def test_success_status_is_skipped_for_drafts(self):
        self.assertIn("steps.check-results.outputs.is_draft != 'true'", self.success)

    def test_draft_check_runs_before_already_passed_label(self):
        # A PR with the agent-reviews-passed label can be converted back to a draft.
        draft = self.check.index('IS_DRAFT="${{ needs.get-context.outputs.is_draft }}"')
        passed = self.check.index("REVIEWS_ALREADY_PASSED=")
        self.assertLess(draft, passed)

    def test_draft_gets_pending_status(self):
        pending = [t for n, t in self.steps.items() if 'state="pending"' in t]
        self.assertEqual(len(pending), 1)
        self.assertIn("steps.check-results.outputs.is_draft == 'true'", pending[0])
        self.assertIn('context="All Required Agent Reviews"', pending[0])
        self.assertNotIn('state="success"', pending[0])
        # Re-checks the live draft flag and drops a stale approval label.
        self.assertIn('IS_DRAFT_NOW" != "true"', pending[0])
        self.assertIn('--remove-label "agent-reviews-passed"', pending[0])

    def test_label_step_cannot_fire_for_drafts(self):
        # should_label is only set after the draft early exit.
        draft = self.check.index('echo "is_draft=true"')
        label = self.check.index('echo "should_label=true"')
        self.assertLess(draft, label)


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
        text = read("ai-code-review.yml")
        self.assertIn("core.setOutput('is_draft', pr.draft ? 'true' : 'false')", text)
        self.assertIn("github.rest.pulls.get", text)


    def test_cancelled_same_sha_test_run_cannot_dispatch_review_or_repair(self):
        # Marking ready cancels the in-flight draft test run for the same SHA.
        text = read("ai-code-review.yml")
        context = text.split("  get-context:\n", 1)[1].split("    outputs:", 1)[0]
        self.assertIn("github.event_name != 'workflow_run' || github.event.workflow_run.conclusion != 'cancelled'", context)

    def test_stale_label_requires_success_on_current_head(self):
        step = steps_of_job(read("ai-code-review.yml"), "get-context")[
            "Check if reviews already passed (or reset on reopen)"
        ]
        self.assertIn('HEAD_SHA="${{ steps.get-pr.outputs.head_sha }}"', step)
        self.assertIn('/commits/$HEAD_SHA/status', step)
        self.assertIn('.context == "All Required Agent Reviews"', step)
        self.assertIn('[ "$REVIEW_STATUS" = "success" ]', step)


if __name__ == "__main__":
    unittest.main()
