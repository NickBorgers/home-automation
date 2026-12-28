#!/usr/bin/env bash
# Is the pull request still open?
#
# Prints one line for $GITHUB_OUTPUT: `open=true` or `open=false`. Messages go
# to stderr. Always exits 0.
#
# Only a clear "merged" or "closed" answer gives `open=false`. An API failure
# gives `open=true`, so an open PR never loses its review to a lookup error.
#
# Env: GH_TOKEN, GITHUB_REPOSITORY, PR_NUMBER.
set -uo pipefail

for attempt in 1 2 3; do
  STATE=$(gh api "repos/${GITHUB_REPOSITORY}/pulls/${PR_NUMBER}" \
    --jq 'if .merged then "merged" else .state end') || STATE=""
  case "$STATE" in
    open)
      echo "open=true"
      exit 0 ;;
    merged|closed)
      echo "::notice::PR #${PR_NUMBER} is ${STATE}. The review stops here. This is not a verdict." >&2
      echo "open=false"
      exit 0 ;;
  esac
  [ "$attempt" -eq 3 ] || sleep 2
done
echo "::warning::Could not read the state of PR #${PR_NUMBER}. The run continues as if it is open." >&2
echo "open=true"
