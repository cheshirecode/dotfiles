#!/usr/bin/env python3
"""Build a JSONL index of every task file under people/*/{active,archive}/.

Called by bin/index.sh. Emits one JSON object per line on stdout:

  {slug, ldap, state, file, kind, status, project, tracker, linear, pr, repos,
   parent_slug, related, supersedes, superseded_by, reopens,
   last_updated, size_bytes, body_refs: {prs, linear, slugs}}

Index is a derivative — never committed. Derived queries (children.sh,
pr.sh, stale.sh) read it to answer cross-reference questions without
rescanning the corpus.

Strict YAML only — frontmatter that fails to parse is treated as an empty
mapping and its record degrades gracefully. bin/lint.sh is the canonical
detector for malformed frontmatter; fix parse errors there.
"""

from __future__ import annotations

import json
import pathlib
import re
from typing import Any

from _frontmatter import (
  ENG_RE,
  FRONTMATTER_RE,
  ensure_list as _ensure_list,
  parse_pr_numbers as _parse_pr_numbers,
  parse_task_file,
)

PR_RE = re.compile(r"(?:^|[^A-Za-z0-9_])#(\d{2,6})\b")
SLUG_MENTION_RE = re.compile(r"\b(?:eng-\d+-)?[a-z][a-z0-9]*(?:-[a-z0-9]+){1,5}\b")


def _normalize_related(value: Any) -> list[dict[str, str]]:
  out: list[dict[str, str]] = []
  for item in _ensure_list(value):
    if isinstance(item, dict) and "slug" in item:
      out.append({"slug": str(item["slug"]), "note": str(item.get("note") or "")})
  return out


def _scan_body_refs(body: str, known_slugs: set[str]) -> dict[str, list[Any]]:
  prs = sorted({int(m) for m in PR_RE.findall(body)})
  linear = sorted(set(ENG_RE.findall(body)))
  slugs = sorted({m for m in SLUG_MENTION_RE.findall(body) if m in known_slugs})
  return {"prs": prs, "linear": linear, "slugs": slugs}


def _collect_tasks(root: pathlib.Path) -> list[tuple[pathlib.Path, str, str, dict[str, Any], str]]:
  """Return (path, ldap, state, frontmatter, body) for every task file."""
  tasks = []
  for ldap_dir in sorted((root / "people").glob("*")):
    if not ldap_dir.is_dir():
      continue
    ldap = ldap_dir.name
    for state in ("active", "archive"):
      state_dir = ldap_dir / state
      if not state_dir.is_dir():
        continue
      for path in sorted(state_dir.glob("*.md")):
        fm, body = parse_task_file(path)
        tasks.append((path, ldap, state, fm, body))
  return tasks


def build_record(
  path: pathlib.Path,
  ldap: str,
  state: str,
  fm: dict[str, Any],
  body: str,
  known_slugs: set[str],
) -> dict[str, Any]:
  slug = str(fm.get("slug") or path.stem)
  return {
    "slug": slug,
    "ldap": ldap,
    "state": state,
    "file": str(path),
    "kind": str(fm.get("kind") or ""),
    "status": str(fm.get("status") or ""),
    "project": str(fm.get("project") or ""),
    # The external ticket id. Distinct from linear:, which predates this
    # vault's Jira use: tasks are filed under tracker: and nothing in the index
    # carried it, so every derived query was blind to the field. Note it is not
    # a unique key — several ids carry two task files with different kind and
    # sometimes different status, so join on slug and treat tracker as an
    # attribute.
    "tracker": str(fm.get("tracker") or ""),
    "linear": str(fm.get("linear") or ""),
    "pr": _parse_pr_numbers(fm.get("pr")),
    "repos": [str(r) for r in _ensure_list(fm.get("repos"))],
    "parent_slug": str(fm.get("parent_slug") or ""),
    "related": _normalize_related(fm.get("related")),
    "supersedes": str(fm.get("supersedes") or ""),
    "superseded_by": str(fm.get("superseded_by") or ""),
    "reopens": str(fm.get("reopens") or ""),
    "last_updated": str(fm.get("last_updated") or ""),
    "size_bytes": path.stat().st_size,
    "body_refs": _scan_body_refs(body, known_slugs),
  }


def main() -> None:
  root = pathlib.Path.cwd()
  raw = _collect_tasks(root)
  known_slugs = {str(fm.get("slug") or path.stem) for path, _, _, fm, _ in raw}
  for path, ldap, state, fm, body in raw:
    record = build_record(path, ldap, state, fm, body, known_slugs)
    print(json.dumps(record, ensure_ascii=False))


if __name__ == "__main__":
  main()
