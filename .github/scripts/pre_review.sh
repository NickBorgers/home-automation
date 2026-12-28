#!/usr/bin/env bash
# Review a large change once, before its pull request opens. Rules and limits: docs/agents/PRE_REVIEW.md.
#
#   pre_review.sh --tier                 print the size gate: small, full or config-only, and why
#   pre_review.sh [--request <file>]     run the gate, then one reviewer if the gate says full
#
# <file> holds the request that the change answers. Without it, the ISSUE_* variables are used.
# The first line of the output starts with "Pre-review:". The PR body quotes it.
#
# Exit 0: reviewed, skipped, or the reviewer could not run. The author opens the PR in each case.
# Exit 2: wrong use, for example uncommitted changes. Fix that and run it again.
#
# PRE_REVIEW_BASE            base branch (default: the default branch of origin)
# PRE_REVIEW_SECONDS         time limit for all attempts together (default 900)
# DESIGN_REVIEW_TOOL, _MODEL the reviewer, as in review_design_note.sh
# With AI_API_KEY the reviewer runs through run-ai.sh. Without it, the script uses the login of the
# local claude or codex CLI, with read-only tools.
set -euo pipefail

usage() { echo "ERROR: $1" >&2; exit 2; }

MODE=review
REQUEST=""
while [ $# -gt 0 ]; do
  case "$1" in
    --tier) MODE=tier; shift ;;
    --request) [ -r "${2:-}" ] || usage "--request needs a readable file"; REQUEST="$(cat "$2")"; shift 2 ;;
    *) usage "unknown argument $1" ;;
  esac
done

PIPELINE="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$(git rev-parse --show-toplevel)"
[ -z "$(git status --porcelain --untracked-files=no)" ] || usage "commit your changes first; the review reads commits only"
UNTRACKED="$(git ls-files --others --exclude-standard)"
[ -z "$UNTRACKED" ] || printf 'WARNING: these untracked files are not in the review:\n%s\n' "$UNTRACKED" >&2

WORK="$(mktemp -d)"
trap 'git worktree remove --force "$WORK/tree" 2>/dev/null || true; rm -rf "$WORK"' EXIT
BRANCH="$(git symbolic-ref -q --short HEAD || echo detached)"
RECORD="$(git rev-parse --absolute-git-dir)/pre-review/${BRANCH//\//_}"

# Print the result and keep it. The issue workflow compares the first line with the PR body.
finish() {
  mkdir -p "$(dirname "$RECORD")"
  tee "$RECORD"
}

BASE="${PRE_REVIEW_BASE:-$(git symbolic-ref -q --short refs/remotes/origin/HEAD || echo origin/main)}"
[[ "$BASE" != origin/* ]] || GIT_TERMINAL_PROMPT=0 timeout 30 git fetch -q origin "${BASE#origin/}" 2>/dev/null \
  || echo "WARNING: could not fetch $BASE; using the local copy" >&2
if ! git merge-base "$BASE" HEAD > /dev/null 2>&1; then
  echo "Pre-review: did not run (no common commit with the base branch $BASE)" | finish
  exit 0
fi
# Fixed options, so that a personal git config cannot change the format.
branch_diff() { git diff --no-ext-diff --no-textconv --no-color -M --src-prefix=a/ --dst-prefix=b/ "$@" "$BASE...HEAD"; }
FILES="$(branch_diff --name-only)"
[ -n "$FILES" ] || usage "no committed change against $BASE"

# The same decision as "Decide the review tier" in agent-code-review.yml, round 1.
decide_tier() {
  if ! grep -qv '^configs/' <<< "$FILES"; then
    printf 'tier=config-only\nreason=every file is under configs/\n'
    return
  fi
  local merge=()
  [ -z "$(git rev-list --merges "$BASE..HEAD")" ] || merge=(--merge-commit)
  git show "$BASE:.github/ci/critical-paths.txt" > "$WORK/critical-paths" 2>/dev/null || : > "$WORK/critical-paths"
  branch_diff > "$WORK/diff"
  python3 "$PIPELINE/.github/scripts/review_tier.py" "${merge[@]}" --critical-paths "$WORK/critical-paths" < "$WORK/diff"
}
GATE="$(decide_tier)" || GATE=$'tier=full\nreason=the tier could not be decided'
if [ "$MODE" = tier ]; then
  echo "$GATE"
  exit 0
fi
TIER="$(sed -n 's/^tier=//p' <<< "$GATE")"
if [ "$TIER" != full ]; then
  echo "Pre-review: skipped ($TIER: $(sed -n 's/^reason=//p' <<< "$GATE"))" | finish
  exit 0
fi

# One pass per branch. A second run shows the first answer again.
if head -n 1 "$RECORD" 2>/dev/null | grep -qE '^Pre-review: [0-9]+ findings by '; then
  echo "This branch already had its one pre-review. This is that answer. Open the PR." >&2
  echo "For a different change on this branch name, delete $RECORD first." >&2
  cat "$RECORD"
  exit 0
fi

if [ -z "$REQUEST" ] && [ -n "${ISSUE_NUMBER:-}" ]; then
  REQUEST="$(printf 'Issue #%s: %s\n\n%s\n\nIssue comments:\n%s' \
    "$ISSUE_NUMBER" "${ISSUE_TITLE:-}" "${ISSUE_BODY:-}" "${ISSUE_COMMENTS:-}")"
fi
REQUEST="${REQUEST:-No request text was given. Judge what the diff itself sets out to do.}"
export BASE REQUEST

PROMPTS="$PIPELINE/.github/ci/prompts"
{
  # The preamble describes the tools of a CI agent.
  [ -z "${AI_API_KEY:-}" ] || cat "$PROMPTS/_preamble.md"
  git show "$BASE:.github/ci/repo-rules.md" 2>/dev/null || true
  # The same @include rule as the run-ci-agent action.
  while IFS= read -r line; do
    if [[ "$line" =~ ^@include\ ([A-Za-z0-9._-]+)$ ]]; then cat "$PROMPTS/${BASH_REMATCH[1]}"; else printf '%s\n' "$line"; fi
  done < "$PROMPTS/pre-review.md"
} > "$WORK/template"
# shellcheck disable=SC2016 # envsubst takes the names literally
PROMPT="$(envsubst '${BASE} ${REQUEST}' < "$WORK/template")" || PROMPT=""

DEADLINE=$(( $(date +%s) + ${PRE_REVIEW_SECONDS:-900} ))
FAILURES=""
failed() { FAILURES="${FAILURES:+$FAILURES; }$1"; }

run_cli() { # tool, model, seconds
  local limit=(timeout -k 10s "$3")
  # CLAUDECODE would tell a nested claude that it runs inside another session.
  local clean=(env -u GH_TOKEN -u GITHUB_TOKEN -u CLAUDECODE)
  if [ -n "${AI_API_KEY:-}" ]; then
    "${clean[@]}" AI_TOOL="$1" CLAUDE_MODEL="$2" CODEX_MODEL="$2" \
      "${limit[@]}" bash "$PIPELINE/.devcontainer/run-ai.sh" "$PROMPT"
  elif [ "$1" = codex ]; then
    "${clean[@]}" "${limit[@]}" codex exec --json --sandbox read-only ${2:+--model "$2"} "$PROMPT"
  else
    "${clean[@]}" "${limit[@]}" claude -p "$PROMPT" ${2:+--model "$2"} --permission-mode default \
      --tools "Read,Grep,Glob,Bash" \
      --allowedTools "Read,Grep,Glob,Bash(git diff:*),Bash(git log:*),Bash(git show:*),Bash(git grep:*)"
  fi
}

review() { # tool, model, description
  local left=$(( DEADLINE - $(date +%s) )) status=0 count name="$1${2:+ $2}"
  [ "$left" -gt 0 ] || { failed "no time left for $name"; return 0; }
  (cd "$WORK/tree" && run_cli "$1" "$2" "$left") < /dev/null > "$WORK/out" 2> "$WORK/err" || status=$?
  if [ "$status" -ne 0 ]; then
    tail -n 5 "$WORK/err" >&2
    case "$status" in
      124 | 137) failed "$name timed out" ;;
      127) failed "$1 is not installed" ;;
      *) failed "$name failed" ;;
    esac
    return 0
  fi
  if [ "$1" = codex ]; then
    # codex prints JSON events; the last message is the review.
    jq -rRn '[inputs | fromjson? | select(.item.type? == "agent_message") | .item.text] | last // empty' \
      "$WORK/out" > "$WORK/text" || : > "$WORK/text"
  else
    cp "$WORK/out" "$WORK/text"
  fi
  # The last line shows that the review is complete.
  count="$(sed -nE 's/^[*`]*FINDINGS: *([0-9]+)[*`. ]*$/\1/p' "$WORK/text" | tail -n 1)"
  [ -n "$count" ] || { failed "$name gave no complete answer"; return 0; }
  { printf 'Pre-review: %s findings by %s (%s) at %s\n\n' "$count" "$name" "$3" "$(git rev-parse --short HEAD)"
    cat "$WORK/text"; } | finish
  exit 0
}

if [ -z "$PROMPT" ]; then
  failed "the prompt could not be built"
elif ! git worktree add -q --detach "$WORK/tree" HEAD; then
  # The reviewer gets its own checkout, so it cannot change the author's files.
  failed "no worktree for the reviewer"
elif [ -n "${AI_API_KEY:-}" ]; then
  OWN_TOOL="${AI_TOOL:-claude}"
  OWN_MODEL="${CLAUDE_MODEL:-}"
  [ "$OWN_TOOL" != codex ] || OWN_MODEL="${CODEX_MODEL:-}"
  TOOL="${DESIGN_REVIEW_TOOL:-$OWN_TOOL}"
  if [ -n "${DESIGN_REVIEW_MODEL:-}" ] && [ "$TOOL $DESIGN_REVIEW_MODEL" != "$OWN_TOOL $OWN_MODEL" ]; then
    review "$TOOL" "$DESIGN_REVIEW_MODEL" "not the implementer's model"
  fi
  review "$OWN_TOOL" "$OWN_MODEL" "the implementer's model, fresh context"
else
  FIRST="${DESIGN_REVIEW_TOOL:-claude}"
  review "$FIRST" "${DESIGN_REVIEW_MODEL:-}" "local login, fresh context"
  if [ "$FIRST" = claude ]; then SECOND=codex; else SECOND=claude; fi
  review "$SECOND" "" "local login, fresh context"
fi
echo "Pre-review: did not run ($FAILURES)" | finish
