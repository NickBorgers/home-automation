#!/usr/bin/env python3
"""Read the escalation line from the combined reviewer's comment.

Input:  the comment body on stdin. The last line that starts with `ESCALATE:` counts:
          ESCALATE: none
          ESCALATE: concurrency = <concern> || docs = <concern>
Output: two lines for $GITHUB_OUTPUT:
          escalated=<facets, space-separated>
          concerns=<JSON object: facet -> concern>

An unknown facet, a facet without a concern and any other text are ignored. No valid entry means
no escalation.
"""

import json
import re
import sys

FACETS = ("design", "code", "tests", "concurrency", "docs")
MAX_CONCERN = 500


def parse(body):
    lines = [line for line in body.splitlines() if line.startswith("ESCALATE:")]
    concerns = {}
    for entry in lines[-1].removeprefix("ESCALATE:").split("||") if lines else ():
        match = re.fullmatch(r"\s*([a-z]+)\s*=\s*(.*\w.*?)\s*", entry)
        if match and match[1] in FACETS:
            concerns.setdefault(match[1], match[2][:MAX_CONCERN])
    return {facet: concerns[facet] for facet in FACETS if facet in concerns}


if __name__ == "__main__":
    found = parse(sys.stdin.buffer.read().decode("utf-8", errors="replace"))
    print("escalated=" + " ".join(found))
    print("concerns=" + json.dumps(found))
