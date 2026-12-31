#!/usr/bin/env python3
"""Gate packets: one packet per (cell, source) holding ONE role's review.

    python3 gate/build.py      # from the judge folder; NEW = the models under test, BASE = baselines

Output: gate/packets/<id>/, gate/key.json (JUDGES NEVER READ IT), gate/prompts/b1..b4.txt (one per judge).
Sanitized copy: corpus2 cells use anonymous round ids; the prompt template is prompts/judge-rubric2.txt.
It reuses findings/meta/diff of an existing packet of the same PR. Baseline text comes from the already-built packets (same text judged before)."""
import json, os, re, random, shutil, secrets, sys
J = os.path.dirname(os.path.dirname(os.path.abspath(__file__))); ROOT = os.path.dirname(J)
sys.path.insert(0, J)
import build_packets as bp
CELLS = ("seeded:p08:test seeded:p15:docs seeded:p01:test seeded:p13:test seeded:p02:code seeded:p09:code "
         "corpus2:round-07:test corpus2:round-01:test corpus2:round-12:docs corpus2:round-08:docs corpus2:round-02:docs "
         "corpus2:round-02:test seeded:p04:code seeded:p10:code seeded:p12:code seeded:p16:code seeded:p04:design "
         "seeded:p10:design seeded:p12:design").split()
NEW = ["qwen4-full", "qwen3.8-flash-next-8bit"]
BASE = {"seeded": ["agentic:qwen4-512", "agentic:gpt-6.2-sol"], "c2": ["agentic:qwen4-512", "cloud"]}
key = json.load(open(f"{J}/key.json"))
names = bp.model_names()
def scrub(t):
    for p in bp.STATIC_LEAKS + [re.escape(n) for n in names]:
        t = re.sub(p, "[redacted]", t, flags=re.I)
    return t
def section(packet, role):
    t = open(f"{J}/packets/{packet}/review.md").read()
    m = re.search(rf"^## Role: {role}\n(.*?)(?=^## Role: |\Z)", t, re.S | re.M)
    return m.group(1).strip() if m else bp.NO_REVIEW
gkey = {}; random.seed(20261231)
for cell in CELLS:
    co, pr, role = cell.split(":"); c = "seeded" if co == "seeded" else "c2"
    ref = [i for i, v in key.items() if v.get("corpus") == c and v["pr"] == pr]
    srcs = {}
    for s in BASE[c]:
        i = [x for x in ref if key[x]["source"] == s][0]; srcs[s] = section(i, role)
    for m in NEW:
        d = f"{bp.CORPORA[c]['agentic']}/{m}/{pr}/{role}/r1"
        f = [x for x in (f"{d}/comment-1.md",) if os.path.exists(x)]
        srcs["agentic:" + m] = scrub(open(f[0]).read().strip()) if f else bp.NO_REVIEW
    for s, text in srcs.items():
        pid = secrets.token_hex(4); out = f"{J}/gate/packets/{pid}"; os.makedirs(out)
        shutil.copy(f"{J}/packets/{ref[0]}/diff.patch", out); shutil.copy(f"{J}/packets/{ref[0]}/findings.json", out)
        meta = json.load(open(f"{J}/packets/{ref[0]}/meta.json")); meta["packet_id"] = pid; meta["roles"] = [role]
        json.dump(meta, open(f"{out}/meta.json", "w"), indent=1)
        open(f"{out}/review.md", "w").write(f"# Review packet {pid}\n\n## Role: {role}\n\n{text}\n")
        gkey[pid] = {"cell": cell, "source": s, "no_review": text == bp.NO_REVIEW, "chars": len(text)}
json.dump(gkey, open(f"{J}/gate/key.json", "w"), indent=1)
# 4 batches: each cell's 4 sources go to 4 different judges
B = [[] for _ in range(4)]
for n, cell in enumerate(CELLS):
    ids = [i for i, v in gkey.items() if v["cell"] == cell]; random.shuffle(ids)
    for j, i in enumerate(ids): B[(j + n) % 4].append(i)
tmpl = open(f"{J}/prompts/judge-rubric2.txt").read()   # the rubric-2 judge prompt, with placeholders
os.makedirs(f"{J}/gate/prompts", exist_ok=True)
for b, ids in enumerate(B):
    random.shuffle(ids)
    paths = "\n".join(f"- {J}/gate/packets/{i}" for i in ids)
    p = (tmpl.replace("(each is a directory with review.md, diff.patch, meta.json, findings.json):",
                      "(each is a directory with review.md, diff.patch, meta.json, findings.json). "
                      "Each packet holds ONE reviewer role only:")
         .replace("{PACKET_PATHS}", paths).replace("{OUTDIR}", f"{J}/gate/verdicts").replace("{JUDGE}", J)
         .replace("{REPO}", f"{ROOT}/corpus/repo").replace("{ROOT}", ROOT))
    open(f"{J}/gate/prompts/b{b+1}.txt", "w").write(p)
    print(b + 1, len(ids))
print(len(gkey), sum(v["no_review"] for v in gkey.values()))
