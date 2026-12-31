# 0003: Retire zero-caller CLIs and lint warnings

Status: Proposed
Date: 2026-12-30

## Context

The read-only caller audit of `skills/worklog/bin/` (`/tmp/worklog-bin-audit.md`, §2a) scanned all tracked files across `skills/worklog/`, `packages/worklog-memory-mcp/`, `packages/fleet/`, `docs/`, `bin/`, and `skills/worklog/tests/` (total footprint: 72 files, 492,509 B, 13,362 lines).

Nine scripts have zero executable/code callers. Separating tested standalone CLIs from untested dead weight isolates **three zero-caller, zero-test CLIs** totaling **15,034 bytes / 449 lines**:

| Script | Bytes | Lines | Tests | Current references | Audit signal |
| --- | ---: | ---: | ---: | --- | --- |
| `sql.sh` | 5,457 | 149 | 0 | `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md`, string in `init-new-data-repo.sh` | Warehouse-specific (`bq` CLI for BigQuery/Spanner); does not belong in generic worklog skill |
| `task-guard.sh` | 3,881 | 150 | 0 | `templates/docs/helpers.md` only | Weakest signal in `bin/`; no callers, no tests, no mode instructions |
| `refactor.sh` | 5,696 | 150 | 0 | `references/protocol.md`, `templates/docs/{cheatsheet,helpers}.md` | Manual CLI with no test coverage or active caller |

The remaining six zero-code-caller scripts are **not** dead weight:

- **Tested standalone CLIs (4):** `verify-refs.sh` (11,301 B), `forge-prs.sh` (7,618 B), `cache-purge.sh` (4,939 B), and `safe-commit-push.sh` (2,371 B) each have dedicated test coverage and active mode/protocol usage.
- **Dev-only runner (1):** `e2e-docker.sh` (1,964 B) is a manual Docker test harness referenced by `templates/Dockerfile.{alpine,debian}` and `templates/docs/helpers.md`.
- **Misnamed prompt-invoked helper (1):** `_stacking_strategy_parser.py` (4,284 B / 140 L, tested in `tests/project/test_phase3.sh`) is the only `_*.{py,sh}` internal helper with zero code callers because `modes/project.md` instructs agents to invoke it directly.

Separately, **8 remaining `_worklog` vault lint warnings** persist in the live vault. Leaving standing warnings in `lint.sh` / `memory_lint` normalizes noisy output and hides newly introduced frontmatter or cross-task regressions.

## Decision

### 1. Disposition of zero-caller, zero-test CLIs *(planned)*

- **Retire `sql.sh` (5,457 B / 149 L):** remove `skills/worklog/bin/sql.sh` from the core worklog skill (warehouse-specific `bq` tooling belongs in a warehouse/data skill or repo, not `skills/worklog/bin/`). Remove its references from `skills/worklog/references/protocol.md`, `skills/worklog/templates/docs/{cheatsheet,helpers}.md`, and the stale string in `skills/worklog/bin/init-new-data-repo.sh`.
- **Retire `task-guard.sh` (3,881 B / 150 L):** remove `skills/worklog/bin/task-guard.sh` and its single reference in `skills/worklog/templates/docs/helpers.md`.
- **Retire or test `refactor.sh` (5,696 B / 150 L):** default to retiring `skills/worklog/bin/refactor.sh` (and its doc listings in `references/protocol.md` and `templates/docs/{cheatsheet,helpers}.md`) unless a live operator workflow claims ownership before execution; if retained, add a dedicated smoke test under `skills/worklog/tests/` in the same commit so zero shipped CLIs remain untested.

### 2. Keep tested standalone CLIs and clarify `_stacking_strategy_parser.py` *(planned)*

- **Keep** `verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`, and `e2e-docker.sh` (label `e2e-docker.sh` explicitly as a dev-only Docker runner in `templates/docs/helpers.md`).
- **Clarify `_stacking_strategy_parser.py`:** document it explicitly as a prompt-invoked helper in `skills/worklog/modes/project.md` and `skills/worklog/templates/docs/cheatsheet.md` (with a header comment noting why it has no code caller despite the leading underscore), so future caller audits do not flag it as orphaned. Defer folding it into a `project.sh` subcommand while `project.sh` remains frozen (`18a1c5a`).

### 3. Clear the 8 remaining `_worklog` lint warnings *(planned)*

- Resolve all 8 standing warnings in the `_worklog` vault by fixing the underlying task files (frontmatter fields, stale metadata, or cross-task references) rather than adding carve-outs or silencing rules in `_lint.py`.
- Treat `lint.sh` / `memory_lint` returning `0 errors, 0 warnings` as the steady-state baseline for subsequent maintenance sweeps (see [ADR-0004](0004-worklog-space-lifecycle-and-ownership.md)).

## Alternatives and consequences

- **Keep all three zero-caller, zero-test CLIs indefinitely:** preserves ~15 KB / 449 lines of unverified shell code that drifts silently when `_lib.sh` or repo conventions evolve.
- **Delete all 9 zero-code-caller scripts:** breaks tested agent/operator workflows (`verify-refs.sh`, `forge-prs.sh`, `cache-purge.sh`, `safe-commit-push.sh`, `_stacking_strategy_parser.py`).
- **Suppress the 8 vault lint warnings in `_lint.py`:** rejected — quieting a check removes coverage and masks real schema drift.
- **Consequences:** trims up to **15,034 B / 449 lines** from `skills/worklog/bin/` (~3% of bin bytes), eliminates every untested user-facing CLI, removes a false-positive audit finding on `_stacking_strategy_parser.py`, and establishes a clean zero-warning lint baseline. If any removed script is ever needed again, git history preserves it verbatim.

## Non-Goals

- Unfreezing or modifying `skills/worklog/bin/project.sh` / `_project.py` (`18a1c5a`).
- Removing or weakening any validation rule in `skills/worklog/bin/_lint.py`.
- Auditing or pruning scripts outside `skills/worklog/bin/`.

## Verification

- `git grep -nE 'sql\.sh|task-guard\.sh|refactor\.sh'` across tracked files returns zero dangling references for every retired script.
- `skills/worklog/tests/` passes in full (including `tests/project/test_phase3.sh` for `_stacking_strategy_parser.py`).
- `bin/leak-guard.sh --tree` exits `0`.
- `lint.sh` (and MCP `memory_lint`) against the `_worklog` vault reports **0 errors, 0 warnings** after the vault-hygiene pass.

## Evidence / History

- `/tmp/worklog-bin-audit.md` (§2a zero-code-caller audit, §4 Rank 5, secondary quick wins).
- `18a1c5a`: froze `project.sh` mutex/DAG features and trimmed dead code.
- `1db1811`: Batch C template shrink and ownership-split clarification.
