# 0007: Phased roadmap aligned with `apps/fleet`

Status: Accepted.

## Context

The Google Drive overview `apps/fleet` describes a broad surface covering session management, multi-session coordination, autonomous controls, a web dashboard (`Herdr Hollow`), background supervision, and self-updates. Building all four layers at once would stall delivery and risk unverified abstractions before real day-to-day usage tests the core workflow.

## Decision

Deliver `fleet` in four explicit phases, each gated by unit/contract tests and live `herdr-core` verification:

### Phase 1 — Core Sessions, Launcher & Structured Briefs *(current)*
- `fleet doctor`, `fleet setup [--dry-run]`
- `fleet new` (`--role`/`--lane`, `--harness`, `--model`, `--brief <file>`, `--name`, `--cwd`, `--on`, `--parent`, `--worktree`, `--outlive`, `--label K=V`, `--gen-cap`, `--max-tabs`, `--json`)
- `fleet ls [--all] [--json]`, `fleet get <name>`, `fleet read <name> [--lines N]`, `fleet send <name> <msg...>`, `fleet stop <name>`, `fleet close <name>`
- `fleet report <msg...>`, `fleet gen`, `fleet agent-exec`
- Canonical templates (`fleet-orchestrator`, `fleet-coder`, `fleet-reviewer`, `fleet-mechanic`) with `command: fleet agent-exec`
- Structured `--brief` parser recognizing `Goal`, `Done when`, `Report to`, and `Limits` headings while preserving full brief text
- Stateless storage (`hc` labels only); zero external Go dependencies

### Phase 2 — Coordination *(partially implemented per council 2026-12-23)*
- Durable state under `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/` *(deferred until contention audit)*
- `fleet tree` + atomic `fleet.lineage` label: parent/child hierarchy across sessions *(implemented)*
- `fleet await`: thin wrapper over `hc wait` and `gh pr checks --watch` / `gh run watch` — see [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) *(implemented)*
- `fleet telemetry <name> [--json]`: pluggable per-harness probe (`opencode` footer tokens; `agy` `state: unknown`) *(implemented)*
- `--worklog-context <file>`: deterministic brief hydration from `worklog-context/v1` JSON *(implemented)*
- `fleet mail send|inbox|ack`, `fleet station serve|start|stop|status`, and scoped `fleet who` / `fleet discover`: designed in [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) *(next deliverable)*
- `fleet task add|ls|claim|done`: deferred (Worklog owns durable tasks)

### Phase 3 — Resilience & Controls *(planned)*
- `fleet cycle --tab` (renamed from `fleet keep` to avoid colliding with `hc keep`): deterministic respawn around `RESPAWN_TOKENS=150000` to skip LLM compaction, seeded from Worklog/external state — see [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md)
- `fleet rules`, `fleet steer`: standing rules enforced via agent hooks
- `fleet docs find <words>`: repository check lookup
- `fleet supervise`, `fleet relay`: background service restoration and GitHub review/CI notices (deterministic `LANE_*` routing first; `ROUTER_CMD` deferred per council 2026-12-23)

### Phase 4 — Dashboard, Distribution & Extraction *(planned)*
- `fleet serve --tab --open`: web dashboard (stdlib `net/http` + SSE)
- `fleet update [--check]`: release-channel updates
- Optional extraction of `packages/fleet/` to standalone `cheshirecode/fleet` via `git subtree split`

## Alternatives and consequences

- **Big-bang implementation (Phases 1–4 together)**: delays replacing the bash prototype and mixes unvalidated state schemas with proven Phase 1 transport.
- **Keep `apps/fleet` as Claude/Codex-only**: violates ADR-0002; every phase remains harness- and model-agnostic.

## Evidence / History

- Source vision: Google Drive `apps/fleet` (accessed 2026-12-23).
- Prior shipped baseline: `e912e96` (bash `herdr-fleet`/`herdr-agent`), superseded by Phase 1 Go implementation.
