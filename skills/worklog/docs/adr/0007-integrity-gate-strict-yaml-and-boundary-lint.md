# 0007: Integrity gate, strict YAML, and boundary lint

Status: Accepted
Date: 2026-12-30

## Context

Markdown task files in `_worklog` are edited by both humans and multiple LLM harnesses. Standard `yaml.safe_load` silently overwrites duplicate top-level keys, naive conflict scanners misidentify Markdown setext-heading underlines (`=======`), split personal/work clones risk cross-domain term leaks, and pre-commit secret scanning must stay synchronized with export scrubbing. A layered, deterministic validation stack is needed where blocking checks run fast on staged files and heavier corpus checks run out-of-band.

## Decision

```mermaid
flowchart LR
  Tool["Tool Call"] --> GD["guard-dispatch.py (PreToolUse, fail-closed)"]
  Stage["git commit"] --> ID["pre-commit-identity"]
  ID --> Int["_integrity.py (markers + dup keys)"]
  Int --> Lint["_lint.py (strict YAML, blocking)"]
  Lint --> Scan["pre-commit-scan.sh (9 secret prefixes)"]
  Scan --> Post["post-commit (1h TTL --cross-task, advisory)"]
  Post --> Aud["audit.sh (6 sections) + _boundary_lint.py"]
```

1. **Pre-YAML structural gate (`_integrity.py`).** Scans before YAML parsing for conflict markers (`=======`/`|||||||` reported **only** inside open `<<<<<<<`…`>>>>>>>`, sparing Markdown setext underlines) and duplicate top-level frontmatter keys. Called by `checkpoint.sh`, `_merge_damage()`, `okf.py`, and `_lint.py`.
2. **Strict YAML & cross-task validator (`_lint.py` / `lint.sh`).** Blocking in `pre-commit` on staged task files (single-pass parse in `3386c14`): checks `_strict_yaml`, `task-schema.json`, `YYYY-MM-DD`, `repos`, relation targets, `related[].note`, global slug uniqueness, and `active/` vs `archive/` parity. `--cross-task` (hourly `post-commit` advisory via `.cache/cross-task.stamp`) flags `blocked` without `Waiting on`, `in-review` >14d without `Worklog-PR:`, and undeclared body slug mentions (`--fix-related`).
3. **Cross-domain boundary profile (`_boundary_lint.py`).** Evaluates `<repo>/.worklog-boundary.json` (`worklog.boundary.v1`: `include`, `exclude`, `deny`, `{path, pattern}` `allow`); exits `1` on violations or reports `configured: false` (exit `0`) when unconfigured.
4. **Typed-prefix secret scanner (`pre-commit-scan.sh`).** Scans only newly added `+` lines (`git diff --cached -U0 -- ':!tests/**'`) for 9 secret token prefixes (parity-checked against `export-setup.sh` by `pre-commit` D5). Advisory by default (`WORKLOG_STRICT_SCAN=1` blocks; `WORKLOG_NO_SCAN=1` bypasses).
5. **Namespace-local PreToolUse guards (`guard-dispatch.py`).** Loads `people/<ns>/guards/*.py` (`WORKLOG_GUARDS_PATH`, skipping `_*.py`/`test_*.py`). First deny wins; load/runtime exceptions **deny** (fail-closed).
6. **Composite read-only audit (`audit.sh`).** Reports 6 sections (`stale`, `blocked`, `in-review`, `drift`, `boundary`, `surface`) and always exits `0`.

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
