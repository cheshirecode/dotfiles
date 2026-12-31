# 0008: OKF sync and body-only auto-slug-link

Status: Accepted
Date: 2026-12-30

## Context

Worklog task files serve two secondary consumers beyond the core CLI: (1) OKF (Open Knowledge Format) source-bundle readers expecting `type`, `worklog_id`, and ISO `timestamp` metadata alongside native worklog frontmatter; and (2) Obsidian backlink/graph views that link notes via `[[wikilink]]` syntax. Naively rewriting frontmatter to add `[[...]]` breaks every bare-slug parser (`_index.py`, `_lint.py`, `children.sh`, `archive.sh`), while naive OKF field syncing risks silent corruption if a task file already has structural merge damage or conflicting timestamps.

## Decision

```mermaid
flowchart LR
  File["Task .md"] --> OKF["okf.py sync-task (_integrity check -> type==kind, timestamp wins)"]
  OKF --> Split{"auto-slug-link.py split"}
  Split -- "YAML frontmatter" --> Keep["Byte-for-byte unchanged (bare slugs)"]
  Split -- "Markdown body" --> Link["Skip fences / inline code / URLs -> wrap known slugs as [[slug]]"]
```

1. **OKF compatibility sync (`skills/worklog/bin/okf.py`).** Called by `checkpoint.sh` (`sync-task`) and standalone (`migrate [--apply]`, `doctor`):
   - Preserves native fields (`kind`, `status`, `last_updated`, `next_action`) while syncing `type` (`== kind`), `worklog_id`, and `timestamp` (`timestamp` wins over `last_updated`; `_lint.py --okf` checks `last_updated == timestamp[:10]`).
   - Runs `_integrity.problems()` pre-check before parsing and skips `.cache`, `.agents`, `.claude`, `.cursor`, `.ruff_cache`, `node_modules` during corpus walks.
2. **Idempotent body-only wikilink conversion (`skills/worklog/bin/auto-slug-link.py`).** Called by `checkpoint.sh` (`--apply --file="$FILE"`):
   - Preserves YAML frontmatter **byte-for-byte** (bare slugs stay bare).
   - Wraps bare known slugs (`people/*/{active,archive}/*.md` stems) in the body as `[[<slug>]]`, skipping code fences, inline code spans, URLs/paths, and existing `[[...]]`. Round-trip safe for `grep -l '<slug>' people/`.

## Edge Cases & Failure Modes

- **Code blocks, inline code, and URLs in `auto-slug-link.py`:** `convert_body()` tracks fenced code blocks (`^``` `) line-by-line and splits lines on inline `` `...` `` spans so commands, paths, and code snippets are never mangled into `[[wikilinks]]`. Negative lookarounds (`(?<!\[\[)(?<![A-Za-z0-9_/-])...(?![A-Za-z0-9_/])(?!\]\])`) prevent double-wrapping or matching slug substrings inside URLs/paths.
- **Files without frontmatter:** `auto-slug-link.py::process_file()` returns `0` (no-op) when `FRONTMATTER_RE` does not match, avoiding accidental edits to non-task Markdown.
- **Namespace inference in `okf.py`:** `_repo_namespace()` checks `WORKLOG_NAMESPACE` env first, then path heuristics (`Documents/oss/_worklog` → `oss`, `Documents/projects/_worklog` → `projects`, `<parent>/_worklog` → `<parent>`). Setting `WORKLOG_NAMESPACE` explicitly avoids ambiguity on non-standard checkout paths.
- **Deprecation tension with `task-schema.json`:** `task-schema.json` marks `worklog_id`, `timestamp`, and `type` in `deprecated_frontmatter` ("Deprecated on write, read-compatible") for new native authors while `okf.py sync-task` still synchronizes them when invoked by `checkpoint.sh`; `_lint.py` accepts both forms and only enforces OKF presence under `--okf`.

## Alternatives and consequences

- **Wrap frontmatter slugs in `[[...]]` for Obsidian:** Rejected — breaks `_index.py`, `_lint.py`, `children.sh`, and `archive.sh`, all of which require bare slugs.
- **Drop OKF fields completely:** Rejected — breaks downstream OKF corpus consumers without an explicit migration cutover.
- **Consequence:** Obsidian graph links stay current automatically on every checkpoint without breaking CLI parsers, and OKF metadata stays consistent with `kind`/`last_updated`.

## Evidence / History

- `skills/worklog/bin/okf.py`, `skills/worklog/bin/auto-slug-link.py`, `skills/worklog/bin/checkpoint.sh`, `skills/worklog/bin/_lint.py`.
- `skills/worklog/references/protocol.md` (§ Task format).
- Tests: `skills/worklog/tests/okf/`, `skills/worklog/tests/frontmatter/`.
