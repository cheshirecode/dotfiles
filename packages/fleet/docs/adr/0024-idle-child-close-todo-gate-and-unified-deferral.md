# 0024: Idle child close TODO gate and unified deferral

Status: Accepted.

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

- **`fleet busy [--ttl DUR] [--reason TEXT]`** (`POST /respawn/busy`, unchanged endpoint): sets `busy_until = now + ttl` (default `10m`, bounded maximum `4h` — amended from `60m` 2026-12-30, see the review log below; over-cap rejected with exit `2` / HTTP `400`) and blocks both auto-respawn and idle-close until `busy_until` expires or is cleared.
- **`fleet ready-to-cycle [--note TEXT]`** (`POST /respawn/ready`, unchanged): clears `busy_until` and readies auto-respawn; it does **not** request a close.
- **`fleet ready-to-close [--note TEXT]`** (new, optional): a worker that has sent its final `fleet report` pushes a close-ready flag so the gate may close it without waiting out `IDLE_CLOSE_GRACE`. All other gate conditions (b)–(f) must still hold; a close-ready signal never overrides an open TODO, a live child, or an unacked mailbox.
- **One-shot advisory mail before idle-close.** Before any automatic close, the station emits at most one non-repeating advisory mail telling the idle child it is close-eligible and how to run `fleet busy --ttl <dur> --reason <text>` to defer. Deduplication mirrors [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) `warned_at`: re-arm only when the peer returns to working, rotates generation, or a lease expires while still idle. A session with unrecorded work thus always gets one guaranteed chance to call `fleet busy` before the close fires.

### 3. Per-peer state and CLI contracts

Added to the [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) per-peer schema (same persistence location):

| Field | Type | Meaning |
| --- | --- | --- |
| `close_warned_at` | RFC3339 timestamp (nullable) | Last idle-close advisory mail timestamp for deduplication |
| `close_backoff_step` | int | Failed-close retry counter; 0 when the last close attempt succeeded or none has failed |
| `close_backoff_until` | RFC3339 timestamp (nullable) | Deadline before which a failed close is not retried (bounded backoff) |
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

## Implementation surface

Implemented 2026-12-24 (Wave 8) in `packages/fleet/internal/station/station.go` (gate evaluation, `close_warned_at` / `ready_to_close` per-peer fields, `POST /respawn/ready-close`), `packages/fleet/internal/cli/cli.go` (`ready-to-close` command and usage), and `packages/fleet/internal/config` (`IDLE_CLOSE_GRACE`), with tests proven red against the pre-fix tree per repo test discipline.

Mechanical choices recorded at implementation time:

- **Close dwell**: the advisory is emitted when the gate first passes; the close itself fires only after one further `IDLE_CLOSE_GRACE` has elapsed since `close_warned_at` (two grace periods total). `ready_to_close` bypasses both waits but still receives the advisory first and still obeys (b)-(f).
- **Advisory mailbox exemption**: the advisory is a station-issued `system` mail (`From: station`, body prefixed `idle close eligible:`); gate (b) excludes exactly these from the emptiness check so the advisory cannot deadlock the gate it announces. Any other unacked item (including the ADR-0010 over-budget advisory) blocks the close until acked.
- **Append before stamp**: the advisory mail is appended *before* `close_warned_at` is stamped; a failed append stamps nothing and fires no close, so the session's one guaranteed chance to defer is never consumed by an advisory that was never delivered.
- **Mid-gate re-check**: the gate's `hc.List`/`hc.Get` window can run for seconds, so immediately before `closeFunc` the station re-reads the fresh state (`busy_until`, `ready_to_close`) and re-checks gate (b); a `fleet busy` or a report that lands mid-gate blocks the close at the end of that tick.
- **Close-failure backoff**: a failed `closeFunc` arms a bounded per-peer exponential backoff (`close_backoff_step`, `close_backoff_until`; 1m doubling to a 30m cap) so a persistently failing close is not retried on every budget tick; a successful close, a working episode, or a lease expiry resets it.
- **Dirty-diff probe**: `git -C <peer cwd> status --porcelain` — applied to any git worktree the peer's `Cwd` points at (main checkout included); an empty cwd, a nil probe, or any git failure fails closed.
- **Worklog-task scan**: deferred to the [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) supervise tick; the shipped gate scans the bridge note mechanically.
- **Idle tracking**: per-peer continuous-idle tracking (`closeIdleSince`) is in-memory; a station restart restarts the grace, which errs closed (delays the close).

## Evidence / History

 - Related: [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md), [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md), [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md).
- **Drafted (historical, 2026-12-24 Wave 7):** initially recorded as planned only prior to Wave 8 implementation.
 - Implemented 2026-12-24 (Wave 8): `packages/fleet/internal/station/station.go` (`evaluateIdleCloses`, `idleCloseGate`, `hasLiveChildren`, `POST /respawn/ready-close`, `RespawnState.CloseWarnedAt`/`ReadyToClose`, `ServerOptions.IdleCloseGrace`/`CloseFunc`/`WorktreeDirty`), `packages/fleet/internal/cli/cli.go` (`fleet ready-to-close`, `IDLE_CLOSE_GRACE` wiring, `station.ErrBadRequest` -> exit 2), `packages/fleet/internal/config` (`IdleCloseGrace`), `config.example`. Tests in `internal/station/station_test.go` (`TestIdleClose_*`, `TestReadyCloseEndpoint_*`, `TestRespawnState_CloseFieldsRoundTrip`) and `internal/cli/cli_test.go` (`TestReadyToCloseCLI`) proven red on a disposable `.git`-less pre-fix copy (endpoint 404; compile red enumerating the new API surface) and green after the fix (`go test -race -count=1 ./...`, `go vet ./...`).
 - Review fixes 2026-12-24 (Wave 8): mid-gate `busy_until`/`ready_to_close`/mailbox re-check before `closeFunc` (TOCTOU), append-before-stamp for the advisory, deterministic `handleMailSend` vs `FlushPending` exactly-once regression test, and bounded failed-close backoff (`close_backoff_step`/`close_backoff_until`); each proven assertion-red on disposable pre-fix copies and green after.
 - Follow-up: add `ready-to-close` to `fleetOrchestratorAllowed` (`packages/fleet/internal/hooks/hooks.go`) so orchestrators are not blocked by the command hook.
 - Amendment 2026-12-30: `MaxBusyTTL` `60m` -> `4h` (`station.go`). Evidence: t106 cycle-2 report §6/§8 — handback fire windows observed up to ~4h (busy hold set ~16:40Z, retry automations expiring ~20:40Z) exceeded the 1h cap, forcing repeated one-shot re-arm automations mid-window; a forgotten re-arm let auto-respawn cycle a terminal while the handback was still coordinating, and the re-arm automations themselves are bound to the live session (dead-session silent no-delivery, the same class as the cycle-2 preflight incident). 24h was rejected: it unbounds the stuck-lineage deferral the maximum exists to bound. Red-proven by `TestBusyTTLCoversHandbackWindow` (SetBusy `4h` rejected under the old cap) and green after.
