# 0004: Worklog space lifecycle and ownership

Status: Proposed
Date: 2026-12-30

## Context

The dedicated `worklog` fleet space (`fl0-worklog-1` and short-lived `fl1-*` workers) completed its initial optimization, template-trimming, and audit wave:

- Template shrink and ownership clarification (`1db1811`, -1,104 lines across `templates/AGENTS.md` and `templates/docs/protocol.md`).
- Frozen `project.sh` mutex/DAG scope (`18a1c5a`).
- Subprocess and MCP latency/token optimizations (`9bfdbbb`, `795845a`, `3386c14`, backed by `/tmp/worklog-bin-audit.md` and `/tmp/worklog-mcp-audit.md`).

Remaining `worklog` improvements are now bounded, discrete items ([ADR-0001](0001-batch-pre-commit-and-checkpoint-subprocesses.md) through [ADR-0003](0003-retire-zero-caller-clis-and-lint-warnings.md)). Two opposing operational failure modes now need an explicit rule:

1. **Always-on idle space waste:** keeping a dedicated `worklog` coordinator warm with no queued backlog burns provider quota and respawn tokens on idle cycles.
2. **Unattended drift and state duplication:** abandoning ownership without mechanical hygiene lets worklog markdown files grow past startup budgets, lets `bridge/*.md` absorb durable history, and lets `worklog` and `fleet board` diverge on live task state.

## Decision

Define a two-state lifecycle for the `worklog` fleet space, reinforce the three-way ownership split, and rely on bounded budgets plus `fleet sweep` rather than an always-on coordinator.

### 1. Space lifecycle: Idle/Parked default vs Active Maintenance *(planned)*

- **Default steady state — Idle / Parked:** once the current batch of queued `worklog` cards merges and `fleet board` shows no open `worklog` work, the coordinator checkpoints final state to Worklog, writes a thin bridge pointer, and parks/closes the `worklog` space (`fleet park` / `fleet close`). No always-on LLM session stays alive for `worklog`.
- **Active maintenance (on demand):** re-activate the `worklog` space only when a concrete trigger creates queued work on `fleet board`:
  - executing an accepted ADR ([ADR-0001](0001-batch-pre-commit-and-checkpoint-subprocesses.md)–[ADR-0003](0003-retire-zero-caller-clis-and-lint-warnings.md)),
  - triaging a `fleet sweep` / `doc-budget.py` / `memory_lint` regression, or
  - landing a schema, MCP (`packages/worklog-memory-mcp/`), or cross-harness contract change.
- Short-lived `fl1-*` workers remain scoped to one card/ADR each and deliver via `fleet merge enqueue`, then close immediately.

### 2. Single-source-of-truth ownership split *(shipped `1db1811`, reinforced here)*

Keep durable knowledge, live execution, and respawn handoff strictly separated across all `worklog` and `fleet` instructions (`skills/worklog/SKILL.md`, `skills/worklog/modes/project.md`, and [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md)):

| Surface | Owns | Must NOT duplicate | Size / hygiene rule |
| --- | --- | --- | --- |
| **`worklog`** | Durable *why*, ADRs, specs, postmortems, multi-day roadmap | Ephemeral per-turn execution status or worker lease state | Active markdown `<= 16,000 B` (`WORKLOG_MAX_BYTES`) |
| **`fleet board`** | Short-lived execution status, dependencies, ownership, priority ([Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md)) | Long-form design rationale or archived history | Cards closed/archived once merged |
| **`bridge/*.md`** | Thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action) | Durable decisions, full logs, or task specs | Target **`<= 1 KiB`**, hard cap **`3,072 B`** across all harnesses in `HARNESS_ORDER` |

### 3. `WORKLOG_MAX_BYTES = 16000` budget *(shipped in `doc-budget.py` and `sweep.go`)*

- Maintain the **16,000-byte** ceiling on active worklog markdown files enforced read-only by:
  - `packages/fleet/scripts/doc-budget.py` (`WORKLOG_MAX_BYTES = 16000`), and
  - `packages/fleet/internal/sweep/sweep.go` (`WorklogCapBytes = 16000`).
- Oversized files are surfaced as a mechanical worklist (`--trim` / `fleet sweep`) for human or session judgment (split, archive completed sections, or move detail to a dedicated doc) — never silently truncated (per [Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)).

### 4. `fleet sweep` cadence *(planned operational norm)*

- **During idle/parked steady state:** run `fleet sweep` on a **weekly** cadence (zero-LLM mechanical audit) to check:
  - worklog markdown files against `WORKLOG_MAX_BYTES=16000`,
  - `bridge/*.md` and startup memory files against the `3,072 B` hard cap (and `1 KiB` target),
  - stale peers/mailboxes and `lint.sh` / `memory_lint` cleanliness.
- **During active maintenance:** run `fleet sweep` at batch boundaries before parking the space again.
- Only open a `worklog` maintenance session when `fleet sweep` or `memory_lint` produces actionable items that require judgment or code edits.

## Alternatives and consequences

- **Keep an always-on `worklog` coordinator:** guarantees instant response to ad-hoc worklog requests, but wastes quota and context cycles during quiet periods.
- **Retire the `worklog` space permanently with no sweep cadence:** saves tokens immediately, but invites gradual bloat in `_worklog` markdown, bridge files, and MCP tool responses.
- **Auto-truncate oversized worklog markdown inside `fleet sweep`:** enforces the 16 KB cap automatically, but risks silently dropping architectural rationale or open decisions.
- **Consequences:** near-zero idle token burn for `worklog` maintenance while preserving deterministic guardrails (`WORKLOG_MAX_BYTES=16000`, `<= 1 KiB` bridge target / `3,072 B` hard cap, weekly `fleet sweep`). Re-activating the space requires creating a `fleet board` card and launching a fresh coordinator from the thin bridge pointer + Worklog slug.

## Non-Goals

- Changing `fleet` governor/scheduler internals or adding a new daemon for `worklog`.
- Raising `WORKLOG_MAX_BYTES` above `16000` or relaxing the `3,072 B` bridge cap in [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md).
- Replacing `worklog` with `fleet board` for durable decision records or multi-day roadmaps.

## Verification

- `skills/worklog/SKILL.md` and `skills/worklog/modes/project.md` remain consistent with the three-way ownership split (`worklog` vs `fleet board` vs `bridge/*.md`).
- `packages/fleet/scripts/doc-budget.py --check` and `fleet sweep` execute cleanly and report `WORKLOG_MAX_BYTES=16000` and `3,072 B` bridge budgets without false positives.
- When parked, `fleet ls` shows no active `worklog` coordinator consuming turns, while the latest Worklog slug and `<= 1 KiB` bridge pointer allow cold re-activation in one turn.

## Evidence / History

- `1db1811`: codified the `worklog` vs `fleet board` vs `bridge/*.md` ownership split in `skills/worklog/SKILL.md` and `skills/worklog/modes/project.md`.
- `18a1c5a`, `9bfdbbb`, `795845a`, `3386c14`: completed the initial `worklog` trim and perf wave.
- `/tmp/worklog-bin-audit.md` and `/tmp/worklog-mcp-audit.md`: measured baselines showing warm MCP/CLI paths are bounded once [ADR-0001](0001-batch-pre-commit-and-checkpoint-subprocesses.md)–[ADR-0003](0003-retire-zero-caller-clis-and-lint-warnings.md) close.
- Cross-references: [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md), [Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md).
