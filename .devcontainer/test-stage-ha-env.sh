#!/bin/bash
# Self-test for stage-ha-env.sh, with a fake .env in a throwaway directory.
# Usage: bash .devcontainer/test-stage-ha-env.sh
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
mkdir "$TMP/dc" "$TMP/bin"
cp "$SRC/stage-ha-env.sh" "$TMP/dc/"

# Wrappers: each time the script runs one of these, no staged file may be group or world readable.
for tool in cat chmod mv; do
  cat >"$TMP/bin/$tool" <<WRAP
#!/bin/bash
[ -z "\$(find "$TMP/dc" -name '.ha-env*' \( -perm -040 -o -perm -004 \))" ] || touch "$TMP/exposed"
[ "$tool" != cat ] || [ -z "\${FAIL_CAT:-}" ] || exit 1
exec "$(command -v "$tool")" "\$@"
WRAP
  chmod +x "$TMP/bin/$tool"
done

stage() { (umask 022; PATH="$TMP/bin:$PATH" HOME_AUTOMATION_ENV_FILE="$TMP/env" bash "$TMP/dc/stage-ha-env.sh" 2>/dev/null); }
left() { find "$TMP/dc" -name '.ha-env*' | wc -l | tr -d ' '; }

stage || fail "a missing source must not fail"
[ "$(left)" = 0 ] || fail "a missing source must stage nothing"

echo "HA_TOKEN=fake" >"$TMP/env"
chmod 644 "$TMP/env"
stage || fail "a mode 644 source must not fail"
[ "$(left)" = 0 ] || fail "a mode 644 source must be ignored"

chmod 600 "$TMP/env"
stage || fail "a mode 600 source must be staged"
cmp -s "$TMP/env" "$TMP/dc/.ha-env" || fail "the staged file must match the source"
[ -n "$(find "$TMP/dc/.ha-env" -perm 600)" ] || fail "the staged file must have mode 600"
[ "$(left)" = 1 ] || fail "no temporary file may be left behind"

! FAIL_CAT=1 stage || fail "a failed copy must fail the script"
[ "$(left)" = 0 ] || fail "a failed copy must leave no file behind"
[ ! -e "$TMP/exposed" ] || fail "a staged file was group or world readable"
echo "OK: stage-ha-env.sh keeps the staged .env private and leaves no temporary file"
