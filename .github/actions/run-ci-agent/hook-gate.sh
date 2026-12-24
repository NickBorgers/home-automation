#!/usr/bin/env bash
# The hook gate: run the repo's pre-push hook on the agent's commit, inside the
# agent container, and give the agent the output so it can fix what fails.
#
# run-ci-agent calls this after the first `codex exec` turn returned 0, and
# only when its `hook_gate` input is "true". It exists so the runner container
# (which has no Go) never has to run the hooks, and so the agent that wrote the
# commit sees the hook feedback while it still has the context to act on it.
#
# Loop (each pass starts from the current HEAD):
#   1. HEAD == expected old SHA and no uncommitted change to tracked files
#                                      -> no-candidate (nothing to publish)
#      (uncommitted tracked changes with HEAD unmoved mean a commit was
#      rejected or forgotten: that gets a repair turn, not a silent pass)
#   2. HEAD does not descend from old  -> not-descendant
#   3. tree not clean                  -> repair turn (commit or discard)
#   4. run run-pre-push-hook.sh <old> <HEAD> <dest ref>
#   5. HEAD moved during the hook      -> hook-moved-head
#      tree dirty after the hook       -> repair turn
#   6. hook passed                     -> validated
#      hook failed                     -> repair turn, or hook-failed
# A repair turn resumes the codex session with the hook output. It ends with
# "GATE: retry" or "GATE: abandon <reason>". A resume that changes nothing
# (HEAD, `git diff HEAD`, untracked files) is terminal.
#
# One deadline covers every turn and hook run. Each command gets
# min(its cap, time left before the deadline minus a reserve).
#
# Result: HOOK_RESULT_FILE gets `outcome=` and `validated_sha=` lines.
# Exit 0 only for `validated` and `no-candidate`.
#
# Environment (all set by run-ci-agent; tests set them directly):
#   HOOK_EXPECTED_OLD_SHA   the SHA the branch had when the agent started
#   HOOK_DEST_REF           fully qualified ref the runner will push to
#   HOOK_REPAIR_TURNS       resume turns allowed (default 2)
#   HOOK_DEADLINE_EPOCH     overall deadline, seconds since the epoch
#   HOOK_RESERVE_SECONDS    kept free before the deadline (default 180)
#   HOOK_RUN_CAP_SECONDS    cap for one hook run (default 900)
#   HOOK_RESUME_CAP_SECONDS cap for one resume turn (default 600)
#   HOOK_KILL_AFTER         grace between SIGTERM and SIGKILL (default 30s)
#   HOOK_MIN_SECONDS        least time worth starting a command (default 30)
#   HOOK_HELPER             path of run-pre-push-hook.sh
#   HOOK_RESULT_FILE        where to write the result
#   HOOK_LOG_FILE           hook output and gate notes (kept in the artifact)
#   CI_AGENT_OUTPUT_FILE    JSONL of the first turn; resume turns are appended
set -uo pipefail

: "${HOOK_EXPECTED_OLD_SHA:?}" "${HOOK_DEST_REF:?}" "${HOOK_RESULT_FILE:?}"
: "${HOOK_DEADLINE_EPOCH:?}" "${CI_AGENT_OUTPUT_FILE:?}"
REPAIR_TURNS="${HOOK_REPAIR_TURNS:-2}"
RESERVE="${HOOK_RESERVE_SECONDS:-180}"
RUN_CAP="${HOOK_RUN_CAP_SECONDS:-900}"
RESUME_CAP="${HOOK_RESUME_CAP_SECONDS:-600}"
MIN_SECONDS="${HOOK_MIN_SECONDS:-30}"
KILL_AFTER="${HOOK_KILL_AFTER:-30s}"
HELPER="${HOOK_HELPER:-$(dirname "${BASH_SOURCE[0]}")/run-pre-push-hook.sh}"
LOG="${HOOK_LOG_FILE:-/dev/null}"
OLD="$HOOK_EXPECTED_OLD_SHA"
SCRATCH="$(mktemp -d "${TMPDIR:-/tmp}/hook-gate.XXXXXX")"
trap 'rm -rf "$SCRATCH"' EXIT

note() { printf '[hook-gate] %s\n' "$*" | tee -a "$LOG" >&2; }

# Write the result atomically, print one summary line, and leave.
finish() { # outcome validated_sha detail
  local outcome="$1" sha="${2:-}" detail="${3:-}"
  printf 'outcome=%s\nvalidated_sha=%s\n' "$outcome" "$sha" > "$HOOK_RESULT_FILE.tmp"
  mv "$HOOK_RESULT_FILE.tmp" "$HOOK_RESULT_FILE"
  case "$outcome" in
    validated | no-candidate)
      note "outcome: $outcome ${sha}"
      exit 0 ;;
    *)
      # first-error-line.sh quotes this line in the "CI agent failed" annotation.
      echo "hook-gate failed ($outcome): ${detail:-no detail}" >&2
      echo "hook-gate failed ($outcome): ${detail:-no detail}" >> "$LOG"
      exit 1 ;;
  esac
}

# Seconds a command may use: its cap, or what is left before the deadline
# minus the reserve. Prints nothing and returns 1 when too little time remains.
# The second argument is time to hold back for what must follow (a repair turn
# must leave room to run the hook on its result).
budget() { # cap [hold back seconds]
  local left=$((HOOK_DEADLINE_EPOCH - $(date +%s) - RESERVE - ${2:-0})) t="$1"
  [ "$left" -lt "$t" ] && t="$left"
  [ "$t" -ge "$MIN_SECONDS" ] || return 1
  echo "$t"
}

first_error() { # file
  grep -m1 -iE 'error|fail|panic|❌|✗' "$1" 2>/dev/null \
    | sed -E 's/^[[:space:]]+//' | cut -c1-200
}

# One hash for HEAD, tracked changes and untracked (not ignored) files.
tree_state() {
  {
    git rev-parse HEAD
    git diff --cached
    git diff
    git ls-files --others --exclude-standard | sort | git hash-object --stdin-paths
  } 2>&1 | git hash-object --stdin
}

dirty() { [ -n "$(git status --porcelain --untracked-files=all)" ]; }

thread_id() {
  grep -m1 '"type":"thread.started"' "$CI_AGENT_OUTPUT_FILE" 2>/dev/null \
    | sed -nE 's/.*"thread_id":"([^"]+)".*/\1/p'
}

repair_prompt() { # reason-text detail-file
  cat <<EOF
The repository's git hooks ran on your commit and reported a problem.

Problem: $1
First error line: ${last_detail:-none}

Details (last part of the output; the whole output is in $2):
$(tail -n 150 "$2" | cut -c1-400 | tail -c 12000)

What to do:
- Fix the cause in the working tree, run \`make pre-commit\`, and commit on the current branch.
- Do not push, fetch, rebase or reset. Do not use --no-verify. Do not leave uncommitted changes.
- Keep to the scope of your original task: fix only what your change broke. If the hook fails on something your change did not cause (an unrelated or flaky test), do not edit unrelated code to make it pass. End with GATE: abandon and name the failing test.
- The gate runs the pre-push hook again on your new HEAD.
- If the failure comes from the environment and not from your change (network, missing tool, runner fault), do not guess at a fix.

End your final message with exactly one line:
GATE: retry
or, for a failure you cannot fix:
GATE: abandon <one-line reason>
EOF
}

repairs=0
while :; do
  head="$(git rev-parse HEAD)"
  if [ "$head" = "$OLD" ] && git diff --quiet HEAD && git diff --cached --quiet; then
    finish no-candidate "" "HEAD is the expected old SHA"
  fi
  if ! git merge-base --is-ancestor "$OLD" "$head"; then
    finish not-descendant "" "HEAD $head does not descend from $OLD"
  fi

  problem=""
  last_detail=""
  detail_file="$SCRATCH/detail.$repairs"
  : > "$detail_file"

  if dirty; then
    problem="the working tree is not clean (uncommitted or untracked files). Commit them or discard them."
    git status --short > "$detail_file"
  else
    run_for="$(budget "$RUN_CAP")" || finish deadline "" "no time left to run the pre-push hook"
    note "running the pre-push hook on $head (cap ${run_for}s)"
    timeout -k "$KILL_AFTER" "${run_for}s" bash "$HELPER" "$OLD" "$head" "$HOOK_DEST_REF" > "$SCRATCH/hook.out" 2>&1
    rc=$?
    # The log file keeps the raw output. The live log gets a "| " prefix. The
    # runner trims leading spaces before it looks for "::", so only a visible
    # prefix keeps a line from acting as a workflow command.
    tee -a "$LOG" < "$SCRATCH/hook.out" | sed 's/^/| /'
    if [ "$rc" -eq 124 ] || [ "$rc" -eq 137 ]; then
      finish hook-timeout "" "the pre-push hook ran past ${run_for}s"
    fi
    if [ "$(git rev-parse HEAD)" != "$head" ]; then
      finish hook-moved-head "" "the hook moved HEAD from $head"
    fi
    if [ "$rc" -ne 0 ]; then
      problem="the pre-push hook failed (exit $rc)."
      cp "$SCRATCH/hook.out" "$detail_file"
      last_detail="$(first_error "$SCRATCH/hook.out")"
    elif dirty; then
      problem="the pre-push hook passed but left the working tree dirty, so this commit is not publishable as is."
      { git status --short; git diff HEAD; } > "$detail_file"
      last_detail="the hook changed the working tree"
    else
      finish validated "$head"
    fi
  fi

  if [ "$repairs" -ge "$REPAIR_TURNS" ]; then
    detail="${last_detail:-$problem}"
    case "$problem" in
      "the working tree"*) finish dirty-tree "" "$problem" ;;
      "the pre-push hook passed"*) finish hook-dirtied-tree "" "$detail" ;;
      *) finish hook-failed "" "$detail" ;;
    esac
  fi

  id="$(thread_id)"
  [ -n "$id" ] || finish resume-failed "" "no thread_id in the first turn's output; cannot resume. $problem ${last_detail}"

  turn_for="$(budget "$RESUME_CAP" "$RUN_CAP")" || finish deadline "" "no time left for a repair turn. $problem ${last_detail}"
  repairs=$((repairs + 1))
  note "repair turn $repairs/$REPAIR_TURNS: $problem (cap ${turn_for}s)"
  before="$(tree_state)"
  repair_prompt "$problem" "$detail_file" > "$SCRATCH/prompt.txt"
  rm -f "$SCRATCH/last.md"
  # `-o` writes the agent's final message; the GATE line is read from it.
  timeout -k "$KILL_AFTER" "${turn_for}s" codex exec resume \
    --json \
    --dangerously-bypass-approvals-and-sandbox \
    -o "$SCRATCH/last.md" \
    "$id" "$(cat "$SCRATCH/prompt.txt")" \
    < /dev/null 2>&1 | tee -a "$CI_AGENT_OUTPUT_FILE"
  rc=${PIPESTATUS[0]}
  if [ "$rc" -eq 124 ] || [ "$rc" -eq 137 ]; then
    finish resume-timeout "" "the repair turn ran past ${turn_for}s"
  fi
  if [ "$rc" -ne 0 ]; then
    finish resume-failed "" "codex exec resume exited $rc"
  fi
  verdict="$(grep -E '^GATE:' "$SCRATCH/last.md" 2>/dev/null | tail -n 1 || true)"
  case "$verdict" in
    "GATE: abandon"*) finish abandoned "" "${verdict#GATE: abandon }" ;;
  esac
  if [ "$(tree_state)" = "$before" ]; then
    finish resume-no-change "" "the repair turn changed nothing. $problem ${last_detail}"
  fi
done
