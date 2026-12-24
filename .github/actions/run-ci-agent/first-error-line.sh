#!/usr/bin/env bash
# Print the line of a CI agent console log that best explains a failure.
#
# Usage: first-error-line.sh <console log> [max length]
#
# The Run agent step calls this when the container exits non-zero, and turns
# the result into an error annotation. The review summary comment reads that
# annotation, so a reader sees why a job failed without opening its log.
#
# Order of preference:
#   0. The hook gate's own failure line ("hook-gate failed (<outcome>): ..."),
#      which already quotes the first error line of the pre-push hook.
#   1. The agent's own failure: the message of the first codex --json event of
#      type "turn.failed", then of type "error". Text after the first escaped
#      line break is dropped, so an HTML error page shows only its first line.
#   2. The first plain (non-JSON) line that reports an error, such as a
#      pre_script failure before the agent starts. A line that ends with ":"
#      introduces the cause, so the next line is added to it.
# It prints nothing when it finds neither. It uses only bash, grep and sed,
# because the self-hosted runner has no jq or python3.
set -euo pipefail

log="${1:?usage: first-error-line.sh <console log> [max length]}"
max="${2:-300}"
[ -s "$log" ] || exit 0

json_message() {
  grep -m1 -E "^\{\"type\":\"$1\"" "$log" \
    | sed -nE 's/.*"message":"(([^"\\]|\\.)*)".*/\1/p' \
    | sed -E 's/\\[rn].*//' \
    | head -n 1
}

# The hook gate prints its failure line last and only when it ends the run,
# so it wins over earlier transient agent errors.
line="$(grep -m1 -E '^hook-gate failed \(' "$log" || true)"
[ -n "$line" ] || line="$(json_message 'turn\.failed' || true)"
[ -n "$line" ] || line="$(json_message 'error' || true)"

if [ -z "$line" ]; then
  # Codex prints "WARNING: ... (os error 1)" on every run, so a WARNING line
  # never counts. "make: *** ... Error 1" does not match: the line before it
  # says what failed.
  pattern='ERROR|[Ee]rror:|FATAL|[Ff]atal:|panic:|[Pp]ermission denied'
  line="$(grep -v -E '^\{' "$log" | grep -v -E '^(WARNING|warning)' \
    | grep -m1 -A1 -E "$pattern" || true)"
  first="$(printf '%s\n' "$line" | head -n 1)"
  if [[ "$first" == *: ]]; then
    line="$first $(printf '%s\n' "$line" | sed -n 2p)"
  else
    line="$first"
  fi
fi

line="$(printf '%s' "$line" | tr -d '\r' | sed -E 's/[[:space:]]+$//')"
[ -n "$line" ] || exit 0
printf '%s\n' "${line:0:$max}"
