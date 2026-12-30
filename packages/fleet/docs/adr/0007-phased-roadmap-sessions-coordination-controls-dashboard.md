# 0007: Phased roadmap for the fleet rebuild

Status: Accepted.

## Context

The predecessor `apps/fleet` prototype (an earlier, unpublished implementation; its planning overview was a private document, since retired) covers a broad surface: session management, multi-session coordination, autonomous controls, a web dashboard (`Herdr Hollow`), background supervision, and self-updates. Building all four layers at once would stall delivery and risk unverified abstractions before real day-to-day usage tests the core workflow.

## Decision

Deliver `fleet` in four explicit phases, each gated by unit/contract tests and live `herdr-core` verification:

### Phase 1 - Core Sessions, Launcher & Structured Briefs *(shipped)*
- `fleet doctor`, `fleet setup [--dry-run]`
- `fleet new` (`--role`/`--lane`, `--harness`, `--model`, `--brief <file>`, `--name`, `--cwd`, `--on`, `--parent`, `--worktree`, `--outlive`, `--label K=V`, `--gen-cap`, `--max-tabs`, `--json`)
- `fleet ls [--all] [--json]`, `fleet get <name>`, `fleet read <name> [--lines N]`, `fleet send <name> <msg...>`, `fleet stop <name>`, `fleet close <name>`
- `fleet report <msg...>`, `fleet gen`, `fleet agent-exec`
- Canonical templates (`fleet-orchestrator`, `fleet-coder`, `fleet-reviewer`, `fleet-mechanic`) with `command: fleet agent-exec`
- Structured `--brief` parser recognizing `Goal`, `Done when`, `Report to`, and `Limits` headings while preserving full brief text
- Stateless storage (`hc` labels only); zero external Go dependencies

### Phase 2 - Coordination *(implemented)*
- Durable state under `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/` *(implemented)*
- `fleet tree` + atomic `fleet.lineage` label: parent/child hierarchy across sessions *(implemented)*
- `fleet await`: thin wrapper over `hc wait` and `gh pr checks --watch` / `gh run watch` - see [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) *(implemented)*
- `fleet telemetry <name> [--json]`: pluggable per-harness probe *(implemented)*
- `--worklog-context <file>`: deterministic brief hydration from `worklog-context/v1` JSON *(implemented)*
- `fleet mail send|inbox|ack`, station daemon, ready/busy leases, and bridge notes: [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) *(implemented)*
- Scoped `fleet who` / `fleet discover` hierarchy filtering *(implemented)*
- `fleet board`: internal fleet kanban board ([ADR-0026](0026-internal-fleet-kanban-board.md)); Worklog retains durable tasks *(implemented)*

### Phase 3 - Resilience & Controls *(partially implemented)*
- `fleet merge` batch landing + Option B `enqueue --commit` + escalation mail: [ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md) *(implemented; `tip_sha`/`merging` status unimplemented)*
- Guarded delivery, turn-gated waits, and session contract: [ADR-0015](0015-guarded-delivery-turn-gated-wait-and-session-contract.md) *(Proposed)*
- Hardened respawn (cutover, process guard, storm limit): [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) *(Proposed)*
- Mail triage, bodies store, secret guards, and hook deadlines: [ADR-0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md) *(Proposed)*
- Governor scopes, FIFO start queue, and supervision: [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) *(Proposed)*
- Bounded storage, lifecycle log, deslop, and sweep: [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md) *(Proposed)*

### Phase 4 - Dashboard, Distribution & Extraction *(in progress)*
- Read-only `fleet serve` Phase 1 MVP dashboard (`ce8f33e`, stdlib `net/http` + SSE + `board.ReadSnapshotOnly`): [ADR-0020](0020-event-driven-dashboard-and-control-hardening.md) *(Phase 1 Accepted; Phase 2 deferred)*
- Seamless updates & reload: [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) *(Proposed; `BuildID` + `schema_version: 1` shipped `b9ab6d9`)*
- Optional extraction of `packages/fleet/` to standalone `cheshirecode/fleet` via `git subtree split` *(planned)*

## Source-ADR disposition table

Each applicable upstream design record (the numbered sources behind ADRs 0015-0020) maps to the fleet ADR that carries its decisions; the rest are deferred, rejected, historical, or out of scope for `fleet`. The `Source` numbers are planning records in the maintainer's private `worklog-memory` vault — durable worklog entries, not files in this repository — cited here by record number and slug.

| Source | Fleet | Disposition |
| --- | --- | --- |
| 0001 one-executable | 0006 | Mapped: one `fleet` binary replaces bash scripts. |
| 0002 terminal-host-inventory | 0001 | Mapped: `hc` is the live terminal inventory. |
| 0003 one-local-proxy-per-remote-session | 0001 | Deferred: remote proxying waits for Phase 3 transport work. |
| 0004 remote-state-from-turn-events | 0001 | Deferred: remote sessions arrive with the proxy design. |
| 0005 structured-output-and-exit-codes | 0015 | Mapped: JSON contract and exit codes. |
| 0006 explicit-account-and-runtime-credentials | Deferred | Credentials are machine-local config, not a fleet decision. |
| 0007 terminal-workspace-placement | 0001 | Historical: placement belongs to `hc`/desktop, not fleet. |
| 0008 bulk-and-destructive-action-limits | 0015 | Mapped: bulk and close guards. |
| 0009 test-layers | Historical | Repo test discipline (tests/run.sh) owns layering. |
| 0010 recovery-after-restart | 0010 | Mapped: recovered shells and station restart. |
| 0011 long-poll-and-outages | 0015 | Deferred: remote long-poll waits for the proxy design. |
| 0012 mechanical-first | 0008 | Mapped: script-first execution. |
| 0013 ranked-build-workspace | 0012 | Mapped: worktree ranking feeds the merge queue. |
| 0014 event-driven-dashboard | 0020 | Mapped: SSE snapshot hub. |
| 0015 local-and-connected-machine-launch | 0002 | Mapped: launcher resolution. |
| 0016 target-and-state-selection | 0015 | Mapped: one target resolution path. |
| 0017 turn-gated-wait-and-await | 0015 | Mapped: turn-gated wait. |
| 0018 guarded-terminal-delivery | 0015 | Mapped: single guarded `deliver`. |
| 0019 change-request-relay | Deferred | Phase 3 `fleet relay` work, not yet designed for fleet. |
| 0020 event-driven-credential-monitor | Deferred | Credential monitors stay machine-local. |
| 0021 diagnostics-and-safe-fixes | 0018 | Mapped: `fleet doctor --fix` non-lossy fixes. |
| 0022 dashboard-token-and-cookie | 0020 | Mapped: token refresh page and Host check. |
| 0023 dashboard-action-routing | 0020 | Mapped: allowlisted `/api/act`. |
| 0024 read-only-diagnostics-drawer | 0020 | Mapped: read-only `/api/settings`. |
| 0025 pixel-garden-and-one-key-answers | Rejected | Cosmetic polish, no architectural decision for fleet. |
| 0026 single-thread-server-client | Deferred | Thread-agent server design not yet adopted. |
| 0027 object-store-release-channel | Deferred | Release channel is a distribution problem, not fleet core. |
| 0028 desktop-dashboard-shell | 0020 | Deferred: desktop shell wrapper around the same routes. |
| 0029 checks-guards-and-server-ci | Historical | Repo CI/test lanes already enforce this shape. |
| 0030 typed-json-output | 0015 | Mapped: superseded by the generated-schema design. |
| 0031 keeper-respawns-hook-tabs-before-compaction | 0016 | Mapped: pre-compaction respawn. |
| 0032 session-tracking-by-lineage | 0013 | Mapped: lineage-keyed identity; log layout in 0019. |
| 0033 mail-between-sessions | 0017 | Mapped: store-and-forward mail. |
| 0034 agents-learn-controller-from-a-skill | 0002 | Mapped: templates and skill carry the CLI. |
| 0035 control-plane-and-autonomous-sessions | 0009 | Mapped: station as the control plane. |
| 0036 session-contract-brief-and-report | 0015 | Mapped: brief headings and report contract. |
| 0037 supervision-of-children | 0018 | Mapped: state edges to the parent. |
| 0038 governor-limits | 0018 | Mapped: person-owned limits. |
| 0039 work-board | 0026 | Mapped: internal fleet kanban board (`fleet board`). |
| 0040 relation-graph-in-dashboard | 0020 | Deferred: board/graph view after the core dashboard. |
| 0041 doc-token-budget | 0019 | Mapped: doc budget checker. |
| 0042 sub-agent-or-managed-session | 0014 | Mapped: bound lifecycles for sub-agents. |
| 0043 service-manager-supervises-controller-services | 0018 | Mapped: supervise tick owns services. |
| 0044 one-binary-one-library-per-mechanism | 0006 | Mapped: package boundary per mechanism. |
| 0045 resources-access-and-storage | 0019 | Mapped: state layout and bounds. |
| 0046 session-scopes | 0018 | Mapped: hierarchical scope labels. |
| 0047 coordinators-only-delegate | 0004 | Mapped: no-edit coordinator policy; hook in 0017. |
| 0048 one-queue-for-ship-and-release | 0012 | Deferred: merge queue covers landing; release queues later. |
| 0049 mail-triage | 0017 | Mapped: kinds and re-ring ladder. |
| 0050 no-file-only-grows | 0019 | Mapped: rotation and retention bounds. |
| 0051 unindexed-build-folders-and-warm-worktrees | Historical | Build-tree hygiene is repo-level, not fleet. |
| 0052 dashboard-fun-from-real-events | Rejected | Presentation detail, no architectural rule. |
| 0053 flexible-minimap | Rejected | Presentation detail. |
| 0054 thread-caller-identity | Deferred | Thread identity arrives with thread-agent support. |
| 0055 second-client-in-a-desktop-virtual-machine | Rejected | Second-client topology out of scope for fleet. |
| 0056 mail-text-for-readers | 0017 | Mapped: compact text view. |
| 0057 server-platform-test-client-container | Historical | Test-harness detail of the source project. |
| 0058 respawn-cost | 0016 | Mapped: lean handoff and per-lineage threshold. |
| 0059 coordinator-checks-in-controller | 0018 | Mapped: close checks in the supervisor. |
| 0060 task-prerequisites | 0026 | Mapped: card `depends_on` / `blockers` in `fleet board`. |
| 0061 mail-task-link | 0026 | Mapped: `worklog_slug` / board linkage (ref_id pending). |
| 0062 one-search | Deferred | `fleet docs find` is planned, not designed. |
| 0063 no-tab-ends-while-a-tool-runs | 0016 | Mapped: process-tree work guard. |
| 0064 model-routing-measured | 0025 | Mapped: deterministic harness/model routing (`fleet route`). |
| 0065 start-queue | 0018 | Mapped: FIFO start queue. |
| 0066 streams | 0018 | Mapped: parked streams and wake. |
| 0067 mail-body-reference | 0017 | Mapped: bodies store and pointer parser. |
| 0068 keeper-respawns-thread-agent-tabs | 0016 | Mapped: thread-agent respawn rules. |
| 0069 thread-agent-thread-names | Historical | Naming detail of the source harness. |
| 0070 coordinator-no-edit | 0017 | Mapped: steer hook refuses coordinator writes. |
| 0071 nursery-warning-gate | Deferred | Sub-agent gating waits for bound-session rollout. |
| 0072 doc-reference-check | 0019 | Mapped: link resolution in the doc budget. |
| 0073 generated-cli-json-contract | 0015 | Mapped: generated response schemas. |
| 0074 stream-wake-from-the-tick | 0018 | Mapped: tick wakes parked streams. |
| 0075 relay-events-to-streams | 0018 | Mapped: relay mails to tab-less streams. |
| 0076 local-tab-budgets | 0018 | Mapped: scope budget caps. |
| 0077 lifecycle-log | 0019 | Mapped: one log layout in pieces. |
| 0078 identity-token-cache | Deferred | Identity caching is machine-local. |
| 0079 trim-tools-measured | 0019 | Mapped: row/prose caps, no trim tool. |
| 0083 rules-registry | Deferred | Standing rules registry is a later control-plane piece. |
| 0085 keep-only-referenced-files | 0019 | Mapped: reference graph worklist. |
| 0086 work-records | 0011 | Mapped: work records live in Worklog. |
| 0088 one-doc-trim-run | 0019 | Mapped: `--trim` worklist plus judgment. |
| 0089 capacity-notice | 0018 | Mapped: capacity notice step. |
| 0090 steer-notice | 0017 | Mapped: person-steer notice to the parent. |
| 0091 strong-tier-default | 0025 | Mapped: lane tier defaults in deterministic routing. |
| 0092 keeper-storm-guard | 0016 | Mapped: 4/hour storm guard and stops. |
| 0093 state-layout-and-lookup | 0019 | Mapped: single state layout and stable keys. |
| 0094 keeper-trace-and-missed-replacements | 0016 | Mapped: hold trace and doctor rows. |
| 0095 coordinator-loop-in-supervisor | 0018 | Mapped: coordinator loop in the tick. |
| 0096 respawn-size-check | 0016 | Mapped: startup-size pre-check. |
| 0097 dashboard-keeper-and-board | 0020 | Mapped: keeper marks and board view. |
| 0098 keeper-follows-live-session | 0016 | Mapped: live rebind. |
| 0101 auto-start | 0018 | Mapped: auto-start of marked tasks. |
| 0102 start-set-per-role | Deferred | Start sets wait for role-based launching. |
| 0103 work-move | 0018 | Mapped: journaled worker move. |
| 0105 mechanical-sweep | 0019 | Mapped: note and store sweep budgets. |
| 0106 retrospective | Deferred | Retrospective cadence is a process, not an ADR rule. |
| 0107 secret-guards | 0017 | Mapped: secret boundary guards. |
| 0108 review-rounds | Deferred | Review rounds are the repo's pr-review process. |
| 0109 hook-read-deadline | 0017 | Mapped: bounded hook read deadlines. |
| 0110 hook-warning | 0017 | Mapped: installer warning on managed hook changes. |
| 0111 local-build-disk-space | Historical | Build-disk hygiene is repo-level. |
| 0112 revive-a-lineage | 0016 | Mapped: `fleet revive`. |
| 0113 keeper-state-transitions | 0016 | Mapped: eligibility, hold, and cutover tables. |
| 0114 replacement-permission-mode | 0016 | Deferred: replacement permission modes arrive with adopt support. |
| 0115 dashboard-wait-notifications | 0020 | Mapped: `/waits` and native notifications. |
| 0116 lineage-start-arguments | 0018 | Mapped: queue entries carry start arguments. |

Unused source numbers (no record): `0080–0082`, `0084`, `0087`, `0099–0100`, `0104` — no decision inferred.

## Alternatives and consequences

- **Big-bang implementation (Phases 1-4 together)**: delays replacing the bash prototype and mixes unvalidated state schemas with proven Phase 1 transport.
- **Keep the predecessor prototype's Claude/Codex-only scope**: violates ADR-0002; every phase remains harness- and model-agnostic.

## Evidence / History

- Source vision: planning overview of the predecessor `apps/fleet` prototype (private document, retired; scope summarized in Context).
- Prior shipped baseline: `e912e96` (bash `herdr-fleet`/`herdr-agent`), superseded by Phase 1 Go implementation.
- ADRs 0015-0020 added (2026-12-24) from the upstream design record; disposition table above records where each source design landed.
