"""Prompt ingest timing sweep. One request at a time, one model per batch.

    LLM_BASE_URL=<gateway> REPO_CHECKOUT=<checkout of the repository> python3 sweep.py results.jsonl
Resumable: rows already in the output file are skipped. Hold the host lock yourself (one model at a time).
"""
import json, os, time, glob, sys, urllib.request
BASE=os.environ.get("LLM_BASE_URL", "http://llm-gateway.invalid").rstrip("/") + "/v1"; OUT=sys.argv[1]
MODELS=[("qwen4-512",262144),("qwen3-coder-next",262144),("qwen3.8-flash-next",262144),("mistral-5-nano",262144),
 ("ministral-3-14b",262144),("deepseek-v4-flash-0731",262144),("mistral-small-3.2",262144),("devstral-small-2",262144),
 ("glm-5.3-flash",262144),("nemotron-3-ultra-local",262144),("qwen3-coder-480b",262144),("mistral-5-flash",262144),
 ("deepseek-v4.1-flash-1214",262144)]
SIZES=[4000,24000,60000,110000]  # approx tokens
src="".join(open(f).read() for f in sorted(glob.glob(os.environ["REPO_CHECKOUT"]+"/homeautomation-go/internal/**/*.go",recursive=True)) if not f.endswith("_test.go"))
done=set()
try:
    for l in open(OUT): r=json.loads(l); done.add((r["model"],r["size"]))
except FileNotFoundError: pass
for m,win in MODELS:
    for i,sz in enumerate(SIZES):
        if sz>win*0.85 or (m,sz) in done: continue
        # shift the offset per size so no prefix cache from the smaller run helps
        off=i*50000; text=src[off:off+int(sz*3.3)]
        body={"model":m,"stream":True,"stream_options":{"include_usage":True},"messages":[{"role":"user","content":"Go source follows.\n\n"+text+"\n\nReply with only the name of the last function defined above."}]}
        t0=time.time(); ttft=None; usage=None; err=None; out=""
        try:
            req=urllib.request.Request(BASE+"/chat/completions",data=json.dumps(body).encode(),headers={"Content-Type":"application/json"})
            with urllib.request.urlopen(req,timeout=4000) as r:
                for line in r:
                    line=line.decode().strip()
                    if not line.startswith("data: ") or line=="data: [DONE]": continue
                    d=json.loads(line[6:])
                    if d.get("usage"): usage=d["usage"]
                    for c in d.get("choices",[]):
                        dl=c.get("delta",{})
                        if ttft is None and (dl.get("content") or dl.get("reasoning_content")): ttft=time.time()-t0
                        out+=dl.get("content") or ""
        except Exception as e:
            err=repr(e)[:300]
            try: err+=" | "+e.read().decode()[:300]
            except Exception: pass
        rec={"model":m,"size":sz,"ttft_s":ttft and round(ttft,1),"total_s":round(time.time()-t0,1),"usage":usage,"err":err,"out":out[:80]}
        open(OUT,"a").write(json.dumps(rec)+"\n"); print(rec,flush=True)
        if err and ("50" in err[:40] or "timed out" in err): break  # stop this model on server trouble
