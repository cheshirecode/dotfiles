# 0026: Internal fleet kanban board

Status: Accepted.

## Context

**Disposition: EXTEND [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted)** (`adr-overlap --query` returned `NEW` at score `1.88`; `--draft` returned `EXTEND` ADR-0007, score `13.11`, revisiting Deferred `0039`/`0060`/`0061`).

[ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) deferred the board-design planning records `0039` (`work-board`), `0060` (`task-prerequisites`), and `0061` (`mail-task-link`) from the maintainer's private `worklog-memory` vault (see the ADR-0007 disposition table) on the grounds that `worklog-memory` owns durable tasks. That boundary stays right for narrative, decisions, checkpoints, and evidence—but `worklog-memory` is a markdown/MCP store tuned for human-readable records, not sub-millisecond coordination across 10–30 live agent sessions.

Without a fast internal execution board, coordinators hit three concrete gaps:

1. **No under-1-ms ready queue.** Checking priorities, dependencies, and blockers across concurrent lanes forces repeated file scans or MCP round-trips, pushing polling work into LLM turns against [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md).
2. **Unstructured cross-cutting execution metadata.** Fields needed purely for runtime dispatch (`owner_lineage`, `depends_on`, `blockers`, bang-for-buck impact, `P0`–`P2` priority) do not belong in `herdr-core` terminal labels ([ADR-0001](0001-herdr-core-transport-and-stateless-labels.md)) and clutter durable worklog entries when updated on every column transition.
3. **Missing backing store for planned supervisor and dashboard features.** [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) sections 6–7 (capacity notices, auto-start, and `fleet work move`) and [ADR-0020](0020-event-driven-dashboard-and-control-hardening.md) section 6 (read-only board view) both assume a canonical, lock-safe board record.

## Decision

Introduce a low-latency (target under `1 ms` for reads and local snapshot mutations) internal kanban board inside `fleet`, revisiting the Deferred [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) records `0039` (`work-board`), `0060` (`task-prerequisites`), and `0061` (`mail-task-link`) while preserving `worklog-memory` as the single source of truth for durable narrative.

### 1. Swimlanes and columns

Every card belongs to one swimlane and one column:

- **Swimlanes:** `station-core`, `updates-dx`, `guards-hygiene`, `routing-cost`, `board-planning`, `dashboard`
- **Columns:** `backlog`, `ready`, `in_progress`, `review`, `blocked`, `done`

A card's column transition is validated mechanically (unknown swimlane or column exits `2`). A card with unresolved `depends_on` references may sit in `backlog` or `blocked`, and `fleet board next` skips any card whose dependencies are not in `done`.

### 2. Storage: append-only NDJSON log + atomic snapshot

Follow [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md) XDG state paths and [ADR-0006](0006-go-implementation-and-package-boundary.md) (pure Go, zero CGo, zero external dependencies):

- **Event log:** `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/board.jsonl` — append-only NDJSON recording every card creation, field update, column move, and close event (`event_id`, `ts`, `op`, `card_id`, `actor_lineage`, `payload`, `schema_version`).
- **Materialized snapshot:** `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/board.json` — current board state rebuilt deterministically from the log and persisted via `flock`-protected atomic write (write sibling temp file in the same directory, flush, atomic rename onto `board.json`).
- **Read path:** `ls` and `next` read `board.json` directly with zero lock contention and no replay cost, achieving under-1-ms latency for typical active boards (tens to hundreds of cards).
- **Write path:** `add` and `move` acquire an exclusive cross-process `flock` on a sibling lockfile, append the NDJSON event to `board.jsonl`, update the materialized state, and atomically rename `board.json`.
- **Snapshot recovery:** if `board.json` is absent or fails schema/JSON validation, `fleet` rebuilds it deterministically from `board.jsonl` under the lock.
- **Storage bounds:** retention and periodic compaction of closed `done` events align with [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md) so neither file grows unbounded.
- **Optional future upgrade path:** if sustained card volume exceeds roughly `1,000` active cards or multi-writer contention outgrows `flock` + atomic snapshot replacement, the internal store interface allows swapping in pure-Go SQLite in WAL mode (`modernc.org/sqlite`, still zero CGo) without changing CLI or wire contracts.

### 3. Clear boundary with `worklog-memory`

| Concern | Owner | Reason |
| --- | --- | --- |
| Durable narrative, decisions, checkpoints, evidence | `worklog-memory` | Human-readable, cross-session durable record |
| Execution state (`priority`, `impact`, `column`, `swimlane`, `owner_lineage`, `depends_on`, `blockers`) | `fleet board` | High-churn, under-1-ms dispatch state |
| Cross-links | `adr_ref`, `worklog_slug` fields on card | Cards reference durable docs; never duplicate prose or transcripts |

**Card fields:**

| Field | Type | Meaning |
| --- | --- | --- |
| `id` | string | Stable short card identifier (e.g., `b-0042`) |
| `title` | string | Concise one-line execution title |
| `swimlane` | enum | One of the six swimlanes above |
| `column` | enum | One of the six columns above |
| `priority` | enum | `P0`, `P1`, or `P2` |
| `impact` | int (1..5) | Bang-for-buck impact score (`1`–`5`) for `next` ordering |
| `owner_lineage` | string (optional) | Active `fleet.lineage` owning the card |
| `adr_ref` | string (optional) | Related ADR reference (e.g., `ADR-0026`) |
| `worklog_slug` | string (optional) | Corresponding `worklog-memory` entry slug |
| `depends_on` | string[] | Card IDs that must reach `done` before `next` selects this card |
| `blockers` | string[] | Explicit blocker notes or external references |
| `created_at` | RFC3339 | Timestamp when the card was created |
| `updated_at` | RFC3339 | Timestamp of last event applied |

### 4. Integration with existing ADRs

- **[ADR-0001](0001-herdr-core-transport-and-stateless-labels.md) (Accepted):** live terminal identity stays in atomic `hc` labels (`fleet.lineage`, `fleet.lane`, `fleet.scope`). Board state lives strictly in XDG state—never stuffed into `hc` labels.
- **[ADR-0006](0006-go-implementation-and-package-boundary.md) (Accepted):** pure-Go package under `packages/fleet/internal/board/`, zero CGo, zero external dependencies.
- **[ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted):** revisits Deferred source designs `0039` (`work-board`), `0060` (`task-prerequisites` via `depends_on`), and `0061` (`mail-task-link` via card ID / `owner_lineage` correlation).
- **[ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) (Accepted) & [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (Accepted):** keeps execution state outside LLM conversation memory and bridge notes so replacement sessions query `fleet board next` deterministically while `worklog-memory` retains durable records.
- **[ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) sections 6–7 (Proposed):** capacity notices and auto-start read ready cards (respecting `depends_on` and `priority`); `fleet work move` updates `owner_lineage` under the board lock alongside claim and mailbox transfer.
- **[ADR-0020](0020-event-driven-dashboard-and-control-hardening.md) section 6 (Proposed):** dashboard snapshots read `board.json` read-only via `board.ReadSnapshotOnly` (`ce8f33e`) and emit board updates inside SSE snapshots; the dashboard does not mutate cards directly.
- **Orchestrator hook allowlist:** `board` is permitted in `fleetOrchestratorAllowed` (`packages/fleet/internal/hooks/hooks.go`, `f442c27`).

### 5. CLI contract

```text
fleet board add|move|update|ls|next|compact|seed-hint [--swimlane NAME] [--json]
```

| Subcommand | Purpose | Key flags |
| --- | --- | --- |
| `add` | Append a new card (default column `backlog`) | `--title`, `--swimlane`, `--priority P0\|P1\|P2`, `--impact`, `--adr`, `--worklog`, `--depends-on`, `--json` |
| `move` | Move a card to a target column and/or update owner/blockers | `<id> <column>`, `--owner`, `--blocker`, `--clear-blocker`, `--json` |
| `update` | Patch mutable card fields (title, swimlane, priority, impact, links, depends/blockers) | `<id>`, field flags, `--json` |
| `ls` | List cards from `board.json` | `--swimlane NAME`, `--column COL`, `--owner LINEAGE`, `--json` |
| `next` | Return the highest-priority unblocked card in `ready` (ordered by `priority`, then `impact`, then age) | `--swimlane NAME`, `--json` |
| `compact` | Prune aged `done` cards and rebuild `board.json` from compacted `board.jsonl` | retention flags, `--json` |
| `seed-hint` | Emit a deterministic hint for seeding board cards from worklog/ADRs without mutating state | `--json` |

Exit codes: `0` ok, `1` I/O or lock error, `2` invalid arguments/swimlane/column/unknown card ID. All `--json` outputs include `schema_version` and strict JSON on stdout only.

## Alternatives and consequences

- **Keep all execution state inside `worklog-memory`:** preserves one store, but forces slow MCP/markdown round-trips for every column transition and mixes ephemeral dispatch fields (`owner_lineage`, `blockers`) into durable records.
- **Require CGo SQLite from day one:** breaks zero-dependency cross-compilation (`GOOS=linux/darwin`) mandated by [ADR-0006](0006-go-implementation-and-package-boundary.md). NDJSON + atomic snapshot stays pure Go; `modernc.org/sqlite` remains an explicit future escape hatch.
- **Store board state in `hc` labels:** `hc` models live terminals, not queued or closed work items; closed tabs would lose board history.
- **Consequence:** operators and skills must honor the split—cards hold terse execution state and `worklog_slug`/`adr_ref` pointers, never copied narrative.

## Evidence / History

- Revisits Deferred entries `0039`, `0060`, and `0061` in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
- `skills/adr-research/bin/adr-overlap --query` returned `Disposition: NEW` (highest overlap: [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md), score `1.88`).
- Builds on [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md), [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md), [ADR-0006](0006-go-implementation-and-package-boundary.md), [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) sections 6–7, [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md), and [ADR-0020](0020-event-driven-dashboard-and-control-hardening.md) section 6.
