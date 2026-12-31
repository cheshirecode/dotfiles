# 0020: Retire zero-caller CLIs and lint warnings

Status: Accepted
Date: 2026-12-30

## Context

The caller audit in `/tmp/worklog-bin-audit.md` (§2a) scanned all 72 files (492,509 B / 13,362 L) in `skills/worklog/bin/`. Nine scripts originally had zero executable/code callers; three of those also had zero test coverage at the time of the audit. `refactor.sh` has since been rewritten as a thin wrapper around `_refactor.py` (42 L / 1,190 B + 252 L / 10,513 B) with test coverage in `tests/refactor/test_refactor.sh` (200 L / 7,029 B), leaving two untested zero-caller CLIs totaling **9,401 B / 299 lines**:

| Script | Bytes | Lines | Tests | Current references | Signal |
| --- | ---: | ---: | ---: | --- | --- |
| `sql.sh` | 5,481 | 149 | 0 | `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, string in `init-new-data-repo.sh` | Warehouse-specific (`bq` CLI); does not belong in generic worklog skill |
| `task-guard.sh` | 3,920 | 150 | 0 | `templates/docs/helpers.md` only | Weakest signal; zero callers, zero tests, zero mode refs |

The other seven zero-code-caller scripts are intentionally kept: five tested standalone CLIs (`refactor.sh` + `_refactor.py`, `verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`), dev-only `e2e-docker.sh`, and `_stacking_strategy_parser.py` (4,284 B / 140 L, tested in `tests/project/test_phase3.sh`, invoked by prompt instructions in `modes/project.md`).

Separately, **8 standing lint warnings** remain in the live `_worklog` vault, adding persistent noise to `lint.sh` and MCP `memory_lint`.

## Decision

```mermaid
flowchart LR
  Zero["9 zero-code-caller scripts"] --> R["Retire 2 untested (9,401 B / 299 L): sql.sh, task-guard.sh"]
  Zero --> K["Keep 6 tested/dev: refactor.sh (+ _refactor.py), verify-refs.sh, forge-prs.sh, cache-purge.sh, safe-commit-push.sh, e2e-docker.sh"]
  Zero --> D["Document 1 prompt-invoked: _stacking_strategy_parser.py"]
  Warn["8 standing _worklog lint warnings"] --> Fix["Fix vault task files (never silence _lint.py) -> 0 err, 0 warn"]
```

1. **Retire zero-caller, zero-test CLIs *(implemented `38c3ec4`)*.** Removed `sql.sh` (superseding [ADR-0016](0016-sql-libraries-and-pii-safety.md)) and `task-guard.sh`, scrubbing all references in `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, `init-new-data-repo.sh`, and `cmd/worklog/main{,_test}.go`. `refactor.sh` was retained after adding `_refactor.py` and `tests/refactor/test_refactor.sh`.
2. **Keep tested standalone CLIs & clarify `_stacking_strategy_parser.py` *(implemented `38c3ec4`)*.** Keep the 5 tested CLIs (`refactor.sh`, `verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`) + dev-only `e2e-docker.sh`; documented `_stacking_strategy_parser.py` explicitly as prompt-invoked in its header and `templates/docs/cheatsheet.md`.
3. **Clear the 8 standing `_worklog` lint warnings *(separate vault follow-up)*.** Repair the underlying vault task files rather than adding carve-outs in `_lint.py`, establishing a clean `0 errors, 0 warnings` baseline for [ADR-0021](0021-worklog-space-lifecycle-and-maintenance-cadence.md).

## Edge Cases & Failure Modes

- **Dangling doc/template references after deletion:** Deleting `sql.sh` or `task-guard.sh` without updating `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, and `init-new-data-repo.sh` leaves broken command hints and triggers drift checks (`pre-commit` D3/D8).
- **Silencing `_lint.py` rules to clear the 8 warnings:** Violates the repo invariant that quieting a check removes coverage; every warning must be resolved in vault data, not filtered in `_lint.py`.
- **Breaking `_stacking_strategy_parser.py` by renaming/deleting:** Although it has zero code callers, `tests/project/test_phase3.sh` and `modes/project.md` rely on its exact filename while `project.sh` is frozen ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)).

## Alternatives and consequences

- **Keep both untested CLIs indefinitely:** Retains ~9.4 KB / 299 L of unverified shell code that drifts silently.
- **Delete all 9 zero-code-caller scripts:** Breaks tested standalone workflows (`refactor.sh`, `verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`).
- **Consequence:** Trims 9,401 B / 299 lines of untested shell code, eliminates every untested user-facing CLI, and yields a clean zero-warning lint baseline. Git history preserves retired scripts if ever needed.

## Non-Goals

- Unfreezing `project.sh` / `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)).
- Weakening any `_lint.py` rule.

## Verification

- `git grep -nE 'sql\.sh|task-guard\.sh'` returns zero dangling references for retired scripts.
- `skills/worklog/tests/` passes in full (including `tests/project/test_phase3.sh`).
- `bin/leak-guard.sh --tree` exits `0`.
- `lint.sh` / `memory_lint` against `_worklog` reports `0 errors, 0 warnings`.

## Evidence / History

- `38c3ec4` (2026-12-31): retired `sql.sh` and `task-guard.sh`, scrubbed doc/template/Go references, and documented `_stacking_strategy_parser.py` as prompt-invoked. Vault-side cleanup of the 8 standing `_worklog` lint warnings remains a separate operational follow-up.
- `/tmp/worklog-bin-audit.md` (§2a, §4 Rank 5, secondary quick wins).
- `18a1c5a`, `1db1811`; relates to [ADR-0010](0010-claims-locking-and-project-runner-freeze.md), [ADR-0016](0016-sql-libraries-and-pii-safety.md).
