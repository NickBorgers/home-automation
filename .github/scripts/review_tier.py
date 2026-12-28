#!/usr/bin/env python3
"""Decide how many agents review a pull request.

Input:  a unified diff on stdin: the whole PR, or with --fix-round only the changes since the last round.
Output: two lines for $GITHUB_OUTPUT:
          tier=small|full
          reason=<one line for the summary comment>

small  One combined reviewer looks at everything, and only the facets that it escalates get
       their own specialist. ALL rules below must hold.
full   Every specialist runs. Anything that this script does not know is full.

Rules for small:
  1. Every file is a doc, a test, a file in configs/, Go code of ONE internal/plugins/<name>/, or a
     low-risk file (LOW_RISK). At most MAX_LOW_RISK_FILES low-risk files with MAX_LOW_RISK changed lines.
     Shared code (SHARED), dot-directories, agent rules and unknown files are full.
  2. At most MAX_PRODUCTION changed lines outside docs and tests, and MAX_TOTAL in all.
  3. No changed Go line creates, changes or stops concurrent structure (CONCURRENCY). No lock call
     disappears, and no subscription is added or removed. An added lock call is fine. This is a text
     search: it cannot see a `range` over a channel, or an access that moved out of a lock whose own
     lines did not change.
  4. No file is under a critical path of the repository (--critical-paths FILE, one prefix per line).
  5. Not a conflict resolution (--merge-commit): nobody reviewed how the two sides were joined.

A fix round (--fix-round) judges the changes since the last review by the same rules, with two differences.
Several plugins may change, and the limits are MAX_FIX_PRODUCTION and MAX_FIX_TOTAL. An earlier round has
already reviewed the code around the fix.
A fix round that changes only prose is small also under a critical path or in shared code, up to MAX_FIX_TOTAL
lines. Prose is a doc, and a Go line that is blank or a `// ` comment. A compiler directive is code, and so are the
prompts, the agent rules and every other pipeline file. This is a text search: a line in a raw string that starts
with `// ` counts as a comment.
"""

import argparse
from collections import Counter
import re
import sys

MAX_PRODUCTION = 60
MAX_TOTAL = 250
MAX_FIX_PRODUCTION = 100
MAX_FIX_TOTAL = 300
MAX_LOW_RISK = 20
MAX_LOW_RISK_FILES = 2

AGENT_RULES = {"AGENTS.md", "CLAUDE.md"}
PLUGIN = re.compile(r"(?:^|/)internal/plugins/([^/]+)/(?:.+/)?[^/]+\.go$")
# Runtime code that every plugin uses, and what builds the image.
SHARED = re.compile(r"(?:^|/)(?:internal|pkg|cmd)/|(?:^|/)(?:go\.(?:mod|sum)|Dockerfile[^/]*)$")
# Neither runtime code nor pipeline: a Makefile, or a Go helper that only tests use.
LOW_RISK = re.compile(r"(?:^|/)Makefile$|(?:^|/)test/(?:.+/)?[^/]+\.go$")
# Starts concurrent work or adds a primitive for it.
STARTS = (r"(?:^|[{;])\s*go\s+\w|\bchan\b|<-|\bselect\s*\{|\b(?:atomic|errgroup)\.|\"sync(?:/\w+)?\""
          r"|\bsync\.(?:Mutex|RWMutex|WaitGroup|Once\w*|Map|Cond|Pool)\b|\b(?:AfterFunc|NewTimer|NewTicker|Tick)\(")
# In production code, also anything that waits for, stops or cancels such work, and the lifecycle
# methods. A false match only costs a full review. In tests these are routine.
STRUCTURE = (r"|\bgo\s+\w|\bcontext\.(?:With\w+|Cancel\w+)|\b(?:time|[cC]lock)\.After\(|\bSleep\("
             r"|\btime\.(?:Timer|Ticker)\b|\bclose\(|\b(?:Start|Stop|Shutdown|Close)\(|[oO]nce\w*\.Do\(|[wW][gG]\.Add\("
             r"|\.(?:Wait|Done|Reset|Load|Store|Swap|CompareAndSwap|LoadOrStore|LoadAndDelete|Broadcast|Signal|Go|TryR?Lock)\("
             r"|(?i:cancel)\w*\(")
CONCURRENCY = {"test": re.compile(STARTS), "production": re.compile(STARTS + STRUCTURE)}
# Calls that the script compares between the removed and the added lines of a file.
LOCK_CALL = re.compile(r"(?:\bdefer\s+)?[\w.\[\]]+\.R?(?:Lock|Unlock)\(\)")
SUBSCRIPTION = re.compile(r"(?i:\w*subscribe)\w*\([^,]*")
# A blank line or a comment with a space after the slashes. Directives such as //go:build have no space. The old
# build constraint, cgo lines and the expected output of an example do, so they are listed. A block comment is not
# recognized. All of these count as code.
GO_PROSE = re.compile(r"\s*(?://(?:\s(?!\s*(?:\+build\b|#\w|(?i:(?:unordered )?output:))).*)?)?")
HUNK = re.compile(r"@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@")


class Doubt(Exception):
    """The PR needs the full review. The text is the reason."""


def parse(diff):
    """Return [(set of paths, [changed lines with the +/- sign])] for each file in the diff."""
    files = []
    old = new = 0  # lines left in the hunk, so that content is never read as a header
    for line in diff.split("\n"):
        if old > 0 or new > 0:
            if line.startswith(("+", "-")):
                files[-1][1].append(line)
            if not line.startswith("\\"):
                old -= not line.startswith("+")
                new -= not line.startswith("-")
        elif line.startswith("diff --git "):
            header = re.fullmatch(r"diff --git a/(.+) b/(.+)", line)
            if not header:
                raise Doubt("a file name that the tier script cannot read")
            files.append(({header[1], header[2]}, []))
        elif line.startswith(("Binary files ", "GIT binary patch")):
            raise Doubt("a binary file changed")
        elif hunk := HUNK.match(line):
            old, new = int(hunk[1] or 1), int(hunk[2] or 1)
    if not files or old or new:
        raise Doubt("the diff is empty or incomplete")
    return files


def kind(path):
    """Return "doc", "test", "config", "low-risk" or the plugin name. The file type counts, not only the place."""
    if path.startswith("."):
        raise Doubt(f"{path} is pipeline or tooling")
    if path.endswith("_test.go") or re.search(r"(?:^|/)testdata/.+\.(?:jsonl?|ya?ml|txt|csv|golden)$", path):
        return "test"
    if path.endswith(".md") and path.rsplit("/", 1)[-1] not in AGENT_RULES or re.match(r"docs/.+\.(?:mmd|svg)$", path):
        return "doc"
    if re.match(r"configs/.+\.ya?ml$", path):
        return "config"
    if plugin := PLUGIN.search(path):
        return "plugin " + plugin[1]
    if SHARED.search(path):
        raise Doubt(f"{path} is shared code")
    if LOW_RISK.search(path):
        return "low-risk"
    raise Doubt(f"{path} is not a known low-risk file")


def check_concurrency(lines, in_production):
    """Raise Doubt when changed Go lines touch concurrent structure, lose a lock call or change what is subscribed."""
    pattern = CONCURRENCY["production" if in_production else "test"]
    code = [line for line in lines if not line[1:].lstrip().startswith("//")]
    if any(pattern.search(line[1:]) for line in code):
        raise Doubt("a changed Go line touches concurrent structure or lifecycle")
    if in_production:
        def calls(regex, sign):
            return Counter(call for line in code if line[0] == sign for call in regex.findall(line))
        if calls(LOCK_CALL, "-") - calls(LOCK_CALL, "+"):
            raise Doubt("a lock call was removed or changed")
        if calls(SUBSCRIPTION, "-") != calls(SUBSCRIPTION, "+"):
            raise Doubt("a subscription was added or removed")


def only_prose(files):
    """Tell whether every changed line is in a doc or is a Go comment. An unknown file is not prose."""
    for paths, lines in files:
        try:
            if {kind(path) for path in paths} == {"doc"}:
                continue
        except Doubt:
            pass
        # A renamed file, a mode change and an empty file have no line that proves the change is prose.
        if len(paths) > 1 or not lines or any(path.startswith(".") or not path.endswith(".go") for path in paths):
            return False
        if not all(GO_PROSE.fullmatch(line[1:]) for line in lines):
            return False
    return True


def small_reason(diff, critical=(), fix_round=False):
    """Return why the change is small. Raise Doubt when it is not."""
    production = total = low_risk = low_risk_files = 0
    plugins = set()
    files = parse(diff)
    if fix_round and only_prose(files):
        total = sum(len(lines) for _, lines in files)
        if total > MAX_FIX_TOTAL:
            raise Doubt(f"{total} changed lines, more than {MAX_FIX_TOTAL}")
        return f"fix round, {total} changed lines, only docs and comments"
    for paths, lines in files:
        if any(path.startswith(tuple(critical)) for path in paths):
            raise Doubt("a critical path of this repository changed")
        kinds = {kind(path) for path in paths}
        plugins |= {k for k in kinds if k.startswith("plugin ")}
        if len(plugins) > 1 and not fix_round:
            raise Doubt("more than one plugin changed")
        total += len(lines)
        in_production = bool(kinds - {"doc", "test"})
        if in_production:
            production += len(lines)
        if "low-risk" in kinds:
            low_risk += len(lines)
            low_risk_files += 1
        if any(path.endswith(".go") for path in paths):
            check_concurrency(lines, in_production)
    if low_risk > MAX_LOW_RISK or low_risk_files > MAX_LOW_RISK_FILES:
        raise Doubt(f"{low_risk} changed lines in {low_risk_files} files outside plugins, "
                    f"more than {MAX_LOW_RISK} lines or {MAX_LOW_RISK_FILES} files")
    max_production, max_total = (MAX_FIX_PRODUCTION, MAX_FIX_TOTAL) if fix_round else (MAX_PRODUCTION, MAX_TOTAL)
    if production > max_production:
        raise Doubt(f"{production} changed production lines, more than {max_production}")
    if total > max_total:
        raise Doubt(f"{total} changed lines, more than {max_total}")
    if fix_round:
        return f"fix round, {total} changed lines, {production} of them production"
    return f"{production} changed production lines, {total} in all"


def decide(diff, merge_commit=False, critical=(), fix_round=False):
    try:
        if merge_commit:
            raise Doubt("a merge commit is part of this round")
        return "small", small_reason(diff, critical, fix_round)
    except Doubt as doubt:
        return "full", f"fix round, {doubt}" if fix_round else str(doubt)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--merge-commit", action="store_true", help="this round contains a merge commit")
    parser.add_argument("--fix-round", action="store_true", help="the diff has only the changes since the last round")
    parser.add_argument("--critical-paths", type=argparse.FileType(), help="path prefixes that always get full")
    args = parser.parse_args()
    lines = [line.strip() for line in args.critical_paths or ()]
    critical = [line for line in lines if line and not line.startswith("#")]
    diff = sys.stdin.buffer.read().decode("utf-8", errors="replace")
    tier, reason = decide(diff, args.merge_commit, critical, args.fix_round)
    print(f"tier={tier}")
    print("reason=" + re.sub(r"[^ -~]", "?", reason))


if __name__ == "__main__":
    main()
