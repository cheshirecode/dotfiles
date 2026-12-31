#!/usr/bin/env python3
"""Validate every task file under people/*/{active,archive}/.

Called by bin/lint.sh. Checks:
  - Frontmatter block exists and parses as strict YAML (warn on block-scalar
    drift even if the init-scan fallback handles it — broken YAML breaks
    downstream tooling that doesn't have the fallback).
  - `kind` ∈ documented set.
  - `status` ∈ documented FSM.
  - `project` is lowercase-kebab or literally 'none' (missing is a warning,
    not an error — some exploratory tasks genuinely have no project).
  - `last_updated` matches YYYY-MM-DD.
  - `repos` is a list (or absent).
  - Relations (`parent_slug`, `related[].slug`, `supersedes`, `superseded_by`,
    `reopens`) resolve to real task files under people/*/{active,archive}/.
  - Task Markdown lives only under people/*/{active,archive}/ and slugs are
    globally unique across task-bearing state directories.
  - `related[]` entries have a `note`.
  - State/status consistency: files under archive/ should have
    `status: archived` (warn if not).
  - With `--okf`, task frontmatter also has `type`, `worklog_id`, and
    `timestamp`, with `type == kind` and `last_updated == timestamp[:10]`.

With `--cross-task`, additionally checks active tasks for protocol drift:
  - `status: blocked` requires `next_action` starting "Waiting on" (FSM contract).
  - `status: in-review` >14d with no `Worklog-PR:` trailer in git log for the
    slug (stale review — PR likely landed/abandoned without status flip).
  - body mentions a known slug not declared in
    `parent_slug` / `related[].slug` / `supersedes` / `superseded_by` / `reopens`
    (undeclared cross-task ref — link rot precursor).

Exit codes:
  0 — no violations (warnings allowed).
  1 — one or more errors.
  2 — invocation error.
"""

from __future__ import annotations

import datetime
import json
import os
import pathlib
import re
import subprocess
import sys
from typing import Any

import yaml

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from _integrity import problems as integrity_problems  # noqa: E402

# Directories under people/<ldap>/ that hold content rather than tasks.
NON_TASK_DIRS = {"transcripts", "artifacts", "guards"}

# The vocabulary lives in ../task-schema.json, not here. This file validates
# what is committed; the MCP server at packages/worklog-memory-mcp builds new
# task files. While each kept its own copy they drifted: this list held 19
# kinds and the server offered 8, so 11 kinds valid here could not be written
# through the MCP at all. Read one file from both sides instead.
#
# Kinds stay additive per AGENTS.md § "Kinds are additive (Liskov)": legacy
# values remain valid and shipped files are not force-rewritten.
#
# "ready" sits between draft and in-progress: scope is settled and the task is
# claimable, where draft means scope is still shifting. Added 2026-09-16 after
# 21 committed task files already used it and lint errored on all 21 - the
# practice was ahead of the list, not wrong.
_SCHEMA_PATH = pathlib.Path(
  os.environ.get("WORKLOG_TASK_SCHEMA")
  or pathlib.Path(__file__).resolve().parent.parent / "task-schema.json"
)
try:
  _SCHEMA = json.loads(_SCHEMA_PATH.read_text())
  KINDS = set(_SCHEMA["kinds"])
  STATUSES = set(_SCHEMA["statuses"]["valid"])
except (OSError, ValueError, KeyError) as _err:
  # Absent is not ok. A lint that silently accepted everything, or nothing,
  # would be worse than one that refuses to run: this file gates every commit
  # through the pre-commit hook.
  print(
    f"_lint.py: cannot read the task schema at {_SCHEMA_PATH}: {_err}\n"
    "  Set WORKLOG_TASK_SCHEMA, or restore packages/worklog/task-schema.json.",
    file=sys.stderr,
  )
  raise SystemExit(2)
if not KINDS or not STATUSES:
  print(f"_lint.py: task schema at {_SCHEMA_PATH} has no kinds or no valid statuses", file=sys.stderr)
  raise SystemExit(2)
# Common wrong statuses → the intended FSM state. active/ is a directory,
# not a status, so a fresh task shouldn't have to guess its way past the hook.
STATUS_HINTS = {
  "active": "the active/ directory is a location, not a status; "
            "use 'in-progress' (ongoing) or 'draft' (not started)",
  "complete": "use 'archived' and move the file to archive/",
  "done": "use 'archived' and move the file to archive/",
  "todo": "use 'draft'",
  "proposal": "that's a kind, not a status; use 'draft'",
  "wip": "use 'in-progress'",
}
DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")
ISO_TS_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:Z|[+-]\d{2}:?\d{2})?$")
PROJECT_RE = re.compile(r"^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$")
SLUG_RE = re.compile(r"^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$")

FRONTMATTER_RE = re.compile(r"^---\n(.*?)\n---\n", re.DOTALL)
BODY_SLUG_RE = re.compile(r"(?<![A-Za-z0-9_/-])(?:eng-\d+-)?[a-z][a-z0-9]+(?:-[a-z0-9]+){1,}(?![A-Za-z0-9_/])")
STALE_REVIEW_DAYS = 14


def _collect(root: pathlib.Path) -> list[tuple[pathlib.Path, str]]:
  out = []
  for ldap_dir in sorted((root / "people").glob("*")):
    if not ldap_dir.is_dir():
      continue
    for state in ("active", "archive"):
      for path in sorted((ldap_dir / state).glob("*.md")):
        out.append((path, state))
  return out


_ParsedEntry = tuple[
  str,
  re.Match[str] | None,
  dict[str, Any] | None,
  str | None,
]


def _read_and_parse(
  path: pathlib.Path,
  cache: dict[pathlib.Path, _ParsedEntry],
) -> _ParsedEntry:
  """Read and strictly YAML-parse a task file's frontmatter once per run."""
  cached = cache.get(path)
  if cached is not None:
    return cached
  text = path.read_text()
  m = FRONTMATTER_RE.match(text)
  if not m:
    entry: _ParsedEntry = (text, None, None, None)
    cache[path] = entry
    return entry
  fm, err = _strict_yaml(m.group(1))
  entry = (text, m, fm, err)
  cache[path] = entry
  return entry


def _task_slug(
  path: pathlib.Path,
  parsed_cache: dict[pathlib.Path, _ParsedEntry] | None = None,
) -> str:
  if parsed_cache is not None:
    _text, _match, fm, _err = _read_and_parse(path, parsed_cache)
    if fm and fm.get("slug"):
      return str(fm["slug"])
    return path.stem
  text = path.read_text()
  match = FRONTMATTER_RE.match(text)
  if match:
    try:
      frontmatter = yaml.safe_load(match.group(1)) or {}
    except yaml.YAMLError:
      frontmatter = {}
    if isinstance(frontmatter, dict) and frontmatter.get("slug"):
      return str(frontmatter["slug"])
  return path.stem


def _layout_issues(
  root: pathlib.Path,
  parsed_cache: dict[pathlib.Path, _ParsedEntry] | None = None,
) -> list[dict[str, Any]]:
  people = root / "people"
  issues: list[dict[str, Any]] = []
  task_paths: list[pathlib.Path] = []

  for ldap_dir in sorted(people.glob("*")):
    if not ldap_dir.is_dir():
      continue
    for state_dir in sorted(path for path in ldap_dir.iterdir() if path.is_dir()):
      if state_dir.name in {"active", "archive"}:
        task_paths.extend(sorted(state_dir.glob("*.md")))
        continue
      # Content directories, not task states. `artifacts/` holds monitor
      # templates, scripts and findings logs that task bodies link to.
      if state_dir.name in NON_TASK_DIRS:
        continue
      markdown = sorted(state_dir.rglob("*.md"))
      # An UNKNOWN directory still has its files validated: `archived/` is a
      # typo for `archive/`, and those files really are tasks worth checking.
      # Only the named content dirs above skip parsing, because their files are
      # not tasks at all. Suppressing the message and skipping the parse are
      # separate decisions, and which one applies depends on whether the files
      # are misplaced tasks or not tasks.
      task_paths.extend(markdown)
      if markdown:
        rel = state_dir.relative_to(root)
        issues.append({
          "file": str(rel),
          "state": "layout",
          "errors": [
            f"unknown task state directory '{rel}' contains {len(markdown)} "
            "Markdown task file(s); supported states: active, archive"
          ],
          "warnings": [],
        })

  paths_by_slug: dict[str, list[pathlib.Path]] = {}
  for path in task_paths:
    paths_by_slug.setdefault(_task_slug(path, parsed_cache), []).append(path)
  for slug, paths in sorted(paths_by_slug.items()):
    if len(paths) < 2:
      continue
    rendered = ", ".join(str(path.relative_to(root)) for path in paths)
    issues.append({
      "file": "people",
      "state": "layout",
      "errors": [f"duplicate slug '{slug}' appears in: {rendered}"],
      "warnings": [],
    })

  return issues


def _strict_yaml(raw: str) -> tuple[dict[str, Any] | None, str | None]:
  try:
    fm = yaml.safe_load(raw)
    if not isinstance(fm, dict):
      return None, "frontmatter did not parse as a mapping"
    return fm, None
  except yaml.YAMLError as e:
      return None, f"YAML parse error: {str(e).splitlines()[0]}"


def _date_from_timestamp(value: Any) -> str | None:
  if isinstance(value, datetime.datetime):
    return value.date().isoformat()
  if isinstance(value, datetime.date):
    return value.isoformat()
  if not isinstance(value, str):
    return None
  value = value.strip()
  if DATE_RE.match(value):
    return value
  if not ISO_TS_RE.match(value):
    return None
  return value[:10]


def _scan_git_trailers() -> tuple[set[str], dict[str, str]]:
  """Single git log pass returning (slugs_with_pr, latest_status_trailers).

  `slugs_with_pr`: slugs with at least one Worklog-PR: trailer (explicit
  Worklog-Slug: trailer only).

  `latest_status_trailers`: slug -> most recent Worklog-Status: trailer value.
  Explicit Worklog-Slug: trailer first; else subject prefix matching `<slug>:`.
  Walks newest-first; first hit per slug wins.
  """
  try:
    out = subprocess.check_output(
      ["git", "log", "--all",
       "--format=%s%x1f%(trailers:key=Worklog-Slug,valueonly=true,separator=%x09)%x1f%(trailers:key=Worklog-PR,valueonly=true,separator=%x09)%x1f%(trailers:key=Worklog-Status,valueonly=true,separator=%x09)%x1e"],
      text=True, stderr=subprocess.DEVNULL,
    )
  except (subprocess.CalledProcessError, FileNotFoundError):
    return set(), {}
  pr_hits: set[str] = set()
  out_map: dict[str, str] = {}
  for record in out.split("\x1e"):
    record = record.strip("\n ")
    if not record:
      continue
    parts = record.split("\x1f", 3)
    if len(parts) < 4:
      continue
    subject, slug_trailer, pr_trailer, status_trailer = parts
    trailer_slugs = [s.strip() for s in slug_trailer.split("\t") if s.strip()]
    if pr_trailer.strip():
      pr_hits.update(trailer_slugs)
    status = status_trailer.split("\t")[0].strip() if status_trailer.strip() else ""
    if not status:
      continue
    slugs = set(trailer_slugs)
    if not slugs:
      m = re.match(r"^([a-z][a-z0-9-]+):\s", subject)
      if m:
        slugs.add(m.group(1))
    for s in slugs:
      out_map.setdefault(s, status)
  return pr_hits, out_map


def _missing_related_slugs(fm: dict[str, Any], body: str, slug: str, known_slugs: set[str],
                           declared_repos: set[str] | None = None) -> list[str]:
  """Return body-mention slugs (sorted) not declared in any relation field."""
  declared: set[str] = set()
  for k in ("parent_slug", "supersedes", "superseded_by", "reopens"):
    v = fm.get(k)
    if v:
      declared.add(str(v))
  for item in fm.get("related") or []:
    if isinstance(item, dict) and item.get("slug"):
      declared.add(str(item["slug"]))
  declared.add(slug)
  # Same repo-vs-task resolution as the check in _cross_task_checks. This path
  # WRITES to the file, so a miss here is worse than a spurious warning: it
  # would commit `related: [decision-engine]` describing a repo as a task.
  declared |= declared_repos or set()
  missing = {t for t in BODY_SLUG_RE.findall(_prose_only(body)) if t in known_slugs and t not in declared}
  return sorted(missing)


def _stub_related_block(missing: list[str], indent: str = "  ") -> str:
  """Build a YAML `related:` block (or appendable items) for the given slugs.

  `indent` is the leading whitespace for the `- slug:` line. `note:` is
  indented two spaces deeper. Both indent-0 (`- slug:` at column 0) and
  indent-2 (`  - slug:`) are valid YAML sequence styles for the parent
  mapping — but they MUST NOT MIX within a single block. The caller
  passes the indent observed in the existing block; default is 2 (the
  canonical style for the corpus).
  """
  note_indent = indent + "  "
  return "".join(
    f"{indent}- slug: {s}\n{note_indent}note: \"(auto-added; refine note)\"\n"
    for s in missing
  )


def _prose_only(body: str) -> str:
  """Body with fenced blocks and table rows blanked out.

  The slug scan means "this prose refers to that task". A slug inside a fenced
  block or a table cell is structured content -- a version table, a clone
  command, a pasted log -- and naming a task there is not a relation. Verified
  2026-08-31: `decision-engine` is both a repo and a task slug here, and a venv
  version table plus a fenced clone line each produced a false relation that
  --fix-related then wrote into frontmatter.

  URLs and frontmatter need no handling: BODY_SLUG_RE's lookbehind already
  rejects a preceding `/`, so `<namespace>/decision-engine` never matches, and
  frontmatter is not part of `body`. Both were reported as failing and neither
  reproduced -- do not add exclusions for them.

  Prose that merely names the service ("decision-engine merged 23 MRs") stays
  in. It is indistinguishable from a task reference without reading intent, and
  a warning a human resolves beats a silent miss.
  """
  out = []
  fenced = False
  for line in body.split("\n"):
    stripped = line.lstrip()
    if stripped.startswith("```") or stripped.startswith("~~~"):
      fenced = not fenced
      out.append("")
      continue
    if fenced or stripped.startswith("|"):
      out.append("")
      continue
    out.append(line)
  return "\n".join(out)


def _apply_fix_related(path: pathlib.Path, missing: list[str]) -> bool:
  """Append missing slugs to related: in the file's frontmatter.

  Returns True if the file was modified. Preserves existing frontmatter
  text byte-for-byte; only inserts inside or before the closing `---`.
  Refuses to edit if related: is in inline-list form (rare in this corpus).
  """
  if not missing:
    return False
  text = path.read_text()
  m = FRONTMATTER_RE.match(text)
  if not m:
    return False
  fm_text = m.group(1)
  fm_end = m.end()  # position of char after the closing "---\n"
  body_after = text[fm_end:]

  lines = fm_text.split("\n")
  # Find existing related: block (block-style only). Look for a line that is
  # exactly "related:" at column 0, then siblings keys at column 0 mark the end.
  related_idx: int | None = None
  for i, line in enumerate(lines):
    if re.match(r"^related:\s*$", line):
      related_idx = i
      break
    if re.match(r"^related:\s*\[", line):
      # inline-list form — refuse to edit
      return False

  if related_idx is None:
    # Insert a new `related:` block at the end of the frontmatter
    # (before closing ---). Existing frontmatter ends with the last key
    # at column 0 followed by its value(s); we just append. New blocks
    # use indent-2 (corpus-canonical style).
    stub_items = _stub_related_block(missing, indent="  ")
    new_fm_text = fm_text.rstrip("\n") + "\n" + "related:\n" + stub_items.rstrip("\n")
  else:
    # Detect the existing block's indent style by inspecting the first
    # `- slug:` line under `related:`. Both indent-0 (`- slug:` at col 0)
    # and indent-2 are valid YAML, but they MUST NOT MIX in one block —
    # YAML errors at the indent boundary. Match the detected style on
    # insert. Default to indent-2 if no existing items.
    existing_indent = "  "
    for j in range(related_idx + 1, len(lines)):
      m_item = re.match(r"^(\s*)- slug:", lines[j])
      if m_item:
        existing_indent = m_item.group(1)
        break
      # Hit a column-0 key that's not a sequence item → block is empty
      if lines[j] and not lines[j].startswith((" ", "\t", "-")):
        break

    # Find block-end. A line is INSIDE the block iff it is either:
    #   - a sequence-item line at the detected item indent (`<indent>- ...`)
    #   - a continuation line at strictly deeper indent (note value, etc.)
    #   - a blank line
    # Anything else (a sibling key at the same or shallower indent than
    # `related:`) marks the block end. `related:` itself is at column 0,
    # so sibling keys are also at column 0.
    item_indent_len = len(existing_indent)
    end_idx = len(lines)
    for j in range(related_idx + 1, len(lines)):
      line = lines[j]
      if not line.strip():
        continue
      lead = len(line) - len(line.lstrip(" \t"))
      stripped = line[lead:]
      if lead == item_indent_len and stripped.startswith("- "):
        continue  # sequence item line, inside block
      if lead > item_indent_len:
        continue  # continuation (note value), inside block
      end_idx = j
      break

    stub_items = _stub_related_block(missing, indent=existing_indent)
    insertion = stub_items.rstrip("\n").split("\n")
    new_lines = lines[:end_idx] + insertion + lines[end_idx:]
    new_fm_text = "\n".join(new_lines)

  new_text = "---\n" + new_fm_text + "\n---\n" + body_after
  path.write_text(new_text)
  return True


def _cross_task_checks(
  fm: dict[str, Any],
  body: str,
  state: str,
  slug: str,
  known_slugs: set[str],
  declared_repos: set[str],
  slugs_with_pr: set[str],
  today: datetime.date,
  latest_status_trailers: dict[str, str] | None = None,
  repo_named: list[str] | None = None,
) -> tuple[list[str], list[str]]:
  errors: list[str] = []
  warnings: list[str] = []
  if state != "active":
    return errors, warnings

  status = fm.get("status")
  last_updated_raw = fm.get("last_updated")

  # 2a. trailer-vs-frontmatter divergence. EITHER side can be the stale one and
  # the lint cannot tell which: a hand-written trailer that skipped the
  # frontmatter, or accurate frontmatter over a trailer nobody re-asserted.
  # This warning used to name only the first case and advise aligning
  # frontmatter DOWN to the trailer — which, in the case reported live
  # 2026-08-31, would have degraded a correct 'in-review' to a stale 'draft'.
  # Name both and both remedies; the reader knows which is true and the linter
  # does not. Warning, not error: brief divergence is legitimate.
  if latest_status_trailers and isinstance(status, str):
    trailer_status = latest_status_trailers.get(slug)
    if trailer_status and trailer_status not in STATUSES:
      errors.append(
        f"latest Worklog-Status: trailer '{trailer_status}' for this slug is not in FSM: {sorted(STATUSES)}"
      )
    elif trailer_status and trailer_status != status:
      warnings.append(
        f"frontmatter status '{status}' diverges from latest "
        f"Worklog-Status: trailer '{trailer_status}' for this slug — "
        f"if the trailer is right, `bin/checkpoint.sh {slug} "
        f"--status={trailer_status}`; if the FRONTMATTER is right, re-assert it "
        f"with `bin/checkpoint.sh {slug} --status={status}`"
      )

  # 2. stale in-review: in-review >14d with no Worklog-PR: trailer for slug
  if status == "in-review" and isinstance(last_updated_raw, str) and DATE_RE.match(last_updated_raw):
    try:
      last_dt = datetime.date.fromisoformat(last_updated_raw)
      age_days = (today - last_dt).days
      if age_days >= STALE_REVIEW_DAYS and slug not in slugs_with_pr:
        warnings.append(f"status 'in-review' for {age_days}d with no Worklog-PR: trailer for this slug — flip to in-progress / shipping or attach a PR")
    except ValueError:
      pass

  # 3. body mentions a known slug not in declared relations.
  # Umbrella tasks that resolve children via grep on parent_slug opt out by
  # including the exact phrase "Children are derived, not listed" in the body
  # — heuristic warning would fire on every child reference and add no signal.
  if "Children are derived, not listed" not in body:
    declared: set[str] = set()
    for k in ("parent_slug", "supersedes", "superseded_by", "reopens"):
      v = fm.get(k)
      if v:
        declared.add(str(v))
    for item in fm.get("related") or []:
      if isinstance(item, dict) and item.get("slug"):
        declared.add(str(item["slug"]))
    declared.add(slug)  # self-mentions are fine

    # A slug that also names a repo THIS task works in is the repo, not the
    # task. Measured 2026-08-31: `decision-engine` is both; the test resolved
    # 6 of 8 live prose mentions, and the 2 files that do not list the repo
    # still warn.
    #
    # The feared false negative — a task that both works in the repo and
    # genuinely references the same-named task — cannot arise for that task
    # itself, since self-mentions are excluded above. It stays possible for a
    # third task, so the signal is not dropped: it is counted and surfaced in
    # the summary rather than left in the warning list, where no edit could
    # ever clear it. A permanently unresolvable warning teaches readers to skim
    # the whole class, the resolvable ones included.
    repo_names = declared_repos
    for token in set(BODY_SLUG_RE.findall(_prose_only(body))):
      if token in known_slugs and token not in declared:
        if token in repo_names:
          if repo_named is not None:
            repo_named.append(f"{slug} -> {token}")
          continue
        warnings.append(f"body mentions slug '{token}' not in parent_slug/related/supersedes/reopens — declare the relation or remove the reference")

  return errors, warnings


def _lint_file(
  path: pathlib.Path,
  state: str,
  known_slugs: set[str],
  declared_repos: set[str] | None = None,
  cross_task: bool = False,
  okf: bool = False,
  slugs_with_pr: set[str] | None = None,
  today: datetime.date | None = None,
  latest_status_trailers: dict[str, str] | None = None,
  repo_named: list[str] | None = None,
  parsed_cache: dict[pathlib.Path, _ParsedEntry] | None = None,
) -> tuple[list[str], list[str]]:
  errors: list[str] = []
  warnings: list[str] = []
  if parsed_cache is not None:
    text, m, fm, err = _read_and_parse(path, parsed_cache)
  else:
    text = path.read_text()
    m = FRONTMATTER_RE.match(text)
    fm, err = _strict_yaml(m.group(1)) if m else (None, None)
  # Merge damage first: a conflict marker makes the YAML error below name the
  # parser, not the line, and a duplicate key parses cleanly with one value
  # silently dropped. Either way the file must not pass.
  damage = integrity_problems(text)
  for line_no, what in damage:
    errors.append(f"line {line_no}: {what}")
  if damage:
    return errors, warnings
  if not m:
    errors.append("missing frontmatter block")
    return errors, warnings

  if err:
    errors.append(err)
    return errors, warnings
  assert fm is not None

  slug = fm.get("slug")
  if not slug:
    errors.append("missing frontmatter key: slug")
  elif not SLUG_RE.match(str(slug)):
    errors.append(f"slug '{slug}' does not match grammar ^(eng-\\d+-)?[a-z0-9]+(-[a-z0-9]+)*$")

  kind = fm.get("kind")
  if not kind:
    errors.append("missing frontmatter key: kind")
  elif kind not in KINDS:
    # Active/ tasks must use the current taxonomy; archive/ is frozen history
    # and may carry legacy kinds (task, feature, fix, content, refactor, ...).
    # Mirrors the project: precedent below — archive is silently grandfathered.
    if state == "active":
      errors.append(f"kind '{kind}' not in documented set: {sorted(KINDS)}")
    # No warning for archive entries — legacy kinds are expected there and
    # rewriting frozen history is exactly what archives are meant to prevent.

  status = fm.get("status")
  if not status:
    errors.append("missing frontmatter key: status")
  elif status not in STATUSES:
    hint = STATUS_HINTS.get(status)
    errors.append(
      f"status '{status}' not in FSM: {sorted(STATUSES)}"
      + (f" — {hint}" if hint else "")
    )

  if state == "archive" and status and status != "archived":
    warnings.append(f"file under archive/ has status '{status}' (expected 'archived')")
  if state == "active" and status == "archived":
    errors.append("status 'archived' but file is under active/")

  # An archived task with no summary is the archive's own silent decay: it is
  # the field that makes the record browsable later, and nothing reported its
  # absence, so 60 of 244 archived tasks across this vault accumulated without
  # one. archive.sh now refuses up front, which stops the count growing; this
  # reports the ones already there so the backlog is visible and countable
  # rather than discovered a task at a time.
  #
  # A warning, not an error. The existing files are a real gap but not a
  # defect anyone introduced today, and making it an error would turn every
  # lint run red on history until a 60-file backfill lands — which is how a
  # check gets suppressed instead of satisfied.
  if state == "archive" and status == "archived" and not fm.get("summary"):
    warnings.append(
      "archived task has no summary: — the archive is the long-term record "
      "and a summary cannot be reconstructed later as cheaply as written now"
    )

  # An optional identifier key written as an explicit null is not the same as
  # an absent one. yaml.safe_load turns `tracker: null` into None, so a YAML
  # consumer cannot tell the two apart, but a line-oriented reader sees the key
  # present with the string "null" and counts the task as tracked. Measured
  # 2026-09-18 on this vault: 17 active tasks carried `tracker: null` against 68
  # that omitted the key, so presence-testing overcounted the tracked set by 17.
  # AGENTS.md already says to omit an optional identifier rather than empty it;
  # this enforces what was previously only written down.
  # Warning not error, and active/ only, for the same reasons as project: below
  # — archive/ is frozen history, and a lint that goes red on history is a lint
  # that gets suppressed instead of satisfied.
  if state == "active":
    for _key in ("tracker", "linear"):
      if _key in fm and (fm[_key] is None or not str(fm[_key]).strip()):
        warnings.append(
          f"{_key}: is present but empty — omit the key entirely when not "
          f"applicable; an explicit null reads as present to any consumer that "
          f"checks for the key rather than its value"
        )

  project = fm.get("project")
  if project is None or project == "":
    # Archive/ tasks are frozen history — don't pester about missing project there.
    if state == "active":
      warnings.append("missing project: (use 'none' if intentional)")
  else:
    if not (project == "none" or PROJECT_RE.match(str(project))):
      errors.append(f"project '{project}' is not lowercase-kebab or 'none'")

  last_updated = fm.get("last_updated")
  if not last_updated:
    errors.append("missing frontmatter key: last_updated")
  elif not DATE_RE.match(str(last_updated)):
    errors.append(f"last_updated '{last_updated}' is not YYYY-MM-DD")

  if okf:
    okf_type = fm.get("type")
    if not okf_type:
      errors.append("missing OKF frontmatter key: type")
    elif kind and str(okf_type) != str(kind):
      errors.append(f"OKF type '{okf_type}' must match kind '{kind}' for task files")

    worklog_id = fm.get("worklog_id")
    if not worklog_id:
      errors.append("missing OKF frontmatter key: worklog_id")
    elif "/" not in str(worklog_id):
      errors.append(f"worklog_id '{worklog_id}' must be namespaced")

    timestamp = fm.get("timestamp")
    timestamp_date = _date_from_timestamp(timestamp)
    if not timestamp:
      errors.append("missing OKF frontmatter key: timestamp")
    elif not timestamp_date:
      errors.append(f"timestamp '{timestamp}' is not OKF ISO timestamp format")
    elif last_updated and DATE_RE.match(str(last_updated)) and str(last_updated) != timestamp_date:
      errors.append(f"last_updated '{last_updated}' disagrees with timestamp date '{timestamp_date}'")

  next_action = fm.get("next_action")
  if not next_action:
    errors.append("missing frontmatter key: next_action")
  elif isinstance(next_action, str) and "\n" in next_action:
    errors.append("next_action must be a single-line string; move detail to the `## Next` body section")

  repos = fm.get("repos", [])
  if repos is not None and not isinstance(repos, list):
    errors.append(f"repos must be a list, got {type(repos).__name__}")

  for rel_key in ("parent_slug", "supersedes", "superseded_by", "reopens"):
    target = fm.get(rel_key)
    if target and str(target) not in known_slugs:
      errors.append(f"{rel_key}: '{target}' does not resolve to a known task file")

  related = fm.get("related", [])
  if related is not None and not isinstance(related, list):
    errors.append(f"related must be a list, got {type(related).__name__}")
  else:
    for i, item in enumerate(related or []):
      if not isinstance(item, dict):
        errors.append(f"related[{i}] must be a mapping")
        continue
      if "slug" not in item:
        errors.append(f"related[{i}] missing 'slug'")
      elif str(item["slug"]) not in known_slugs:
        errors.append(f"related[{i}].slug '{item['slug']}' does not resolve")
      if not item.get("note"):
        errors.append(f"related[{i}] missing 'note' (required to prevent link rot)")
      elif "auto-added" in str(item.get("note", "")) and "refine note" in str(item.get("note", "")):
        warnings.append(f"related[{i}].note is the auto-generated placeholder — replace with a one-line *why* (relation purpose, not a body-mention rephrase)")

  # Hard ban: off-repo file:// and Cursor canvas paths in external_refs — not greppable
  # via search.sh and fail cold resume. Prefer an in-repo kind:runbook (*-integration-map).
  ext_refs = fm.get("external_refs", []) or []
  if isinstance(ext_refs, list):
    for i, ref in enumerate(ext_refs):
      blob = ""
      platform = ""
      if isinstance(ref, dict):
        platform = str(ref.get("platform") or "").lower()
        blob = " ".join(str(v) for v in ref.values())
      else:
        blob = str(ref)
      lower = blob.lower()
      if "file://" in lower:
        errors.append(
          f"external_refs[{i}]: file:// URLs are forbidden — copy durable content into an "
          "in-repo task/runbook (e.g. *-integration-map) instead of off-repo paths"
        )
      if platform in {"cursor-canvas", "cursor_canvas"} or "/canvases/" in lower or "cursor-canvas" in lower:
        errors.append(
          f"external_refs[{i}]: Cursor canvas refs are forbidden — migrate to an in-repo "
          "kind:runbook and link via related[] / [[slug]]"
        )

  # Advisory: notion.so URL in external_refs: but no notion: field — init --full won't match it.
  if state == "active" and not fm.get("notion"):
    if isinstance(ext_refs, list):
      if any("notion.so" in str(r) for r in ext_refs):
        warnings.append("external_refs: contains a notion.so URL but notion: field is absent — add 'notion: <page-id>' so init --full can match this task")

  # blocked -> next_action must start "Waiting on" (FSM contract, AGENTS.md
  # § Status lifecycle). This is a SINGLE-FILE invariant — it reads only this
  # file's own frontmatter — but it lived in _cross_task_checks, so it fired
  # only under --cross-task. checkpoint.sh runs `lint.sh --file=...` WITHOUT
  # that flag, so the tool that accepted a bad blocked transition also linted
  # the file and reported nothing. Reported live 2026-08-31 by a session whose
  # broken file passed a bare lint.sh cleanly.
  if state == "active" and fm.get("status") == "blocked":
    na = fm.get("next_action") or ""
    if isinstance(na, str) and not na.lstrip().lower().startswith("waiting on"):
      errors.append("status 'blocked' but next_action does not start with 'Waiting on' (FSM contract, AGENTS.md § Status lifecycle)")

  body = text[m.end():]
  if state == "active":
    # A `kind: project` file is a program, not a task. It carries ## Goal,
    # ## Objective and ## Tasks — strictly more orientation than ## Context —
    # so demanding ## Context of it applied a task rule to a non-task, and
    # `project.sh new` produced a file that warned the moment it was written.
    # Reported live 2026-08-31: 3 of one clone's 8 remaining warnings were
    # generator output. A generator that fails its own linter teaches people to
    # ignore the linter, so this is not exempted quietly — the project sections
    # are checked instead, and a hand-written program missing ## Tasks is still
    # caught.
    if fm.get("kind") == "project":
      # Orientation may live in EITHER place. `project.sh new` writes it twice —
      # frontmatter `goal:`/`objective:`/`tasks:` and matching body sections —
      # but a hand-maintained program legitimately keeps only the frontmatter
      # (machine-readable) and organises its body as Context / Findings / Scope
      # / Work items / Verification. Demanding the body sections flagged three
      # of those on a well-formed file: the first version of this check swapped
      # one false-positive class for another, caught by running it on the live
      # corpus rather than by re-reading it.
      for key, section in (("goal", "## Goal"), ("objective", "## Objective"),
                           ("tasks", "## Tasks")):
        if not fm.get(key) and f"\n{section}" not in f"\n{body}":
          warnings.append(
            f"program (kind: project) has neither a '{key}:' field nor a "
            f"{section} section — a program needs its goal, objective and tasks "
            f"recorded in one place or the other")
    elif "\n## Context" not in f"\n{body}":
      warnings.append("missing ## Context section")
    if "\n## Next" not in f"\n{body}":
      warnings.append("missing ## Next section")
  elif state == "archive" and status == "archived":
    if not re.search(r"^Archived \d{4}-\d{2}-\d{2}:", body, re.MULTILINE):
      warnings.append("archived task missing 'Archived YYYY-MM-DD:' marker")

  if cross_task and slug and isinstance(slug, str):
    ct_errors, ct_warnings = _cross_task_checks(
      fm, body, state, slug, known_slugs,
      declared_repos or set(),
      slugs_with_pr or set(),
      today or datetime.date.today(),
      latest_status_trailers=latest_status_trailers,
      repo_named=repo_named,
    )
    errors.extend(ct_errors)
    warnings.extend(ct_warnings)

  return errors, warnings


def main() -> None:
  fmt = "md"
  single_file: str | None = None
  cross_task = False
  okf = False
  fix_related = False
  for arg in sys.argv[1:]:
    if arg in ("--format=md", "--format=markdown"):
      fmt = "md"
    elif arg == "--format=json":
      fmt = "json"
    elif arg.startswith("--file="):
      single_file = arg[len("--file="):]
    elif arg == "--cross-task":
      cross_task = True
    elif arg == "--okf":
      okf = True
    elif arg == "--fix-related":
      # --fix-related implies --cross-task (the missing-related lint runs
      # only in cross-task mode). It auto-stubs missing slug references
      # into each file's `related:` block with a placeholder note.
      cross_task = True
      fix_related = True
    elif arg in ("-h", "--help"):
      print(__doc__)
      sys.exit(0)
    else:
      print(f"lint: unknown arg: {arg}", file=sys.stderr)
      sys.exit(2)

  root = pathlib.Path.cwd()
  # Always collect all files — known_slugs must span the whole corpus for
  # relation resolution — then narrow the lint loop if --file was passed.
  all_files = _collect(root)
  if single_file:
    target = pathlib.Path(single_file)
    if not target.is_absolute():
      target = (root / target).resolve()
    try:
      target_rel = target.relative_to(root)
    except ValueError:
      print(f"lint: --file must be inside {root}", file=sys.stderr)
      sys.exit(2)
    files = [(p, s) for p, s in all_files if p.resolve() == target]
    if not files:
      print(f"lint: --file {target_rel} is not a tracked task file", file=sys.stderr)
      sys.exit(2)
  else:
    files = all_files
  parsed_cache: dict[pathlib.Path, _ParsedEntry] = {}
  layout_report = [] if single_file else _layout_issues(root, parsed_cache)
  known_slugs: set[str] = set()
  # Every repo name declared anywhere in the corpus. Keyed corpus-wide, not
  # per-file, because a task that names a repo it ruled OUT will never declare
  # that repo — "decision-engine carries no CA underwriting deny rules" is a
  # recorded negative result, and its repos: is [example-repo, monorepo] permanently.
  # Per-file, those mentions stayed unresolvable warnings. Measured 2026-08-31:
  # across 297 tasks and 17 declared repos, exactly ONE name is both a slug and
  # a repo, so the union changes behaviour for that name and no other.
  declared_repos: set[str] = set()
  for path, _ in all_files:
    _text, m, fm, _err = _read_and_parse(path, parsed_cache)
    if not m:
      known_slugs.add(path.stem)
      continue
    if fm is not None:
      for r in fm.get("repos") or []:
        declared_repos.add(str(r))
    if fm is not None and fm.get("slug"):
      known_slugs.add(str(fm["slug"]))
    else:
      known_slugs.add(path.stem)

  if cross_task:
    slugs_with_pr, latest_status_trailers = _scan_git_trailers()
  else:
    slugs_with_pr, latest_status_trailers = set(), {}
  # Body mentions resolved as repo names rather than task references. Counted,
  # not warned — see _cross_task_checks. Reported so the resolution is never
  # silent: a wrong resolution is visible as a number that will not go down.
  repo_named: list[str] = []
  today = datetime.date.today()

  fixed_files: list[tuple[str, list[str]]] = []
  if fix_related:
    for path, state in files:
      if state != "active":
        continue
      text, m, fm, _err = _read_and_parse(path, parsed_cache)
      if not m or fm is None:
        continue
      slug = fm.get("slug") or path.stem
      body = text[m.end():]
      missing = _missing_related_slugs(fm, body, str(slug), known_slugs, declared_repos)
      if missing and _apply_fix_related(path, missing):
        parsed_cache.pop(path, None)
        fixed_files.append((str(path.relative_to(root)), missing))

  report: list[dict[str, Any]] = list(layout_report)
  total_errors = sum(len(issue["errors"]) for issue in layout_report)
  total_warnings = 0
  for path, state in files:
    errors, warnings = _lint_file(
      path, state, known_slugs,
      declared_repos=declared_repos,
      cross_task=cross_task,
      okf=okf,
      slugs_with_pr=slugs_with_pr,
      today=today,
      latest_status_trailers=latest_status_trailers,
      repo_named=repo_named,
      parsed_cache=parsed_cache,
    )
    total_errors += len(errors)
    total_warnings += len(warnings)
    if errors or warnings:
      report.append({
        "file": str(path.relative_to(root)),
        "state": state,
        "errors": errors,
        "warnings": warnings,
      })

  if fmt == "json":
    print(json.dumps({
      "total_files": len(files),
      "files_with_issues": len(report),
      "total_errors": total_errors,
      "total_warnings": total_warnings,
      "issues": report,
    }, indent=2))
  else:
    if fixed_files:
      # Report the placeholders created, not only the files touched. Each one
      # trades a "body mentions slug" warning for a "note is the placeholder"
      # warning 1:1, so the total does not fall — and a caller reading
      # "N file(s) modified" plus exit 0 reasonably concludes the work is done.
      # It is not: the relation is now asserted with "refine note" as its stated
      # purpose, and related: is load-bearing for context.sh and the graph.
      # (Live 2026-08-31: 65 warnings before, 65 after.)
      stubs = sum(len(slugs) for _f, slugs in fixed_files)
      print(f"--fix-related applied: {len(fixed_files)} file(s) modified, "
            f"{stubs} note(s) still need a real why "
            f"(the warning count will not drop until they do)")
      for f, slugs in fixed_files:
        print(f"  {f}")
        for s in slugs:
          print(f"    + related: {s}  (auto-added; refine note)")
      print()
    print(f"Scanned {len(files)} task files — {total_errors} errors, {total_warnings} warnings")
    if repo_named:
      # Not a warning: nothing to fix, and no edit could ever clear it.
      # Printed so a wrong resolution stays discoverable rather than silent.
      print(f"  ({len(repo_named)} body mention(s) read as a repo name "
            f"declared in this corpus, not a task reference: "
            f"{', '.join(sorted(repo_named))})")
    print()
    for item in report:
      print(f"{item['file']}  [{item['state']}]")
      for e in item["errors"]:
        print(f"  ERROR   {e}")
      for w in item["warnings"]:
        print(f"  warn    {w}")
      print()

  sys.exit(1 if total_errors else 0)


if __name__ == "__main__":
  main()
