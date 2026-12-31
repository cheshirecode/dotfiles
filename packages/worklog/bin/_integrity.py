#!/usr/bin/env python3
"""Structural damage a merge can leave in a task file, found before YAML sees it.

Two shapes, both observed on one task file on 2026-12-12:

  - conflict markers. An autostash pop that conflicted left
    `<<<<<<< Updated upstream` / `>>>>>>> Stashed changes` around next_action;
    the next checkpoint crashed in okf.py on a yaml ScannerError, and nothing
    named the line.
  - a duplicate top-level frontmatter key. A clean merge of two sessions'
    edits left two `next_action:` lines; yaml.safe_load keeps the last one and
    says nothing, so one session's value vanished silently.

A bare `=======` line is also a Markdown setext-heading underline, so it is
reported only between an opening and a closing marker, never on its own.

Usage (exit 1 and one `path:line: problem` per finding when damaged):
  _integrity.py FILE [FILE ...]
"""

from __future__ import annotations

import re
import sys

_OPEN = re.compile(r"^<{7}(?: |$)")
_BASE = re.compile(r"^\|{7}(?: |$)")
_SEP = re.compile(r"^={7}$")
_CLOSE = re.compile(r"^>{7}(?: |$)")
_TOP_KEY = re.compile(r"^([A-Za-z_][A-Za-z0-9_-]*)\s*:")


def problems(text: str) -> list[tuple[int, str]]:
  """Return (1-based line, description) for each marker or duplicate key."""
  found: list[tuple[int, str]] = []
  lines = text.split("\n")

  inside = False
  for n, line in enumerate(lines, 1):
    if _OPEN.match(line):
      inside = True
      found.append((n, f"conflict marker: {line.strip()}"))
    elif _CLOSE.match(line):
      inside = False
      found.append((n, f"conflict marker: {line.strip()}"))
    elif inside and (_SEP.match(line) or _BASE.match(line)):
      found.append((n, f"conflict marker: {line.strip()}"))

  if lines and lines[0] == "---":
    seen: dict[str, int] = {}
    for n, line in enumerate(lines[1:], 2):
      if line == "---":
        break
      m = _TOP_KEY.match(line)
      if not m:
        continue
      key = m.group(1)
      if key in seen:
        found.append((n, f"duplicate frontmatter key '{key}' (first at line {seen[key]})"))
      else:
        seen[key] = n

  found.sort()
  return found


def main(argv: list[str]) -> int:
  if not argv:
    print("usage: _integrity.py FILE [FILE ...]", file=sys.stderr)
    return 2
  bad = 0
  for path in argv:
    try:
      with open(path, encoding="utf-8", errors="replace") as fh:
        text = fh.read()
    except OSError as exc:
      print(f"{path}: unreadable: {exc}", file=sys.stderr)
      bad = 1
      continue
    for n, what in problems(text):
      print(f"{path}:{n}: {what}", file=sys.stderr)
      bad = 1
  return bad


if __name__ == "__main__":
  sys.exit(main(sys.argv[1:]))
