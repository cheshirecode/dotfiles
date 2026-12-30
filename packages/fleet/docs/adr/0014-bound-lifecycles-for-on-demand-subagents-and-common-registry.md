# 0014: Bound lifecycles for on-demand sub-agents and common registry reporting

Status: Accepted (extends [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) and [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md); amends ADR-0004 items 5 and 7 and ADR-0013 items 2 and 4 for bound sessions; keeps independent lifecycles as the default for durable workers and orchestrators).

## Context

[ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) (`209749d`, `341c59d`) decoupled durable workers and orchestrators from ephemeral `hc` `parent` addresses via `--no-parent --outlive-parent` and `fleet.parent_lineage`. That solved the orchestrator-respawn cascade-kill trap, but it treated every `die_with_parent: true` terminal as a legacy hazard guarded by exit-`3` refusals.

In practice, a fleet has two distinct session classes:

1. **Durable independent lineages** (orchestrators and long-lived workers): survive parent respawns, cycle around ~150k tokens (`ADR-0008`), persist bridge/mail state keyed by `fleet.lineage`, and use `fleet.lifecycle=independent` (`parent: null`, `die_with_parent: false`).
2. **On-demand bound sub-agents/sessions**: spawned by a session to execute a bounded task, intentionally tied to their owner's OS/terminal lifetime (`parent: <owner>`, `die_with_parent: true`) so they cannot leak as orphans, while still reporting to and remaining discoverable through the common `station` registry.

Inspecting `341c59d` against that requirement shows five concrete gaps:

1. **No lifecycle discriminator or registry field**: `fleet` writes no `fleet.lifecycle` label, and `station.Peer` (`packages/fleet/internal/station/station.go`) carries neither `lifecycle` nor `die_with_parent`. Intentional bound sub-agents are indistinguishable from accidental pre-ADR-0013 `die_with_parent: true` terminals.
2. **All `die_with_parent: true` children hit legacy refusals**: `cmdClose` and `cmdCycle` (`packages/fleet/internal/cli/cli.go`) treat every live terminal with `parent == target && die_with_parent == true` as a legacy trap and exit `3` unless `--cascade` is passed.
3. **Auto-respawn and `cmdCycle` silently detach or abort bound sub-agents**: `station`'s budget monitor does not skip bound sub-agents or defer an owner that has live bound children, and `cmdCycle` unconditionally spawns replacements with `NoParent: true, OutliveParent: true`, silently turning a bound sub-agent into an orphan independent session.
4. **Silent `parent: null` fallback on `--die-with-parent`**: `cmdNew` passes `runOpts.Parent = opts.parent` when `--die-with-parent` is set; if `--parent` is omitted and `$HC_TERMINAL_ID` is unset (or cannot be resolved), `hc` spawns without a bound owner instead of failing closed.
5. **Routing and ephemeral state hygiene**: `cmdReport` resolves `fleet.parent_lineage` ahead of `term.Parent` even for bound sessions, and closing an ephemeral bound sub-agent can leave unused per-lineage files under `mail/`, `bridge/`, and `lineage/`.

## Decision

Keep independent lifecycles (`ADR-0013`) as the default for durable lineages, and restore bound lifecycles as an explicit, first-class session mode that reports into the single `station` registry.

### 1. Explicit lifecycle label (`fleet.lifecycle=independent|bound`)

- `fleet new` defaults to `fleet.lifecycle=independent` (`NoParent: true`, `OutliveParent: true`, unchanged from ADR-0013).
- `fleet new --bound` is added as an alias for `--die-with-parent`; either flag sets `fleet.lifecycle=bound`, resolves the live owner terminal (`--parent` or `$HC_TERMINAL_ID`), sets `hc` `Parent: <ownerAddr>`, `NoParent: false`, and `OutliveParent: false` (so `hc` records `parent: <ownerAddr>` and `die_with_parent: true`), and still stamps `fleet.parent_lineage=<owner-lineage>` for logical ancestry.
- Fail closed (exit `2` for missing owner argument/env, exit `3` if the owner terminal is not live or resolvable) whenever `--bound` / `--die-with-parent` is requested without a live owner terminal.

### 2. Common registry reporting and visibility

- Bound sessions are indexed in the same `station` discovery directory (`station.ListPeers`) as independent sessions; no parallel registry is introduced.
- Extend `station.Peer`, `treeNode` (`fleet tree --json`), and `fleet ls --json` with:
  - `lifecycle`: `"independent"`, `"bound"`, or `"legacy-bound"` (derived when `die_with_parent == true` and `fleet.lifecycle` is unset),
  - `die_with_parent`: boolean (from `hc` `Terminal.DiesWithParent()`).
- `fleet tree`, `fleet who`, and `fleet discover` show both independent and bound sessions in one unified hierarchy, rendering a clear `[bound]` (or `[legacy-bound]`) marker for bound sessions. Add optional `--lifecycle independent|bound` filtering to `who` / `discover`.
- `station.FilterScope` (`fleet who`):
  - Owners see both their independent logical children and their bound sub-agents.
  - Bound sub-agents see their owner and sibling bound sub-agents by default, and can query fleet-wide via `fleet who --all` / `fleet discover`.
- `fleet report`:
  - When `fleet.lifecycle == "bound"`, resolve `term.Parent` (the bound owner address) first, falling back to `fleet.parent_lineage` only if `term.Parent` is empty.
  - Independent sessions keep ADR-0013's `fleet.parent_lineage` resolution unchanged.
- `fleet mail`:
  - Bound sub-agents remain addressable in the common registry by `lineage`, `name`, or `address`.
  - When closing an owner, `cmdClose` skips sending closure mail to `fleet.lifecycle=bound` children that are being torn down with their owner.

### 3. Teardown, cycle, and cascade-kill semantics

Partition `die_with_parent: true` children into **intentional** (`fleet.lifecycle=bound`) and **legacy** (`legacy-bound`: `die_with_parent: true` without `fleet.lifecycle=bound`):

- **`legacy-bound` children**: retain ADR-0013's fail-closed exit-`3` refusal on both `fleet close` and `fleet cycle` unless `--cascade` is explicitly passed.
- **`fleet close <owner>`**:
  - Allows intentional `fleet.lifecycle=bound` children to cascade-terminate with their owner without requiring `--cascade`, logging the torn-down bound children.
  - Still refuses with exit `3` if any `legacy-bound` child exists (or if live terminal inspection fails) unless `--cascade` is passed.
- **`fleet cycle <owner>`**:
  - Station `tryAutoCycle` uses a dedicated pre-check for live `fleet.lifecycle=bound` children that skips auto-cycling without incrementing ADR-0010 respawn backoff, waiting for bound children to finish rather than aborting them mid-flight.
  - Manual `fleet cycle <owner>` refuses with exit `3` while live `fleet.lifecycle=bound` children exist (naming them) unless `--keep-old` or `--cascade` is explicitly passed.
- **`fleet cycle <bound-child>`**:
  - Refused with exit `3` manually, and skipped by station auto-respawn. Bound sub-agents are ephemeral and non-cyclable; work requiring ~150k context cycling must use `fleet.lifecycle=independent`.

### 4. Caps, policy, and state hygiene

- Bound sub-agents increment `fleet.gen` and obey `--gen-cap` (default `2`), `--max-tabs`, and ADR-0004's no-commit / no-Worklog-write policy (a `gen 1` worker may spawn `gen 2` bound sub-agents; `gen 2` stops at the cap).
- Bound sub-agents do not create persistent `lineage/<id>.json` cycle history or `bridge/<id>.md` files (`cmdBridgeWrite` refuses `bound` sub-agent sessions with exit `2`); closing a bound session prunes its ephemeral mailbox on `fleet close` and during `station` reaping of closed bound sessions to prevent state-dir accumulation.
- Inherit `herdr.space` from the owner by default (with `--space` / `--no-space` override).

## Alternatives and consequences

- **Revert ADR-0013 globally (make `die_with_parent: true` the default again)**: re-introduces the orchestrator-respawn cascade-kill trap that broke long-running lineages on `t16`.
- **Introduce a separate registry or process manager for sub-agents**: splits visibility across two tools, breaks unified `fleet who`/`fleet discover`/`fleet tree`, and duplicates `station`.
- **Allow `fleet cycle` on bound sub-agents**: incompatible with `hc`'s immutable `Terminal.parent`; cycling would either detach the child into an orphan or kill it under its owner.
- **Consequence**: callers choose lifecycle explicitly by intent—default independent for durable lineages, `--bound` for on-demand sub-agents—while the common `station` registry tracks both and `legacy-bound` protections stay intact until no unlabeled `die_with_parent: true` terminals remain.

## Implementation surface

Implementation touches:

- `packages/fleet/internal/cli/cli.go`: `parseNewArgs` (`--bound`, `fleet.lifecycle` label), `cmdNew` (fail-closed live-owner validation), `cmdReport` (`term.Parent`-first routing for `bound`), `cmdTree` (`lifecycle` / `die_with_parent` fields and `[bound]` / `[legacy-bound]` markers), `cmdClose` (allow intentional `bound` teardown without `--cascade`, skip closure mail to torn-down bound children, keep exit-`3` guard for `legacy-bound`), `cmdCycle` (refuse cycling a `bound` child, refuse cycling an owner with live `bound` children unless `--keep-old`/`--cascade`), `dieWithParentChildren` (partition `bound` vs `legacy-bound`), and `printUsage`.
- `packages/fleet/internal/station/station.go`: `Peer` (`Lifecycle`, `DieWithParent`), `ListPeers` (populate fields from `hc` `Terminal`), `FilterScope` / `FilterPeers` (optional `--lifecycle` filter), and the budget monitor / `tryAutoCycle` (skip `bound` children; dedicated pre-check for live `bound` children that skips auto-cycling without incrementing ADR-0010 respawn backoff).
- `packages/fleet/internal/cli/cli_test.go` and `packages/fleet/internal/station/station_test.go`: unit and integration tests covering each decision above, proven red against `341c59d` before applying fixes.

## Evidence / History

- Related: [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md).
- ADR-0013 baseline commits: `209749d` (docs) and `341c59d` (feat), both on `origin/main`.
- Live fleet state verified prior to drafting this ADR: 3-session independent fleet `fl0-orchestrator-2` (`t22`, `lineage=orchestrator`, `parent=null`, `die_with_parent=false`) -> `fl1-coder-1` (`t20`, `lineage=fl0-coder-1`, `parent=null`, `die_with_parent=false`), `fl1-reviewer-1` (`t21`, `lineage=fl0-reviewer-1`, `parent=null`, `die_with_parent=false`).
- Owner directive (2026-12-24): confirm ADR-0013 lineage implementation, then draft a ready ADR restoring bound lifecycles for on-demand sub-agents/sessions reporting to a common registry (plan only, no implementation).
