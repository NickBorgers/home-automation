#!/bin/bash
# Self-test: the devcontainer scripts hand over nothing of the host's Claude
# login. Runs init-host-credentials.sh against FAKE credentials in a throwaway
# HOME, so it never touches the real ~/.claude or this directory's files.
# Usage: bash .devcontainer/test-claude-token.sh
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
ACCESS="fake-access-token-AAAA"
REFRESH="fake-refresh-token-ZZZZ"
LONG="fake-long-lived-LLLL"
fail() { echo "FAIL: $*" >&2; exit 1; }
run_init() { HOME="$TMP/home" XDG_CONFIG_HOME="$TMP/home/.config" bash "$TMP/dc/init-host-credentials.sh" 2>&1; }

# A host with a login and a long-lived token, and files an earlier revision left.
mkdir -p "$TMP/home/.claude" "$TMP/home/.config/claude-devcontainer" "$TMP/dc"
cp "$SRC"/init-host-credentials.sh "$SRC"/stage-ha-env.sh "$TMP/dc/"
printf '{"claudeAiOauth":{"accessToken":"%s","refreshToken":"%s","expiresAt":%s}}' \
  "$ACCESS" "$REFRESH" "$(( ($(date +%s) + 3600) * 1000 ))" >"$TMP/home/.claude/.credentials.json"
echo "$LONG" >"$TMP/home/.config/claude-devcontainer/oauth-token"
chmod 600 "$TMP/home/.config/claude-devcontainer/oauth-token"
echo "$REFRESH" >"$TMP/dc/.claude-credentials"
echo "$ACCESS" >"$TMP/dc/.claude-oauth-token"

out="$(CLAUDE_DEVCONTAINER_OAUTH_TOKEN="$LONG" run_init)"
for secret in "$ACCESS" "$REFRESH" "$LONG"; do
  if grep -rqF "$secret" "$TMP/dc"; then fail "a Claude credential reached .devcontainer"; fi
  if printf '%s' "$out" | grep -qF "$secret"; then fail "a Claude credential was printed"; fi
done
[ ! -e "$TMP/dc/.claude-credentials" ] || fail "old credentials copy should be removed"
[ ! -e "$TMP/dc/.claude-oauth-token" ] || fail "old token file should be removed"

# No lifecycle script may export a Claude token either.
if grep -lE 'CLAUDE_CODE_OAUTH_TOKEN' "$SRC"/*.sh "$SRC"/devcontainer.json | grep -v '/test-claude-token.sh$'; then
  fail "the devcontainer must not set CLAUDE_CODE_OAUTH_TOKEN"
fi
echo "OK: nothing of the host Claude login reaches the container"
