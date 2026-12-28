#!/bin/bash
#
# Install git hooks
# This script sets up git hooks from the .githooks directory.
# It's automatically run by the devcontainer postCreateCommand.
#

set -e

echo "📦 Installing git hooks..."

# Get repository root
REPO_ROOT="$(git rev-parse --show-toplevel 2>/dev/null || echo ".")"
cd "$REPO_ROOT"

# Make sure .githooks directory exists
if [ ! -d ".githooks" ]; then
    echo "❌ Error: .githooks directory not found!"
    exit 1
fi

# Make hook scripts executable
chmod +x .githooks/pre-commit .githooks/pre-push .githooks/test-cache.sh

# Point git at the tracked hooks. The path is relative, so every worktree runs its own copy.
# A link in .git/hooks would not do that: worktrees share it, and it leads to the main checkout.
git config core.hooksPath .githooks

echo "✅ Git hooks installed successfully!"
echo ""
echo "Hooks installed:"
echo "  • pre-commit: Formatting, linting, build checks"
echo "  • pre-push: All tests with race detector and coverage"
echo ""
echo "Test caching enabled:"
echo "  • Hooks skip tests if no code changed since last successful run"
echo "  • View status:  .githooks/test-cache.sh --status"
echo "  • Clear cache:  .githooks/test-cache.sh --clear"
echo ""
echo "Emergency bypass (NOT recommended): git commit --no-verify / git push --no-verify"
