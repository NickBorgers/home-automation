#!/bin/bash

set -euo pipefail

# Load shared tool selection: sets AI_TOOL and AI_BASE_URL.
source "$(dirname "${BASH_SOURCE[0]}")/ai-tool.env"

export PATH="$HOME/.local/bin:$PATH"

# Codex reads its provider config from $CODEX_HOME/config.toml (default
# ~/.codex). The model is
# settable per-workflow via the CODEX_MODEL env var (passed through the
# run-ci-agent composite action's env-file plumbing). Falling back to the
# default lets local devcontainer work without a workflow context.
#
# CODEX_LOCAL_MODEL=true marks a model that the gateway serves from local
# hardware and not from a cloud provider. run-ci-agent sets it after its start
# check (see local-model.sh). Such a model gets extra settings:
# - No reasoning summaries and no web search: these are OpenAI server features.
# - An explicit context window with an earlier auto-compaction limit. Codex
#   does not know the window of a model outside its own list. A local model
#   also gets slow and less exact long before its real window is full.
# - A long stream idle timeout, because a local model can be silent for
#   minutes while it reads a large prompt.
write_codex_config() {
  local base_url="$1"
  local codex_model="${CODEX_MODEL:-gpt-6.2-sol}"
  local codex_dir="${CODEX_HOME:-$HOME/.codex}"
  local model_settings="" provider_settings=""
  if [ "${CODEX_LOCAL_MODEL:-false}" = true ]; then
    model_settings='model_reasoning_summary = "none"
web_search = "disabled"
model_context_window = '"${CODEX_LOCAL_CONTEXT_WINDOW:-327680}"'
model_auto_compact_token_limit = '"${CODEX_LOCAL_COMPACT_LIMIT:-100000}"
    provider_settings='wire_api = "responses"
stream_idle_timeout_ms = 1800000'
  fi
  mkdir -p "$codex_dir"
  cat > "$codex_dir/config.toml" <<EOF
model = "${codex_model}"
model_provider = "litellm"
${model_settings}

[model_providers.litellm]
name = "LiteLLM"
base_url = "${base_url}"
env_key = "OPENAI_API_KEY"
${provider_settings}

# Local models through llm-local. Not the default: start with: codex --profile local
[model_providers.llm-local]
name = "LiteLLM local"
base_url = "https://llm-local.featherback-mermaid.ts.net/v1"
EOF
  # Codex 0.179 and later reject a [profiles.local] table in config.toml when
  # --profile is used. A profile is a file next to it, with top-level keys.
  cat > "$codex_dir/local.config.toml" <<'EOF'
model = "qwen4-4bit"
model_provider = "llm-local"
model_context_window = 327680
model_auto_compact_token_limit = 290000

# Codex turns the apps of the ChatGPT account on by default. They add about
# 85,000 tokens of tool definitions to each request, and they offer the local
# model tools that act on that account.
[features]
apps = false
EOF
}

# Dispatch per selected tool: verify the binary is available, pick a bot git
# identity that matches the tool actually running, and write any on-disk config
# the CLI requires.
case "$AI_TOOL" in
  claude)
    if ! command -v claude &>/dev/null; then
      echo "ERROR: claude not found — expected it baked into the devcontainer image" >&2
      exit 1
    fi
    # Author name preserves tool branding for `git log --author`.
    # Email intentionally uses the RFC 6761 `.invalid` TLD so it cannot map to
    # any GitHub account — if it did (e.g. `claude[bot]@users.noreply.github.com`
    # maps to the claude[bot] GitHub App), then every AI-authored commit would
    # trip GitHub's "require approval for first-time contributors" gate and
    # block PR Tests from running until a maintainer manually approves.
    AI_GIT_NAME_DEFAULT="claude[bot]"
    AI_GIT_EMAIL_DEFAULT="claude-bot@ci.invalid"
    # Claude Code reads ANTHROPIC_API_KEY / ANTHROPIC_BASE_URL straight from the
    # environment — run-ai.sh sets those at invocation time. Nothing to write here.
    #
    # Codex is also used interactively in the devcontainer (for example as a
    # second-opinion reviewer), and AI_TOOL defaults to claude there. Without a
    # config it falls back to a ChatGPT login instead of the LiteLLM proxy.
    # AI_BASE_URL is the Anthropic path here, so name the OpenAI-compatible one
    # explicitly.
    if command -v codex &>/dev/null; then
      write_codex_config "${CODEX_LITELLM_URL}"
    fi
    ;;
  codex)
    if ! command -v codex &>/dev/null; then
      echo "ERROR: codex not found — expected it baked into the devcontainer image" >&2
      exit 1
    fi
    # See claude arm above for why the email uses `.invalid` instead of
    # `@users.noreply.github.com`.
    AI_GIT_NAME_DEFAULT="codex[bot]"
    AI_GIT_EMAIL_DEFAULT="codex-bot@ci.invalid"
    write_codex_config "${AI_BASE_URL}"
    ;;
  *)
    echo "ERROR: unknown AI_TOOL='${AI_TOOL}' (expected 'claude' or 'codex')" >&2
    exit 1
    ;;
esac

AI_GIT_NAME="${AI_GIT_NAME:-$AI_GIT_NAME_DEFAULT}"
AI_GIT_EMAIL="${AI_GIT_EMAIL:-$AI_GIT_EMAIL_DEFAULT}"

if [ "${GITHUB_ACTIONS:-}" = "true" ]; then
  git config --global user.name "${AI_GIT_NAME}"
  git config --global user.email "${AI_GIT_EMAIL}"

  export GIT_AUTHOR_NAME="${AI_GIT_NAME}"
  export GIT_AUTHOR_EMAIL="${AI_GIT_EMAIL}"
  export GIT_COMMITTER_NAME="${AI_GIT_NAME}"
  export GIT_COMMITTER_EMAIL="${AI_GIT_EMAIL}"
fi

echo "AI pipeline configured: AI_TOOL=${AI_TOOL} (bot identity: ${AI_GIT_NAME})"
