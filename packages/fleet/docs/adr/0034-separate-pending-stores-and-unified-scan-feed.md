# 0034: Separate pending-work stores with unified read-only `pending.Scan` feed

Status: Accepted.

## Context

`fleet` tracks three distinct kinds of pending work in separate on-disk stores under `<stateDir>`:

1. **Kanban board** (`board.json`, `internal/board`, [ADR-0026](0026-internal-fleet-kanban-board.md)) — long-lived tasks, blockers, and dependency edges.
2. **Start queue** (`queue/*.json`, `internal/startqueue`, [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) §3) — short-lived FIFO admission entries waiting on slot limits.
3. **Merge queue** (`merge-queue/*.json`, `internal/merge`, [ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md)) — worktree landing batches (`queued` / `merging`).

Idle coordinators previously needed each consumer (station nudge loop, future supervision, diagnostics) to inspect these files separately, duplicating read/parse logic and risking missed work or inconsistent state handling.

## Decision

Keep the three stores separate on disk, unify reads through one read-only feed (`internal/pending.Scan`), and gate idle coordinator nudges behind opt-in config with env override (`b8018ef`, `02a18df`, `aef5022`).

### 1. Keep board, startqueue, and merge-queue separate

- **Different schemas, locking, and lifecycles:** `board.json` is a single snapshot with dependency graphs and human-visible history; `queue/*.json` uses per-entry atomic files for FIFO slot admission (`corrupt/` quarantined); `merge-queue/*.json` tracks optimistic batch landing states.
- Merging them into one file or database would couple unrelated writers, increase lock contention, and weaken git/human inspectability ([ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)).

### 2. Unified read-only `internal/pending.Scan` (`b8018ef`)

- `pending.Scan(stateDir)` returns a `Summary` (`BoardReady`, `QueuedStarts`, `QueuedMerges`, `Total`, `Reason`, `Errors`) without mutating any store on disk and without external exec.
- Absent stores contribute `0` with no error; read, parse, or validation failures surface in `Summary.Errors` (never silently collapsed to healthy `0`).
- Board cards count only when `Column == ready`, no active blocker, and all `DependsOn` cards are `done`. Start queue skips dotfiles and subdirectories (e.g., `corrupt/`). Merge queue counts only `queued` and `merging` items.

### 3. Opt-in, overridable `IDLE_COORDINATOR_NUDGE` (`02a18df`, `aef5022`)

- `IdleCoordinatorNudger` is **off by default**. Set `IDLE_COORDINATOR_NUDGE` to `1` in config or the environment to opt in.
- **Precedence (`resolveIdleCoordinatorNudgeConfig`):** a nonblank environment value for `IDLE_COORDINATOR_NUDGE` or `IDLE_COORDINATOR_NUDGE_AFTER` overrides the corresponding config value. `fleet station reload` applies the effective settings in place and returns them as `idle_coordinator_nudge` and `idle_coordinator_nudge_after`.
- At startup, nudges can run on the budget loop when auto-respawn is enabled. With auto-respawn disabled, `Serve` starts a dedicated nudge ticker if nudges are enabled, an hc client is available, and the interval is positive. If reload enables nudges while neither loop is active, it returns `restart_required` with a nudge-specific reason.
- `hasPendingQueueWork` in `station.go` uses `pending.Scan(stateDir)` for ready board cards, queued starts, and queued merges. It logs scan errors and includes them in the reason when it finds pending work.

## Cross-references

- **[ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md) (Accepted):** merge-queue store layout unchanged.
- **[ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) (Accepted):** the start queue supplies one input to the pending-work feed.
- **[ADR-0026](0026-internal-fleet-kanban-board.md) (Accepted):** `board.ReadSnapshotOnly` reused read-only.
- **[ADR-0031](0031-in-place-station-reload-and-binary-restart-contract.md) (Accepted):** config reload surface extended with `idle_coordinator_nudge*`.

## Alternatives and consequences

- **Unified SQLite/single JSON store:** rejected; couples independent writers, adds locking/migration risk, and harms inspectability.
- **Enable coordinator nudge by default:** rejected; opt-in prevents surprising idle-turn wakeups on existing setups while env override supports per-session testing.
- **Consequence:** writers stay simple and isolated; read-side consumers gain one tested, four-state-honest summary via `pending.Scan`.

## Evidence / History

- `b8018ef` — `feat(fleet): add read-only pending-work feed package` (`internal/pending/pending.go`, `pending_test.go`).
- `02a18df` — `feat(fleet/station): wire opt-in IdleCoordinatorNudger into Serve loop`.
- `aef5022` — `feat(station): load and reload idle coordinator nudge from config`.
- `fe5fdeb` — `feat(station): wire pending.Scan into hasPendingQueueWork`.
- Related station commits: `f29e171` (ADR-0018 §6 mechanical coordinator helpers), `ce1bece` (ready board card check in child supervision).
