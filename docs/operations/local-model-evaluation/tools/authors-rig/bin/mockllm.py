#!/usr/bin/env python3
"""Scripted stand-in for the LLM gateway, for dry runs of the author rig without the Mac.

usage: mockllm.py <port> <script.json>

script.json is a list of shell commands. Each request that offers tools gets the next
command as one shell tool call; when the list is used up it gets a final text message.
A request without tools (for example Crush's title request) gets a short text.
Speaks /v1/responses (Codex) and /v1/chat/completions (Crush), streamed or not.
Standard library only.
"""
import http.server
import json
import re
import sys
import threading

PORT = int(sys.argv[1])
SCRIPT = json.load(open(sys.argv[2]))
state = {"step": 0, "n": 0}
lock = threading.Lock()
SHELL_NAMES = ("shell", "exec_command", "bash", "shell_command", "container.exec")


def pick_tool(tools):
    """Return (name, argument-builder) for the first shell-like tool the client offers."""
    for t in tools or []:
        fn = t.get("function") if isinstance(t.get("function"), dict) else t
        name = fn.get("name") or t.get("type")
        if name not in SHELL_NAMES:
            continue
        props = ((fn.get("parameters") or {}).get("properties")) or {}
        req = (fn.get("parameters") or {}).get("required") or []

        def build(cmd, props=props, req=req):
            a = {}
            if "command" in props:
                a["command"] = ["bash", "-lc", cmd] if props["command"].get("type") == "array" else cmd
            elif "cmd" in props:
                a["cmd"] = cmd
            else:
                a["command"] = cmd
            for r in req:
                if r not in a:
                    a[r] = "mock" if props.get(r, {}).get("type", "string") == "string" else 1
            return a
        return name, build
    return None, None


class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def do_GET(self):
        self.send_json({"object": "list", "data": [{"id": "mock", "object": "model"}]})

    def send_json(self, obj):
        b = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def send_sse(self, events):
        b = b"".join((f"event: {e['type']}\n" if "type" in e else "").encode() + b"data: " + json.dumps(e).encode()
                     + b"\n\n" for e in events) + b"data: [DONE]\n\n"
        self.send_response(200)
        self.send_header("content-type", "text/event-stream")
        self.send_header("content-length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers.get("content-length", 0))) or b"{}")
        name, build = pick_tool(req.get("tools"))
        # Codex's exec_command returns after a few seconds while the process keeps running. Poll it.
        poll = None
        items = req.get("input") if isinstance(req.get("input"), list) else []
        if items:
            mo = re.search(r"command_sessions>running (\d+)|Process running with session ID (\d+)",
                           json.dumps(items[-2:]))
            if mo:
                poll = int(mo.group(1) or mo.group(2))
        with lock:
            state["n"] += 1
            n = state["n"]
            cmd = None
            if poll is not None:
                pass
            elif name and state["step"] < len(SCRIPT):
                cmd = SCRIPT[state["step"]]  # a null entry ends the turn (the next turn goes on after it)
                state["step"] += 1
        text = None if cmd is not None else ("Mock agent finished.\nGATE: retry" if name else "mock title")
        usage_in = len(json.dumps(req)) // 4
        if self.path.rstrip("/").endswith("/responses"):
            if poll is not None:
                item = {"type": "function_call", "id": f"fc_{n}", "call_id": f"call_{n}", "name": "write_stdin",
                        "arguments": json.dumps({"session_id": poll, "chars": "", "yield_time_ms": 120000}),
                        "status": "completed"}
            elif cmd is not None:
                item = {"type": "function_call", "id": f"fc_{n}", "call_id": f"call_{n}", "name": name,
                        "arguments": json.dumps(build(cmd)), "status": "completed"}
            else:
                item = {"type": "message", "id": f"msg_{n}", "role": "assistant", "status": "completed",
                        "content": [{"type": "output_text", "text": text, "annotations": []}]}
            resp = {"id": f"resp_{n}", "object": "response", "status": "completed", "model": req.get("model"),
                    "output": [item], "usage": {"input_tokens": usage_in, "input_tokens_details": {"cached_tokens": 0},
                                                "output_tokens": 20, "output_tokens_details": {"reasoning_tokens": 0},
                                                "total_tokens": usage_in + 20}}
            if req.get("stream"):
                self.send_sse([{"type": "response.created", "response": {"id": resp["id"], "status": "in_progress"}},
                               {"type": "response.output_item.added", "output_index": 0, "item": item},
                               {"type": "response.output_item.done", "output_index": 0, "item": item},
                               {"type": "response.completed", "response": resp}])
            else:
                self.send_json(resp)
            return
        # chat completions
        msg = {"role": "assistant", "content": text}
        if cmd is not None:
            msg = {"role": "assistant", "content": None, "tool_calls": [
                {"index": 0, "id": f"call_{n}", "type": "function",
                 "function": {"name": name, "arguments": json.dumps(build(cmd))}}]}
        usage = {"prompt_tokens": usage_in, "completion_tokens": 20, "total_tokens": usage_in + 20}
        fin = "tool_calls" if cmd is not None else "stop"
        base = {"id": f"chatcmpl-{n}", "model": req.get("model"), "created": 0}
        if req.get("stream"):
            self.send_sse([dict(base, object="chat.completion.chunk",
                                choices=[{"index": 0, "delta": msg, "finish_reason": None}]),
                           dict(base, object="chat.completion.chunk",
                                choices=[{"index": 0, "delta": {}, "finish_reason": fin}]),
                           dict(base, object="chat.completion.chunk", choices=[], usage=usage)])
        else:
            self.send_json(dict(base, object="chat.completion", usage=usage,
                                choices=[{"index": 0, "message": msg, "finish_reason": fin}]))


class S(http.server.ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


S(("127.0.0.1", PORT), H).serve_forever()
