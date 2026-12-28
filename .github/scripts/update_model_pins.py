#!/usr/bin/env python3
"""Propose newer AI models for the pins in the agent pipeline.

A pin is a line that gives a `*_MODEL` variable a Claude or GPT model name:
`CODEX_MODEL=gpt-1.2-sol`, `X_MODEL: claude-opus-1-2` or `${X_MODEL:-gpt-1.2-sol}`.
The script finds pins by that shape, so a pin can move to another file.

For each pin it picks the highest version of the same family and tier that the
gateway lists. It never changes the tier. Names it does not understand (aliases
such as `-latest`, variants such as `-fast`) are never proposed.

Run without --write to see the result and change nothing.
"""

import argparse
import json
from pathlib import Path
import re
import sys
from typing import NamedTuple

SCAN_DIRS = (".github", ".devcontainer")
SCAN_SUFFIXES = {".yml", ".yaml", ".sh", ".env", ".json"}
# Prose that names the models in use. Only `old` -> `new` in backticks changes.
DOC = "docs/operations/AI_GHA_PIPELINES.md"

PIN = re.compile(r"""\b([A-Z][A-Z0-9_]*_MODEL)("?\s*(?:=|:-|:)\s*["']?)((?:claude|gpt)-[A-Za-z0-9._-]+)""")
DATE = re.compile(r"-(\d{8}|\d{4}-\d{2}-\d{2})$")
PREVIEW = re.compile(r"-(?:preview|beta|alpha|rc|exp|experimental)$")
CLAUDE = re.compile(r"claude-([a-z]+)-(\d{1,2}(?:-\d{1,2})?)")
GPT = re.compile(r"gpt-(\d+(?:\.\d+)*)((?:-[a-z]+)*)")


class Model(NamedTuple):
    family: str
    tier: str
    version: tuple
    stable: bool
    date: str

    @property
    def rank(self):
        return self.version, self.stable


def parse(name):
    """Return the Model for a name, or None if the name has no clear version and tier."""
    date = ""
    if m := DATE.search(name):
        name, date = name[:m.start()], m[1].replace("-", "")
    stable = not PREVIEW.search(name)
    name = PREVIEW.sub("", name)
    if m := CLAUDE.fullmatch(name):
        family, tier, version = "claude", m[1], m[2].split("-")
    elif (m := GPT.fullmatch(name)) and not m[2].endswith("-latest"):
        family, tier, version = "gpt", m[2].lstrip("-"), m[1].split(".")
    else:
        return None
    numbers = [int(n) for n in version]
    while len(numbers) > 1 and numbers[-1] == 0:  # 5.0 is 5
        numbers.pop()
    return Model(family, tier, tuple(numbers), stable, date)


def newest(pin, available):
    """Return the newest name of the pin's family and tier, or the pin itself if none is newer."""
    current = parse(pin)
    best_name, best = pin, current
    for name in available:
        model = parse(name)
        if model is None or (model.family, model.tier) != (current.family, current.tier):
            continue
        if not model.stable and current.stable:
            continue
        if model.rank <= current.rank:
            continue
        # For one version, prefer the undated name, then the latest date.
        if (model.rank, not model.date, model.date) > (best.rank, not best.date, best.date):
            best_name, best = name, model
    return best_name


def find_pins(root):
    """Return {(variable, model): {relative path: count}}."""
    pins = {}
    for path in scan_files(root):
        for variable, _, name in PIN.findall(path.read_text()):
            files = pins.setdefault((variable, name), {})
            where = str(path.relative_to(root))
            files[where] = files.get(where, 0) + 1
    return pins


def scan_files(root):
    for directory in SCAN_DIRS:
        for path in sorted((root / directory).rglob("*")):
            if path.is_file() and path.suffix in SCAN_SUFFIXES:
                yield path


def rewrite(root, changes):
    """Replace each old model name with the new one, in pins and in the doc."""
    def new_pin(match):
        return match[1] + match[2] + changes.get(match[3], match[3])

    for path in scan_files(root):
        text = path.read_text()
        updated = PIN.sub(new_pin, text)
        if updated != text:
            path.write_text(updated)
    doc = root / DOC
    if doc.is_file():
        text = doc.read_text()
        updated = re.sub(r"`([^`\n]+)`", lambda m: f"`{changes.get(m[1], m[1])}`", text)
        if updated != text:
            doc.write_text(updated)


def load_names(path, family):
    """Read a `GET /v1/models` answer. An incomplete or useless list is an error, not "up to date"."""
    data = json.loads(Path(path).read_text())
    if data.get("has_more"):
        raise ValueError(f"{path}: the model list has more pages")
    names = [entry["id"] for entry in data.get("data", [])]
    if not any((model := parse(name)) and model.family == family for name in names):
        raise ValueError(f"{path}: the model list has no {family} model")
    return names


def report(pins, available):
    """Return (changes, markdown rows of changed pins, status lines, warnings)."""
    changes, rows, status, warnings = {}, [], [], []
    for (variable, old), files in sorted(pins.items()):
        where = ", ".join(f"{path} ({count}x)" for path, count in files.items())
        model = parse(old)
        if model is None:
            warnings.append(f"{variable}={old}: cannot read a version and tier from this name; check it by hand: {where}")
            continue
        names = available[model.family]
        new = newest(old, names)
        if new != old:
            changes[old] = new
            rows.append(f"| `{variable}` | `{old}` | `{new}` | {where} |")
            status.append(f"UPDATE  {variable}: {old} -> {new}  [{where}]")
        else:
            status.append(f"current {variable}: {old}  [{where}]")
            if old not in names:
                warnings.append(f"{variable}={old}: the gateway does not list this model or a newer one of its tier: {where}")
    return changes, rows, status, warnings


BODY = """\
The gateway lists a newer model for the pins below. The family and the tier stay the same.

| Variable | Old | New | Where |
|----------|-----|-----|-------|
{rows}
{warnings}
**Check before the merge.** A new model can change cost and behaviour. The model list proves only that the
gateway offers the model, not that an agent run works with it. The reviews on this PR still run the old models,
because the pipeline runs from `main`. To try the new ones first, see "Changing the Pipeline Safely" in
`docs/operations/AI_GHA_PIPELINES.md`.

**To take only some of them,** restore the other lines on this branch and merge. The weekly job rebuilds this
branch, so it overwrites such an edit and proposes a rejected model again until the pin changes.

**After the merge,** repositories that call the shared pipeline at a tag keep the old models until the
`agent-pipeline-v1` tag moves. The same section has the commands.

Generated by the `update-ai-models` job of `update-ai-clis.yml`. It never merges.
"""


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    # Each CLI uses its own gateway route, and the two routes list different models.
    parser.add_argument("--claude-list", required=True, help="GET /v1/models answer of the Anthropic route")
    parser.add_argument("--gpt-list", required=True, help="GET /v1/models answer of the OpenAI route")
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parents[2])
    parser.add_argument("--write", action="store_true", help="rewrite the pins")
    parser.add_argument("--body", type=Path, help="write the PR description to this file")
    args = parser.parse_args()

    available = {"claude": load_names(args.claude_list, "claude"), "gpt": load_names(args.gpt_list, "gpt")}
    pins = find_pins(args.root)
    if not pins:
        sys.exit("No model pins found. The pin pattern no longer matches this repository.")
    changes, rows, status, warnings = report(pins, available)
    print("\n".join(status))
    for warning in warnings:
        print(f"::warning title=Model pin::{warning}")
    if args.write:
        rewrite(args.root, changes)
    if args.body:
        notes = "".join(f"\n- Not updated: {warning}" for warning in warnings)
        args.body.write_text(BODY.format(rows="\n".join(rows), warnings=notes + "\n" if notes else ""))


if __name__ == "__main__":
    main()
