#!/usr/bin/env python3
"""Gateway client and CI guard for the replay. Standard library only.

- One local model only: LOCAL_MODEL. A cloud model is called only when the caller passes one (--cloud-model).
- No request before NOT_BEFORE (UTC).
- Streaming chat completions, so time to first token is measured. Client socket timeout >= 600 s.
- A 5xx answer raises GatewayDown: the caller stops the run.
"""
import json
import os
import socket
import subprocess
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

BASE = os.environ.get("LLM_BASE_URL", "http://llm-gateway.invalid").rstrip("/") + "/v1"
LOCAL_MODEL = os.environ.get("SMD_LOCAL_MODEL", "qwen4-4bit")
NOT_BEFORE = os.environ.get("SMD_NOT_BEFORE", "1970-01-01T00:00:00Z")
SOCKET_TIMEOUT_S = 600          # never shorter than 600 s
TOTAL_DEADLINE_S = 1800         # one request may stream this long before it counts as a timeout
CI_REPOS = tuple(os.environ.get("CI_REPOS", "example-owner/example-repo").split())
CI_WORKFLOW = "AI Code Review"


class GatewayDown(RuntimeError):
    """A 5xx answer or an unreachable gateway: stop and report."""


class HoldActive(RuntimeError):
    pass


def check_hold(not_before=NOT_BEFORE):
    nb = datetime.strptime(not_before, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
    now = datetime.now(timezone.utc)
    if now < nb:
        raise HoldActive(f"no gateway request before {not_before} (now {now:%H:%M:%S}Z)")


def health(base=BASE, not_before=NOT_BEFORE):
    """GET /v1/models (never /health/...). Returns the model ids."""
    check_hold(not_before)
    try:
        with urllib.request.urlopen(f"{base}/models", timeout=60) as r:
            return [m.get("id") for m in json.load(r).get("data", [])]
    except urllib.error.HTTPError as e:
        if e.code >= 500:
            raise GatewayDown(f"/v1/models HTTP {e.code}")
        raise
    except (urllib.error.URLError, socket.timeout, ConnectionError) as e:
        raise GatewayDown(f"/v1/models unreachable: {e}")


def ci_busy(repos=CI_REPOS, workflow=CI_WORKFLOW):
    """Number of in-progress AI Code Review runs across the repos, or None when gh fails."""
    n = 0
    for repo in repos:
        try:
            out = subprocess.run(["gh", "run", "list", "-R", repo, "--workflow", workflow, "--status", "in_progress",
                                  "--json", "databaseId", "--jq", "length"], capture_output=True, text=True,
                                 timeout=60)
        except (OSError, subprocess.TimeoutExpired):
            return None
        if out.returncode != 0:
            return None
        try:
            n += int(out.stdout.strip() or 0)
        except ValueError:
            return None
    return n


def wait_for_ci(log, poll_s=60, max_gh_errors=10):
    errs = 0
    while True:
        n = ci_busy()
        if n == 0:
            return
        if n is None:
            errs += 1
            if errs >= max_gh_errors:
                raise RuntimeError("gh run list failed repeatedly: cannot tell whether CI runs")
            log(f"CI check: gh failed ({errs}); waiting {poll_s}s")
        else:
            errs = 0
            log(f"CI check: {n} AI Code Review run(s) in progress; waiting {poll_s}s")
        time.sleep(poll_s)


_slots = threading.BoundedSemaphore(2)


def set_parallel(n):
    global _slots
    _slots = threading.BoundedSemaphore(max(1, min(6, n)))


def chat(messages, model, max_tokens=16000, temperature=None, base=BASE, not_before=NOT_BEFORE,
         allow_models=(LOCAL_MODEL,)):
    """One streamed chat completion. Never raises for a timeout or a bad stream: returns a record with
    "error" set. Raises GatewayDown on 5xx or an unreachable gateway, HoldActive before the hold ends."""
    if model not in allow_models:
        raise ValueError(f"model {model!r} not allowed here (allowed: {allow_models})")
    check_hold(not_before)
    body = {"model": model, "messages": messages, "stream": True, "max_tokens": max_tokens,
            "stream_options": {"include_usage": True}}
    if temperature is not None:
        body["temperature"] = temperature
    data = json.dumps(body).encode()
    rec = {"model": model, "request_chars": sum(len(m["content"]) for m in messages), "content": "",
           "reasoning": "", "usage": None, "finish_reason": None, "ttft_s": None, "total_s": None,
           "error": None, "started": time.time()}
    t_wait = time.monotonic()
    with _slots:
        t0 = time.monotonic()
        rec["queued_s"] = round(t0 - t_wait, 3)
        req = urllib.request.Request(f"{base}/chat/completions", data=data,
                                     headers={"Content-Type": "application/json", "Accept": "text/event-stream"})
        content, reasoning = [], []
        try:
            with urllib.request.urlopen(req, timeout=SOCKET_TIMEOUT_S) as r:
                for raw in r:
                    if time.monotonic() - t0 > TOTAL_DEADLINE_S:
                        rec["error"] = f"timeout: stream longer than {TOTAL_DEADLINE_S}s"
                        break
                    line = raw.decode("utf-8", "replace").strip()
                    if not line.startswith("data:"):
                        continue
                    payload = line[5:].strip()
                    if payload == "[DONE]":
                        break
                    try:
                        ev = json.loads(payload)
                    except ValueError:
                        continue
                    if ev.get("usage"):
                        rec["usage"] = ev["usage"]
                    for ch in ev.get("choices") or []:
                        d = ch.get("delta") or {}
                        piece_r = d.get("reasoning_content") or d.get("reasoning") or ""
                        piece_c = d.get("content") or ""
                        if (piece_r or piece_c) and rec["ttft_s"] is None:
                            rec["ttft_s"] = round(time.monotonic() - t0, 3)
                        reasoning.append(piece_r)
                        content.append(piece_c)
                        if ch.get("finish_reason"):
                            rec["finish_reason"] = ch["finish_reason"]
        except urllib.error.HTTPError as e:
            msg = e.read()[:2000].decode("utf-8", "replace") if hasattr(e, "read") else ""
            if e.code >= 500:
                raise GatewayDown(f"HTTP {e.code}: {msg}")
            rec["error"] = f"http {e.code}: {msg}"
        except (socket.timeout, TimeoutError) as e:
            rec["error"] = f"timeout: {e}"
        except urllib.error.URLError as e:
            if isinstance(getattr(e, "reason", None), (socket.timeout, TimeoutError)):
                rec["error"] = f"timeout: {e}"
            else:
                raise GatewayDown(f"unreachable: {e}")
        except (ConnectionError, OSError) as e:
            rec["error"] = f"connection: {e}"
        rec["total_s"] = round(time.monotonic() - t0, 3)
        rec["content"], rec["reasoning"] = "".join(content), "".join(reasoning)
    if rec["error"] is None and rec["finish_reason"] == "length":
        rec["error"] = "length: answer cut at max_tokens"
    return rec
