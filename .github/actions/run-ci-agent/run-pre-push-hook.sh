#!/usr/bin/env bash
# Run .githooks/pre-push the way `git push origin <sha>:<dest ref>` would.
#
# Usage: run-pre-push-hook.sh <expected old sha> <candidate sha> <dest ref>
#
# The CI hook gate calls this inside the agent container, where nothing is
# pushed yet. Git runs the hook with the arguments `<remote name> <remote url>`
# and one stdin line `<local ref> <local sha> <remote ref> <remote sha>`.
# For a push of a raw SHA, the local ref is the SHA itself. A guard test
# (.github/scripts/test_ci_hook_gate.py) compares this output with real git.
set -euo pipefail

old="${1:?usage: run-pre-push-hook.sh <expected old sha> <candidate sha> <dest ref>}"
candidate="${2:?usage: run-pre-push-hook.sh <expected old sha> <candidate sha> <dest ref>}"
dest="${3:?usage: run-pre-push-hook.sh <expected old sha> <candidate sha> <dest ref>}"

root="$(git rev-parse --show-toplevel)"
cd "$root"
url="$(git remote get-url origin)"
printf '%s %s %s %s\n' "$candidate" "$candidate" "$dest" "$old" \
  | "$root/.githooks/pre-push" origin "$url"
