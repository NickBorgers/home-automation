#!/usr/bin/env python3
"""Streaming logging proxy between Codex and the LLM gateway.

usage: logproxy.py <port> <out_dir> [upstream]

Passes every request to the gateway and streams the answer back unchanged.
Per request it appends one JSON line to <out_dir>/requests.jsonl with timing
(headers, first SSE event, first output delta, end), sizes, token usage from
`response.completed`, and how much of the prompt repeats the previous request
(prefix check, by item). It saves the first request body whole, then only the
new input items of each later request, plus the output items of each answer.
Standard library only, so it runs inside the CI image.
"""
import hashlib
import http.client
import http.server
import json
import os
import ssl
import sys
import threading
import time
import urllib.parse

PORT = int(sys.argv[1])
OUT = sys.argv[2]
UP = urllib.parse.urlsplit(sys.argv[3] if len(sys.argv) > 3 else os.environ.get("LLM_BASE_URL", "http://llm-gateway.invalid"))
UP_TIMEOUT = int(os.environ.get("LOGPROXY_UPSTREAM_TIMEOUT", "1800"))
os.makedirs(OUT, exist_ok=True)
lock = threading.Lock()
state = {"n": 0, "prev_items": None, "prev_head": None}
# The gateway (since 2026-12-26) no longer merges parallel tool calls, so the split is off by default.
# History with non-JSON arguments is still wrapped, and counted, so one bad call cannot end the run in a 500.
REPAIR = os.environ.get("LOGPROXY_SPLIT", "0") == "1"
SANITIZE = os.environ.get("LOGPROXY_SANITIZE", "1") == "1"
HOP = {"host", "content-length", "accept-encoding", "connection", "transfer-encoding", "keep-alive"}


def h(obj):
    return hashlib.sha1(json.dumps(obj, sort_keys=True).encode()).hexdigest()


def split_calls(item, added):
    """Split a function_call whose arguments hold several concatenated JSON objects."""
    args = item.get("arguments") or ""
    objs, pos, dec = [], 0, json.JSONDecoder()
    try:
        while pos < len(args):
            while pos < len(args) and args[pos].isspace():
                pos += 1
            if pos >= len(args):
                break
            o, pos = dec.raw_decode(args, pos)
            objs.append(o)
    except ValueError:
        return [item]
    if len(objs) < 2 or not all(isinstance(o, dict) for o in objs):
        return [item]
    names = [a.get("name") for a in added] if len(added) == len(objs) else [item.get("name")] * len(objs)
    out = []
    for k, o in enumerate(objs):
        cid = item.get("call_id") if k == len(objs) - 1 else f"{item.get('call_id')}-p{k}"
        out.append(dict(item, name=names[k] or item.get("name"), arguments=json.dumps(o), call_id=cid, id=cid))
    return out


def sanitize_history(req):
    """Gateway answers HTTP 500 when a function_call in the history has arguments that are not JSON.
    Wrap such arguments so the session can go on; the model still sees Codex's parse error output."""
    n = 0
    inp = req.get("input")
    if isinstance(inp, list):
        for it in inp:
            if isinstance(it, dict) and it.get("type") == "function_call":
                try:
                    ok = isinstance(json.loads(it.get("arguments") or ""), dict)
                except ValueError:
                    ok = False
                if not ok:
                    it["arguments"] = json.dumps({"malformed_arguments": str(it.get("arguments"))})
                    n += 1
    return n


def upstream():
    if UP.scheme == "https":
        return http.client.HTTPSConnection(UP.hostname, UP.port or 443, timeout=UP_TIMEOUT,
                                           context=ssl.create_default_context())
    return http.client.HTTPConnection(UP.hostname, UP.port or 80, timeout=UP_TIMEOUT)


class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def do_GET(self):
        self.handle_any()

    def do_POST(self):
        self.handle_any()

    def handle_any(self):
        t0 = time.time()
        n = int(self.headers.get("content-length", 0) or 0)
        body = self.rfile.read(n) if n else b""
        with lock:
            state["n"] += 1
            idx = state["n"]
        rec = {"i": idx, "t_start": t0, "method": self.command, "path": self.path, "req_bytes": len(body)}
        is_resp = self.command == "POST" and self.path.rstrip("/").endswith("/responses")
        if is_resp:
            try:
                req = json.loads(body)
                if SANITIZE:
                    rec["sanitized_bad_args"] = sanitize_history(req)
                    if rec["sanitized_bad_args"]:
                        body = json.dumps(req).encode()
                self.note_request(rec, idx, req)
            except Exception as e:  # logging must never break the run
                rec["req_parse_error"] = repr(e)
        is_chat = self.command == "POST" and self.path.rstrip("/").endswith("/chat/completions")
        if is_chat:
            try:
                req = json.loads(body)
                if req.get("stream") and not (req.get("stream_options") or {}).get("include_usage"):
                    req.setdefault("stream_options", {})["include_usage"] = True  # usage is the metric we need
                    body = json.dumps(req).encode()
                    rec["forced_include_usage"] = True
                self.note_request(rec, idx, dict(req, input=req.get("messages") or []))
                rec["api"] = "chat"
            except Exception as e:
                rec["req_parse_error"] = repr(e)
        hdrs = {k: v for k, v in self.headers.items() if k.lower() not in HOP}
        try:
            conn = upstream()
            conn.request(self.command, UP.path.rstrip("/") + self.path, body=body or None, headers=hdrs)
            r = conn.getresponse()
        except Exception as e:
            rec.update(status=502, error=f"upstream: {e!r}", t_end=time.time())
            self.finish_rec(rec)
            msg = json.dumps({"error": {"message": f"logproxy upstream error: {e!r}"}}).encode()
            try:
                self.send_response(502)
                self.send_header("content-type", "application/json")
                self.send_header("content-length", str(len(msg)))
                self.end_headers()
                self.wfile.write(msg)
            except Exception:
                pass
            return
        rec["status"] = r.status
        rec["t_headers"] = time.time()
        ctype = r.getheader("content-type", "application/json")
        self.send_response(r.status)
        self.send_header("content-type", ctype)
        self.send_header("transfer-encoding", "chunked")
        self.send_header("cache-control", "no-cache")
        self.end_headers()
        sse = "event-stream" in ctype
        buf = b""
        total = 0
        keep = b""
        client_gone = False
        pend = {"added": [], "skip_blank": False}
        try:
            while True:
                chunk = r.read1(65536)
                if not chunk:
                    break
                total += len(chunk)
                if sse and is_chat:
                    buf += chunk
                    while b"\n" in buf:
                        line, buf = buf.split(b"\n", 1)
                        self.note_chat_sse(rec, line, pend)
                elif sse:
                    buf += chunk
                    outb = b""
                    while b"\n" in buf:
                        line, buf = buf.split(b"\n", 1)
                        outb += self.transform(rec, line, pend)
                    chunk = outb
                elif len(keep) < 20000:
                    keep += chunk
                if not chunk:
                    continue
                try:
                    self.wfile.write(b"%x\r\n" % len(chunk) + chunk + b"\r\n")
                    self.wfile.flush()
                except Exception as e:
                    client_gone = True
                    rec["error"] = f"client closed: {e!r}"
                    break
            if not client_gone:
                self.wfile.write(b"0\r\n\r\n")
                self.wfile.flush()
        except Exception as e:
            rec["error"] = f"stream: {e!r}"
        finally:
            try:
                conn.close()
            except Exception:
                pass
        rec["t_end"] = time.time()
        rec["resp_bytes"] = total
        if is_chat:
            self.finish_chat(rec, pend, keep if not sse else None)
        if r.status >= 400 or (not sse and is_resp):
            rec["resp_text"] = keep[:4000].decode("utf-8", "replace")
        if is_chat and sse and "usage" not in rec and "error" not in rec and r.status == 200:
            rec["error"] = "chat stream ended without a usage chunk"
        if is_resp and sse and "usage" not in rec and "error" not in rec:
            rec["error"] = "stream ended without response.completed"
        self.finish_rec(rec)


    def transform(self, rec, line, pend):
        """Return the bytes to forward for one SSE line. Repairs merged parallel tool calls.

        Gateway bug (an OpenAI-compatible gateway that bridges streaming /v1/responses to a chat backend): parallel tool calls
        arrive as ONE function_call whose arguments are the concatenated JSON objects. Codex cannot
        parse that, and the gateway then answers HTTP 500 when the item comes back in history.
        Function-call events are held back and re-emitted, one item per call.
        """
        raw = line + b"\n"
        st = line.strip()
        if not st:
            if pend["skip_blank"]:
                pend["skip_blank"] = False
                return b""
            return raw
        self.note_sse(rec, line)
        if not REPAIR or not st.startswith(b"data:") or st[5:].strip() == b"[DONE]":
            return raw
        try:
            ev = json.loads(st[5:])
        except ValueError:
            return raw
        t = ev.get("type", "")
        item = ev.get("item") or {}
        if t == "response.output_item.added" and item.get("type") == "function_call":
            pend["added"].append(item)
            pend["skip_blank"] = True
            return b""
        if t.startswith("response.function_call_arguments."):
            pend["skip_blank"] = True
            return b""
        if t == "response.output_item.done" and item.get("type") == "function_call":
            parts = split_calls(item, pend["added"])
            pend["added"] = []
            if len(parts) > 1:
                rec["split_parallel_calls"] = rec.get("split_parallel_calls", 0) + len(parts) - 1
            out = b""
            for k, it in enumerate(parts):
                idx = ev.get("output_index", 0) + k
                a = {"type": "response.output_item.added", "output_index": idx,
                     "item": dict(it, status="in_progress", arguments="")}
                d = dict(ev, output_index=idx, item=it)
                out += b"data: " + json.dumps(a).encode() + b"\n\n" + b"data: " + json.dumps(d).encode() + b"\n\n"
            return out[:-1]  # the stream's own blank line ends the last event
        if t == "response.completed":
            outl = []
            for o in ev.get("response", {}).get("output") or []:
                outl += split_calls(o, []) if o.get("type") == "function_call" else [o]
            ev["response"]["output"] = outl
            self.note_final(rec, ev)
            return b"data: " + json.dumps(ev).encode() + b"\n"
        return raw

    def note_chat_sse(self, rec, line, pend):
        """Chat-completions stream: collect usage, text size and tool calls. Nothing is rewritten."""
        line = line.strip()
        if not line.startswith(b"data:"):
            return
        now = time.time()
        rec.setdefault("t_first_event", now)
        data = line[5:].strip()
        if data == b"[DONE]":
            return
        try:
            ev = json.loads(data)
        except ValueError:
            rec["bad_sse_lines"] = rec.get("bad_sse_lines", 0) + 1
            return
        rec["events"] = rec.get("events", 0) + 1
        if ev.get("usage"):
            u = ev["usage"]
            rec["usage"] = {"input_tokens": u.get("prompt_tokens"), "output_tokens": u.get("completion_tokens"),
                            "total_tokens": u.get("total_tokens")}
        calls = pend.setdefault("calls", {})
        for ch in ev.get("choices") or []:
            d = ch.get("delta") or {}
            if ch.get("finish_reason"):
                rec["finish_reason"] = ch["finish_reason"]
            for key, kind in (("content", "text"), ("reasoning_content", "reasoning"), ("reasoning", "reasoning")):
                if isinstance(d.get(key), str) and d[key]:
                    rec.setdefault("t_first_delta", now)
                    rec["t_last_delta"] = now
                    rec["delta_chars_" + kind] = rec.get("delta_chars_" + kind, 0) + len(d[key])
                    if kind == "text":
                        rec.setdefault("t_first_answer_delta", now)
                        pend["text"] = pend.get("text", "") + d[key]
            for tc in d.get("tool_calls") or []:
                rec.setdefault("t_first_delta", now)
                rec.setdefault("t_first_answer_delta", now)
                c = calls.setdefault(tc.get("index", 0), {"name": "", "arguments": ""})
                fn = tc.get("function") or {}
                c["name"] += fn.get("name") or ""
                c["arguments"] += fn.get("arguments") or ""

    def finish_chat(self, rec, pend, body):
        out, bad = [], 0
        if body is not None:  # not streamed
            try:
                j = json.loads(body)
                u = j.get("usage") or {}
                rec["usage"] = {"input_tokens": u.get("prompt_tokens"), "output_tokens": u.get("completion_tokens"),
                                "total_tokens": u.get("total_tokens")}
                for ch in j.get("choices") or []:
                    m = ch.get("message") or {}
                    if m.get("content"):
                        out.append({"type": "message", "text": m["content"]})
                    for tc in m.get("tool_calls") or []:
                        fn = tc.get("function") or {}
                        out.append({"type": "function_call", "name": fn.get("name"), "arguments": fn.get("arguments")})
            except ValueError:
                pass
        else:
            if pend.get("text"):
                out.append({"type": "message", "text": pend["text"]})
            for _, c in sorted((pend.get("calls") or {}).items()):
                out.append({"type": "function_call", "name": c["name"], "arguments": c["arguments"]})
        for o in out:
            if o["type"] == "function_call":
                try:
                    json.loads(o.get("arguments") or "")
                except ValueError:
                    bad += 1
        rec["output_types"] = [o["type"] for o in out]
        rec["bad_tool_args"] = bad
        try:
            with open(os.path.join(OUT, f"resp-{rec['i']:04d}.output.json"), "w") as f:
                json.dump(out, f)
        except OSError:
            pass

    def note_request(self, rec, idx, req):
        inp = req.get("input")
        items = inp if isinstance(inp, list) else [inp]
        hashes = [h(x) for x in items]
        sizes = [len(json.dumps(x)) for x in items]
        head = {k: v for k, v in req.items() if k not in ("input", "client_metadata", "prompt_cache_key")}
        head_hash = h(head)
        head_chars = len(json.dumps(head))
        with lock:
            prev, prev_head = state["prev_items"], state["prev_head"]
            state["prev_items"], state["prev_head"] = hashes, head_hash
        common = 0
        if prev is not None:
            while common < min(len(prev), len(hashes)) and prev[common] == hashes[common]:
                common += 1
        rec.update(model=req.get("model"), stream=req.get("stream"), input_items=len(items),
                   input_chars=sum(sizes), head_chars=head_chars, tools=len(req.get("tools") or []),
                   head_same=(prev_head == head_hash) if prev_head else None,
                   prev_items=len(prev) if prev is not None else None, common_prefix_items=common,
                   common_prefix_chars=sum(sizes[:common]),
                   prefix_intact=(prev is not None and common == len(prev) and prev_head == head_hash))
        if idx == 1 or prev is None:
            with open(os.path.join(OUT, f"req-{idx:04d}.full.json"), "w") as f:
                json.dump(req, f)
        else:
            with open(os.path.join(OUT, f"req-{idx:04d}.new-items.json"), "w") as f:
                json.dump({"common_prefix_items": common, "new_items": items[common:],
                           "head_changed": None if prev_head == head_hash else head}, f)

    def note_sse(self, rec, line):
        line = line.strip()
        if not line.startswith(b"data:"):
            return
        now = time.time()
        rec.setdefault("t_first_event", now)
        data = line[5:].strip()
        if data == b"[DONE]":
            return
        try:
            ev = json.loads(data)
        except ValueError:
            rec["bad_sse_lines"] = rec.get("bad_sse_lines", 0) + 1
            return
        t = ev.get("type", "")
        rec["events"] = rec.get("events", 0) + 1
        if t.endswith(".delta"):
            rec.setdefault("t_first_delta", now)
            rec["t_last_delta"] = now
            kind = "reasoning" if "reasoning" in t else "args" if "function_call" in t else "text"
            rec["delta_chars_" + kind] = rec.get("delta_chars_" + kind, 0) + len(str(ev.get("delta", "")))
            if kind != "reasoning":
                rec.setdefault("t_first_answer_delta", now)
        elif t in ("response.incomplete", "response.failed") or (t == "response.completed" and not REPAIR):
            self.note_final(rec, ev)
        elif t == "error":
            rec["resp_error"] = ev

    def note_final(self, rec, ev):
        t = ev.get("type", "")
        resp = ev.get("response", {})
        rec["final_event"] = t
        rec["usage"] = resp.get("usage")
        if resp.get("error") or resp.get("incomplete_details"):
            rec["resp_error"] = resp.get("error") or resp.get("incomplete_details")
        out = resp.get("output") or []
        kinds, bad = [], 0
        for o in out:
            kinds.append(o.get("type"))
            if o.get("type") == "function_call":
                try:
                    json.loads(o.get("arguments") or "")
                except ValueError:
                    bad += 1
        rec["output_types"] = kinds
        rec["bad_tool_args"] = bad
        try:
            with open(os.path.join(OUT, f"resp-{rec['i']:04d}.output.json"), "w") as f:
                json.dump(out, f)
        except OSError:
            pass

    def finish_rec(self, rec):
        with lock:
            with open(os.path.join(OUT, "requests.jsonl"), "a") as f:
                f.write(json.dumps(rec) + "\n")


class S(http.server.ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


S(("127.0.0.1", PORT), H).serve_forever()
