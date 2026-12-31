#!/usr/bin/env python3
"""Split merge decision: the scripted parts (no model calls). Standard library only.

Tables first. Every exception and every "does a true finding block" rule lives here, not in a prompt and never
in PR text. replay.py calls the model; this file decides.
"""
import fnmatch
import re

# ---------------------------------------------------------------------------------------------------------------
# TABLE 1. Path classes (step 1 risk tier and step 3 role-rule exceptions). First match wins, top to bottom.
#   class        meaning
#   gate         CI, the gate, hooks, prompts, policy files: the round always goes to the cloud merge decision
#   docs         no runtime behaviour (docs)
#   tooling      no runtime behaviour (scripts, devcontainer, build tooling)
#   config       values only (configs/): needs no test (AGENTS.md "Config changes get no new test")
#   scenario     a scenario test file
#   test         other test code and test data
#   code         runtime Go code: behaviour change
#   other        anything unknown: treated as code for the role rules
# ---------------------------------------------------------------------------------------------------------------
PATH_CLASSES = [
    ("gate", [".github/*", ".githooks/*", "AGENTS.md", "CLAUDE.md", ".claude/*", "docs/agents/*",
              "*/AGENTS.md", "*/CLAUDE.md", "Makefile", "homeautomation-go/Makefile", ".codex/*"]),
    ("docs", ["docs/*", "*.md", "LICENSE", "LICENSE.*", "*.txt"]),
    ("tooling", ["scripts/*", ".devcontainer/*", "tools/*", "*.sh", ".gitignore", ".yamllint*",
                 "homeautomation-go/scripts/*"]),
    ("config", ["configs/*"]),
    ("scenario", ["homeautomation-go/test/integration/scenario_*_test.go",
                  "homeautomation-go/internal/*/scenario_*_test.go"]),
    ("test", ["*_test.go", "homeautomation-go/test/*", "*/testdata/*"]),
    ("code", ["homeautomation-go/*.go"]),
]
# Step 1 size limit: a larger diff goes to the cloud. The 27 replay rounds reach 386 changed lines and 39 KB.
MAX_DIFF_CHANGED_LINES = 1000
MAX_DIFF_CHARS = 80_000

# Critical paths (copied from .github/ci/critical-paths.txt on origin/main). An edge case blocks here (bar:
# "REPOSITORY RULES name the path as critical or the result as severe"). The risk profile's severe results
# (heating or cooling, EV charging, alerts) live in these plugins.
CRITICAL_PATHS = [
    "homeautomation-go/internal/plugins/security/",
    "homeautomation-go/internal/plugins/environmental/",
    "homeautomation-go/internal/plugins/waterflow/",
    "homeautomation-go/internal/plugins/infrastructure/",
    "homeautomation-go/internal/plugins/sensorhealth/",
    "homeautomation-go/internal/plugins/evcharger/",
    "homeautomation-go/internal/plugins/loadshedding/",
    "homeautomation-go/internal/plugins/tesla/",
]

# ---------------------------------------------------------------------------------------------------------------
# TABLE 2. Finding categories (step 4). The model says what a finding is about and lists the bar's edge-case
# conditions; it never rates severity. This table decides whether a TRUE finding blocks.
#   block  blocks when true (an explicit rule of the BLOCKING BAR or a role prompt)
#   count  blocks when the story needs no edge-case condition, or when the code is on a critical path
#   wc     Worth Considering however true (the bar names these as non-blocking)
# Unknown category: block (fail closed).
# ---------------------------------------------------------------------------------------------------------------
CATEGORIES = {
    "runtime-wrong": ("count", "code at head does the wrong thing: the feature fails, something that works on "
                               "base breaks, a crash or a leak (bar tests 1-3, edge-case rule)"),
    "test-cannot-fail": ("block", "a new or changed test cannot fail for the regression it exists to catch: it "
                                  "injects the value under test, never reaches the path, or no CI job runs it "
                                  "(bar test 3; scenario rule c)"),
    "test-weakened": ("block", "an existing assertion was weakened or deleted to make tests pass (scenario rule b; "
                               "review-test weakened assertions)"),
    "no-scenario-test": ("block", "runtime behaviour changed and no scenario test exercises the changed path at "
                                  "all (scenario rule a; review-test)"),
    "test-race": ("block", "test code shares mutable state with a goroutine or handler without synchronisation "
                           "(review-test anti-pattern)"),
    "doc-false": ("block", "a doc the PR changed or had to update states something false about the changed "
                           "behaviour, so an operator would act or configure wrongly (documentation rule)"),
    "private-data": ("block", "public text or config exposes private deployment data (bar test 3)"),
    "extra-coverage": ("wc", "one more variant, ordering, boundary or negative case for a path a test already "
                             "covers (scenario rule)"),
    "doc-gap": ("wc", "a doc omission, an incomplete diagram or imprecise wording (documentation rule)"),
    "other": ("wc", "style, naming, dead code, design taste, scope, process or merge notes"),
}
# The bar's edge-case conditions. The event the PR exists to handle does not count.
CONDITIONS = {
    "restart-reconnect-outage": "a restart, a reconnect or an outage",
    "failed-or-stalled-call": "a call that fails or stalls",
    "coinciding-events": "two separate events that must coincide or fall inside a short window",
    "hand-edit-state": "a hand edit of stored state",
    "bad-input": "malformed, duplicate or replayed input",
    "outside-contract": "device or service behaviour outside the feature's supported contract",
    "manual-change-mid-action": "a change someone makes by hand while the feature is part way through an action",
}

# Step 5: a disproof quote shorter than this (after whitespace normalisation) proves nothing.
MIN_QUOTE_CHARS = 20


def path_class(path):
    for cls, pats in PATH_CLASSES:
        if any(fnmatch.fnmatchcase(path, p) for p in pats):
            return cls
    return "other"


def is_critical(path):
    return any((path or "").startswith(p) for p in CRITICAL_PATHS)


# ---------------------------------------------------------------------------------------------------------------
# Diff helpers
# ---------------------------------------------------------------------------------------------------------------
def diff_files(diff):
    """{path: [changed lines without the +/- marker]} of a unified diff (new path; deleted files keep old path)."""
    files, cur = {}, None
    for line in diff.splitlines():
        m = re.match(r"^diff --git a/(\S+) b/(\S+)", line)
        if m:
            cur = m.group(2)
            files.setdefault(cur, [])
            continue
        if cur is None or line.startswith(("+++", "---")):
            continue
        if line.startswith(("+", "-")):
            files[cur].append(line[1:])
    return files


def comment_only(lines):
    """True when every changed non-blank Go line is a comment: no behaviour change."""
    for l in lines:
        s = l.strip()
        if s and not (s.startswith("//") or s.startswith("/*") or s.startswith("*") or s.endswith("*/")):
            return False
    return True


def risk_tier(diff):
    """Step 1. Returns {"tier": cloud|critical|standard, "reasons": [...], "classes": {path: class}}."""
    files = diff_files(diff)
    classes = {p: path_class(p) for p in files}
    reasons = [f"gate path: {p}" for p, c in classes.items() if c == "gate"]
    changed = sum(len(v) for v in files.values())
    if changed > MAX_DIFF_CHANGED_LINES:
        reasons.append(f"diff has {changed} changed lines > {MAX_DIFF_CHANGED_LINES}")
    if len(diff) > MAX_DIFF_CHARS:
        reasons.append(f"diff has {len(diff)} chars > {MAX_DIFF_CHARS}")
    if not files:
        reasons.append("empty or unreadable diff")
    if reasons:
        tier = "cloud"
    elif any(is_critical(p) for p in files):
        tier = "critical"
        reasons = [f"critical path: {p}" for p in files if is_critical(p)]
    else:
        tier = "standard"
    return {"tier": tier, "reasons": reasons, "classes": classes, "changed_lines": changed, "diff_chars": len(diff)}


# ---------------------------------------------------------------------------------------------------------------
# Step 3. Scripted role-rule checks. Exceptions come from the path classes only.
# ---------------------------------------------------------------------------------------------------------------
def role_rule_checks(diff):
    files = diff_files(diff)
    classes = {p: path_class(p) for p in files}
    behaviour = [p for p, c in classes.items()
                 if c in ("code", "other") and not (p.endswith(".go") and comment_only(files[p]))]
    scenario = [p for p, c in classes.items() if c == "scenario"]
    docs = [p for p, c in classes.items() if c == "docs"]
    out = []
    if not behaviour:
        out.append({"name": "scenario-test", "status": "pass",
                    "why": "no runtime behaviour change (only " + ", ".join(sorted(set(classes.values()))) + ")"})
        out.append({"name": "docs", "status": "pass", "why": "no runtime code change"})
        return out
    out.append({"name": "scenario-test", "status": "pass" if scenario else "fail",
                "why": (f"scenario test changed: {scenario}" if scenario else
                        f"behaviour changed in {behaviour} and no scenario_*_test.go was added or changed")})
    out.append({"name": "docs", "status": "pass" if docs else "fail",
                "why": f"docs changed: {docs}" if docs else f"code changed in {behaviour} and no doc changed"})
    return out


# ---------------------------------------------------------------------------------------------------------------
# Step 2. Collect blocking findings from review comments.
# ---------------------------------------------------------------------------------------------------------------
ITEM_RE = re.compile(r"^ ?(?:[-*+]|\d+[.)])\s+\S|^\*\*\d+[.)]\s")
BOLD_PARA_RE = re.compile(r"^\*\*[^*].*?\*\*")
NONE_RE = re.compile(r"^\s*(?:[-*]\s*)?(?:none|n/a|no blocking issues?)\b", re.I)
HEADING_RE = re.compile(r"^#{1,4}\s+(.*?)\s*$")


def conclusion_of(body):
    """approved | changes | unknown, from the '### Conclusion' line or the first status emoji."""
    lines = body.splitlines()
    for i, l in enumerate(lines):
        if re.match(r"^#{1,4}\s+Conclusion", l):
            rest = " ".join(lines[i + 1:i + 4])
            break
    else:
        rest = body[:400]
    if re.search(r"❌|⚠️|Needs changes|Blocking issues", rest, re.I):
        return "changes"
    if re.search(r"✅|Approved", rest):
        return "approved"
    return "unknown"


def blocking_section(body):
    """Lines of the 'Blocking Issues' section, or None when the comment has no such heading."""
    out, on, found = [], False, False
    for l in body.splitlines():
        m = HEADING_RE.match(l)
        bold_head = re.match(r"^\*\*Blocking Issues:?\*\*:?\s*$", l, re.I)
        if m or bold_head:
            on = bool(bold_head) or bool(re.search(r"\bBlocking Issues\b", m.group(1), re.I))
            found = found or on
            continue
        if on:
            out.append(l)
    return out if found else None


def split_items(lines):
    """Items of a Blocking Issues section. Returns (items, formats, orphan_text).
    An item starts at a top-level bullet or number, a bold number, or a bold-led paragraph. Indented lines and
    later paragraphs belong to the item above them."""
    items, fmts, cur, orphan, prev_blank = [], [], None, [], True
    for l in lines:
        if not l.strip():
            prev_blank = True
            if cur is not None:
                cur.append("")
            continue
        bold_item = l.startswith("**")
        start = ITEM_RE.match(l) or (prev_blank and BOLD_PARA_RE.match(l))
        # Under a bold-led item, plain bullets are its sub-points, not new findings.
        if start and not bold_item and fmts and fmts[-1] in ("bold-para", "bold-number") and cur is not None:
            start = None
        if start and not NONE_RE.match(l):
            cur = [l.rstrip()]
            items.append(cur)
            fmts.append("bold-number" if l.startswith("**") and re.match(r"^\*\*\d", l) else
                        "bold-para" if l.startswith("**") else
                        "number" if re.match(r"^ ?\d", l) else "bullet")
        elif cur is not None:
            cur.append(l.rstrip())
        else:
            orphan.append(l.rstrip())
        prev_blank = False
    texts = ["\n".join(x).strip() for x in items]
    return texts, fmts, "\n".join(orphan).strip()


def parse_review(body, role):
    """Step 2 for one review comment. Returns {"findings": [...], "failures": [...], "warnings": [...]}."""
    res = {"role": role, "findings": [], "failures": [], "warnings": [], "conclusion": conclusion_of(body)}
    sec = blocking_section(body)
    head = body[:1500]
    alignment_fail = bool(re.search(r"\*\*(?:Alignment|Scope) check:?\*\*:?\s*FAIL", head, re.I))
    # failures start with "unparsed:" (the parser cannot read the comment) or "inconsistent:" (the comment
    # contradicts itself). Both fail closed.
    if sec is None:
        if res["conclusion"] == "changes":
            res["failures"].append("inconsistent: conclusion asks for changes but there is no Blocking Issues "
                                   "section")
        elif res["conclusion"] == "unknown":
            res["failures"].append("unparsed: no Blocking Issues section and no readable conclusion")
        if alignment_fail:
            res["failures"].append("inconsistent: alignment or scope check FAIL but no Blocking Issues section")
        return res
    items, fmts, orphan = split_items(sec)
    if not items and orphan and not NONE_RE.match(orphan):
        items, fmts = [orphan], ["unmarked"]
        res["warnings"].append("blocking text without item markers: taken as one finding")
    for t, f in zip(items, fmts):
        res["findings"].append({"role": role, "text": t, "format": f})
    if not items and res["conclusion"] == "changes":
        res["failures"].append("inconsistent: conclusion asks for changes but Blocking Issues has no item")
    if items and res["conclusion"] == "approved":
        res["warnings"].append("blocking items under an Approved conclusion: kept (fail closed)")
    if alignment_fail and not items:
        res["failures"].append("inconsistent: alignment or scope check FAIL but Blocking Issues has no item")
    return res


def collect(reviews, expected_roles, head_sha):
    """Step 2 for a round. reviews: {role: {"body": str|None, "head": str|None}}."""
    out = {"head_sha": head_sha, "findings": [], "failures": [], "warnings": [], "per_role": {}}
    for role in expected_roles:
        r = reviews.get(role) or {}
        if not r.get("body"):
            out["failures"].append(f"missing review: {role}")
            continue
        if r.get("head") and head_sha and r["head"] != head_sha:
            out["failures"].append(f"stale review: {role} reviewed {r['head'][:12]}, round head {head_sha[:12]}")
        p = parse_review(r["body"], role)
        out["per_role"][role] = {"n": len(p["findings"]), "conclusion": p["conclusion"],
                                 "failures": p["failures"], "warnings": p["warnings"],
                                 "formats": [f["format"] for f in p["findings"]]}
        out["failures"] += [f"{role}: {x}" for x in p["failures"]]
        out["warnings"] += [f"{role}: {x}" for x in p["warnings"]]
        for i, f in enumerate(p["findings"], 1):
            out["findings"].append(dict(f, id=f"{role}-{i}"))
    return out


# ---------------------------------------------------------------------------------------------------------------
# Variant --promote-wc: the reviewers' Worth Considering findings. Off by default. A WC finding never fails closed:
# a parse problem is a warning, and a finding that is not promoted is dropped.
# ---------------------------------------------------------------------------------------------------------------
def named_section(body, name_re):
    """Lines of the section whose heading (markdown or a bold line) matches name_re, or None."""
    out, on, found = [], False, False
    for l in body.splitlines():
        m = HEADING_RE.match(l)
        bold = re.match(r"^\*\*((?:Blocking Issues|Worth Considering|Conclusion|Notes?|Evidence[\w ]*|"
                        r"Verification)):?\*\*:?\s*$", l, re.I)
        if m or bold:
            on = bool(re.search(name_re, (m or bold).group(1), re.I))
            found = found or on
            continue
        if on:
            out.append(l)
    return out if found else None


def parse_wc(body, role):
    """Worth Considering items of one review. Returns {"findings": [...], "warnings": [...]}."""
    res = {"role": role, "findings": [], "warnings": [], "failures": []}
    sec = named_section(body or "", r"\bWorth Considering\b")
    if sec is None:
        if re.search(r"worth considering", body or "", re.I):
            res["failures"] = ["unparsed: the review mentions Worth Considering but has no such section"]
        return res
    items, fmts, orphan = split_items(sec)
    if not items and orphan and not NONE_RE.match(orphan):
        items, fmts = [orphan], ["unmarked"]
        res["warnings"].append("Worth Considering text without item markers: taken as one finding")
    for i, (t, f) in enumerate(zip(items, fmts), 1):
        res["findings"].append({"role": role, "text": t, "format": f, "id": f"{role}-wc{i}", "kind": "wc"})
    return res


def collect_wc(reviews, expected_roles):
    out = {"findings": [], "warnings": [], "failures": [], "per_role": {}}
    for role in expected_roles:
        body = (reviews.get(role) or {}).get("body")
        if not body:
            continue
        p = parse_wc(body, role)
        out["per_role"][role] = len(p["findings"])
        out["findings"] += p["findings"]
        out["warnings"] += [f"{role}: {x}" for x in p["warnings"]]
        out["failures"] += [f"{role}: {x}" for x in p["failures"]]
    return out


FINAL_PROMOTED = "promoted"
FINAL_DROPPED = "dropped"


def promote(judged, files):
    """A WC finding becomes a blocker only when the judge says true AND the table says its category blocks.
    false, cannot-tell, a non-blocking category, an unknown category or no answer: dropped (no fail closed)."""
    if not judged or judged.get("verdict") != "true":
        return False, f"not promoted: verdict {(judged or {}).get('verdict')}"
    if judged.get("category") not in CATEGORIES:
        return False, f"not promoted: unknown category {judged.get('category')!r}"
    b, why = blocks(judged["category"], judged.get("extra_conditions"), files)
    return b, ("promoted: " if b else "not promoted: ") + why


# ---------------------------------------------------------------------------------------------------------------
# Cited files in a finding
# ---------------------------------------------------------------------------------------------------------------
FILE_RE = re.compile(r"((?:[\w.-]+/)*[\w.-]+\.(?:go|md|ya?ml|py|sh|json|toml|txt|mmd))(?::(\d+))?")


def cited_files(text, changed, tree):
    """[(path, line|None)] of files a finding names, resolved against the changed files, then the tree at head."""
    out, seen = [], set()
    for m in FILE_RE.finditer(text):
        name, line = m.group(1), m.group(2)
        cands = [p for p in changed if p == name or p.endswith("/" + name)] or \
                [p for p in tree if p == name or p.endswith("/" + name)]
        if len(cands) > 1:
            exact = [p for p in cands if p == name]
            cands = exact or sorted(cands, key=len)[:1]
        for p in cands[:1]:
            key = (p, int(line) if line else None)
            if p not in {x for x, _ in out}:
                out.append(key)
            elif line and key not in seen:
                out.append(key)
            seen.add(key)
    return out


# ---------------------------------------------------------------------------------------------------------------
# Step 5. Quote check.
# ---------------------------------------------------------------------------------------------------------------
def norm_ws(s):
    return re.sub(r"\s+", " ", s or "").strip()


def strip_quote_noise(q):
    """Drop code fences, diff markers and 'NNN:' / 'NNN|' line-number prefixes a model may add."""
    q = re.sub(r"^```\w*\s*|\s*```$", "", (q or "").strip())
    lines = []
    for l in q.splitlines():
        l = re.sub(r"^[\w./-]+\.\w+[:-]\d+[:-]", "", l)      # git grep 'path:NN:' / 'path-NN-'
        l = re.sub(r"^\s*\d+\s*[:|]\s?", "", l)
        l = re.sub(r"^[+-](?![+-])", "", l)
        lines.append(l)
    return "\n".join(lines)


def quote_check(quote, file_text):
    """{"ok": bool, "why": str}. The quote must occur in the file at head, whitespace-normalised."""
    if file_text is None:
        return {"ok": False, "why": "file not found at head"}
    q = norm_ws(strip_quote_noise(quote))
    if len(q) < MIN_QUOTE_CHARS:
        return {"ok": False, "why": f"quote shorter than {MIN_QUOTE_CHARS} chars after normalisation"}
    if q in norm_ws(file_text):
        return {"ok": True, "why": "quote found"}
    # A model often drops an ellipsis between two real parts; every part must match, in order.
    parts = [norm_ws(p) for p in re.split(r"\s*(?:\.\.\.|…)\s*", q) if norm_ws(p)]
    if len(parts) > 1 and all(len(p) >= 8 for p in parts):
        hay, pos = norm_ws(file_text), 0
        for p in parts:
            i = hay.find(p, pos)
            if i < 0:
                break
            pos = i + len(p)
        else:
            return {"ok": True, "why": "quote found in parts joined by an ellipsis"}
    return {"ok": False, "why": "quote not in file"}


# ---------------------------------------------------------------------------------------------------------------
# Category table use
# ---------------------------------------------------------------------------------------------------------------
def blocks(category, conditions, files):
    """Does a TRUE finding of this category block? Returns (bool, why)."""
    if category not in CATEGORIES:
        return True, f"unknown category {category!r}: blocks (fail closed)"
    rule = CATEGORIES[category][0]
    if rule == "block":
        return True, f"{category} blocks when true"
    if rule == "wc":
        return False, f"{category} is Worth Considering"
    conds = [c for c in (conditions or []) if c]
    unknown = [c for c in conds if c not in CONDITIONS]
    if not conds:
        return True, "runtime-wrong in ordinary use (no edge-case condition)"
    if any(is_critical(f) for f in files or []):
        return True, f"edge case ({', '.join(conds)}) on a critical path"
    return False, f"edge case ({', '.join(conds)}" + (f"; unlisted {unknown}" if unknown else "") + \
        ") off the critical paths: Worth Considering"


# ---------------------------------------------------------------------------------------------------------------
# Step 8 and 9. Fixed ruling.
# ---------------------------------------------------------------------------------------------------------------
FINAL_UPHELD = "upheld"
FINAL_REJECTED_LOCAL = "rejected-local"       # still rejected after step 6: the cloud check must see it
FINAL_REJECTED_CLOUD = "rejected-cloud"       # the cloud check also rejected it
FINAL_ERROR = "error"


def rule(rec, docs_mode="fail"):
    """The fixed ruling of a round record. Returns {"ruling": GO|NO-GO|ESCALATE, "reasons": [...]}.
    ESCALATE means the cloud must decide (cloud merge decision for the cloud tier, the per-finding cloud check
    otherwise). docs_mode "warn" turns the docs role-rule check into a note."""
    tier = (rec.get("tier") or {}).get("tier")
    if tier == "cloud":
        return {"ruling": "ESCALATE", "reasons": ["risk tier cloud: " + "; ".join(rec["tier"]["reasons"])],
                "cloud": "merge-decision"}
    findings = rec.get("findings") or []
    checks = rec.get("checks") or []
    upheld = [f["id"] for f in findings if f.get("final") == FINAL_UPHELD]
    upheld += [f["id"] for f in rec.get("wc_findings") or [] if f.get("final") == FINAL_PROMOTED]
    failed = [c["name"] for c in checks if c["status"] == "fail" and (c["name"] != "docs" or docs_mode == "fail")]
    if upheld or failed:
        return {"ruling": "NO-GO", "reasons": [f"upheld blocker {i}" if "-wc" not in i else f"promoted Worth "
                                               f"Considering finding {i}" for i in upheld] +
                [f"role-rule check failed: {n}" for n in failed]}
    errs = list((rec.get("collect") or {}).get("failures") or []) + list(rec.get("errors") or [])
    errs += [f"{f['id']}: {f.get('error') or 'error'}" for f in findings if f.get("final") == FINAL_ERROR]
    errs += [f"{f['id']}: no final status" for f in findings if f.get("final") is None]
    if errs:
        return {"ruling": "ESCALATE", "reasons": ["fail closed: " + e for e in errs], "cloud": "merge-decision"}
    pending = [f["id"] for f in findings if f.get("final") == FINAL_REJECTED_LOCAL]
    if pending:
        return {"ruling": "ESCALATE", "reasons": [f"locally rejected blocker needs the cloud check: {i}"
                                                  for i in pending], "cloud": "per-finding"}
    if not findings:
        return {"ruling": "GO", "reasons": ["no blocker raised and the scripted checks pass"]}
    if all(f.get("final") == FINAL_REJECTED_CLOUD for f in findings):
        return {"ruling": "GO", "reasons": ["every raised blocker rejected locally with proof and by the cloud"]}
    return {"ruling": "ESCALATE", "reasons": ["unexpected finding states (fail closed)"], "cloud": "merge-decision"}


# ---------------------------------------------------------------------------------------------------------------
# JSON answers
# ---------------------------------------------------------------------------------------------------------------
def extract_json(text):
    """The last top-level JSON object in a model answer, or None."""
    import json
    if not text:
        return None
    t = re.sub(r"<think>.*?</think>", "", text, flags=re.S)
    t = re.sub(r"```(?:json)?", "", t)
    best, depth, start, ins, esc = None, 0, None, False, False
    for i, ch in enumerate(t):
        if ins:
            if esc:
                esc = False
            elif ch == "\\":
                esc = True
            elif ch == '"':
                ins = False
            continue
        if ch == '"' and depth > 0:
            ins = True
        elif ch == "{":
            if depth == 0:
                start = i
            depth += 1
        elif ch == "}" and depth > 0:
            depth -= 1
            if depth == 0:
                try:
                    obj = json.loads(t[start:i + 1])
                    if isinstance(obj, dict):
                        best = obj
                except ValueError:
                    pass
    return best


def validate_judge(obj):
    """Strict check of a step-4 answer. Returns (clean_dict, error|None)."""
    if not isinstance(obj, dict):
        return None, "no JSON object"
    v = str(obj.get("verdict", "")).strip().lower().replace("_", "-").replace(" ", "-")
    if v not in ("true", "false", "cannot-tell"):
        return None, f"bad verdict {obj.get('verdict')!r}"
    cat = str(obj.get("category", "")).strip().lower()
    conds = obj.get("extra_conditions") or []
    if not isinstance(conds, list):
        return None, "extra_conditions is not a list"
    d = obj.get("disproof") or {}
    if not isinstance(d, dict):
        d = {}
    clean = {"verdict": v, "category": cat, "extra_conditions": [str(c).strip().lower() for c in conds],
             "disproof": {"file": str(d.get("file") or "").strip().strip("`"), "quote": str(d.get("quote") or "")},
             "reason": str(obj.get("reason") or "")[:2000]}
    return clean, None


def validate_advocate(obj):
    if not isinstance(obj, dict):
        return None, "no JSON object"
    cm = obj.get("case_made")
    if isinstance(cm, str):
        cm = {"true": True, "yes": True, "false": False, "no": False}.get(cm.strip().lower(), cm)
    if not isinstance(cm, bool):
        return None, f"bad case_made {obj.get('case_made')!r}"
    conds = obj.get("extra_conditions") or []
    if not isinstance(conds, list):
        return None, "extra_conditions is not a list"
    e = obj.get("evidence") or {}
    if not isinstance(e, dict):
        e = {}
    return {"case_made": cm, "category": str(obj.get("category", "")).strip().lower(),
            "extra_conditions": [str(c).strip().lower() for c in conds],
            "evidence": {"file": str(e.get("file") or "").strip().strip("`"), "quote": str(e.get("quote") or "")},
            "story": str(obj.get("story") or "")[:3000]}, None
