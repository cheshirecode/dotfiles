# 0007: Integrity gate, strict YAML, and boundary lint

Status: Accepted
Date: 2026-12-30

## Context

Markdown task files in `_worklog` are edited by both humans and multiple LLM harnesses. Standard `yaml.safe_load` silently overwrites duplicate top-level keys, naive conflict scanners misidentify Markdown setext-heading underlines (`=======`), split personal/work clones risk cross-domain term leaks, and pre-commit secret scanning must stay synchronized with export scrubbing. A layered, deterministic validation stack is needed where blocking checks run fast on staged files and heavier corpus checks run out-of-band.

## Decision

1. **Pre-YAML structural integrity gate (`skills/worklog/bin/_integrity.py`).** Scans files *before* YAML parsing for two corruption shapes observed on 2026-12-12:
   - Git conflict markers (`<<<<<<<`, `|||||||`, `=======`, `>>>>>>>`), reporting `=======` and `|||||||` **only** while inside an open `<<<<<<<`…`>>>>>>>` block so Markdown setext underlines are never false positives.
   - Duplicate top-level frontmatter keys between opening and closing `---` delimiters, reporting both the duplicate line and the first occurrence line.
   Called by `checkpoint.sh`, `_lib.sh::_merge_damage()`, `okf.py`, and `_lint.py`.
2. **Strict YAML & cross-task validator (`skills/worklog/bin/_lint.py` / `lint.sh`).**
   - Default (blocking in `pre-commit` on staged task files; exit `1` on errors, `0` on warnings): validates strict YAML mapping (`_strict_yaml`), `task-schema.json` vocabulary, `YYYY-MM-DD` `last_updated`, `repos` list shape, relation target existence, `related[].note` presence, global slug uniqueness, `active/` vs `archive/` status consistency, and `--okf` fields when requested. Single-pass frontmatter parse landed in `3386c14`.
   - `--cross-task` (advisory; runs hourly via `git-hooks/post-commit` `.cache/cross-task.stamp` TTL=3600s): checks `status: blocked` `Waiting on` prefix, `status: in-review` >14d with no `Worklog-PR:` trailer, and undeclared body slug mentions (`--fix-related` auto-stubs `related[]`).
3. **Cross-domain boundary profile (`_boundary_lint.py` / `boundary-lint.sh`).** Reads `<repo>/.worklog-boundary.json` (`schema: "worklog.boundary.v1"`) defining `include` (default `people/*/{active,archive}/*.md`, `projects/*.md`), `exclude`, `deny` regexes with notes, and targeted `{path, pattern}` `allow` carve-outs. Exits `1` on violations; reports `configured: false` (exit `0`) when no deny patterns exist.
4. **Typed-prefix secret scanner (`pre-commit-scan.sh`).** Scans only newly added lines (`+` lines from `git diff --cached -U0 -- ':!tests/**'`) for 9 typed secret prefixes (OpenAI, GitHub PAT/fine-grained, Slack, GCP, AWS, GitLab, Atlassian, Datadog), intentionally skipping general PII so collaborator/PR author references remain valid. Advisory by default (`WORKLOG_STRICT_SCAN=1` blocks; `WORKLOG_NO_SCAN=1` bypasses). Pre-commit advisory D5 checks regex parity with `export-setup.sh::scrub()`.
5. **Namespace-local PreToolUse guard dispatcher (`guard-dispatch.py`).** The skill ships the dispatcher, not the rules. When `people/<ns>/guards/*.py` exists, `install-hooks.sh --write` registers one Claude `PreToolUse` hook with `WORKLOG_GUARDS_PATH`. Each module exports `check(event) -> str | None` and optional `TOOLS`. Skips `_*.py` and `test_*.py`; first deny wins; any load or runtime exception **denies** with the error (fail-closed — a broken guard never reads as a pass).
6. **Composite read-only health audit (`audit.sh`).** Composes 6 read-only sections (`stale` >=14d, `blocked` >=7d, `in-review` >=14d, `drift` via `lint.sh --cross-task`, `boundary` via `boundary-lint.sh`, `surface` via `codex-surface-check.sh`); always exits `0` (report, not gate).

## Edge Cases & Failure Modes

- **Silent lint skip in `post-commit`:** Previously `2>/dev/null` + `except Exception: pass` made crashed lint look identical to a clean repo. `post-commit` now captures stderr to a tempfile and prints `cross-task lint SKIPPED — <detail>` while still exiting `0`, and labels counts as `repo-wide, not only this commit`.
- **Setext headings vs conflict markers:** A standalone `=======` under a Markdown heading is ignored by `_integrity.py` unless an unclosed `<<<<<<<` marker precedes it.
- **Unreadable or invalid UTF-8 files:** `_boundary_lint.py` fails loudly (`SystemExit`) rather than skipping undecodable files; `_integrity.py` opens with `errors="replace"` and exits `1` on `OSError`.
- **Tool-absence resilience in `pre-commit`:** Optional linters (`ruff`, `shellcheck`, `yamllint`) print a skip note when uninstalled rather than failing commits on minimal hosts, while core `lint.sh`, `pre-commit-identity`, and `pre-commit-scan.sh` always run.

## Alternatives and consequences

- **Rely on `yaml.safe_load` alone:** Rejected — silently loses duplicate frontmatter keys and emits opaque `ScannerError`s on merge markers.
- **Hardcode org-specific deny lists in `dotfiles`:** Rejected — leaks private org names into a public repo; per-clone `.worklog-boundary.json` keeps rules local.
- **Consequence:** Fast staged-file gates prevent bad commits while `audit.sh` and hourly `post-commit` surface slower corpus drift.

## Evidence / History

- `skills/worklog/bin/_integrity.py`, `_lint.py`, `_boundary_lint.py`, `boundary-lint.sh`, `pre-commit-scan.sh`, `guard-dispatch.py`, `audit.sh`, `git-hooks/{pre-commit,post-commit}`.
- Commit `3386c14` (`933f882`) single-pass `_lint.py`; tests: `skills/worklog/tests/{lint,boundary,audit,hooks,hygiene}/`.
