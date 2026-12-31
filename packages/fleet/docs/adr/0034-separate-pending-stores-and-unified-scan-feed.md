# 0034: Separate pending-work stores with unified read-only `pending.Scan` feed

Status: Accepted.

## Context

`fleet` stores three kinds of pending work separately under `<stateDir>`:

1. **Kanban board** (`board.json`, `internal/board`, [ADR-0026](0026-internal-fleet-kanban-board.md)) — tasks, blockers, and dependencies.
2. **Start queue** (`queue/*.json`, `internal/startqueue`, [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) §3) — FIFO admission entries waiting on slot limits.
3. **Merge queue** (`merge-queue/*.json`, `internal/merge`, [ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md)) — worktree landing batches (`queued` / `merging`).

Read-side consumers need one consistent summary without coupling the stores' writers, locks, or lifecycles.

## Decision

1. **Keep stores separate on disk.** Avoids coupling unrelated writers, lock contention, and migration risk while keeping files human-inspectable ([ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)).
2. **Unified read-only `internal/pending.Scan`.** `pending.Scan(stateDir)` returns `Summary` (`BoardReady`, `QueuedStarts`, `QueuedMerges`, `Total`, `Reason`, `Errors`) with no writes or external exec. Absent stores contribute `0` with no error; read/parse/validation failures surface in `Summary.Errors`. Ready board cards require `Column == ready`, no active blocker, and all `DependsOn` cards `done`. Start queue skips dotfiles and subdirectories (e.g., `corrupt/`). Merge queue counts `queued` and `merging`.
3. **Opt-in `IDLE_COORDINATOR_NUDGE`.** Off by default; enabled via `IDLE_COORDINATOR_NUDGE=1` in config or environment (`resolveIdleCoordinatorNudgeConfig` lets nonblank env override config for `IDLE_COORDINATOR_NUDGE` and `IDLE_COORDINATOR_NUDGE_AFTER`). Applied in place by `fleet station reload`; enabling when neither the budget loop nor dedicated nudge ticker is active returns `restart_required`. `hasPendingQueueWork` in `station.go` consumes `pending.Scan(stateDir)` and logs/includes scan errors when pending work is found.

## Non-goals

- Merging the three stores into SQLite or a single JSON file.
- Enabling idle coordinator nudges by default.

## Evidence

- `b8018ef` (`internal/pending/pending.go` read-only feed).
- `02a18df` (opt-in `IdleCoordinatorNudger` in `Serve` loop).
- `aef5022` (config load/reload for `idle_coordinator_nudge*`).
- `fe5fdeb` (`pending.Scan` wired into `hasPendingQueueWork`).
- Related: `f29e171`, `ce1bece`, [ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md), [ADR-0026](0026-internal-fleet-kanban-board.md), [ADR-0031](0031-in-place-station-reload-and-binary-restart-contract.md).
