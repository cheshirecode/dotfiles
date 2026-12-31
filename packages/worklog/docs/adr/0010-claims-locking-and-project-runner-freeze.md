# 0010: Advisory claim mutex and project runner freeze

Status: Accepted
Date: 2026-12-30

## Context

Worklog originally built a multi-task project runner (`project.sh`, `_project.py`, `_claim.py`) supporting declaration-order sequencing, `depends_on:` DAG validation, and a git-backed advisory per-task mutex so concurrent agent sessions would not edit the same child task simultaneously. Once `fleet` introduced its dedicated internal kanban board ([Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md)), continuing to expand `project.sh`'s mutex/DAG execution engine created a second, competing task scheduler inside Markdown files.

## Decision

```mermaid
sequenceDiagram
  participant S1 as Session A
  participant S2 as Session B
  participant Hook as git-hooks/pre-commit (_claim.py)
  S1->>S1: project.sh claim (write claim: {session_id, lock_at, heartbeat_at})
  S1->>S1: checkpoint.sh (_claim.py tick refreshes heartbeat_at)
  S2->>Hook: commit conflicting edit while claim fresh (<stale_after)
  Hook-->>S2: exit 2 (LOCKED_BY Session A)
  Note over S1,S2: project.sh mutex/DAG features FROZEN (18a1c5a); fleet board owns live execution
```

1. **File-based advisory mutex (`_claim.py` + `pre-commit` + `checkpoint.sh`).**
   - Claimed tasks hold `claim: {session_id, lock_at, heartbeat_at}` (dumped with `FrontmatterDumper` for yamllint compliance).
   - **Session ID (`_lib.sh::resolve_session_id()`):** `<host>:<id>` from `$CLAUDE_CODE_SESSION_ID`, `$CODEX_SESSION_ID`/`$OPENAI_SESSION_ID`, `$CURSOR_SESSION_ID`, or `${XDG_CONFIG_HOME:-$HOME/.config}/worklog/session-id` (`machine:<uuid>`). Registered in `.cache/sessions/<safe-id>.json` for `LOCKED_BY` disambiguation.
   - **Arbitration & lifecycle:** `pre-commit` §8 runs `_claim.py arbitrate` against `HEAD` using project `mutex.stale_after` (default `30m`), exiting `2` on live conflict. `checkpoint.sh` refreshes via `_claim.py tick`; `project.sh reap` clears stale claims.
2. **Freeze of new mutex/DAG/execution features (`18a1c5a`).** `project.sh` is **frozen** for new execution/mutex/DAG features; `fleet board` owns short-lived execution status, dependencies, ownership, and priority ([Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md)). Existing tested commands (`new`, `add-child`, `next`, `claim`, `release`, `reap`, `verify`, `list`) stay supported for backwards compatibility.

## Edge Cases & Failure Modes

- **Same session ID across different hosts:** Because the arbitration key is the full `<host>:<id>` string, identical raw IDs from different harnesses (e.g., `codex:123` vs `claude-code:123`) are treated as distinct holders.
- **Opaque machine-UUID claims:** When no harness session env var is set, `machine:<uuid>` is opaque on its own; `_claim.py read` enriches output with `{host, started_at, pid}` from `.cache/sessions/<safe-id>.json` when present.
- **Missing or malformed `heartbeat_at`:** `_claim.py::_is_stale()` treats missing or unparseable timestamps as stale (`return True`) so a corrupted claim block cannot permanently deadlock a task.
- **Pre-commit O(2N) fork cost on claimed batches:** `git-hooks/pre-commit` currently invokes `_claim.py project-stale-after` and `_claim.py arbitrate` inside the per-file loop (~77 ms per staged claimed file); batching this is tracked in [ADR-0018](0018-batch-pre-commit-and-checkpoint-subprocesses.md).
- **Prompt-invoked `_stacking_strategy_parser.py`:** Used by `modes/project.md` (tested in `tests/project/test_phase3.sh`) rather than called from `project.sh`; its naming/disposition is tracked in [ADR-0020](0020-retire-zero-caller-clis-and-lint-warnings.md).

## Alternatives and consequences

- **Delete `project.sh` and `_claim.py` immediately:** Rejected — breaks existing standalone multi-task workflows and tests (`tests/project/`).
- **Keep adding scheduler/DAG features to `project.sh`:** Rejected — duplicates `fleet board` and pushes ephemeral execution state into durable git history.
- **Consequence:** Existing project-mode commands stay stable and tested while new orchestration investment goes exclusively to `fleet board`.

## Evidence / History

- Commit `18a1c5a`: `chore(worklog): freeze project.sh mutex/DAG features and trim dead code`.
- `skills/worklog/bin/{project.sh,_project.py,_claim.py,_lib.sh,git-hooks/pre-commit}`, `skills/worklog/modes/project.md`.
- Tests: `skills/worklog/tests/project/`, `skills/worklog/tests/hooks/`.
