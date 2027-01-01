# Architecture Decision Records

Record Fleet architecture decisions here before implementation. ADRs 0015–0020
include lessons from `oc-herdr` and bash `herdr-fleet`/`herdr-agent` (`e912e96`).
[ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md)
maps them to the upstream design record.

**Goal.** Fleet runs software work continuously, learns from results, limits
token use and applies guards while unrelated work continues.

**Configuration.** Harnesses and lanes support `subscription_quota`, `api_key`,
`credits` and `local_free`. Probes distinguish absent from error. Set
machine-specific overrides such as `MAX_CMD_TABS` locally.

| ADR | Title | Status |
| --- | --- | --- |
| [0001](0001-herdr-core-transport-and-stateless-labels.md) | `herdr-core` (`hc`) transport and stateless atomic labels | Accepted |
| [0002](0002-model-and-harness-agnostic-launcher.md) | Model- and harness-agnostic launcher | Accepted |
| [0003](0003-status-silent-tui-delivery.md) | Status-silent TUI delivery protocol | Accepted |
| [0004](0004-lineage-generation-cap-and-no-commit-workers.md) | Lineage, generation cap, and no-commit workers | Accepted |
| [0005](0005-cross-platform-wsl2-and-xdg-isolation.md) | Cross-platform, WSL2, and XDG isolation | Accepted |
| [0006](0006-go-implementation-and-package-boundary.md) | Go implementation and standalone-ready package boundary | Accepted |
| [0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) | Phased roadmap for the fleet rebuild | Accepted |
| [0008](0008-script-first-context-budget-and-stateless-respawn.md) | Script-first execution, ~150k context ceiling, and stateless respawn | Accepted |
| [0009](0009-dumb-station-mail-and-scoped-hierarchy.md) | Dumb station mail daemon and scoped coordinator hierarchy | Accepted |
| [0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) | Non-disruptive respawn backoff and ready protocol | Accepted |
| [0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) | Worklog-paired respawn and 3 KB bridge memory cap | Accepted |
| [0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md) | Optimistic batch merge queue for multi-session worktrees | Accepted |
| [0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) | Ephemeral sessions, independent lifecycles, and lineage-keyed hierarchy | Accepted |
| [0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) | Bound lifecycles for on-demand sub-agents and common registry reporting | Accepted |
| [0015](0015-guarded-delivery-turn-gated-wait-and-session-contract.md) | Guarded delivery, turn-gated wait, and session contract | Accepted |
| [0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) | Hardened respawn: cutover, process guard, and storm limit | Accepted |
| [0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md) | Mail triage, long bodies, secret guards, and hook deadlines | Accepted |
| [0018](0018-governor-scopes-start-queue-and-supervision.md) | Governor scopes, start queue, and supervision | Accepted |
| [0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md) | Bounded storage, lifecycle log, deslop, and sweep | Accepted |
| [0020](0020-event-driven-dashboard-and-control-hardening.md) | Event-driven dashboard and control hardening (Phase 1 MVP) | Accepted |
| [0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) | Tab naming, non-LLM command tabs, and deterministic telemetry | Accepted |
| [0022](0022-two-phase-lineage-messaging-and-space-isolation.md) | Two-phase lineage messaging and per-space coordinator isolation | Accepted |
| [0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md) | Harness startup overhead, token budgets, and script-first loops | Accepted |
| [0024](0024-idle-child-close-todo-gate-and-unified-deferral.md) | Idle child close TODO gate and unified deferral | Accepted |
| [0025](0025-deterministic-harness-and-model-routing.md) | Deterministic harness and model routing | Accepted |
| [0026](0026-internal-fleet-kanban-board.md) | Internal fleet kanban board | Accepted |
| [0027](0027-seamless-cross-platform-fleet-updates.md) | Seamless cross-platform fleet updates | Accepted |
| [0028](0028-generic-provider-quota-and-balance-aware-routing-and-respawn.md) | Generic provider quota and balance-aware routing and respawn | Accepted |
| [0029](0029-cpu-first-mail-telemetry-and-worker-pinning.md) | CPU-first mail coalescing, WAL telemetry, and worker pinning | Accepted |
| [0030](0030-fleet-retro-skill-and-session-lessons.md) | `fleet-retro` skill and 2026-12-30/31 session lessons | Accepted |
| [0031](0031-in-place-station-reload-and-binary-restart-contract.md) | In-place station reload vs binary restart and `build_id` contract | Accepted |
| [0032](0032-orchestrator-guard-read-only-inspection-boundary.md) | Orchestrator pre-tool guard read-only inspection boundary | Accepted |
| [0033](0033-cmd-tab-deadline-watchdogs-and-push-ci-streaming.md) | Cmd-tab deadline watchdogs, report sender prefix, monotonic coalesce clock, and push-CI streaming | Accepted |
| [0034](0034-separate-pending-stores-and-unified-scan-feed.md) | Separate pending-work stores with unified read-only `pending.Scan` feed and `IDLE_COORDINATOR_NUDGE` | Accepted |
| [0035](0035-show-why-a-coordinator-has-paused.md) | Show why a coordinator has paused | Proposed |

## Format

Each ADR follows the repository's decision-record style:

- **Status**: `Proposed` | `Accepted` | `Superseded by NNNN`
- **Context**: the constraint or observed failure that forced a choice
- **Decision**: the concrete rule implemented by `fleet`, marking implemented vs planned
- **Alternatives and consequences**: rejected options and tradeoffs
- **Evidence / History**: commits, tests, or incidents backing the record
