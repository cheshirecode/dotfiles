# 0010: Advisory claim mutex and project runner freeze

Status: Accepted
Date: 2026-12-30

## Context

Worklog originally built a multi-task project runner (`project.sh`, `_project.py`, `_claim.py`) supporting declaration-order sequencing, `depends_on:` DAG validation, and a git-backed advisory per-task mutex so concurrent agent sessions would not edit the same child task simultaneously. Once `fleet` introduced its dedicated internal kanban board ([Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md)), continuing to expand `project.sh`'s mutex/DAG execution engine created a second, competing task scheduler inside Markdown files.

## Decision

1. **File-based advisory mutex protocol (`_claim.py` + `git-hooks/pre-commit` + `checkpoint.sh`).**
   - A claimed task carries a `claim: {session_id, lock_at, heartbeat_at}` block in YAML frontmatter (written with `FrontmatterDumper` to preserve yamllint-friendly block sequence indentation).
   - **Session identity (`_lib.sh::resolve_session_id()`):** returns `<host>:<id>` from `$CLAUDE_CODE_SESSION_ID` (`claude-code:`), `$CODEX_SESSION_ID` / `$OPENAI_SESSION_ID` (`codex:`), `$CURSOR_SESSION_ID` (`cursor:`), or a per-machine UUID persisted at `${XDG_CONFIG_HOME:-$HOME/.config}/worklog/session-id` (`machine:`). `register_session()` records `{host, pid, started_at}` under `.cache/sessions/<safe-id>.json` so `LOCKED_BY` messages are human-disambiguated.
   - **Pre-commit arbitration (`git-hooks/pre-commit` §8):** for any staged task file where either staged or `HEAD` contains `claim:`, resolves `stale_after` from `parent_slug` project `mutex.stale_after` (default `30m`) and runs `_claim.py arbitrate`. Exits `2` (blocking commit) if `HEAD` holds a non-stale claim owned by a different `session_id`.
   - **Heartbeat & reaping:** `checkpoint.sh` calls `_claim.py tick <file> --session=<sid>` best-effort to refresh `heartbeat_at`; `project.sh reap` clears stale claims whose `heartbeat_at` (or `lock_at`) exceeds `stale_after`.
2. **Freeze of new mutex/DAG/execution features (`18a1c5a`).**
   - `skills/worklog/bin/project.sh` is **frozen** for new mutex, DAG, or execution-orchestration features.
   - For fleet-managed work, `fleet board` owns short-lived execution status, dependencies, ownership, and priority (`skills/worklog/modes/project.md`).
   - All existing tested subcommands (`new`, `add-child`, `next`, `claim`, `release`, `reap`, `verify`, `list`) remain supported for backwards compatibility and standalone non-fleet multi-task coordination.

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
