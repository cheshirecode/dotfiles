# 0021: Worklog space lifecycle and maintenance cadence

Status: Proposed
Date: 2026-12-30

## Context

The dedicated `worklog` fleet space (`fl0-worklog-1` and short-lived `fl1-*` workers) completed its initial hygiene, template-shrink, and performance wave (`1db1811`, `18a1c5a`, `9bfdbbb`, `795845a`, `3386c14`, backed by `/tmp/worklog-bin-audit.md` and `/tmp/worklog-mcp-audit.md`). Only bounded, discrete follow-ups remain ([ADR-0018](0018-batch-pre-commit-and-checkpoint-subprocesses.md)–[ADR-0020](0020-retire-zero-caller-clis-and-lint-warnings.md)). Keeping a dedicated coordinator warm indefinitely burns provider quota and respawn tokens on idle cycles, while abandoning maintenance cadence lets markdown size, bridge notes, and lint warnings drift back.

## Decision

1. **Two-state space lifecycle: Idle/Parked default vs Active Maintenance *(planned)*.**
   - **Idle / Parked (default steady state):** Once queued `worklog` cards merge and `fleet board` has no open `worklog` work, checkpoint final state to Worklog, write a thin bridge pointer, and park/close the `worklog` space (`fleet park` / `fleet close`). No always-on LLM session remains running.
   - **Active Maintenance (on demand):** Re-activate the `worklog` space only when a concrete trigger queues work on `fleet board` (executing accepted [ADR-0018](0018-batch-pre-commit-and-checkpoint-subprocesses.md)–[ADR-0020](0020-retire-zero-caller-clis-and-lint-warnings.md), triaging a `fleet sweep` / `doc-budget.py` / `memory_lint` regression, or shipping a schema/MCP change). Scoped `fl1-*` workers deliver one card each via `fleet merge enqueue` and close immediately.
2. **Reinforce the three-way ownership split *(shipped `1db1811`, [ADR-0015](0015-doc-budget-templates-and-ownership-split.md))*.**
   - **`worklog`:** durable *why*, ADRs, specs, postmortems, multi-day roadmap (`WORKLOG_MAX_BYTES = 16000`).
   - **`fleet board`:** short-lived execution status, dependencies, ownership, priority ([Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md)).
   - **`bridge/*.md`:** thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action) — target **`<= 1 KiB`**, hard cap **`3,072 B`** across all harnesses in `HARNESS_ORDER` (`opencode`, `agy`, `claude`, `codex`, `gemini`; [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md)).
3. **Maintain `WORKLOG_MAX_BYTES = 16000` budget *(shipped in `doc-budget.py` and `sweep.go`)*.** Active worklog markdown stays audited read-only against 16,000 bytes (`packages/fleet/scripts/doc-budget.py` and `packages/fleet/internal/sweep/sweep.go`), surfacing oversized files as a trim worklist — never auto-truncating ([Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)).
4. **Weekly `fleet sweep` cadence *(planned operational norm)*.** Run `fleet sweep` weekly during idle/parked steady state (and at batch boundaries during active maintenance) to audit `WORKLOG_MAX_BYTES=16000`, `bridge/*.md` caps, stale peers/mailboxes, and `lint.sh` / `memory_lint` cleanliness with zero LLM turns. Open a maintenance session only when the sweep reports actionable items.

## Edge Cases & Failure Modes

- **Cold re-activation without a bridge pointer or Worklog slug:** Parking the space without checkpointing final state and writing a `<= 1 KiB` bridge pointer forces the next coordinator to re-scan git history and rebuild context from scratch.
- **Bridge note creeping past `3,072 B` during active waves:** `fleet bridge write` fails with exit `3` (never silently truncating) and emits a `near_cap` warning at `2,457 B` (80%); durable rationale must be moved into Worklog immediately.
- **Silent drift while parked:** Skipping weekly `fleet sweep` allows `_worklog` files to cross `16,000 B` or new lint warnings to accumulate unnoticed until a high-pressure session hits them.
- **Stale peer-error mail after worker close:** Because stations re-deliver notifications, coordinators re-activating or closing workers must check `fleet get NAME` before acting on error mail (absent is a state, not an incident).

## Alternatives and consequences

- **Always-on `worklog` coordinator:** Wastes quota/tokens during quiet intervals.
- **Permanent teardown with no sweep cadence:** Invites gradual bloat and lint drift.
- **Auto-truncate oversized worklog markdown in `fleet sweep`:** Risks silently dropping architectural decisions or open blockers.
- **Consequence:** Near-zero idle token burn with deterministic weekly guardrails and one-turn cold re-activation via Worklog slug + thin bridge pointer.

## Non-Goals

- Modifying `fleet` governor/scheduler internals or adding a dedicated `worklog` daemon.
- Raising `WORKLOG_MAX_BYTES` above `16000` or relaxing the `3,072 B` bridge cap.

## Verification

- `packages/fleet/scripts/doc-budget.py --check` and `fleet sweep` pass cleanly and report `16000 B` worklog and `3072 B` bridge budgets accurately.
- `skills/worklog/SKILL.md` and `skills/worklog/modes/project.md` match the three-way ownership split.
- When parked, `fleet ls` shows zero active `worklog` coordinator sessions while the latest Worklog slug + `<= 1 KiB` bridge pointer remain intact.

## Evidence / History

- `1db1811`, `18a1c5a`, `9bfdbbb`, `795845a`, `3386c14`; `/tmp/worklog-bin-audit.md`, `/tmp/worklog-mcp-audit.md`.
- Cross-references: [ADR-0015](0015-doc-budget-templates-and-ownership-split.md), [ADR-0018](0018-batch-pre-commit-and-checkpoint-subprocesses.md)–[ADR-0020](0020-retire-zero-caller-clis-and-lint-warnings.md), [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md), [Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md).
