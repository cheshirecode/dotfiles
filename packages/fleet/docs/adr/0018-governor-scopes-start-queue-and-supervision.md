# 0018: Governor scopes, start queue, and supervision

Status: Proposed.

## Context

One coordinator watching a flat session list burns its context fast, and one governor that refuses starts by hand teaches callers to retry in loops. As the fleet grows past one coordinator and a few workers it needs: person-owned limits, hierarchical visibility, a fair queue in front of the slot limits, a supervisor that hears every child's state change, and mechanical completion of coordinator busywork. Synthesizes source designs 0019, 0021, 0037, 0038, 0043, 0046, 0065, 0066, 0074, 0075, 0076, 0089, 0095, 0101, and 0103.

## Decision

1. **Person-owned limits.** Limits live in two files the person writes and code only reads: `limits.toml` (depth, memory, money, `children`, `local_tabs`) and `budgets.toml` (`total_local_tabs`, `scope:<path> = N`, where 0 means no new local tab). An unknown key never resets a limit: a bad line skips only itself with a named warning, and an older binary must never zero the person's caps. *(`--gen-cap`/`--max-tabs` implemented per [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md); `limits.toml`/`budgets.toml` parsing with named warnings surfaced in `new`/`doctor`, plus enforcement of `depth`, `children`, `local_tabs`, `total_local_tabs`, and `scope:<path>` are implemented; `memory` and `money` are parsed and surfaced but not yet enforced.)*
2. **Hierarchical scopes.** One label, a path: `fleet.scope=<a/b/c>`, no label = root. A caller in scope `S` sees and reaches tabs in `S` or under `S/`, its own parent one hop up, and other coordinators; the root sees all. Children and respawns inherit the label; scope is a visibility and context-budget boundary, not a security sandbox. *(`fleet.scope` label, inheritance in `new`/`cycle`, `CanReachScope`, hierarchical `FilterScope` with unscoped ADR-0009 fallback, and `send`/`read` reachability checks are implemented.)*
3. **FIFO start queue.** A `fleet new` refused only by a slot limit waits in a per-entry queue file keyed by `local_tabs:<scope>` and `children:<lineage>`, drained FIFO by the supervise tick; a start waits behind an older entry that shares a key even when a slot is free now. Hard limits (depth, memory, money) always refuse, never queue. The person and explicit `--no-queue` go first by design, and nothing queues while the drain is down. *(Planned.)*
4. **Child supervision.** The supervisor observes children and sends evidence to the parent - never acts for the child: `blocked`/`error` edges ring as `system`, `idle`/`done`/`respawned` file as `done`, a `working` child with no transcript growth for 20 minutes files one `stuck` notice, and a child still `blocked` 15 minutes after its parent was told is marked on the dashboard's "needs you" line. A respawn of any child tells its parent the new lineage address. *(Planned.)*
5. **Service supervision.** The supervise tick owns the background loops (queue drain, mail relay, capacity notice, keeper): each service writes a heartbeat, an exited or hung loop is restarted from the installed binary, and `fleet doctor` reports heartbeat freshness and per-service job state. *(Planned; the station daemon with backoff exists per [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md).)*
6. **Mechanical coordinator steps.** The tick replaces the coordinator's polling loop: a capacity notice mails "room and ready work" facts per task revision, marked tasks auto-start in place of the notice (one attempt per task name, daily cap, backoff on failure), dated tasks wake by their `not-before` time, finished children are closed after fresh checks, and asks whose sender is gone are cleared. *(Planned.)*
7. **`fleet work move`.** A live, childless worker moves to another coordinator: board lock and retry journal written first, claim and mailbox travel, scope and parent labels are updated, and the kept brief re-routes `Report to` unless it names a fixed recipient. Refuse workers with children, hosted starts, or several claims. *(Planned.)*
8. **`fleet doctor --fix`** does only what cannot lose work: move a stale lock aside, replace a recovered shell, restart an idle proxy. It never removes finished terminals (they hold history) and never restarts a busy or blocked proxy. *(Implemented in `9960dad`: moves stale locks via `lineage.MoveStaleLocks` and moves dead station sockets aside; recovered-shell and idle-proxy recovery remain planned.)*

## Alternatives and consequences

- **Hard-isolate workers from peers**: every one-line question costs two coordinator hops; scoped discovery with direct mail keeps contexts small without relay hops.
- **A shared mutable working tree instead of the queue**: races and clobbered edits; [ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md) owns landing work instead.
- **`--fix` for everything**: hides a turn the person is watching or deletes history.
- **Consequence**: queued starts add latency under load by design; the queue receipt, not a refusal retry loop, is the caller's feedback.

## Evidence / History

- Builds on [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md), and [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (keeper inside the tick).
- Source designs 0019, 0021, 0037, 0038, 0043, 0046, 0065, 0066, 0074, 0075, 0076, 0089, 0095, 0101, 0103; disposition table in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
- Implemented: `9960dad` (`doctor --fix`), `62aa8ca` (§3 FIFO start queue + `--no-queue`), `935a43b`/`ce1bece` (§4 child stuck/blocked supervisor MVP + ready board checks), `d370da6`/`cc4f62c` (§5 `servicehb` + doctor wiring), `f29e171`/`02a18df`/`aef5022` (§6 mechanical coordinator helpers + opt-in `IDLE_COORDINATOR_NUDGE`). Remains `Proposed` pending queue drain loop, §7 `fleet work move`, and `memory`/`money` enforcement.
