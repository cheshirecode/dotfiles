# 0008: Script-first execution, ~150k context ceiling, and stateless respawn

Status: Accepted.

## Context

Long-running coding-agent sessions degrade in reliability and cost as context windows grow. Relying on in-session LLM compaction creates three failure modes:

1. **Lossy summarization**: compaction silently drops exact constraints, failing test output, or file/line evidence.
2. **Wasted LLM tokens**: polling loops, git/CI checks, handoff formatting, and routine dispatch waste model turns on work deterministic code handles instantaneously.
3. **In-memory state fragility**: keeping task progress, decisions, or coordination state only inside a chat transcript loses it whenever a session closes, crashes, or rotates.

Additionally, live WSL smoke testing confirmed `opencode` already exposes context token usage in its terminal status bar (e.g., `18.0K (2%)`), making deterministic threshold monitoring feasible across harnesses.

## Decision

1. **Hard ~150k token respawn ceiling (bounded compaction cushion, respawn at ceiling)**:
   - Default respawn threshold: `RESPAWN_TOKENS=150000` (configurable in `${XDG_CONFIG_HOME:-~/.config}/herdr-fleet/config`).
   - Instead of relying on LLM compaction to keep a session alive indefinitely, `fleet cycle` (Phase 3; renamed from `fleet keep` to avoid colliding with `hc keep`) closes an eligible idle session once its reported or parsed context usage reaches `RESPAWN_TOKENS` and spawns a fresh replacement tab sharing the same `fleet.lineage` label. Harnesses that support it may still enable bounded auto-compaction (`compaction.auto=true, tail_turns=10` per [ADR-0023 §2](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md)) as a cushion before reaching `RESPAWN_TOKENS`, never as a replacement for stateless respawn.
   - **Secondary OR-caps (extension).** `RESPAWN_TOKENS` is joined by two per-harness ceilings that recommend a cycle when they trip *first*, without disabling the token ceiling: `RESPAWN_TURNS` (default `25`) reads the real `opencode.db` assistant-turn count via `OpenCodeTurnCount` wired into telemetry (`f1db8da`; falling back to `term.Turn` only when absent), and `RESPAWN_STEPS` (default `40`) counts `PLANNER_RESPONSE` steps in the `agy` `transcript.jsonl`. A literal `0` disables either cap. Text `fleet telemetry` and the station report `reason`/`turns`/`steps` showing which cap tripped (`f1db8da`).
2. **Nothing durable in conversation memory**:
   - All durable state lives outside the LLM session:
     - **Worklog** (`worklog-memory` / vault): tasks, decisions, checkpoints, and evidence.
     - **Fleet state** (`${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/`): structured briefs, inter-session mail, task board, and lineage history.
     - **Git / worktrees**: code edits, diffs, and test logs.
   - A replacement session reconstructs its working context deterministically from those external sources via a generated brief—never from chat history or compaction summaries.
3. **Prioritize scripting over LLM tokens**:
   - Deterministic Go/shell code owns: terminal lifecycle, `fleet await` waits (turn finish, report arrival, GitHub CI checks via `gh`), git/test/lint execution, brief/handoff assembly, threshold detection, and state updates.
   - LLMs are invoked only for work that requires reasoning, synthesis, or code authoring. Never burn an LLM turn to poll, wait, parse structured JSON, or copy state between tools.
4. **Lightweight, local-first routing**:
   - Route tasks using deterministic rules first (role, explicit flags, file paths, `LANE_*` config tables, `HARNESS_<KEY>_*` settle/args profiles).
   - Per-harness startup quirks are configured explicitly (`HARNESS_OPENCODE_SETTLE=4`, `HARNESS_AGY_SETTLE=12`, `HARNESS_<KEY>_ARGS`), with a screen-fingerprint duplicate-send guard so slow-reporting TUIs never receive duplicate fallback sends.
   - Defer `ROUTER_CMD` (e.g., Ollama or another lightweight local router) until Phase 3 `fleet relay` hits unstructured prose that deterministic rules misroute (council 2026-12-23).

## Alternatives and consequences

- **Rely on harness auto-compaction**: simpler to leave enabled, but drops exact evidence unpredictably and compounds token cost over long sessions.
- **Store fleet history in a long-lived orchestrator's context**: turns the orchestrator into a single point of failure and pushes it past the 150k ceiling prematurely.
- **Use a frontier model for routing and polling**: increases latency and cost sharply when deterministic scripts or a small local router suffice.
- **Consequence for harness adapters**: Phase 3 `fleet cycle` reads token counts from `fleet telemetry` (each harness's native telemetry: status file, JSON event stream, or screen footer) and treats missing telemetry as `unknown` (never `0` or `ok`).

## Evidence / History

- Owner architectural directive (2026-12-23): respawn around 150k tokens to skip compaction; zero in-memory durability (Worklog/external state); script-first over LLM tokens; lightweight/local-first routing (e.g., Ollama or a similar local-first router).
- Live WSL smoke test (`opencode` + `agy` side by side in `herdr-core 0.1.23`): both booted cleanly (`oc_rc=0`, `agy_rc=0`), `opencode` reported `18.0K (2%)` in its footer, `agy` ran `fleet report "OK"`, and both closed cleanly.
