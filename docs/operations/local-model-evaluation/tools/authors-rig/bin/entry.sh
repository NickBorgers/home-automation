#!/bin/bash
# Runs inside the CI image. Mirrors the container script of
# .github/actions/run-ci-agent/action.yml (pipeline-45b8da1d), with these replay changes:
#   - The CLI config is written here (local model, context window, logging proxy) instead of by
#     configure-ai.sh. HARNESS selects codex or crush (run-ai.sh knows only claude|codex).
#   - Prompt variables come from files in /replay/vars (CI: env-file plus the pre_script).
#   - A short replay note sits between repo-rules.md and the role prompt.
#   - No credentials exist. /usr/bin/gh is the replay stub, `origin` is a local bare repository,
#     /usr/local/bin/git is a logging wrapper around the real git.
# Inputs (env): HARNESS MODEL TIMEOUT_MINUTES PROXY_PORT UPSTREAM SETUP_COMMAND SETUP_REQUIRED
#   CONTEXT_WINDOW COMPACT_LIMIT HOOK_GATE HOOK_OLD_SHA HOOK_DEST_REF HOOK_RUN_CAP_MINUTES
#   HOOK_REPAIR_TURNS HOOK_RESUME_CAP_MINUTES MOCK_SCRIPT (dry run only)
set -uo pipefail

export PATH="$HOME/.local/bin:$PATH"
OUT=/out
R=/replay
TOOLS="$R/pipeline"
export CRUSH_DATA_DIR="$OUT/crush-data" CRUSH_STDERR="$OUT/crush-stderr.log" CRUSH_MODEL="rigproxy/$MODEL"

# --- dry-run model ----------------------------------------------------------
if [ -n "${MOCK_SCRIPT:-}" ]; then
  python3 "$R/bin/mockllm.py" "$((PROXY_PORT + 1))" "$MOCK_SCRIPT" > "$OUT/mock.log" 2>&1 &
  MOCK_PID=$!
  UPSTREAM="http://127.0.0.1:$((PROXY_PORT + 1))"
fi

# --- configure-ai.sh equivalent -------------------------------------------
case "$HARNESS" in
  codex)
    mkdir -p "$HOME/.codex"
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
stream_idle_timeout_ms = 1800000
EOF
    cp "$HOME/.codex/config.toml" "$OUT/codex-config.toml"
    BOT="codex[bot]"; BOT_EMAIL="codex-bot@ci.invalid"
    codex --version > "$OUT/harness-version.txt" 2>&1
    ;;
  crush)
    # The repository has its own .crush.json with a provider that points straight at
    # the gateway. The rig's provider has another id and is selected with -m, so every request goes
    # through the logging proxy (and, in a dry run, never leaves the container).
    mkdir -p "$HOME/.config/crush"
    cat > "$HOME/.config/crush/crush.json" <<EOF
{
  "\$schema": "https://charm.land/crush.json",
  "providers": {
    "rigproxy": {
      "name": "Rig proxy", "type": "${CRUSH_API:-openai-compat}",
      "base_url": "http://127.0.0.1:${PROXY_PORT}/v1", "api_key": "dummy",
      "models": [{"id": "${MODEL}", "name": "${MODEL}", "context_window": ${CONTEXT_WINDOW:-120000},
                  "default_max_tokens": ${CRUSH_MAX_TOKENS:-16000}}]
    }
  },
  "models": {"large": {"model": "${MODEL}", "provider": "rigproxy"},
             "small": {"model": "${MODEL}", "provider": "rigproxy"}},
  "options": {"disable_provider_auto_update": true, "disable_metrics": true}
}
EOF
    cp "$HOME/.config/crush/crush.json" "$OUT/crush-config.json"
    BOT="crush[bot]"; BOT_EMAIL="crush-bot@ci.invalid"
    crush --version > "$OUT/harness-version.txt" 2>&1
    ;;
  *) echo "unknown HARNESS=$HARNESS"; exit 2 ;;
esac
export OPENAI_API_KEY=dummy AI_API_KEY=dummy

git config --global user.name "$BOT"
git config --global user.email "$BOT_EMAIL"
git config --global --add safe.directory /workspace
git config --global --add safe.directory /remote.git
export GIT_AUTHOR_NAME="$BOT" GIT_AUTHOR_EMAIL="$BOT_EMAIL"
export GIT_COMMITTER_NAME="$BOT" GIT_COMMITTER_EMAIL="$BOT_EMAIL"
export GIT_TERMINAL_PROMPT=0
echo "AI pipeline configured: AI_TOOL=$HARNESS (bot identity: $BOT)"

# --- logging proxy ----------------------------------------------------------
python3 "$R/bin/logproxy.py" "$PROXY_PORT" "$OUT/proxy" "${UPSTREAM:-${LLM_BASE_URL:?set LLM_BASE_URL}}" \
  > "$OUT/proxy.log" 2>&1 &
PROXY_PID=$!
for _ in $(seq 1 50); do
  (exec 3<>"/dev/tcp/127.0.0.1/$PROXY_PORT") 2>/dev/null && break
  sleep 0.1
done

finish() { # rc phase
  kill "$PROXY_PID" ${MOCK_PID:-} 2>/dev/null
  printf '{"rc": %s, "start": %s, "end": %s, "phase": "%s", "gate_rc": %s}\n' \
    "$1" "${START:-0}" "$(date +%s.%N)" "$2" "${GATE_RC:-null}" > "$OUT/exit.json"
  exit "$1"
}

# --- setup command (action.yml: setup_command / setup_required) --------------
if [ -n "${SETUP_COMMAND:-}" ] && ! bash -c "$SETUP_COMMAND" > "$OUT/setup.log" 2>&1; then
  if [ "${SETUP_REQUIRED:-true}" = true ]; then
    echo "ERROR: the setup command failed: $SETUP_COMMAND"
    finish 97 setup
  fi
  echo "::warning::the setup command failed; the agent starts anyway"
  git config core.hooksPath .githooks
fi

# --- prompt (action.yml: preamble + repo rules + prompt, envsubst with an explicit list) -------
SHELL_FORMAT=""
for f in "$R"/vars/*; do
  v="$(basename "$f")"
  export "$v=$(cat "$f")"
  SHELL_FORMAT="$SHELL_FORMAT \${$v}"
done
SHELL_FORMAT="$SHELL_FORMAT \${SETUP_COMMAND}"
PROMPT="$(cat "$TOOLS/_preamble.md" "$TOOLS/repo-rules.md" "$R/replay-note.md" "$TOOLS/prompt.md" \
  | envsubst "$SHELL_FORMAT")"
printf '%s' "$PROMPT" > "$OUT/prompt.txt"

DEADLINE_SECONDS=$((TIMEOUT_MINUTES * 60))
INITIAL_SECONDS="$DEADLINE_SECONDS"
if [ "${HOOK_GATE:-false}" = true ]; then
  INITIAL_SECONDS=$((DEADLINE_SECONDS - 180 - ${HOOK_RUN_CAP_MINUTES:-15} * 60))
  [ "$INITIAL_SECONDS" -ge 60 ] || INITIAL_SECONDS=60
fi
DEADLINE_EPOCH=$(( $(date +%s) + DEADLINE_SECONDS ))

# --- run-ai.sh equivalent ---------------------------------------------------
START=$(date +%s.%N)
case "$HARNESS" in
  codex)
    timeout -k 30s "${INITIAL_SECONDS}s" \
      codex exec --json --dangerously-bypass-approvals-and-sandbox "$PROMPT" \
      < /dev/null > "$OUT/transcript.jsonl" 2>&1
    RC=$?
    ;;
  crush)
    # Headless: `crush run`; -yy = no approvals and no command block list (the Codex equivalent is
    # --dangerously-bypass-approvals-and-sandbox). The prompt goes in on stdin. The session data
    # stays out of the checkout, so the working tree stays clean for the hooks.
    timeout -k 30s "${INITIAL_SECONDS}s" \
      crush run -yy --quiet --data-dir "$CRUSH_DATA_DIR" -m "rigproxy/$MODEL" --small-model "rigproxy/$MODEL" \
      < "$OUT/prompt.txt" > "$OUT/transcript.txt" 2> "$CRUSH_STDERR"
    RC=$?
    # hook-gate.sh finds the session through this line in CI_AGENT_OUTPUT_FILE.
    printf '{"type":"thread.started","thread_id":"crush-continue"}\n' > "$OUT/transcript.jsonl"
    ;;
esac
date +%s.%N > "$OUT/first-turn-end.txt"

# --- hook gate (fix-test-failures) ------------------------------------------
if [ "${HOOK_GATE:-false}" = true ] && [ "$RC" -eq 0 ]; then
  GATE_PATH="$PATH"
  if [ "$HARNESS" = crush ]; then
    mkdir -p /tmp/gate-shim && cp "$R/bin/codex-shim-crush" /tmp/gate-shim/codex && chmod +x /tmp/gate-shim/codex
    GATE_PATH="/tmp/gate-shim:$PATH"
  fi
  PATH="$GATE_PATH" \
  HOOK_EXPECTED_OLD_SHA="$HOOK_OLD_SHA" \
  HOOK_DEST_REF="$HOOK_DEST_REF" \
  HOOK_REPAIR_TURNS="${HOOK_REPAIR_TURNS:-2}" \
  HOOK_DEADLINE_EPOCH="$DEADLINE_EPOCH" \
  HOOK_RUN_CAP_SECONDS=$((${HOOK_RUN_CAP_MINUTES:-15} * 60)) \
  HOOK_RESUME_CAP_SECONDS=$((${HOOK_RESUME_CAP_MINUTES:-10} * 60)) \
  HOOK_HELPER="$TOOLS/run-pre-push-hook.sh" \
  HOOK_RESULT_FILE="$OUT/hook-gate-result" \
  HOOK_LOG_FILE="$OUT/hook-gate.log" \
  CI_AGENT_OUTPUT_FILE="$OUT/transcript.jsonl" \
    bash "$TOOLS/hook-gate.sh" > "$OUT/hook-gate.stdout" 2>&1
  GATE_RC=$?
fi

# --- evidence for the metrics ----------------------------------------------
/usr/bin/git -C /workspace status --porcelain > "$OUT/git-status.txt" 2>&1
/usr/bin/git -C /workspace rev-parse HEAD > "$OUT/git-head.txt" 2>&1
/usr/bin/git -C /workspace rev-parse --abbrev-ref HEAD > "$OUT/git-branch.txt" 2>&1
/usr/bin/git -C /workspace diff HEAD > "$OUT/git-diff-uncommitted.patch" 2>&1
/usr/bin/git -C /workspace config --get core.hooksPath > "$OUT/git-hookspath.txt" 2>&1
ls -la /workspace/.git/hooks > "$OUT/git-hooks-dir.txt" 2>&1
cp -r "$HOME/.codex/sessions" "$OUT/codex-sessions" 2>/dev/null
# implement-blockers: the report the workflow would post
cp /workspace/.git/implement-blockers-report.md "$OUT/implement-blockers-report.md" 2>/dev/null
sleep 1
finish "$RC" agent
