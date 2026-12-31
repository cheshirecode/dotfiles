# 0028: Generic provider quota and balance-aware routing and respawn

Status: Accepted. `BUDGET_AWARE_HEURISTIC` defaults to off (`0`).

## Context

`fleet` needs a single, opt-in provider-budget contract shared by routing (`fleet route`, `routeSpawn`), respawn (`fleet cycle`, station auto-respawn), and coordinator quota failover (`Server.CheckQuota`). Provider probes must separate probe health from budget state and never block spawns or expose secrets.

**Boundaries:**
- [ADR-0025](0025-deterministic-harness-and-model-routing.md): zero-LLM routing and 6-level precedence (flags and labels always win).
- [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md): idle-only auto-respawn and `ready-to-cycle`/`busy` leases.
- [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md): cutover safety, checkpoint gate (F1), and storm limits.

## Decision

### 1. Coordinator quota loop (`HERDR_QUOTA_LOOP=1`)

- `Server.CheckQuota` runs every `DefaultQuotaInterval` (`60s`) on idle/done coordinators.
- **Gemini thresholds:** `ok` fraction `<= 0.10` fails over to the first alternative in `HARNESS_ORDER` (`QuotaFailoverModel` derives from `router.OpenCodeModelForLane("orchestrator", "")`). `ok` fraction `> 0.15` plus passing `handbackPreflightScript` hands back to the primary harness. Non-`ok` probes (`absent`, `broken`, `unknown`, `stale`) never trigger failover or handback.
- **Pin guard (F3):** `CheckQuota` does not infer failover or handback from a live non-primary harness label when no explicit persisted failover latch exists for that lineage. Explicit non-primary selections (e.g., Claude) stay put on healthy and exhausted Gemini snapshots.
- **Cooldown guard (F4):** per-lineage `DefaultQuotaCooldown` (`10m`, persisted in `last_cutover_at` under `config.StateDir`, negative disables) suppresses flapping across repeated full threshold crossings.
- **Checkpoint gate (F1):** `cmdCycle` refuses to launch a replacement or retire the predecessor without a usable bridge note or explicit `--brief` / `--worklog-context` (override with `--force`). See [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md).

### 2. Generic provider-budget contract

- `internal/quota` defines `ProviderBudgetSnapshot` (distinct from `station.BudgetSnapshot` context telemetry):
  - **Identity:** logical provider and pool (e.g., `gemini` for `agy`, `openrouter` for `opencode`, `anthropic` for `claude`, `openai` for `codex`).
  - **Units:** `kind: "percent"` (`remaining_fraction`, optional `window`, `reset_time`, `buckets[]`) and `kind: "balance"` (`remaining_amount`, optional `spend_cap`, `currency`, `period_reset`).
  - **Four-state orthogonality:** `probe_state` (`ok` | `broken` | `absent` | `unknown`) is separate from `budget_state` (`ok` | `low` | `exhausted`, valid only when `probe_state == "ok"`). Snapshots older than `max_age` (default `2 × 60s`) are treated as non-actionable `unknown`.
  - **Secrets:** balance probes (including OpenRouter) read keys via env/secret helpers and never log or emit credentials.
- `GET /quota` (F6) exposes cached `provider_budget_snapshots` (including OpenRouter when configured) alongside `gemini`, `failed_over`, and `budget_mode`.
- `config` supports per-provider `BUDGET_<PROVIDER>_{FAILOVER,HANDBACK,MAX_AGE}` keys. Absent balance thresholds leave a provider `absent` (never fabricated `ok`).

### 3. Shared opt-in heuristic (`BUDGET_AWARE_HEURISTIC`)

- Default `"0"` (`BudgetModeOff`). `"shadow"` (`BudgetModeShadow`) records advisory decisions without mutating choice or blocking respawn. `"1"`/`"true"`/`"on"` (`BudgetModeEnforce`) enforces routing fallback and exhausted-budget deferral.
- **Routing (`router.Resolve`, `cmdRoute`, `routeSpawn`):** consumes cached snapshots from station `GET /quota` with no live probe or LLM call. Explicit flags/labels (Levels 1–2) always win with a non-fatal warning on exhaustion.
- **Respawn / `fleet doctor`:** `fleet cycle` and station auto-respawn defer cleanly on exhausted budget without advancing ADR-0010 backoff or tripping `StormGuard`; `fleet doctor` reports consumer-vantage quota state via `ProbeGeminiQuota`.

## Open gaps / non-goals

- Keep `BUDGET_AWARE_HEURISTIC=0` by default until a shadow-mode soak completes at least one full refill cycle with zero spurious non-`ok` recommendations, `< 2%` operator-disputed recommendations, and zero flapping.
- Generic per-provider coordinator failover/handback latches (beyond the Gemini loop) and multi-step fallback after a failed stand-in remain pending.
- Automatic provider transcript/task checkpointing and post-delivery completion acknowledgment remain pending.
- Worker lanes support exhaustion deferral, not automatic cross-harness failover.
- Live probes inside `router.Resolve` and auto-enabling the heuristic from credential presence are non-goals.

## Evidence

- `d16027c`, `aa4166a` (quota loop wiring, `GET /quota`, `fleet cycle --harness/--model/--allow-below-threshold`, router-derived failover model, `DefaultHarnessOrder` alignment).
- `78f4571`, `9b809a0`, `75b8047`, `94d240f`, `caa9cdc` (`ProviderBudgetSnapshot`, `BUDGET_AWARE_HEURISTIC` in station/`doctor`/`router.Resolve`/`cmdRoute`/`routeSpawn`).
- `38f793c`, `d9893c2`, `8f80920`, `3f84782`, `bb6cfc1`, `09bcca7` (staleness + exhaustion deferral, balance model, `HANDBACK_BRIDGE_LINEAGE`, OpenRouter balance probe, per-provider env config).
- `e17b733` (F6: expose cached `provider_budget_snapshots` on `GET /quota`).
- `8408517` (F1: refuse `cmdCycle` without usable bridge checkpoint or brief).
- `a7b8de3` (F3/F4: explicit-pin guard and `DefaultQuotaCooldown` in `CheckQuota`).
- Related: [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md), [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md), [ADR-0025](0025-deterministic-harness-and-model-routing.md).
