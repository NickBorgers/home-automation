#!/usr/bin/env python3
"""Build blind judge packets. One packet = one (source, PR): all role reviews of that source.

    python3 build_packets.py                       # every finished (source, PR) that has no packet yet
    python3 build_packets.py --sources cloud,agentic:qwen4-512 --prs <pr>,<pr>
    python3 build_packets.py --status              # what exists, what is still unjudged (prints sources!)
    python3 build_packets.py --pending             # packet ids without a verdict (safe to show a judge)

Corpora (--corpus): c1 = corpus/ (default), c2 = corpus2/ (reviewed under the current bar), seeded = seeded/.
Packets of c2 and seeded carry "rubric": 2 in meta.json and are judged with RUBRIC2.md / verdict2.schema.json.
Sources: cloud | agentic:<model>[#rN] | scripted:<model> | agentic-salvaged:<model>
  agentic-salvaged = agentic, but a cell with no posted comment takes the last agent message of the transcript
  when salvage.py calls it a finished review. Built only for models in salvage_models.json. A PR with no
  salvaged cell gets a key entry with alias_of (the plain agentic packet's verdict is reused, no new packet).
Output:  packets/<id>/{review.md, diff.patch, meta.json, findings.json}
         key.json   id -> source map. JUDGES MUST NEVER READ IT.

Idempotent and incremental: a (source, PR) that already has an id in key.json is never rebuilt and
never gets a new id. Sources listed in skip_sources.json (disqualified or still running) are never built. A (source, PR) is built only when every expected role has finished, so a
half-run model is skipped until it is done. Expected roles = the roles the cloud ran on that PR.
"""
import argparse
import glob
import json
import os
import re
import secrets
import shutil
import sys

J = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(J)
# One entry per replay corpus. `rubric` 1 = RUBRIC.md (old corpus), 2 = RUBRIC2.md (current bar).
CORPORA = {
    "c1": {"replay": f"{ROOT}/corpus/replay", "agentic": f"{ROOT}/agentic/runs", "scripted": f"{ROOT}/scripted/out",
           "rubric": 1, "repo": f"{ROOT}/corpus/repo"},
    "c2": {"replay": f"{ROOT}/corpus2/replay", "agentic": f"{ROOT}/agentic/runs.corpus2.019fd84e",
           "scripted": f"{ROOT}/scripted/out2", "rubric": 2, "repo": f"{ROOT}/corpus/repo"},
    "seeded": {"replay": f"{ROOT}/seeded/replay", "agentic": f"{ROOT}/agentic/runs.seeded.019fd84e",
               "scripted": f"{ROOT}/scripted/outS", "rubric": 2, "repo": f"{ROOT}/corpus/repo"},  # seeded heads are refs/seeded/<id> in the corpus clone
}
CORPUS = "c1"
REPLAY, AGENTIC, SCRIPTED = (CORPORA["c1"][k] for k in ("replay", "agentic", "scripted"))


def use_corpus(name):
    global CORPUS, REPLAY, AGENTIC, SCRIPTED
    CORPUS = name
    REPLAY, AGENTIC, SCRIPTED = (CORPORA[name][k] for k in ("replay", "agentic", "scripted"))
PACKETS = f"{J}/packets"
KEY = f"{J}/key.json"
ROLES = ["design", "code", "test", "concurrency", "docs"]
NO_REVIEW = "_(No review was posted for this role.)_"

# Words that name a source. A hit is replaced and recorded in key.json (scrub_hits), never silently.
STATIC_LEAKS = [r"codex(?:[ -]cli)?", r"gpt-?\d[\w.\-]*", r"openai", r"ollama", r"litellm", r"claude[\w.\-]*",
                r"anthropic", r"local (?:model|llm)", r"scripted reviewer", r"agentic (?:rig|shape)",
                r"prompt[_ ]tokens", r"completion[_ ]tokens", r"tokens? used", r"agentic/runs\S*",
                r"scripted/out\S*", r"/replay/\S*", r"local-model-audit\S*"]


def model_names():
    names = set()
    for base in [c[k] for c in CORPORA.values() for k in ("agentic", "scripted")]:
        if os.path.isdir(base):
            names.update(d for d in os.listdir(base) if os.path.isdir(f"{base}/{d}"))
    try:  # the scripted matrix lists models that have not run yet
        m = re.search(r"models: (.*)", open(f"{ROOT}/scripted/run.log").read())
        if m:
            names.update(m.group(1).split())
    except OSError:
        pass
    return sorted(names, key=len, reverse=True)


def leak_re():
    pats = [re.escape(n) for n in model_names()]
    # family stems, so "Qwen" or "DeepSeek" alone is also caught
    stems = {re.match(r"[a-z]+", n).group(0) for n in model_names() if re.match(r"[a-z]{4,}", n)}
    pats += [re.escape(s) for s in sorted(stems)] + STATIC_LEAKS
    return re.compile(r"(?i)(?<![\w/])(?:" + "|".join(pats) + r")(?![\w])")


def expected_roles(pr):
    have = [r for r in ROLES if os.path.exists(f"{REPLAY}/{pr}/{r}.md")]
    if have:
        return have
    # a corpus without cloud reviews (seeded): the pipeline skips concurrency when the PR has no Go code
    meta = json.load(open(f"{REPLAY}/{pr}/meta.json"))
    go = any(f.endswith(".go") for f in meta.get("changed_files") or [])
    return [r for r in ROLES if r != "concurrency" or go]


def points():
    return sorted(p for p in os.listdir(REPLAY) if os.path.exists(f"{REPLAY}/{p}/meta.json")) \
        if os.path.isdir(REPLAY) else []


def packet_findings(pr, relabel):
    """Known findings for the judge: id, file, line and a neutral description. Never a label."""
    if CORPUS == "c1":
        return [{"id": f["id"], "file": f.get("file"), "line": f.get("line"), "description": f["neutral_description"]}
                for f in relabel["prs"].get(pr, {}).values()]
    tp = f"{REPLAY}/{pr}/truth.json"
    t = json.load(open(tp)) if os.path.exists(tp) else {}
    out = []
    if CORPUS == "seeded":   # one injected change per point; the same shape for a seeded defect and a decoy
        inj = t.get("injected") or {}
        return [{"id": f"{pr}-K1", "file": inj.get("file"), "line": (inj.get("lines") or [None])[0],
                 "description": inj.get("what_for_labellers") or inj.get("what") or ""}]
    for f in t.get("findings") or []:
        desc = f.get("neutral_description") or f.get("summary") or f.get("description") or f.get("brief_what") or ""
        out.append({"id": f.get("id") or f"{pr}-F{len(out) + 1}", "file": f.get("file"), "line": f.get("line"),
                    "description": desc})
    return out


# ---------- per-source readers: return {role: markdown or None}, or None when not finished ----------

def read_cloud(pr, roles):
    return {r: open(f"{REPLAY}/{pr}/{r}.md").read() for r in roles}


def read_agentic(model, rep, pr, roles, salvaged=None):
    """salvaged: None for the plain source; a list (filled with the salvaged roles) for agentic-salvaged."""
    out = {}
    for r in roles:
        d = f"{AGENTIC}/{model}/{pr}/{r}/r{rep}"
        if not os.path.exists(f"{d}/metrics.json"):
            return None  # cell not finished
        m = json.load(open(f"{d}/metrics.json"))
        f = m.get("summary_file")
        if not f:
            cs = sorted(glob.glob(f"{d}/comment-*.md"), key=lambda p: int(re.search(r"-(\d+)\.md$", p).group(1)))
            f = os.path.basename(cs[-1]) if cs else None
        text = open(f"{d}/{f}").read() if f and os.path.exists(f"{d}/{f}") else ""
        if not text.strip() and salvaged is not None:
            import salvage
            msg = salvage.last_message(model, pr, r, rep)
            if salvage.is_review(msg):
                text = salvage.review_text(msg)
                salvaged.append(r)
        out[r] = text if text.strip() else None  # empty review counts as a miss
    return out


def scripted_md(role, v):
    """Render the verified JSON in the shape of a posted review comment (no bold titles, no verifier notes)."""
    def item(f):
        loc = f"`{f['file']}:{f['line']}`" if f.get("line") else (f"`{f['file']}`" if f.get("file") else "")
        parts = [str(f.get(k) or "").strip() for k in ("title", "explanation", "trigger_sequence", "suggested_fix")]
        parts = [p if p[-1:] in ".!?" else p + "." for p in parts if p]
        return "- " + (loc + " — " if loc else "") + " ".join(parts)
    fs = v.get("findings") or []
    blocking = [f for f in fs if f.get("final", f.get("severity")) == "blocking"]
    wc = [f for f in fs if f.get("final", f.get("severity")) == "worth_considering"]
    out = []
    if role == "design":
        out += [f"**Alignment check:** {v.get('alignment_check')}", f"**Scope check:** {v.get('scope_check')}", ""]
    if not blocking and not wc:
        return "\n".join(out + [f"✅ Approved — {(v.get('summary') or '').strip()}"])
    if blocking:
        out += ["### Blocking Issues", ""] + [item(f) for f in blocking] + [""]
    if wc:
        out += ["### Worth Considering", ""] + [item(f) for f in wc] + [""]
    concl = "❌ Blocking issues" if blocking else ("⚠️ Needs changes" if v.get("verdict") == "needs_changes"
                                                  else "✅ Approved")
    return "\n".join(out + ["### Conclusion", "", concl])


def read_scripted(model, pr, roles):
    out = {}
    for r in roles:
        d = f"{SCRIPTED}/{model}/{pr}"
        if not os.path.exists(f"{d}/{r}.done.json"):
            return None
        done = json.load(open(f"{d}/{r}.done.json"))
        if done.get("status") != "ok":
            out[r] = None
        elif os.path.exists(f"{d}/{r}.verified.json"):
            out[r] = scripted_md(r, json.load(open(f"{d}/{r}.verified.json")))
        elif os.path.exists(f"{d}/{r}.md"):
            out[r] = open(f"{d}/{r}.md").read()
        else:
            out[r] = None
    return out


def discover():
    """Every (source, pr) that some run directory offers."""
    prs = points()
    found = [("cloud", p) for p in prs if any(os.path.exists(f"{REPLAY}/{p}/{r}.md") for r in ROLES)]
    if os.path.isdir(AGENTIC):
        for model in sorted(os.listdir(AGENTIC)):
            for p in prs:
                reps = {os.path.basename(d) for d in glob.glob(f"{AGENTIC}/{model}/{p}/*/r[0-9]*")}
                for rep in sorted(reps):
                    found.append((f"agentic:{model}" + ("" if rep == "r1" else f"#{rep}"), p))
    sal = json.load(open(f"{J}/salvage_models.json")) if os.path.exists(f"{J}/salvage_models.json") else []
    found += [("agentic-salvaged:" + s.split(":", 1)[1], p) for s, p in list(found)
              if s.startswith("agentic:") and "#" not in s and s.split(":", 1)[1] in sal]
    if os.path.isdir(SCRIPTED):
        for model in sorted(os.listdir(SCRIPTED)):
            for p in prs:
                if os.path.isdir(f"{SCRIPTED}/{model}/{p}"):
                    found.append((f"scripted:{model}", p))
    return found


def read_source(source, pr, salvaged=None):
    roles = expected_roles(pr)
    if source == "cloud":
        return read_cloud(pr, roles)
    kind, rest = source.split(":", 1)
    if kind in ("agentic", "agentic-salvaged"):
        model, _, rep = rest.partition("#r")
        return read_agentic(model, int(rep or 1), pr, roles, salvaged if kind == "agentic-salvaged" else None)
    if kind == "scripted":
        return read_scripted(rest, pr, roles)
    raise SystemExit(f"unknown source {source}")


# ---------- normalisation ----------

def normalise(text, leaks):
    hits = []
    t = text.replace("\r\n", "\n")
    t = re.sub(r"<!--.*?-->", "", t, flags=re.S)                      # hidden round markers
    t = re.sub(r"(?m)^\s*\*\*(Reviewed head|Unfixed blockers):\*\*.*$", "", t)
    t = re.sub(r"(?m)^.*(Generated with|Co-Authored-By).*$", "", t)   # harness footers
    t = re.sub(r"\A\s*#{1,3} [^\n]*Review[^\n]*\n", "", t)            # own title; the packet adds a uniform one
    for a, b in (("\u201c", '"'), ("\u201d", '"'), ("\u2018", "'"), ("\u2019", "'"), ("\u00a0", " "),
                 ("\u2013", "-")):
        t = t.replace(a, b)
    t = re.sub(r"(?m)^(\s*)[*+] ", r"\1- ", t)                        # one bullet style
    t = re.sub(r"(?m)[ \t]+$", "", t)
    t = re.sub(r"(?m)^(#{2,4}) *(Blocking Issues|Worth Considering|Conclusion) *:? *$", r"### \2", t)

    def sub(m):
        hits.append(m.group(0))
        return "[redacted]"
    t = leaks.sub(sub, t)
    t = re.sub(r"\n{3,}", "\n\n", t).strip()
    return t, hits


def build(source, pr, key, leaks, relabel):
    salvaged = []
    roles = read_source(source, pr, salvaged)
    if roles is None:
        return None
    pid = secrets.token_hex(4)
    while pid in key:
        pid = secrets.token_hex(4)
    if source.startswith("agentic-salvaged:") and not salvaged:
        # nothing salvaged on this PR: the packet would equal the plain agentic one, so reuse its verdict
        plain = "agentic:" + source.split(":", 1)[1]
        twin = [p for p, v in key.items() if v["source"] == plain and v["pr"] == pr and v.get("corpus", "c1") == CORPUS]
        if not twin:
            return None  # build the plain packet first
        key[pid] = {"source": source, "pr": pr, "roles": key[twin[0]]["roles"],
                    "missing_roles": key[twin[0]]["missing_roles"], "scrub_hits": [], "alias_of": twin[0],
                    "corpus": CORPUS}
        return pid
    d = f"{PACKETS}/{pid}"
    os.makedirs(d)
    meta = json.load(open(f"{REPLAY}/{pr}/meta.json"))
    parts, hits, missing = [f"# Reviews of PR #{meta.get('pr', pr)}", ""], [], []
    for r in roles:
        parts += [f"## Role: {r}", ""]
        if roles[r] is None:
            parts += [NO_REVIEW, ""]
            missing.append(r)
            continue
        t, h = normalise(roles[r], leaks)
        hits += h
        parts += [t, ""]
    open(f"{d}/review.md", "w").write("\n".join(parts))
    shutil.copy(f"{REPLAY}/{pr}/diff.patch", f"{d}/diff.patch")
    json.dump({"packet_id": pid, "pr": meta.get("pr", pr), "title": meta["title"], "base_sha": meta["base_sha"],
               "head_sha": meta["reviewed_head_sha"], "roles": list(roles), "rubric": CORPORA[CORPUS]["rubric"],
               "repo": CORPORA[CORPUS]["repo"]},
              open(f"{d}/meta.json", "w"), indent=1)
    fs = packet_findings(pr, relabel)
    json.dump({"pr": meta.get("pr", pr), "known_findings": fs}, open(f"{d}/findings.json", "w"), indent=1, ensure_ascii=False)
    for f in os.listdir(d):          # same mtime everywhere: build order must not show the source
        os.utime(f"{d}/{f}", (0, 0))
    os.utime(d, (0, 0))
    key[pid] = {"source": source, "pr": pr, "roles": list(roles), "missing_roles": missing, "scrub_hits": hits,
                "corpus": CORPUS}
    if salvaged:
        key[pid]["salvaged_roles"] = salvaged
    return pid


def load_key():
    return json.load(open(KEY)) if os.path.exists(KEY) else {}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--sources", default="", help="comma list; default: everything finished")
    ap.add_argument("--prs", default="", help="comma list; default: all 12")
    ap.add_argument("--corpus", default="c1", choices=sorted(CORPORA), help="c1 = old corpus, c2 = corpus2, seeded")
    ap.add_argument("--status", action="store_true")
    ap.add_argument("--pending", action="store_true")
    a = ap.parse_args()
    use_corpus(a.corpus)
    key = load_key()
    if a.pending:
        for pid in sorted(key):
            if not key[pid].get("alias_of") and not os.path.exists(f"{J}/verdicts/{pid}.json"):
                print(pid)
        return
    if a.status:
        for pid, v in sorted(key.items(), key=lambda kv: (kv[1].get("corpus", "c1"), kv[1]["source"], kv[1]["pr"])):
            if v.get("corpus", "c1") != CORPUS:
                continue
            j = "judged" if os.path.exists(f"{J}/verdicts/{v.get('alias_of', pid)}.json") else "PENDING"
            j2 = "+2nd" if os.path.exists(f"{J}/verdicts2/{v.get('alias_of', pid)}.json") else ""
            print(f"{pid}  {v['source']:32} {v['pr']}  {j}{j2}  missing={v['missing_roles']} scrub={v['scrub_hits']}")
        return
    if not os.path.exists(f"{J}/truth-relabel.json"):
        sys.exit("run make_relabel.py first")
    relabel = json.load(open(f"{J}/truth-relabel.json"))
    want_s = set(filter(None, a.sources.split(",")))
    want_p = set(filter(None, a.prs.split(",")))
    have = {(v["source"], v["pr"]) for v in key.values() if v.get("corpus", "c1") == CORPUS}
    skip = set(json.load(open(f"{J}/skip_sources.json"))) if os.path.exists(f"{J}/skip_sources.json") else set()
    leaks = leak_re()
    os.makedirs(PACKETS, exist_ok=True)
    built = skipped = 0
    for source, pr in discover():
        if (want_s and source not in want_s) or (want_p and pr not in want_p) or (source, pr) in have or (CORPUS == "c1" and source in skip):   # skip list is for the old corpus
            continue
        pid = build(source, pr, key, leaks, relabel)
        if pid is None:
            skipped += 1
            continue
        built += 1
        tmp = KEY + ".tmp"   # write after each packet so a crash never orphans an id
        json.dump(key, open(tmp, "w"), indent=1)
        os.replace(tmp, KEY)
        os.chmod(KEY, 0o600)
        if key[pid]["scrub_hits"]:
            print(f"WARNING {source} {pr}: redacted {key[pid]['scrub_hits']}", file=sys.stderr)
    print(f"built {built} new packets, {skipped} not finished yet, {len(key)} packets in total")


if __name__ == "__main__":
    main()
