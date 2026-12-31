"""Shared frontmatter parsing and task metadata helpers for worklog scripts.

No top-level ``import yaml``: provably flat YAML headers are parsed with pure
stdlib (~19.8 ms cold start), while nested, block, or ambiguous YAML falls back
lazily to ``yaml.safe_load`` (ADR-0019).
"""

from __future__ import annotations

import pathlib
import re
import sys
from typing import Any, Callable

ENG_RE = re.compile(r"\bENG-\d+\b")
FRONTMATTER_RE = re.compile(r"^---\r?\n(.*?)\r?\n---(?:\r?\n|$)(.*)", re.DOTALL)

_FALLBACK = object()
_SAFE_KEY_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_-]*$")
_SAFE_INT_RE = re.compile(r"^-?(?:0|[1-9][0-9]*)$")
_SAFE_PLAIN_STR_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9._/@+ -]*$")
_SAFE_DQUOTE_RE = re.compile(r'^"[^"\\]*"$')
_SAFE_SQUOTE_RE = re.compile(r"^'[^']*'$")
_YAML_RESERVED = frozenset({
  "y",
  "yes",
  "n",
  "no",
  "true",
  "false",
  "on",
  "off",
  "null",
  "none",
  "inf",
  "infinity",
  "nan",
})
_LINE_SEP_RE = re.compile(r"[\t\x0b\x0c\x1c\x1d\x1e\x85\u2028\u2029]")


def _parse_flat_scalar(raw_val: str) -> Any:
  """Parse one scalar if it is provably equivalent to ``yaml.safe_load``."""
  if raw_val == "":
    return None
  if raw_val == "true":
    return True
  if raw_val == "false":
    return False
  if raw_val == "null" or raw_val == "~":
    return None
  if _SAFE_INT_RE.match(raw_val):
    return int(raw_val)
  if _SAFE_DQUOTE_RE.match(raw_val) or _SAFE_SQUOTE_RE.match(raw_val):
    return raw_val[1:-1]
  if _SAFE_PLAIN_STR_RE.match(raw_val) and raw_val.lower() not in _YAML_RESERVED:
    return raw_val
  return _FALLBACK


def _parse_flat_flow_list(raw_val: str) -> Any:
  """Parse a flat ``[...]`` flow list of safe scalars without quotes."""
  inner = raw_val[1:-1]
  if any(ch in inner for ch in ("[", "]", "{", "}", '"', "'", "\\", ":", "#")):
    return _FALLBACK
  stripped = inner.strip()
  if not stripped:
    return []
  items: list[Any] = []
  for part in stripped.split(","):
    token = part.strip()
    if not token:
      return _FALLBACK
    value = _parse_flat_scalar(token)
    if value is _FALLBACK:
      return _FALLBACK
    items.append(value)
  return items


def _parse_flat_frontmatter(raw: str) -> Any:
  """Return a dict for provably flat headers, or ``_FALLBACK`` for PyYAML."""
  if _LINE_SEP_RE.search(raw):
    return _FALLBACK

  result: dict[str, Any] = {}
  for raw_line in raw.split("\n"):
    line = raw_line[:-1] if raw_line.endswith("\r") else raw_line
    if not line.strip():
      continue
    if line.startswith("#"):
      continue
    if line[0].isspace():
      return _FALLBACK
    if ":" not in line:
      return _FALLBACK

    key, rest = line.split(":", 1)
    if not _SAFE_KEY_RE.match(key):
      return _FALLBACK
    if key in result:
      return _FALLBACK

    if rest == "":
      result[key] = None
      continue
    if not rest.startswith(" "):
      return _FALLBACK

    raw_val = rest.strip()
    if raw_val == "":
      result[key] = None
    elif raw_val.startswith("[") and raw_val.endswith("]"):
      value = _parse_flat_flow_list(raw_val)
      if value is _FALLBACK:
        return _FALLBACK
      result[key] = value
    else:
      value = _parse_flat_scalar(raw_val)
      if value is _FALLBACK:
        return _FALLBACK
      result[key] = value

  return result


def _load_yaml(raw: str) -> dict[str, Any]:
  import yaml

  parsed = yaml.safe_load(raw) or {}
  if not isinstance(parsed, dict):
    return {}
  return parsed


def split_frontmatter(text: str) -> tuple[str | None, str]:
  """Return ``(raw_frontmatter, body)``, or ``(None, text)`` if absent."""
  match = FRONTMATTER_RE.match(text)
  if not match:
    return None, text
  return match.group(1), match.group(2)


def parse_frontmatter(raw: str, *, strict: bool = True) -> dict[str, Any]:
  """Parse raw YAML frontmatter text into a dict.

  Uses a conservative stdlib fast path for provably flat headers; falls back
  to lazy ``import yaml; yaml.safe_load`` on nested, block, or ambiguous YAML.

  Strict by default: malformed YAML raises ``yaml.YAMLError``. Pass
  ``strict=False`` to return ``{}`` instead.
  """
  fast = _parse_flat_frontmatter(raw)
  if fast is not _FALLBACK:
    return fast
  import yaml

  try:
    return _load_yaml(raw)
  except yaml.YAMLError:
    if strict:
      raise
    return {}


def parse_task_text(
  text: str,
  *,
  strict: bool = False,
  on_error: Callable[[str], dict[str, Any]] | None = None,
) -> tuple[dict[str, Any], str]:
  """Split and parse a markdown task document already in memory."""
  raw, body = split_frontmatter(text)
  if raw is None:
    return {}, text
  if strict:
    return parse_frontmatter(raw, strict=True), body
  try:
    return parse_frontmatter(raw, strict=True), body
  except Exception as exc:
    yaml_mod = sys.modules.get("yaml")
    if yaml_mod is not None and isinstance(exc, yaml_mod.YAMLError):
      return (on_error(raw) if on_error is not None else {}), body
    raise


def parse_task_file(
  path: str | pathlib.Path,
  *,
  strict: bool = False,
  on_error: Callable[[str], dict[str, Any]] | None = None,
) -> tuple[dict[str, Any], str]:
  """Read and parse a markdown task file from disk."""
  return parse_task_text(pathlib.Path(path).read_text(), strict=strict, on_error=on_error)


def ensure_list(value: Any) -> list[Any]:
  """Normalize None, scalar, or list metadata into a list."""
  if value is None:
    return []
  if isinstance(value, list):
    return value
  return [value]


def parse_pr_numbers(value: Any) -> list[int]:
  """Extract sorted unique integer PR numbers from frontmatter ``pr`` values."""
  nums: set[int] = set()
  for item in ensure_list(value):
    if isinstance(item, int) and not isinstance(item, bool):
      nums.add(item)
      continue
    for match in re.findall(r"\d+", str(item)):
      nums.add(int(match))
  return sorted(nums)


__all__ = [
  "ENG_RE",
  "FRONTMATTER_RE",
  "ensure_list",
  "parse_frontmatter",
  "parse_pr_numbers",
  "parse_task_file",
  "parse_task_text",
  "split_frontmatter",
]
