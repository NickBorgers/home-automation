#!/bin/bash
# Runs inside the CI image. Mirrors the container script of
# .github/actions/run-ci-agent/action.yml, with these replay changes:
#   - Codex config is written here (local model, reasoning lines, context window)
#     instead of by configure-ai.sh, and points at the in-container logging proxy.
#   - Prompt variables come from files in /replay/vars (CI passes them by env-file and base64).
#   - A replay note sits between repo-rules.md and the role prompt.
#   - No credentials exist. /usr/bin/gh is the replay stub.
# Inputs (env): MODEL, TIMEOUT_MINUTES, PROXY_PORT, SETUP_COMMAND, CONTEXT_WINDOW, COMPACT_LIMIT, LLM_BASE_URL
# Optional (pipeline snapshots with `@include` prompts): WIRE_API (the provider's wire_api line of
# configure-ai.sh for a local model), /replay/envonly (see below). rig.py resolves the includes.
set -uo pipefail

export PATH="$HOME/.local/bin:$PATH"
OUT=/out
R=/replay

# --- configure-ai.sh equivalent -------------------------------------------
mkdir -p "$HOME/.codex"
if [ -n "${CI_CONFIG:-}" ]; then
# Cloud model: exactly what configure-ai.sh writes in CI (no reasoning, window or search overrides),
# except that base_url is the in-container logging proxy, which forwards to the same gateway.
cat > "$HOME/.codex/config.toml" <<EOF
model = "${MODEL}"
model_provider = "gateway"

[model_providers.gateway]
name = "gateway"
base_url = "http://127.0.0.1:${PROXY_PORT}/v1"
env_key = "OPENAI_API_KEY"
EOF
else
WIRE_API_LINE=""
[ -n "${WIRE_API:-}" ] && WIRE_API_LINE="wire_api = \"${WIRE_API}\""
cat > "$HOME/.codex/config.toml" <<EOF
model = "${MODEL}"
model_provider = "gateway"
model_reasoning_summary = "none"
web_search = "disabled"
${CONTEXT_WINDOW:+model_context_window = ${CONTEXT_WINDOW}}
${COMPACT_LIMIT:+model_auto_compact_token_limit = ${COMPACT_LIMIT}}

[model_providers.gateway]
name = "gateway"
base_url = "http://127.0.0.1:${PROXY_PORT}/v1"
env_key = "OPENAI_API_KEY"
${WIRE_API_LINE:-}
stream_idle_timeout_ms = 1800000
EOF
fi
cp "$HOME/.codex/config.toml" "$OUT/codex-config.toml"
export OPENAI_API_KEY=dummy

git config --global user.name "codex[bot]"
git config --global user.email "codex-bot@ci.invalid"
git config --global --add safe.directory /workspace
export GIT_AUTHOR_NAME="codex[bot]" GIT_AUTHOR_EMAIL="codex-bot@ci.invalid"
export GIT_COMMITTER_NAME="codex[bot]" GIT_COMMITTER_EMAIL="codex-bot@ci.invalid"
export GIT_TERMINAL_PROMPT=0
echo "AI pipeline configured: AI_TOOL=codex (bot identity: codex[bot])"

# --- logging proxy ----------------------------------------------------------
[ -n "${CI_CONFIG:-}" ] && export LOGPROXY_SANITIZE=0   # cloud path: pure pass-through
python3 "$R/bin/logproxy.py" "$PROXY_PORT" "$OUT/proxy" "${LLM_BASE_URL:?set LLM_BASE_URL}" > "$OUT/proxy.log" 2>&1 &
PROXY_PID=$!
for _ in $(seq 1 50); do
  (exec 3<>"/dev/tcp/127.0.0.1/$PROXY_PORT") 2>/dev/null && break
  sleep 0.1
done

# --- setup command ----------------------------------------------------------
if [ -n "${SETUP_COMMAND:-}" ] && ! bash -c "$SETUP_COMMAND" > "$OUT/setup.log" 2>&1; then
  echo "ERROR: the setup command failed: $SETUP_COMMAND"
  echo '{"rc": 97, "phase": "setup"}' > "$OUT/exit.json"
  kill "$PROXY_PID" 2>/dev/null
  exit 97
fi

# --- prompt -----------------------------------------------------------------
SHELL_FORMAT=""
for f in "$R"/vars/*; do
  v="$(basename "$f")"
  export "$v=$(cat "$f")"
  SHELL_FORMAT="$SHELL_FORMAT \${$v}"
done
SHELL_FORMAT="$SHELL_FORMAT \${SETUP_COMMAND}"
# Variables the real job exports only after it built the prompt (local-model.sh): in the agent's
# environment, not expanded in the prompt. Absent for the first two pipeline snapshots.
if [ -d "$R/envonly" ]; then
  for f in "$R"/envonly/*; do
    [ -e "$f" ] && export "$(basename "$f")=$(cat "$f")"
  done
fi
PROMPT="$(cat "$R/pipeline/_preamble.md" "$R/pipeline/repo-rules.md" "$R/replay-note.md" "$R/pipeline/prompt.md" \
  | envsubst "$SHELL_FORMAT")"
printf '%s' "$PROMPT" > "$OUT/prompt.txt"
# The prompt variables are not part of the agent's environment in a way that matters, but the
# replay-only ones must not leak into it.
unset REPLAY_NOTE

# --- run-ai.sh equivalent ---------------------------------------------------
codex --version > "$OUT/codex-version.txt" 2>&1
START=$(date +%s.%N)
timeout -k 30s "$((TIMEOUT_MINUTES * 60))s" \
  codex exec --json --dangerously-bypass-approvals-and-sandbox "$PROMPT" \
  < /dev/null > "$OUT/transcript.jsonl" 2>&1
RC=$?
END=$(date +%s.%N)

# --- evidence for the metrics ----------------------------------------------
git -C /workspace status --porcelain > "$OUT/git-status.txt" 2>&1
git -C /workspace rev-parse HEAD > "$OUT/git-head.txt" 2>&1
git -C /workspace diff HEAD > "$OUT/git-diff.patch" 2>&1
cp -r "$HOME/.codex/sessions" "$OUT/codex-sessions" 2>/dev/null
sleep 1
kill "$PROXY_PID" 2>/dev/null
printf '{"rc": %s, "start": %s, "end": %s, "phase": "agent"}\n' "$RC" "$START" "$END" > "$OUT/exit.json"
exit "$RC"
