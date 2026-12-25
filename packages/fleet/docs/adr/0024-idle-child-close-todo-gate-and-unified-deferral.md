# 0024: Idle child close TODO gate and unified deferral

Status: Proposed.

## Context

[ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) gives the station a fail-closed, zero-LLM gate for *auto-respawn*, but the station never *closes* finished children, so dead leaf workers accumulate as live tabs until a person or coordinator closes each by hand. [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) item 6 plans "finished children are closed after fresh checks" inside the supervise tick, but no rule defines what "finished" means mechanically.

Closing a child that only *looks* idle loses work. The observed failure shape is always "looks idle but is not done":

- a worker that paused between commands (the exact hazard [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md)'s grace period already guards for respawn),
- a worker whose `fleet report` was enqueued under [ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md)-era fallback or [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md) two-phase delivery but not yet acked — closing kills the delivery attempt and the report,
- a worker with live children ([ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) independent or [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) bound / legacy-bound), where closing the parent cascades or strands them,
- a worker with an unchecked `- [ ]` in its bridge note or assigned worklog task, or an uncommitted diff in its dedicated worktree,
- a coordinator at `gen 0`, whose death disrupts an entire subtree.

A heuristic that keys only on status fails silently in every one of these cases. The gate must fail closed the same way the respawn gate does, and deferral must be one protocol, not two.

## Decision

### 1. Fail-closed zero-LLM "no TODOs" gate for idle child close

The station (or the [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) supervise tick) may propose closing a child **only** when **all six** conditions hold. Any unknown, missing, or unreadable value fails closed. Zero LLM calls are involved in the evaluation.

- **(a) Explicit idle status past grace.** `detail.Status.State` from `hc get` — the primary source per [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) — is explicitly `"idle"` or `"done"` and has remained so past `IDLE_CLOSE_GRACE` (default `10m`; deliberately longer than `RESPAWN_IDLE_GRACE`). `"working"`, `"blocked"`, `"unknown"`, or empty `""` never close.
- **(b) Empty mailbox.** Zero unread/pending items in the child's station mailbox, including [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md) two-phase messages enqueued but not yet acked or delivered. An unreadable mailbox fails closed.
- **(c) Zero live children.** No live terminal whose `fleet.parent_lineage` resolves to the candidate, and no live bound or legacy-bound child (`die_with_parent: true`, per [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md)). Inspection that fails or is ambiguous refuses with exit `3`, matching `cmdClose`'s cascade guard in [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md).
- **(d) Zero open TODOs.** No unchecked `- [ ]` task or open work item in the child's bridge note or its assigned worklog task, and — when the session is bound to a dedicated worktree — no uncommitted dirty diff in that worktree. The scan is mechanical text matching; a missing or unreadable bridge note fails closed rather than reading as "no TODOs".
- **(e) No active deferral lease.** `busy_until` ([ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) schema) is null or expired.
- **(f) Role/depth guard.** Never auto-close `fleet.gen = 0` or `fleet-orchestrator` lineages. Only leaf workers (`gen > 0`, zero children per (c)) are eligible unless the person explicitly opts a lineage into auto-close.

### 2. Unified deferral protocol (extends ADR-0010)

[ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md)'s leases currently defer only auto-respawn. The same lease now defers **both** auto-respawn and idle-close, so a session defers once for both mechanical lifecycle actions:

- **`fleet busy [--ttl DUR] [--reason TEXT]`** (`POST /respawn/busy`, unchanged endpoint): sets `busy_until = now + ttl` (default `10m`, bounded maximum `60m`; over-cap rejected with exit `2` / HTTP `400`) and blocks both auto-respawn and idle-close until `busy_until` expires or is cleared.
- **`fleet ready-to-cycle [--note TEXT]`** (`POST /respawn/ready`, unchanged): clears `busy_until` and readies auto-respawn; it does **not** request a close.
- **`fleet ready-to-close [--note TEXT]`** (new, optional): a worker that has sent its final `fleet report` pushes a close-ready flag so the gate may close it without waiting out `IDLE_CLOSE_GRACE`. All other gate conditions (b)–(f) must still hold; a close-ready signal never overrides an open TODO, a live child, or an unacked mailbox.
- **One-shot advisory mail before idle-close.** Before any automatic close, the station emits at most one non-repeating advisory mail telling the idle child it is close-eligible and how to run `fleet busy --ttl <dur> --reason <text>` to defer. Deduplication mirrors [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) `warned_at`: re-arm only when the peer returns to working, rotates generation, or a lease expires while still idle. A session with unrecorded work thus always gets one guaranteed chance to call `fleet busy` before the close fires.

### 3. Per-peer state and CLI contracts

Added to the [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) per-peer schema (same persistence location):

| Field | Type | Meaning |
| --- | --- | --- |
| `close_warned_at` | RFC3339 timestamp (nullable) | Last idle-close advisory mail timestamp for deduplication |
| `ready_to_close` | bool | True when the session pushed `ready-to-close` |

| Command | HTTP endpoint | Request JSON | Success JSON |
| --- | --- | --- | --- |
| `fleet busy [--ttl DUR] [--reason TEXT]` | `POST /respawn/busy` | `{"lineage","address","ttl","reason"}` | `{"ok":true,"busy_until":"...","busy_reason":"..."}` |
| `fleet ready-to-cycle [--note TEXT]` | `POST /respawn/ready` | `{"lineage","address","note"}` | `{"ok":true,"ready_flag":true,"cycle_triggered":bool}` |
| `fleet ready-to-close [--note TEXT]` | `POST /respawn/ready-close` | `{"lineage","address","note"}` | `{"ok":true,"ready_to_close":true}` |

Exit codes follow [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md): `0` accepted and persisted, `1` runtime/transport error, `2` invalid arguments or policy rejection. Like `ready-to-cycle` and `busy`, `ready-to-close` requires the live station daemon and has no offline direct-write fallback.

## Alternatives and consequences

- **Close on status alone**: reproduces every silent-loss case above; the cheapest-looking gate is the one that loses unacked reports and unrecorded bridge-note work.
- **Ask the child LLM "are you done?"**: burns tokens per candidate on every tick and reintroduces the loop [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) removed; measurement stays in code.
- **Close silently, no advisory mail**: removes the one guaranteed chance to defer; advisory mail plus the lease makes deferral the session's explicit choice.
- **Separate close-lease from respawn-lease (two timestamps)**: two sources of truth drift apart; one `busy_until` deferring both actions cannot disagree with itself.
- **Consequence**: a leaf worker that never sends a final report lingers one `IDLE_CLOSE_GRACE` plus one advisory beyond its last turn, and the person can always close by hand — the gate governs only automatic closes, never `fleet close` invoked by a person or coordinator.

## Planned implementation surface

No code changes are part of this ADR. When approved, implementation will touch `packages/fleet/internal/station/station.go` (gate evaluation, `close_warned_at` / `ready_to_close` fields, `/respawn/ready-close`), `packages/fleet/internal/cli/cli.go` (`ready-to-close` command and usage), and the [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) supervise tick's close step, with tests proven red against the pre-fix tree per repo test discipline.

## Evidence / History

- Related: [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md), [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md), [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md).
- Drafted 2026-12-24 (Wave 7); planned only, no implementation or tests yet.
