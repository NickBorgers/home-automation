#!/bin/bash
# Snapshot the pipeline files the author rig needs from ONE commit of a checkout of the repository.
# usage: REPO_CHECKOUT=<checkout> snapshot-pipeline.sh <commit> [<out dir>]   -> pipeline-<short>/ next to this script
# New in this report (the audit built these folders by hand with the same `git show` calls). Files are stored
# flat by base name. A path that does not exist at that commit is skipped and listed.
set -euo pipefail
REF="${REPO_CHECKOUT:?set REPO_CHECKOUT to a checkout of the repository under test}"
A="$(cd "$(dirname "$0")" && pwd)"; FULL="$(git -C "$REF" rev-parse "$1^{commit}")"
P="${2:-$A/pipeline-${FULL:0:8}}"; mkdir -p "$P"
for f in .github/ci/prompts/_preamble.md .github/ci/prompts/resolve-issue.md .github/ci/prompts/resolve-pr-conflicts.md \
         .github/ci/prompts/fix-test-failures.md .github/ci/prompts/merge-decision.md .github/ci/prompts/implement-blockers.md \
         .github/ci/prompts/review-code.md .github/ci/prompts/review-design.md .github/ci/prompts/review-test.md \
         .github/ci/prompts/review-concurrency.md .github/ci/prompts/review-docs.md .github/ci/repo-rules.md \
         .github/ci/Dockerfile .github/ci/versions.env .devcontainer/configure-ai.sh .devcontainer/run-ai.sh \
         .devcontainer/ai-tool.env .github/actions/run-ci-agent/action.yml .github/actions/run-ci-agent/hook-gate.sh \
         .github/actions/run-ci-agent/run-pre-push-hook.sh .github/workflows/agent-code-review.yml \
         .github/workflows/ai-code-review.yml .github/workflows/agent-assistant.yml \
         .github/workflows/ai-assistant.yml .github/workflows/pr-tests.yml; do
  if git -C "$REF" cat-file -e "$FULL:$f" 2>/dev/null; then git -C "$REF" show "$FULL:$f" > "$P/$(basename "$f")"; else echo "skipped (absent): $f"; fi
done
echo "$FULL" > "$P/SOURCE_COMMIT"; echo "$P"
