# 0020: Retire zero-caller CLIs and lint warnings

Status: Proposed
Date: 2026-12-30

## Context

The caller audit in `/tmp/worklog-bin-audit.md` (§2a) scanned all 72 files (492,509 B / 13,362 L) in `skills/worklog/bin/`. Nine scripts have zero executable/code callers; three of those also have **zero test coverage**, totaling **15,034 B / 449 lines**:

| Script | Bytes | Lines | Tests | Current references | Signal |
| --- | ---: | ---: | ---: | --- | --- |
| `sql.sh` | 5,457 | 149 | 0 | `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, string in `init-new-data-repo.sh` | Warehouse-specific (`bq` CLI); does not belong in generic worklog skill |
| `task-guard.sh` | 3,881 | 150 | 0 | `templates/docs/helpers.md` only | Weakest signal; zero callers, zero tests, zero mode refs |
| `refactor.sh` | 5,696 | 150 | 0 | `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md` | Manual CLI with no test coverage |

The other six zero-code-caller scripts are intentionally kept: four tested standalone CLIs (`verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`), dev-only `e2e-docker.sh`, and `_stacking_strategy_parser.py` (4,284 B / 140 L, tested in `tests/project/test_phase3.sh`, invoked by prompt instructions in `modes/project.md`).

Separately, **8 standing lint warnings** remain in the live `_worklog` vault, adding persistent noise to `lint.sh` and MCP `memory_lint`.

## Decision

1. **Retire zero-caller, zero-test CLIs *(planned)*.**
   - **Retire `sql.sh`:** remove `skills/worklog/bin/sql.sh` from the core skill (moving warehouse `bq` tooling out of generic worklog) and clean up references in `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, and `init-new-data-repo.sh` (superseding [ADR-0016](0016-sql-libraries-and-pii-safety.md) once executed).
   - **Retire `task-guard.sh`:** remove `skills/worklog/bin/task-guard.sh` and its listing in `templates/docs/helpers.md`.
   - **Retire or test `refactor.sh`:** default to retiring `skills/worklog/bin/refactor.sh` and its doc references unless an operator claims active ownership before execution; if retained, add a dedicated smoke test under `skills/worklog/tests/` in the same commit.
2. **Keep tested standalone CLIs and clarify `_stacking_strategy_parser.py` *(planned)*.** Retain `verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`, and `e2e-docker.sh` (marking `e2e-docker.sh` dev-only in `helpers.md`). Document `_stacking_strategy_parser.py` explicitly as a prompt-invoked helper in its header, `modes/project.md`, and `templates/docs/cheatsheet.md` so future caller audits do not misclassify it as dead code.
3. **Clear the 8 remaining `_worklog` vault lint warnings *(planned)*.** Fix the underlying vault task files (frontmatter/relations/metadata) rather than suppressing rules in `_lint.py`, establishing a `0 errors, 0 warnings` baseline for [ADR-0021](0021-worklog-space-lifecycle-and-maintenance-cadence.md).

## Edge Cases & Failure Modes

- **Dangling doc/template references after deletion:** Deleting `sql.sh`, `task-guard.sh`, or `refactor.sh` without updating `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, and `init-new-data-repo.sh` leaves broken command hints and triggers drift checks (`pre-commit` D3/D8).
- **Silencing `_lint.py` rules to clear the 8 warnings:** Violates the repo invariant that quieting a check removes coverage; every warning must be resolved in vault data, not filtered in `_lint.py`.
- **Breaking `_stacking_strategy_parser.py` by renaming/deleting:** Although it has zero code callers, `tests/project/test_phase3.sh` and `modes/project.md` rely on its exact filename while `project.sh` is frozen ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)).

## Alternatives and consequences

- **Keep all three untested CLIs indefinitely:** Retains ~15 KB / 449 L of unverified shell code that drifts silently.
- **Delete all 9 zero-code-caller scripts:** Breaks tested standalone workflows (`verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`).
- **Consequence:** Trims up to 15,034 B / 449 lines (~3% of `bin/`), eliminates every untested user-facing CLI, and yields a clean zero-warning lint baseline. Git history preserves retired scripts if ever needed.

## Non-Goals

- Unfreezing `project.sh` / `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)).
- Weakening any `_lint.py` rule.

## Verification

- `git grep -nE 'sql\.sh|task-guard\.sh|refactor\.sh'` returns zero dangling references for retired scripts.
- `skills/worklog/tests/` passes in full (including `tests/project/test_phase3.sh`).
- `bin/leak-guard.sh --tree` exits `0`.
- `lint.sh` / `memory_lint` against `_worklog` reports `0 errors, 0 warnings`.

## Evidence / History

- `/tmp/worklog-bin-audit.md` (§2a, §4 Rank 5, secondary quick wins).
- `18a1c5a`, `1db1811`; relates to [ADR-0010](0010-claims-locking-and-project-runner-freeze.md), [ADR-0016](0016-sql-libraries-and-pii-safety.md).
