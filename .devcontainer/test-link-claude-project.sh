#!/bin/bash

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LINKER="$SCRIPT_DIR/link-claude-project.sh"
PROJECT_SLUG=$(printf '%s' "$(cd "$SCRIPT_DIR/.." && pwd)" | sed 's/[^a-zA-Z0-9]/-/g')
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

new_case() {
    CASE_DIR="$TMP/$1"
    TEST_HOME="$CASE_DIR/home"
    HOST_PROJECTS="$CASE_DIR/host-projects"
    PROJECT_PATH="$TEST_HOME/.claude/projects/$PROJECT_SLUG"
    HOST_PATH="$HOST_PROJECTS/$PROJECT_SLUG"
    MOUNTINFO="$CASE_DIR/mountinfo"
    MOCK_BIN="$CASE_DIR/bin"
    mkdir -p "$PROJECT_PATH" "$HOST_PATH" "$MOCK_BIN"
    : >"$MOUNTINFO"
}

run_linker() {
    HOME="$TEST_HOME" \
        CLAUDE_HOST_PROJECTS_DIR="$HOST_PROJECTS" \
        CLAUDE_MOUNTINFO_FILE="$MOUNTINFO" \
        PATH="$MOCK_BIN:$PATH" \
        bash "$LINKER"
}

new_case plain-migration
printf 'session' >"$PROJECT_PATH/session.jsonl"
run_linker
[ -L "$PROJECT_PATH" ] || fail "plain project directory was not replaced by a symlink"
[ "$(cat "$HOST_PATH/session.jsonl")" = session ] || fail "session was not migrated"

new_case nested-memory-mount
printf 'plan' >"$PROJECT_PATH/plan.md"
printf '1 2 3 4 %s/memory 6 7\n' "$PROJECT_PATH" >"$MOUNTINFO"
cat >"$MOCK_BIN/sudo" <<'EOF'
#!/bin/bash
printf '%s\n' "$*" >"$MOCK_SUDO_LOG"
EOF
chmod +x "$MOCK_BIN/sudo"
MOCK_SUDO_LOG="$CASE_DIR/sudo.log" run_linker
[ "$(cat "$HOST_PATH/plan.md")" = plan ] || fail "state was not migrated before bind mount"
[ "$(cat "$CASE_DIR/sudo.log")" = "mount --bind $HOST_PATH $PROJECT_PATH" ] || fail "whole project was not bind-mounted"

new_case already-mounted
printf '1 2 3 4 %s 6 7\n1 2 3 4 %s/memory 6 7\n' "$PROJECT_PATH" "$PROJECT_PATH" >"$MOUNTINFO"
cat >"$MOCK_BIN/sudo" <<'EOF'
#!/bin/bash
exit 99
EOF
chmod +x "$MOCK_BIN/sudo"
run_linker

new_case "nested mount escaped path"
escaped_project_path=${PROJECT_PATH// /\\040}
printf '1 2 3 4 %s/memory 6 7\n' "$escaped_project_path" >"$MOUNTINFO"
cat >"$MOCK_BIN/sudo" <<'EOF'
#!/bin/bash
printf '%s\n' "$*" >"$MOCK_SUDO_LOG"
EOF
chmod +x "$MOCK_BIN/sudo"
MOCK_SUDO_LOG="$CASE_DIR/sudo.log" run_linker
[ "$(cat "$CASE_DIR/sudo.log")" = "mount --bind $HOST_PATH $PROJECT_PATH" ] || fail "escaped nested mount was not detected"

new_case copy-failure
printf 'only-copy' >"$PROJECT_PATH/session.jsonl"
cat >"$MOCK_BIN/cp" <<'EOF'
#!/bin/bash
exit 1
EOF
chmod +x "$MOCK_BIN/cp"
if run_linker; then
    fail "copy failure unexpectedly succeeded"
fi
[ -f "$PROJECT_PATH/session.jsonl" ] || fail "copy failure removed the source state"
[ ! -L "$PROJECT_PATH" ] || fail "copy failure replaced the source with a symlink"

echo "Claude project linker tests passed"
