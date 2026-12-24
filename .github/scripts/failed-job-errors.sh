#!/usr/bin/env bash
# Print one line per failed job of a workflow run: "<job name>: <first error>".
#
# Usage: failed-job-errors.sh <owner/repo> <run id>
#
# The review summary comment shows these lines, so a reader sees which job
# failed and why without opening the logs. The error is the job's first
# error annotation, in this order:
#   1. "CI agent failed", which run-ci-agent writes from the container output.
#   2. Any other error, except the generic "Process completed with exit code".
#   3. The generic exit-code error.
# Needs `gh` with actions: read and checks: read, and `jq`.
set -euo pipefail

repo="${1:?usage: failed-job-errors.sh <owner/repo> <run id>}"
run_id="${2:?usage: failed-job-errors.sh <owner/repo> <run id>}"

gh api --paginate "repos/${repo}/actions/runs/${run_id}/jobs?per_page=100" \
  --jq '.jobs[] | select(.conclusion == "failure") | [.id, .name] | @tsv' \
| while IFS=$'\t' read -r job_id job_name; do
    message="$(gh api "repos/${repo}/check-runs/${job_id}/annotations?per_page=100" \
      --jq '[.[] | select(.annotation_level == "failure")]
            | (map(select(.title == "CI agent failed"))
               + map(select(.title != "CI agent failed"
                            and (.message | startswith("Process completed with exit code") | not)))
               + .)
            | (.[0].message // "no error annotation")
            | split("\n")[0]' 2>/dev/null || echo "could not read annotations")"
    # The summary puts these lines in a code block; a backtick could close it.
    printf '%s: %s\n' "$job_name" "${message//\`/}" | cut -c1-400
  done
