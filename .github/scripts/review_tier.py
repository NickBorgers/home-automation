#!/usr/bin/env python3
"""Decide how many agents review a pull request.

Input:  the PR's unified diff on stdin (`gh pr diff`).
Output: two lines for $GITHUB_OUTPUT:
          tier=small|full
          reason=<one line for the summary comment>

small  One combined reviewer looks at everything, and only the facets that it escalates get
       their own specialist. ALL rules below must hold.
full   Every specialist runs. Anything that this script does not know is full.

Rules for small:
  1. Every file is a doc, a test, a file in configs/, or Go code in ONE internal/plugins/<name>/.
     All other code is shared, builds the image or runs the pipeline.
  2. At most MAX_PRODUCTION changed lines outside docs and tests, and MAX_TOTAL in all.
  3. No changed Go line of production code starts, stops or guards concurrent work. A removed lock
     counts too. In tests, no changed line starts concurrent work. This is a text search: it cannot see
     a `range` over a channel, or an access that moved out of a lock whose own lines did not change.
  4. No file is under a critical path of the repository (--critical-paths FILE, one prefix per line).
  5. Not a conflict resolution (--merge-commit): nobody reviewed how the two sides were joined.
"""

import argparse
import re
import sys

MAX_PRODUCTION = 60
MAX_TOTAL = 250

AGENT_RULES = {"AGENTS.md", "CLAUDE.md"}
PLUGIN = re.compile(r"(?:^|/)internal/plugins/([^/]+)/(?:.+/)?[^/]+\.go$")
# Starts concurrent work or adds a primitive for it.
STARTS = (r"(?:^|[{;])\s*go\s+\w|\bchan\b|<-|\bselect\s*\{|\b(?:atomic|errgroup)\.|\"sync(?:/\w+)?\""
          r"|\bsync\.(?:Mutex|RWMutex|WaitGroup|Once\w*|Map|Cond|Pool)\b|\b(?:AfterFunc|NewTimer|NewTicker|Tick)\(")
# In production code, also anything that guards, waits for, stops or registers such work. This is broad on
# purpose: a false match only costs a full review. In tests these are routine: every scenario test
# passes context.Background() and locks its mock.
GUARDS = (r"|\bgo\s+\w|\.(?:Try)?R?(?:Lock|Unlock)\(|\bcontext\.|\"context\"|\b(?:After|Sleep)\(|\btime\.(?:Timer|Ticker)\b"
          r"|\bclose\(|\.(?:Wait|Done|Do|Stop|Reset|Store|Load|Swap|CompareAndSwap|LoadOrStore|LoadAndDelete|Broadcast|Signal|Go)\(|[wW][gG]\.Add\("
          r"|(?i:cancel)\w*\(|(?i:subscribe)\w*\(")
CONCURRENCY = {"test": re.compile(STARTS), "production": re.compile(STARTS + GUARDS)}
HUNK = re.compile(r"@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@")


class Doubt(Exception):
    """The PR needs the full review. The text is the reason."""


def parse(diff):
    """Return [(set of paths, [changed lines without the +/- sign])] for each file in the diff."""
    files = []
    old = new = 0  # lines left in the hunk, so that content is never read as a header
    for line in diff.split("\n"):
        if old > 0 or new > 0:
            if line.startswith(("+", "-")):
                files[-1][1].append(line[1:])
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
    """Return "doc", "test", "config" or the plugin name of a path. The file type counts, not only the place."""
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
    raise Doubt(f"{path} is outside a plugin directory")


def small_reason(diff, critical=()):
    """Return why the PR is small. Raise Doubt when it is not."""
    production = total = 0
    plugins = set()
    for paths, lines in parse(diff):
        if any(path.startswith(tuple(critical)) for path in paths):
            raise Doubt("a critical path of this repository changed")
        kinds = {kind(path) for path in paths}
        plugins |= {k for k in kinds if k.startswith("plugin ")}
        if len(plugins) > 1:
            raise Doubt("more than one plugin changed")
        total += len(lines)
        in_production = bool(kinds - {"doc", "test"})
        if in_production:
            production += len(lines)
        if any(path.endswith(".go") for path in paths):
            pattern = CONCURRENCY["production" if in_production else "test"]
            if any(pattern.search(line) and not line.lstrip().startswith("//") for line in lines):
                raise Doubt("a changed Go line touches concurrency")
    if production > MAX_PRODUCTION:
        raise Doubt(f"{production} changed production lines, more than {MAX_PRODUCTION}")
    if total > MAX_TOTAL:
        raise Doubt(f"{total} changed lines, more than {MAX_TOTAL}")
    return f"{production} changed production lines, {total} in all"


def decide(diff, merge_commit=False, critical=()):
    try:
        if merge_commit:
            raise Doubt("a merge commit is part of this round")
        return "small", small_reason(diff, critical)
    except Doubt as doubt:
        return "full", str(doubt)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--merge-commit", action="store_true", help="this round contains a merge commit")
    parser.add_argument("--critical-paths", type=argparse.FileType(), help="path prefixes that always get full")
    args = parser.parse_args()
    lines = [line.strip() for line in args.critical_paths or ()]
    critical = [line for line in lines if line and not line.startswith("#")]
    diff = sys.stdin.buffer.read().decode("utf-8", errors="replace")
    tier, reason = decide(diff, args.merge_commit, critical)
    print(f"tier={tier}")
    print("reason=" + re.sub(r"[^ -~]", "?", reason))


if __name__ == "__main__":
    main()
