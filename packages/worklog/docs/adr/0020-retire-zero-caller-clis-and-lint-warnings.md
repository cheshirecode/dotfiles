# 0020: Retire zero-caller CLIs and lint warnings

Status: Accepted
Date: 2026-12-30

## Context

An audit of `skills/worklog/bin/` identified two untested zero-caller scripts (`sql.sh`, `task-guard.sh`, 9,401 B / 299 lines), seven intentionally retained standalone/prompt-invoked scripts, and 8 standing lint warnings in the live `_worklog` vault.

## Decision

1. **Retire untested zero-caller CLIs.** `sql.sh` (superseding [ADR-0016](0016-sql-libraries-and-pii-safety.md)) and `task-guard.sh` are removed, along with references in `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, `init-new-data-repo.sh`, and `cmd/worklog/main{,_test}.go`.
2. **Retain tested standalone CLIs.** `refactor.sh` (+ `_refactor.py`), `verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`, and dev-only `e2e-docker.sh` stay.
3. **Document prompt-invoked helper.** `_stacking_strategy_parser.py` is kept and documented as prompt-invoked in its header and `templates/docs/cheatsheet.md`.

## Open gaps / non-goals

- Clearing the 8 standing `_worklog` vault lint warnings by fixing vault task files (never silencing `_lint.py`) remains a separate operational follow-up for [ADR-0021](0021-worklog-space-lifecycle-and-maintenance-cadence.md).
- Unfreezing `project.sh` / `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)) and weakening `_lint.py` rules are non-goals.

## Evidence

- `38c3ec4` (retired `sql.sh` and `task-guard.sh`, scrubbed references, documented `_stacking_strategy_parser.py`).
- `18a1c5a`, `1db1811`.
- Related: [ADR-0010](0010-claims-locking-and-project-runner-freeze.md), [ADR-0016](0016-sql-libraries-and-pii-safety.md).
