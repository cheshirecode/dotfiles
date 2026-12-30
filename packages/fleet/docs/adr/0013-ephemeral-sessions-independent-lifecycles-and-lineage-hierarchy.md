# 0013: Ephemeral sessions, independent lifecycles, and lineage-keyed hierarchy

Status: Accepted.

## Context

**Sessions are ephemeral; tasks and lineages live longer.** Context windows fill, harnesses restart, and orchestrators at any depth (`gen 0 -> gen 1 orchestrator -> gen 2 workers`) must be able to respawn without disrupting long-running tasks or terminating sibling and descendant sessions.

In December 2026, attempting to close an old `gen 0` orchestrator (`t16`) exposed a cascade-kill trap:

1. All three live sessions (`t1f` spawned `13:38`, `t1q` spawned `22:17`, `t1s` spawned `23:12`) predated commit `09366d1` (`23:15`) and therefore carried `parent: "t16"` **and** `die_with_parent: true`. Closing `t16` would have cascade-killed every live session in the tree.
2. `hc schema` confirms that `Terminal.parent` is immutable (*"set once at start"*): there is no `terminal.reparent`, `set_parent`, or `die_with_parent` mutation RPC. Only `terminal.label` can mutate labels post-start.
3. `hc run` auto-parents every new terminal to the caller's terminal (`HC_TERMINAL_ID`) unless `--no-parent` is explicitly passed. Omitting `--parent` does not decouple a child from its caller.
4. `packages/fleet/internal/hc/client.go` neither unmarshaled `die_with_parent` nor passed `--no-parent`, and had no `Label` wrapper. Commit `09366d1` also dropped `hasLiveChildren` from `cmdCycle`'s `keepOld` logic, leaving both `cmdClose` and `cmdCycle` blind to cascade-kill risk.
5. While `fleet mail` and `fleet bridge` (ADR-0009, ADR-0011) were already lineage-keyed, `fleet report`, `fleet tree`, `liveChildrenOf`, and `station.FilterScope` (`fleet who`) were still hard-wired to ephemeral `hc` `term.Parent` addresses. Respawning a `gen 1` orchestrator silently broke downward edges, propagated stale upward `term.Parent` addresses, and never notified parent or children.

A 6-agent `/council` (`2` research angles, `1` discussion agent, `3` independent voters; `3/3` validated ballots) unanimously approved four changes (`Items 1, 2, 5, 8`) to decouple session lifetime from task lifetime across arbitrary tree depths.

## Decision

1. **Independent OS/terminal lifecycles by default.**
   - `hc.RunOptions` gains `NoParent bool`. When `NoParent` is true, `hc.Client.Run` passes `--no-parent` and omits `--parent`.
   - `cmdNew` defaults to independent sessions (`NoParent: true`, `OutliveParent: true`). `--die-with-parent` is an explicit opt-in only and is never the default for workers or orchestrators.
   - `cmdCycle` always spawns replacements with `NoParent: true`, `OutliveParent: true` and never copies a stale `hc` `term.Parent` address forward.

2. **Lineage-keyed logical hierarchy (`fleet.parent_lineage`).**
   - `parentContext` resolves the caller's durable lineage key (`fleet.lineage`, else `Name`, else `Address`). `cmdNew` stamps `fleet.parent_lineage=<key>` atomically at spawn (unless overridden), and `cmdCycle` preserves `fleet.parent_lineage` on replacements.
   - `cmdReport` resolves `fleet.parent_lineage` to the unique non-retired live terminal carrying that `fleet.lineage` (via `lineage.RetiredAddresses`). Zero or multiple live matches fail closed with exit `3`. It falls back to `hc` `term.Parent` only when `fleet.parent_lineage` is unset. *(Amended by [ADR-0022 §1](0022-two-phase-lineage-messaging-and-space-isolation.md) for two-phase lineage messaging.)*
   - `cmdTree`, `liveChildrenOf`, and `station.FilterScope` (`fleet who`) resolve parent-child and sibling edges via `fleet.parent_lineage` first, falling back to `term.Parent` only for legacy terminals lacking `fleet.parent_lineage`.
   - In multi-level trees (`gen 0 -> gen 1 -> gen 2`), respawning at any depth swaps only the live terminal holding that lineage; upward, downward, and sibling edges stay intact regardless of respawn order.

3. **Bidirectional, non-interrupting handoff via durable station mail.**
   - `cmdCycle` (after `RecordCycle`) notifies every live child lineage (`parent lineage <id> cycled: <old> -> <new>`) and, for `gen > 0` with `fleet.parent_lineage`, notifies the live parent lineage (`child lineage <id> cycled: <old> -> <new>`).
   - `cmdClose` notifies every live logical child lineage (`parent lineage <id> (<addr>) closed`) before termination.
   - All handoff notices go through durable station mail (`notifyLineageMail`), falling back to offline JSONL append (`mail.Append`) when the station daemon is unavailable. Raw mid-turn `hc send` is never used for lifecycle notifications.

4. **Fail-closed cascade-kill guards on both `cmdClose` and `cmdCycle`.**
   - `hc.Terminal` unmarshals `DieWithParent *bool` (`json:"die_with_parent,omitempty"`) with helper `DiesWithParent()`. Using `*bool` distinguishes absent/older-`hc` fields from explicit `true`/`false`.
   - `dieWithParentChildren` inspects live terminals (enriching via `hc get` when `parent` or `die_with_parent` is missing from `hc ls`) and returns any live terminal whose `parent == target && die_with_parent == true`. If `hc get` or `hc ls` fails during inspection, the guard fails closed with exit `3` unless `--cascade` is explicitly passed.
   - `fleet close` refuses with exit `3` (naming dependent children or the unverified terminal, without calling `kill` or `rm`) unless `--cascade` is explicitly passed. *(Amended by [ADR-0014 §3](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) for bound-child close refusal.)*
   - `fleet cycle` runs the guard **pre-flight before spawning**, recording the cycle, or sending handoff mail: it refuses with exit `3` (no duplicate replacement leaked, no premature `"cycled"` mail) unless `--keep-old` or `--cascade` is passed. `--force` overrides telemetry thresholds **only** and never bypasses cascade-kill protection.

5. **Post-spawn label mutation and legacy fleet rehoming.**
   - `hc.Client.Label` wraps `hc label <target> k=v...` (the only mutable post-start metadata RPC in `hc`).
   - Existing `die_with_parent: true` fleets cannot be mutated in place. The safe one-off migration order is: checkpoint state to Worklog and `<= 3072B` bridge notes -> spawn replacement children under the target lineage (independent lifecycle + `fleet.parent_lineage`) -> close old `die_with_parent: true` leaves -> verify zero live terminals report `parent == <old> && die_with_parent == true` -> close `<old>`.

## Alternatives and consequences

- **Keep `die_with_parent: true` as default**: makes orchestrator respawning impossible without cascade-killing every live worker and breaks long-running tasks when a coordinator session rotates.
- **Omit `--parent` without passing `--no-parent`**: insufficient because `hc run` auto-parents to `HC_TERMINAL_ID`.
- **Keep raw `hc send` for respawn announcements**: risks corrupting or interrupting active child turns; durable station mail with offline JSONL append delivers safely at turn boundaries.
- **Conflate `cmdCycle --force` with `--cascade`**: dangerous because forcing an early telemetry rotation would silently cascade-kill legacy `die_with_parent: true` children. Keeping `--cascade` separate prevents accidental termination.
- **Consequence**: truly ephemeral helper subprocesses that should die with their launcher must opt in with `--die-with-parent`. Logical hierarchy stays queryable via `fleet tree`, `fleet who`, and `fleet report` even though `hc`'s own OS parent pointer is `null`.

## Evidence / History

- Related: [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md) (items 5 and 7 updated to match), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md).
- Council record: multi-stage review findings, discussion, and three validated ballots from the `/council` session behind this decision (ephemeral session scratch, since deleted; conclusions are recorded in this ADR).
- Verified baseline: `packages/fleet` `go test -race -count=1 ./...` (12/12 packages), `go vet ./...`, `./tests/run.sh static` (`22 pass, 0 fail`).
- Live disposable `hc` + rebuilt `fleet` simulations executed against `herdr-core` (Scenarios 1 & 2 verifying `--no-parent --outlive-parent` survival, `hc label` mutation, and `fleet close` exit `3` refusal on legacy `die_with_parent: true` child).
