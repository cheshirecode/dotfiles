# Architecture Decision Records

Every architectural choice in `fleet`—including lessons carried forward from the removed `oc-herdr` prototype and the first bash `herdr-fleet`/`herdr-agent` implementation (`e912e96`)—is recorded here before implementation changes.

| ADR | Title | Status |
| --- | --- | --- |
| [0001](0001-herdr-core-transport-and-stateless-labels.md) | `herdr-core` (`hc`) transport and stateless atomic labels | Accepted |
| [0002](0002-model-and-harness-agnostic-launcher.md) | Model- and harness-agnostic launcher | Accepted |
| [0003](0003-status-silent-tui-delivery.md) | Status-silent TUI delivery protocol | Accepted |
| [0004](0004-lineage-generation-cap-and-no-commit-workers.md) | Lineage, generation cap, and no-commit workers | Accepted |
| [0005](0005-cross-platform-wsl2-and-xdg-isolation.md) | Cross-platform, WSL2, and XDG isolation | Accepted |
| [0006](0006-go-implementation-and-package-boundary.md) | Go implementation and standalone-ready package boundary | Accepted |
| [0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) | Phased roadmap aligned with `apps/fleet` | Accepted |
| [0008](0008-script-first-context-budget-and-stateless-respawn.md) | Script-first execution, ~150k context ceiling, and stateless respawn | Accepted |
| [0009](0009-dumb-station-mail-and-scoped-hierarchy.md) | Dumb station mail daemon and scoped coordinator hierarchy | Accepted |
| [0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) | Non-disruptive respawn backoff and ready protocol | Accepted |
| [0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) | Worklog-paired respawn and 3 KB bridge memory cap | Accepted |
| [0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md) | Optimistic batch merge queue for multi-session worktrees | Accepted |
| [0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) | Ephemeral sessions, independent lifecycles, and lineage-keyed hierarchy | Accepted |
| [0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) | Bound lifecycles for on-demand sub-agents and common registry reporting | Accepted |

## Format

Each ADR follows the repository's decision-record style:

- **Status**: `Proposed` | `Accepted` | `Superseded by NNNN`
- **Context**: the constraint or observed failure that forced a choice
- **Decision**: the concrete rule implemented by `fleet`
- **Alternatives and consequences**: rejected options and tradeoffs
- **Evidence / History**: commits, tests, or incidents backing the record
