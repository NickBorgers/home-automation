#!/usr/bin/env python3
"""Read the escalation line from the combined reviewer's comment.

Input:  the comment body on stdin, with one line that starts with `ESCALATE:`:
          ESCALATE: none
          ESCALATE: concurrency = <concern> || docs = <concern>
Output: two lines for $GITHUB_OUTPUT:
          escalated=<facets, space-separated>
          concerns=<JSON object: facet -> concern>

Letter case, bold and backticks around the line or a facet do not matter. Anything else that is not
exactly `none` or a list of known facets with a concern is an error (exit 1), because the combined review
is the only review of a small PR. This catches the malformed forms that it can recognize, not all of them:
`code = a and tests = b` is one concern. The Merge Decision reads the whole comment as the backstop.
"""

import json
import re
import sys

FACETS = ("design", "code", "tests", "concurrency", "docs")
MAX_CONCERN = 500

MARKUP = r"[*_`]*"
LINE = re.compile(rf"\s*({MARKUP})ESCALATE{MARKUP}\s*:(.*)", re.IGNORECASE)
ENTRY = re.compile(rf"{MARKUP}([a-z]+){MARKUP}\s*=(?!=)\s*(.*\w.*)", re.IGNORECASE)
# `||` separates entries only where a new entry starts: a word and `=`, a bare facet, or nothing.
# Elsewhere it is part of a concern.
SEPARATOR = re.compile(
    rf"\|\|\s*(?={MARKUP}\w+{MARKUP}\s*=(?!=)|{MARKUP}(?:{'|'.join(FACETS)}){MARKUP}\s*(?:\|\||$)|$)", re.IGNORECASE)
# A second entry behind a wrong separator, such as `code = a, tests = b`. It would vanish in the concern.
ABSORBED = re.compile(rf"[,;|]\s*{MARKUP}(?:{'|'.join(FACETS)}){MARKUP}\s*[=:]", re.IGNORECASE)


def parse(body):
    """Return {facet: concern}. Raise ValueError when the line is missing or not understood."""
    lines = [match for line in body.splitlines() if (match := LINE.fullmatch(line))]
    if not lines:
        raise ValueError("the comment has no ESCALATE line")
    if len({match[0].strip() for match in lines}) > 1:
        raise ValueError("the comment has ESCALATE lines that differ")
    markup, text = lines[-1].groups()
    text = text.strip()
    if markup:
        text = text.removesuffix(markup[::-1])
    if re.fullmatch(r"[\s*_`]*none[\s*_`.!]*", text, re.IGNORECASE):
        return {}
    concerns = {}
    for entry in SEPARATOR.split(re.sub(r"^[*_]+\s+", "", text)):
        match = ENTRY.fullmatch(entry.strip())
        facet = match[1].lower() if match else ""
        if facet not in FACETS:
            raise ValueError("an entry of the ESCALATE line is not `<facet> = <concern>` with a known facet")
        if ABSORBED.search(match[2]):
            raise ValueError("a concern on the ESCALATE line contains another entry; separate entries with ` || `")
        concerns[facet] = f"{concerns[facet]} | {match[2]}" if facet in concerns else match[2]
    return {facet: concerns[facet][:MAX_CONCERN] for facet in FACETS if facet in concerns}


if __name__ == "__main__":
    try:
        found = parse(sys.stdin.buffer.read().decode("utf-8", errors="replace"))
    except ValueError as error:
        sys.exit(f"::error::Combined review: {error}")
    print("escalated=" + " ".join(found))
    print("concerns=" + json.dumps(found))
