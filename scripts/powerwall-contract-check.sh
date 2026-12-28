#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 ]]; then
    echo "Usage: $0 <base-url>" >&2
    exit 2
fi

fixtures="$(dirname "$0")/../homeautomation-go/internal/powerwallsim/testdata"
base="${1%/}"
status=0
while read -r fixture endpoint; do
    echo "$endpoint"
    # Print key paths only. Live bodies may contain hardware serial numbers.
    keys='[paths | select(all(.[]; type == "string")) |
        if $vitals then .[0] |= split("--")[0] else . end | join(".")] | unique[]'
    vitals=false
    if [[ $endpoint == /vitals ]]; then vitals=true; fi
    expected=$(jq -r --argjson vitals "$vitals" "$keys" "$fixtures/$fixture.json")
    actual=$(curl --fail --silent --show-error --max-time 10 "$base$endpoint" | jq -er --argjson vitals "$vitals" "$keys")
    if ! diff -u --label fixture --label proxy <(printf '%s\n' "$expected") <(printf '%s\n' "$actual"); then
        status=1
    fi
done <<'ENDPOINTS'
aggregates /aggregates
charge /api/system_status/soe
capacity /api/system_status
grid /api/system_status/grid_status
name /api/site_info/site_name
health /health
vitals /vitals
ENDPOINTS
exit "$status"
