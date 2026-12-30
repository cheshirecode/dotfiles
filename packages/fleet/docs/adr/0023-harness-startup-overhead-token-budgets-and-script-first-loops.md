# 0023: Harness startup overhead, token budgets, and script-first loops

Status: Accepted.

## Context

Live audits of `agy` and `opencode` v2 fleet sessions surfaced four recurring token- and turn-waste mechanisms that were not captured in a single architectural contract:

1. **Unmeasured per-harness startup baselines.** Root rule files (`AGENTS.md`/`CLAUDE.md` at ~12 KB), verbose skill frontmatter, and global MCP tool lists load on every turn before work begins, while bridge notes are already capped at 3,072 B (`ADR-0011`).
2. **Accumulation misread as cold start.** Observed `opencode` reviewer sessions around `89.5K` tokens were turn accumulation (~1.24K tokens/turn over 61 turns), not startup overhead; confusing the two risks pointless config churn instead of tuning compaction and `RESPAWN_TOKENS`.
3. **LLM polling and flicker loops.** Transient `blocked (permission)` OSC-7501 events from `permission.bash: {"*": "ask"}` tripped `hc wait`/`fleet await` early, inflated turn counters, and pushed `<hc>... is blocked (permission)</hc>` wakeups back into parent coordinators.
4. **Brief/lane MCP mismatch.** Briefing a `mechanic`/`coder` subagent whose prompt excludes MCP tools to call an MCP server burned 4 steps (~25K tokens) diagnosing an intentionally absent server.

## Decision

1. **Measured per-harness startup baselines.** Record concrete baselines rather than estimates when tuning prompts or respawn thresholds:
   - **`agy`:** ~`9.2K` tokens/turn always-present prompt overhead (~`37 KB`: ~`12.3 KB` root rule file + ~`15.6 KB` user skill frontmatter where `golang-*` accounts for `64.7%` + ~`8.2 KB` builtin skill frontmatter + ~`0.9 KB` lazy MCP tool names across `paper` and `worklog-memory`). Full MCP schemas load lazily on disk (`paper`: 49 tools, ~`75.8 KB`; `worklog-memory`: 8 tools, ~`5.1 KB`). Hook latency is `2.4–17.9 ms`.
   - **`opencode` v2:** `13.9K` tokens cold start in TUI (Code Mode defers tool schemas so 61 connected MCP tools cost ~0 at rest); `17.5K` headless with repo rule files (`13.8K` in an empty directory; skills add ~`+190` tokens).
   - **3,072 B bridge-memory cap across `HARNESS_ORDER`:** All five harnesses (`opencode`, `agy`, `claude`, `codex`, `gemini`; aligned with `config.DefaultHarnessOrder` in `aa4166a`) keep bridge notes and harness startup memory files at or under `3,072 B` (`ADR-0011`), verified mechanically by `fleet sweep` and `fleet doctor`.

2. **Token budget and respawn calibration.**
   - Keep `RESPAWN_TOKENS=150000` (`ADR-0008`) paired with bounded harness compaction (`compaction.auto=true, tail_turns=10` where supported) as a cushion before reaching `RESPAWN_TOKENS` — never as a replacement for stateless respawn ([ADR-0008 §1](0008-script-first-context-budget-and-stateless-respawn.md)).
   - Distinguish **turn accumulation** (expected in long review/coding loops) from **cold-start overhead** (measured with a 1-turn `"reply ok"` probe in a clean directory).
   - Keep repository rule files (`AGENTS.md`, `CLAUDE.md`) distinct from bridge notes: `HARNESS_MEMORY_FILES` covers bridge/startup memory files only, never repo-wide discipline docs. Keep hard invariants concise in root rule files and link long rationales from `docs/`.
   - Scope non-essential MCP servers (e.g., design-only `paper`) out of non-design worker sessions, and trim verbose skill frontmatter where a harness injects it every turn.

3. **Script-first execution loops and flicker-free permissions.**
   - **No LLM polling loops.** Status checks, CI waits, mail triage, bridge-size audits, and handoff assembly must use deterministic commands: `fleet await`, `fleet sweep`, `fleet mail inbox --text`, `fleet doctor`, and mechanical handoffs (`ADR-0008`, `ADR-0016`, `ADR-0019`).
   - **Separate allowlists from security guards.** On `opencode` v2, set `permission.bash` fallback `"*": "allow"` so ordinary shell calls never emit transient `blocked (permission)` OSC-7501 flickers that break `hc wait`/`fleet await` and inflate turn counters. Enforce destructive, secret, and coordinator no-edit boundaries inside fleet guard hooks and explicit `deny` rules instead.
   - **Match brief tools to lane capabilities.** Never assign MCP-dependent tasks to `mechanic`/`coder` lanes whose agent prompts declare MCP tools are not routed to them. Keep those briefs strictly file/CLI/shell-based (exact paths, gate commands, exit codes).
   - **Prefer headless verification when possible.** One-shot scripted checks (e.g., `opencode run --archived --format json`) return exit status and token usage without spending an interactive TUI turn.

4. **Contract tests and drift guards.**
   - Pre-tool hook tests must include real camelCase `agy` protojson payloads (`toolCall.args.Path`, `toolCall.args.CommandLine`) so harness schema drift fails CI instead of failing closed in live orchestrators.
   - Track repo-owned defaults vs machine-local tuning separately; never commit local home paths, usernames, or asset IDs into shared ADRs or skill docs.

## Alternatives and consequences

- **Blanket `permission.bash: {"*": "ask"}` with TUI auto-accept:** Rejected. Even ~100 ms auto-accept creates a `working -> blocked -> working` flicker that ends `hc wait` and wastes coordinator turns.
- **Listing `AGENTS.md`/`CLAUDE.md` in `HARNESS_MEMORY_FILES`:** Rejected. Discipline files (~12 KB) are repo-scoped rules, not ephemeral 3 KB bridge notes; mixing them breaks cap semantics.
- **Raising `RESPAWN_TOKENS` instead of fixing startup/flicker waste:** Rejected. Larger windows increase per-turn cost and latency while hiding turn-inflation bugs.
- **Consequence:** Operators measure cold start before editing configs, enforce safety via hooks/deny rules rather than interactive permission prompts, and keep `fleet` loops mechanical across all five harnesses.

## Evidence / History

- Live `agy` and `opencode` v2 audits (2026-12-24): `t3n` flicker reproduction vs `t3j` clean control; `fl1-reviewer-1` `89.5K` turn-61 telemetry; `opencode run --archived --format json` cold-start ablation; `agy` hook latency and `Path` fail-closed reproduction.
- Builds on [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) (`RESPAWN_TOKENS`, script-first), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (3 KB bridge cap), [ADR-0015](0015-guarded-delivery-turn-gated-wait-and-session-contract.md) (guarded delivery), [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (respawn hardening), [ADR-0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md) (hooks/mail), and [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md) (`fleet sweep`).
