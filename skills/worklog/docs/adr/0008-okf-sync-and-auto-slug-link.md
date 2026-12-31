# 0008: OKF sync and body-only auto-slug-link

Status: Accepted
Date: 2026-12-30

## Context

Worklog task files serve two secondary consumers beyond the core CLI: (1) OKF (Open Knowledge Format) source-bundle readers expecting `type`, `worklog_id`, and ISO `timestamp` metadata alongside native worklog frontmatter; and (2) Obsidian backlink/graph views that link notes via `[[wikilink]]` syntax. Naively rewriting frontmatter to add `[[...]]` breaks every bare-slug parser (`_index.py`, `_lint.py`, `children.sh`, `archive.sh`), while naive OKF field syncing risks silent corruption if a task file already has structural merge damage or conflicting timestamps.

## Decision

1. **OKF compatibility sync (`skills/worklog/bin/okf.py`).** Invoked automatically on `checkpoint.sh` (`okf.py sync-task <file> --repo <root> --date <today>`) and available standalone via `okf.py migrate [--apply]` and `okf.py doctor`:
   - Preserves native worklog fields (`kind`, `status`, `last_updated`, `next_action`) while maintaining OKF interoperability fields (`type`, `worklog_id`, `timestamp`).
   - Enforces `type == kind` on task files.
   - Resolves date/timestamp conflicts deterministically: when `timestamp` and `last_updated` disagree, `timestamp` wins (and `_lint.py --okf` validates `last_updated == timestamp[:10]`).
   - Runs `_integrity.problems()` before parsing/writing so damaged files fail loudly instead of throwing opaque YAML errors.
   - Skips generated/local directories (`.cache`, `.agents`, `.claude`, `.cursor`, `.ruff_cache`, `node_modules`) during corpus `migrate`/`doctor` walks.
2. **Idempotent body-only wikilink conversion (`skills/worklog/bin/auto-slug-link.py`).** Invoked during `checkpoint.sh` (`auto-slug-link.py --apply --file="$FILE"`) and available corpus-wide in dry-run or `--apply` mode:
   - Splits frontmatter via `FRONTMATTER_RE` and preserves frontmatter **byte-for-byte** (bare slugs remain bare in YAML).
   - Converts bare known slugs in the Markdown body to `[[<slug>]]`, matching only stems present in `people/*/{active,archive}/*.md`.
   - Round-trip safe: `grep -l '<slug>' people/` matches both bare and `[[<slug>]]` forms, and re-running produces zero changes.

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
