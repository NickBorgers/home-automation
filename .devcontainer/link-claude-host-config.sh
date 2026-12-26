#!/bin/bash
# Preserve absolute paths in host Claude settings when the homes differ.
set -euo pipefail

original="${CLAUDE_HOST_CONFIG_ORIGINAL:-}"
[ -n "$original" ] || exit 0

# Compare the parent directories to handle aliases for the container home.
[ "$(realpath -m -- "$(dirname -- "$original")")" != "$(realpath -m -- "$HOME")" ] || exit 0
[ -L "$original" ] && [ "$(readlink -- "$original")" = "$CLAUDE_HOST_CONFIG_DIR" ] && exit 0

# The host bashrc bind already creates the parent directory. The link inherits
# the access restrictions of the read-only mount.
sudo ln -sT -- "$CLAUDE_HOST_CONFIG_DIR" "$original"
