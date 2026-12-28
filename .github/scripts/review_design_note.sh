#!/usr/bin/env bash
# Review a design note with a model that did not write it. The issue agent calls
# this from inside its own run, before it writes code (see "Design step" in
# docs/operations/AI_GHA_PIPELINES.md).
#
#   review_design_note.sh <note-file>
#
# DESIGN_REVIEW_TOOL and DESIGN_REVIEW_MODEL choose the reviewer. If it is unset
# or fails, a fresh run of the implementer's own tool reviews instead. The first
# line of the output names the reviewer that answered.
set -euo pipefail

NOTE="$(cat "$1")"
export NOTE
PIPELINE="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'git worktree remove --force "$WORK/tree" 2>/dev/null || true; rm -rf "$WORK"' EXIT
# The reviewer gets its own checkout, so it cannot change the implementer's files.
git worktree add -q --detach "$WORK/tree" HEAD

RULES="$WORK/tree/.github/ci/repo-rules.md"
[ -f "$RULES" ] || RULES=/dev/null
# shellcheck disable=SC2016 # envsubst takes the names literally
PROMPT="$(cat "$PIPELINE/.github/ci/prompts/_preamble.md" "$RULES" "$PIPELINE/.github/ci/prompts/review-design-note.md" \
  | envsubst '${ISSUE_NUMBER} ${ISSUE_TITLE} ${ISSUE_BODY} ${ISSUE_COMMENTS} ${NOTE}')"

review() { # tool, model, description
  local text
  (cd "$WORK/tree" && env -u GH_TOKEN AI_TOOL="$1" CLAUDE_MODEL="$2" CODEX_MODEL="$2" \
    timeout -k 30s "${DESIGN_REVIEW_TIMEOUT:-10m}" bash "$PIPELINE/.devcontainer/run-ai.sh" "$PROMPT" \
    < /dev/null > "$WORK/out") || return 1
  text="$(cat "$WORK/out")"
  if [ "$1" = codex ]; then
    # codex prints JSON events; the last message is the review.
    text="$(jq -rRn '[inputs | fromjson? | select(.item.type? == "agent_message") | .item.text] | last // empty' "$WORK/out")"
  fi
  [ -n "$text" ] || return 1
  printf 'Reviewer: %s %s (%s)\n\n%s\n' "$1" "${2:-default model}" "$3" "$text"
}

OWN_MODEL="${CLAUDE_MODEL:-}"
[ "$AI_TOOL" != codex ] || OWN_MODEL="${CODEX_MODEL:-}"
REVIEW_TOOL="${DESIGN_REVIEW_TOOL:-$AI_TOOL}"
REVIEW_MODEL="${DESIGN_REVIEW_MODEL:-}"

if [ "$REVIEW_TOOL $REVIEW_MODEL" != "$AI_TOOL $OWN_MODEL" ] && [ -n "$REVIEW_MODEL" ]; then
  review "$REVIEW_TOOL" "$REVIEW_MODEL" "not the implementer's model" && exit 0
  echo "The reviewer $REVIEW_TOOL $REVIEW_MODEL failed; using a fresh run of $AI_TOOL." >&2
fi
review "$AI_TOOL" "$OWN_MODEL" "the implementer's model, fresh context" && exit 0
echo "ERROR: no reviewer answered" >&2
exit 1
