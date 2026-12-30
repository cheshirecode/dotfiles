# 0004: Lineage, generation cap, and no-commit workers

Status: Accepted.

## Context

Unbounded recursive delegation ("an orchestrator spawns an orchestrator spawns an orchestrator") burns tokens, creates orphan trees, and makes review ownership impossible.

In addition, prior measurements (eight blocked dispatches, recorded under the `herdr-mod` task in the `worklog-memory` vault) showed that MCP tool routing is primary-agent-scoped: in-process Task lanes see MCP server names but cannot call their tools, and shared Worklog persistence is not isolated by git worktrees. Allowing workers to commit directly or write to the vault causes race conditions and unreviewed history.

## Decision

1. Track recursion depth via the `fleet.gen` label (`0` when unset, `parent + 1` on spawn). Refuse `fleet new` with exit code `3` when the caller's `fleet.gen >= --gen-cap` (default `2`).
2. Enforce a no-commit policy on all worker lanes (`fleet-coder`, `fleet-mechanic`, `fleet-reviewer`) and on `fleet-orchestrator`: children leave changes in their assigned working directory or scratch worktree and report back. Only the parent session verifies, ports, commits by concern, and performs vault/MCP writes.
   - **Amendment (Option B, `f753041`, `ccd8731`):** isolated `fleet/<name>` worktree lanes may auto-commit **only** to their assigned `fleet/<name>` branch and enqueue via `fleet merge enqueue --commit` ([ADR-0012](0012-optimistic-batch-merge-queue-for-multi-session-worktrees.md)); committing or pushing directly to `main` remains forbidden.
3. Preserve pairing-header discipline in lane templates: each `fleet-<role>.md` explicitly states its counterpart role and policy delta (`never commit`, or branch-commit only to `fleet/<name>` for isolated worktree lanes).
4. Embed the report contract in every launched task:
   `Report when done or stuck: fleet report "<result or blocker>". Write long findings to a file and send its path.`
5. `fleet report` resolves the caller's parent via `fleet.parent_lineage` (matched to the unique live non-retired terminal carrying that `fleet.lineage`), falling back to `hc get $HC_TERMINAL_ID --json` `parent` only when `fleet.parent_lineage` is unset. Calling `fleet report` when no live parent (or ambiguous live parents) exists fails clearly with exit code `3`. *(Amended by [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) §2 and [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md) §1: two-phase lineage messaging replaces the synchronous exit-`3` parent check.)*
6. Optionally enforce concurrent session caps via `--max-tabs <N>` (from flag or `MAX_TABS` config) at launch time, failing before spawning when the limit of live `fl*` terminals is reached.
7. Sessions have independent lifecycles by default (`hc run --no-parent --outlive-parent`); `--die-with-parent` is explicit opt-in only. Logical parent-child hierarchy lives in `fleet.parent_lineage` labels, and `fleet close` / `fleet cycle` fail closed (exit `3`) before killing a terminal that still has live `die_with_parent: true` children. *(Amended by [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) §3: bound sub-agent close-refusal rules.)*

## Alternatives and consequences

- **Workers commit to branches**: adds commit-message/identity drift and complicates porting into the primary checkout; leaving edits in a worktree lets the parent inspect one clean diff and commit by concern.
- **No generation cap**: allows accidental fork bombs across autonomous orchestrators.
- **Allow children to write Worklog directly**: violates the measured MCP capability boundary and risks concurrent vault conflicts.

## Evidence / History

- `docs/decisions/portable-loop-engineering.md`: parent-serialized persistence and worktree non-isolation of Worklog.
- `worklog-memory` vault task `herdr-mod` and commit `e912e96`: measured gen-cap refusal (exit 3) and parent->child `report` delivery against real `herdr-core 0.1.23`.
