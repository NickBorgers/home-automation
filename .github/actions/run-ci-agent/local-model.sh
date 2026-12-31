#!/bin/bash
#
# run-ci-agent sources this file inside the agent container, after
# configure-ai.sh, when the caller gave a local model (`local_model`).
#
# It decides once, before the agent starts, which model the agent uses:
#   1. Take one of the local slots, so only a fixed number of agents use the
#      model host at one time.
#   2. Send one small request to the local model (the start check).
#   3. If both succeed: export CODEX_MODEL=<local model> and write the Codex
#      config for a local model. The slot stays held until the container ends.
#   4. If not: leave the cloud model in place.
# Either way it writes one outcome word to CI_AGENT_MODEL_NOTE_FILE. The action
# turns the word into a fixed sentence for the job summary. The agent can write
# to that file too, so the action never prints its text.
#
# After the agent has started there is no fallback. A local model that fails
# in the middle of a run fails the job, as a cloud model does.
#
# Inputs (environment):
#   CI_AGENT_LOCAL_MODEL              model name on the gateway
#   CI_AGENT_LOCAL_SLOTS_DIR          directory with the slot directories 1..N
#   CI_AGENT_LOCAL_MAX_PARALLEL       N
#   CI_AGENT_LOCAL_SLOT_WAIT_MINUTES  how long to wait for a free slot
#   CI_AGENT_LOCAL_PREFLIGHT_SECONDS  time limit of one start check request
#   CI_AGENT_MODEL_NOTE_FILE          where the outcome word goes
#   AI_TOOL, AI_BASE_URL, AI_API_KEY  from the pipeline

LOCAL_SLOT_POLL_SECONDS="${LOCAL_SLOT_POLL_SECONDS:-15}"
LOCAL_PREFLIGHT_RETRY_SECONDS="${LOCAL_PREFLIGHT_RETRY_SECONDS:-10}"

# Outcome words: local, not-codex, bad-name, no-slots-mounted, no-slot,
# start-check-<three digit HTTP code>. Every word but `local` is a fallback.
local_model_note() {
  printf '%s\n' "$1" > "$CI_AGENT_MODEL_NOTE_FILE"
  echo "Local model outcome: $1"
}

# Take a free slot. Each slot is a directory that every agent container on the
# Docker host sees. The lock is a flock on that directory, so the kernel
# releases it when the container ends, however it ends.
local_model_take_slot() {
  local wait_until slot fd
  wait_until=$(( $(date +%s) + CI_AGENT_LOCAL_SLOT_WAIT_MINUTES * 60 ))
  while :; do
    for slot in $(seq 1 "$CI_AGENT_LOCAL_MAX_PARALLEL"); do
      [ -d "$CI_AGENT_LOCAL_SLOTS_DIR/$slot" ] || return 2
      exec {fd}< "$CI_AGENT_LOCAL_SLOTS_DIR/$slot"
      if flock -n "$fd"; then
        LOCAL_MODEL_SLOT_FD="$fd"
        echo "Local model slot $slot of $CI_AGENT_LOCAL_MAX_PARALLEL taken"
        return 0
      fi
      exec {fd}<&-
    done
    [ "$(date +%s)" -lt "$wait_until" ] || return 1
    sleep "$LOCAL_SLOT_POLL_SECONDS"
  done
}

# One small request. A model that is not loaded yet can need most of a minute
# to answer, so the time limit is generous and one retry is allowed.
local_model_preflight() {
  local attempt
  LOCAL_MODEL_HTTP_CODE=000
  for attempt in 1 2; do
    if LOCAL_MODEL_HTTP_CODE="$(curl -sS -o /dev/null -w "%{http_code}" \
      --max-time "$CI_AGENT_LOCAL_PREFLIGHT_SECONDS" \
      -H "Authorization: Bearer $AI_API_KEY" \
      -H "Content-Type: application/json" \
      -d "{\"model\":\"$CI_AGENT_LOCAL_MODEL\",\"input\":\"Reply with OK.\",\"max_output_tokens\":16}" \
      "${AI_BASE_URL%/}/responses" 2>/dev/null)" && [ "$LOCAL_MODEL_HTTP_CODE" = 200 ]; then
      return 0
    fi
    echo "Local model start check failed (attempt $attempt/2, HTTP ${LOCAL_MODEL_HTTP_CODE:-000})"
    [ "$attempt" -eq 2 ] || sleep "$LOCAL_PREFLIGHT_RETRY_SECONDS"
  done
  return 1
}

select_local_model() {
  local name="$CI_AGENT_LOCAL_MODEL" rc=0
  if [ "$AI_TOOL" != codex ]; then
    local_model_note not-codex
    return 0
  fi
  # A Codex job never runs a Claude model. The name also goes into JSON and
  # TOML, so it may hold only plain name characters.
  if [[ ! "$name" =~ ^[A-Za-z0-9][A-Za-z0-9._:-]*$ ]] || [[ "$name" == claude* ]]; then
    local_model_note bad-name
    return 0
  fi

  local_model_take_slot || rc=$?
  if [ "$rc" -eq 2 ]; then
    local_model_note no-slots-mounted
    return 0
  elif [ "$rc" -ne 0 ]; then
    local_model_note no-slot
    return 0
  fi

  if ! local_model_preflight; then
    exec {LOCAL_MODEL_SLOT_FD}<&-
    [[ "$LOCAL_MODEL_HTTP_CODE" =~ ^[0-9]{3}$ ]] || LOCAL_MODEL_HTTP_CODE=000
    local_model_note "start-check-$LOCAL_MODEL_HTTP_CODE"
    return 0
  fi

  export CODEX_MODEL="$name"
  export CODEX_LOCAL_MODEL=true
  write_codex_config "$AI_BASE_URL"
  local_model_note local
}

select_local_model
