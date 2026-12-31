#!/bin/bash
# Snapshot every pipeline file from ONE commit of the reference checkout.
# usage: snapshot-pipeline.sh <commit>   -> $A/pipeline-<short>/
# Files are stored flat by base name. The first group is required and is the set of the first
# snapshots. The second group is optional (absent at older commits): every other reviewer prompt and
# shared include (`@include NAME` lines), the run-reviewer action, the local model script and
# parse_escalation.py, which the combined reviewer needs.
set -euo pipefail
A="$(cd "$(dirname "$0")/.." && pwd)"; C="$1"; REF="${REPO_CHECKOUT:?set REPO_CHECKOUT to a checkout of the repository under test}"
FULL="$(git -C "$REF" rev-parse "$C^{commit}")"; P="$A/pipeline-${FULL:0:8}"; mkdir -p "$P"
s(){ git -C "$REF" show "$FULL:$1" > "$P/${2:-$(basename "$1")}"; }
opt(){ if git -C "$REF" cat-file -e "$FULL:$1" 2>/dev/null; then s "$1" "${2:-}"; fi; }
for f in _preamble review-code review-design review-test review-concurrency review-docs; do s ".github/ci/prompts/$f.md"; done
s .github/ci/repo-rules.md; s .devcontainer/configure-ai.sh; s .devcontainer/run-ai.sh; s .devcontainer/ai-tool.env
s .github/actions/run-ci-agent/action.yml; s .github/workflows/agent-code-review.yml
for f in $(git -C "$REF" ls-tree --name-only "$FULL" .github/ci/prompts/ | grep -E '/(_[^/]*|review-[^/]*)\.md$'); do
  opt "$f"
done
opt .github/scripts/parse_escalation.py
opt .github/actions/run-reviewer/action.yml run-reviewer-action.yml
opt .github/actions/run-ci-agent/local-model.sh
echo "$FULL" > "$P/SOURCE_COMMIT"; echo "$P"
