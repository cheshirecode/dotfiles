# 0028: Generic provider quota and balance-aware routing and respawn

Status: Accepted (core contract, OpenRouter balance adapter, env config parser, and station/router/CLI wiring shipped; `BUDGET_AWARE_HEURISTIC=0` stays off by default until the shadow-mode soak completes).

## Context

`fleet` enforces provider quota awareness in the station's coordinator failover/handback loop (`packages/fleet/internal/station/station.go`, `Server.CheckQuota`). Recent landings (`d16027c`, `aa4166a`) closed the original wiring bugs in that loop:

- `cmdStation serve` wires `serveOpts.QuotaFunc` when opted in via `HERDR_QUOTA_LOOP=1` (`cli.go`).
- `GET /quota` exposes live quota/failover status (`station.go`).
- `fleet cycle` accepts `--harness`, `--model`, and `--allow-below-threshold` (`cli.go`).
- `QuotaFailoverModel` derives from `router.OpenCodeModelForLane("orchestrator", "")` (`station.go`) rather than a hardcoded duplicate.
- `handbackPreflightScript` resolves via `HERDR_HANDBACK_PREFLIGHT`, `PATH`, `<home>/bin`, or repo walk (`station.go`).
- Cross-harness failover order aligns with `config.DefaultHarnessOrder` / `router.DefaultHarnessOrder` (`aa4166a`).

Three architectural gaps remain before flipping any fleet-wide budget heuristic on by default:

1. **Single-provider, single-unit model.** `packages/fleet/internal/quota/quota.go` models only Gemini percentage buckets (`QuotaSnapshot.GeminiMinFraction`, parsed from `agy usage --output-format json`), not credit/balance providers (e.g., OpenRouter / `opencode`).
2. **Routing and respawn do not share a budget signal.** `router.Resolve` (`packages/fleet/internal/router/router.go`) selects purely from ADR-0025 precedence, keywords, and `PATH`. `fleet route`, `routeSpawn`, and `cmdCycle` do not consult a shared provider budget cache before spawning or cycling.
3. **Orchestrator-only latch.** `Server.CheckQuota` targets only a live `fleet-orchestrator` terminal (`findOrchestratorPeer`) and keeps its latch in memory (`quotaFailedOver`). Worker lanes (`coder`, `mechanic`, `reviewer`) and manual `fleet cycle` lack a shared exhaustion guard.

`packages/fleet/internal/config/limits.go` already parses a person-owned `money` cap in `limits.toml`, and `telemetry.go` separates probe `State` from token counts. What remains is a single generic, **opt-in** provider-budget contract shared by routing and respawn.

**Boundaries:**
- [ADR-0025](0025-deterministic-harness-and-model-routing.md) (Accepted): zero-LLM routing, lane tiers, 6-level precedence. This ADR adds an opt-in budget input without LLM calls or overriding levels 1–4.
- [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) (Accepted): idle-only auto-respawn backoff and `ready-to-cycle`/`busy` leases.
- [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed): cutover safety, process guards, and storm limits.

## Decision

Introduce a **generic, opt-in** provider-budget heuristic backed by a single snapshot contract shared by routing (`fleet route`/`routeSpawn`) and respawn (`fleet cycle`/station auto-respawn). Off by default (`BUDGET_AWARE_HEURISTIC=0`).

### Existing primitives (shipped / reused)

- `internal/quota/quota.go`: `ProbeGeminiQuota`, `QuotaSnapshot`, `Bucket`, `Runner`, `DefaultRunner`, four-state constants (`StateOK`, `StateBroken`, `StateAbsent`, `StateUnknown`), `FailoverThreshold` (`0.10`), `HandbackThreshold` (`0.15`), `HysteresisGap` (`0.05`), `ProbeTimeout` (`5s`).
- `internal/station/station.go`: `Server.CheckQuota`, `DefaultQuotaInterval` (`60s`), `ServerOptions.QuotaFunc` (wired under `HERDR_QUOTA_LOOP=1`), `GET /quota`, `QuotaCycleFunc`, `HandbackPreflight`, `defaultQuotaCycleFunc`, `handbackPreflightScript`, `QuotaFailoverHarness`, router-derived `QuotaFailoverModel`, `QuotaHandbackHarness`, `findOrchestratorPeer`.
- `internal/station/storm.go`: `StormGuard` (`DefaultStormWindow = 1h`, `DefaultStormLimit = 4`).
- `internal/router/router.go`: `Resolve`, `Env`, `DefaultHarnessOrder`, `OpenCodeModelForLane`, source labels.
- `internal/cli/cli.go`: `cmdRoute`, `routeSpawn`, `cmdCycle` (`--harness`, `--model`, `--allow-below-threshold`).
- `internal/cli/doctor_quota.go`: `doctorQuota` (consumer-vantage diagnostic sharing `ProbeGeminiQuota`).
- `internal/config/{config.go,limits.go}`: `Config`, `StateDir`, `AutoRespawn`, `DefaultHarnessOrder` (`aa4166a`), `Limits.Money`, `Budgets`.

### 1. Generic provider-budget interface *(`ProviderBudgetSnapshot` shipped `78f4571`; adapters/wiring planned)*

Generalize `internal/quota` with a provider-agnostic envelope (`ProviderBudgetSnapshot`, distinct from `station.BudgetSnapshot`) while keeping `ProbeGeminiQuota` as the Gemini adapter:

- **Provider identity:** key budgets by logical provider/pool (`gemini` for `agy`, `openrouter` for `opencode`, `anthropic` for `claude`, `openai` for `codex`) with a `(harness, model) -> provider` mapping.
- **Two budget units under `ProviderBudgetSnapshot`:**
  - `kind: "percent"` — `remaining_fraction` (`[0.0, 1.0]`), optional `window`, `reset_time`, `buckets[]` (wrapping `quota.Bucket` / `GeminiMinFraction`).
  - `kind: "balance"` — `remaining_amount`, optional `spend_cap`, `currency` (e.g., `"USD"`), optional `period_reset`.
- **Four-state discipline (two orthogonal fields):**
  - `probe_state`: `ok` | `broken` | `absent` | `unknown` — missing binary/cred (`absent`), error/HTTP/parse failure (`broken`), or empty/schema-mismatch (`unknown`) is never collapsed into `ok`.
  - `budget_state` (valid only when `probe_state == "ok"`): `ok` | `low` | `exhausted`.
  - **Freshness:** `checked_at` and `max_age` (default `2 × 60s`). Older snapshots are `stale` (non-actionable `unknown` for failover).
- **Safe default on non-`ok` probes:** `absent`, `broken`, `unknown`, or `stale` never trigger failover, never block spawns/respawns, and never read healthy in `fleet doctor`.
- **Secret discipline:** balance probes read credentials through existing secret/env helpers and never print API keys or auth headers in logs, `Detail`, or JSON.

### 2. Hysteresis thresholds (planned)

Two separate edges per provider bound flapping to at most one transition per refill cycle:

| Budget kind | Failover / `exhausted` edge | `low` band | Refill / handback edge | Initial default |
| --- | --- | --- | --- | --- |
| `percent` (`gemini` / `agy`) | `remaining_fraction <= failover` | `failover < f <= handback` | `remaining_fraction > handback` | `0.10` / `0.15` |
| `balance` (e.g., `openrouter` / `opencode`) | `remaining_amount <= min_balance` | `min_balance < a <= refill_balance` | `remaining_amount > refill_balance` | Unset (opt-in; no fabricated dollar floor) |

Thresholds are latched in station state under `config.StateDir` (replacing in-memory-only `quotaFailedOver`) so restarts preserve active failover.

### 3. Shared heuristic across routing and respawn *(`EvaluateBudgetSwitch` shipped `78f4571`; `SnapshotToProviderBudget` `75b8047`, `router.Resolve` `94d240f`, `cmdRoute`/`routeSpawn` `caa9cdc`; `cmdCycle`/auto-respawn wiring planned)*

One pure, deterministic decision function over cached snapshots (zero LLM calls, zero live subprocess blocking in `router.Resolve`):

- **Routing (`fleet route` / `routeSpawn` / `router.Resolve`):**
  - Cache-fed via optional snapshot map on `router.Env`.
  - Level 1 flags (`--harness`, `--model`) and Level 2 labels (`fleet.harness`, `fleet.model`) always win; emit a non-fatal warning if the requested provider is `exhausted`.
  - Levels 3–6: when enabled and primary provider is `exhausted` (or `low` with an eligible `ok` fallback), pick the first eligible fallback with `fallback: true` and explicit `fallback_reason`. If all candidates are `exhausted`, keep the original selection and record exhaustion in `reason`.
  - Extend `router.Result` with `omitempty` fields (`budget_provider`, `budget_state`, `budget_probe_state`) only when active.
- **Respawn (`fleet cycle` / station auto-respawn):**
  - Explicit `--harness`/`--model` overrides win with a warning.
  - Otherwise, if target provider is `exhausted` (or latched failed-over): cycle to an eligible failover `(harness, model)`, or **defer cleanly** with an explicit reason (`provider_budget_exhausted:<provider>`) without advancing ADR-0010 backoff or tripping `StormGuard`.
  - Coordinator handback still requires both refill past the handback threshold **and** passing `handbackPreflightScript`.

### 4. Opt-in configuration *(`ParseBudgetMode` shipped `78f4571`; `BUDGET_AWARE_HEURISTIC` wired into `station GET /quota` and `fleet doctor` in `9b809a0`)*

Safe `KEY=VALUE` config (never `source`):

- `BUDGET_AWARE_HEURISTIC` — default `"0"` (`BudgetModeOff`, bypassed). `"shadow"` (`BudgetModeShadow`) logs would-have-routed/deferred decisions without mutating choice or blocking respawn. `"1"`/`"true"`/`"on"` (`BudgetModeEnforce`) enforces failover and deferral.
- Optional per-provider keys: `BUDGET_<PROVIDER>_FAILOVER`, `BUDGET_<PROVIDER>_HANDBACK`, `BUDGET_<PROVIDER>_MAX_AGE`. Absent balance thresholds leave that provider `absent` (never `ok`).
- Credentials or `limits.toml` presence never auto-enables the heuristic.

## Alternatives and consequences

- **Keep quota checks only in `station.Server.CheckQuota`:** rejected (leaves routing, `fleet cycle`, and worker lanes blind to exhaustion).
- **Run live probes inside `router.Resolve`:** rejected (violates ADR-0025 sub-ms routing and couples lookups to `5s` probe timeouts).
- **Fail-open silently or fail-closed globally on probe failure:** rejected (violates four-state discipline; either hides breakage or halts all spawns on one broken probe).
- **Enable by default immediately:** rejected (shadow-mode soak must precede flipping the default).
- **Consequences:** one shared contract aligns routing, `fleet cycle`, station failover, and `fleet doctor`; caching adds up to `max_age` propagation lag.

## Rollout / vetting criteria

Keep `BUDGET_AWARE_HEURISTIC=0` by default until:

1. Unit coverage passes offline for `ProviderBudgetSnapshot`, percent/balance adapters, four-state + `stale` handling, hysteresis edges, Level 1–6 precedence, and `cmdCycle` deferral/failover.
2. Shadow-mode soak (`BUDGET_AWARE_HEURISTIC=shadow`) completes at least one full refill cycle across coordinator and worker lanes.
3. Zero spurious recommendations from `absent`/`broken`/`unknown`/`stale` probes, and `< 2%` operator-disputed recommendations.
4. At most one failover + handback transition per refill cycle (zero flapping).
5. Probe-failure fallback verified with injected non-`ok` snapshots and `fleet doctor` parity.

## Evidence / History

- Proposed 2026-12-29 as design record; `Status` remains `Proposed` pending `ProviderBudgetSnapshot` implementation and shadow-mode soak.
- 2026-12-30 (`d16027c`): wired `serveOpts.QuotaFunc` behind `HERDR_QUOTA_LOOP=1`, added `GET /quota`, and added `fleet cycle --harness/--model/--allow-below-threshold`.
- 2026-12-30 (`aa4166a`): derived `QuotaFailoverModel` from `router.OpenCodeModelForLane("orchestrator", "")`, fixed `handbackPreflightScript` resolution, and aligned `config.DefaultHarnessOrder` with `router.DefaultHarnessOrder` for dynamic cross-harness failover.
- 2026-12-30 (`78f4571`, `b-0006`): added `packages/fleet/internal/quota/heuristic.go` with `ProviderBudgetSnapshot`, `BudgetModeOff`/`BudgetModeShadow`/`BudgetModeEnforce`, `ParseBudgetMode`, `BudgetDecision`, and `EvaluateBudgetSwitch`; remains `Proposed` until shadow-mode soak finishes.
- 2026-12-30 (`9b809a0`): wired `BUDGET_AWARE_HEURISTIC` into `station GET /quota` and `fleet doctor`.
- 2026-12-30 (`75b8047`): added `SnapshotToProviderBudget` adapter helper in `internal/quota/heuristic.go`.
- 2026-12-30 (`94d240f`): wired opt-in ADR-0028 budget heuristic into `router.Resolve`.
- 2026-12-30 (`caa9cdc`): wired ADR-0028 budget snapshots into `cmdRoute` and `routeSpawn` via cached station `GET /quota` (`Status` remains `Proposed` pending shadow-mode soak).
- Implemented (2026-12-31): `38f793c` (budget staleness + exhausted deferral), `d9893c2` (balance snapshot model + provider mapping), `8f80920` (`HANDBACK_BRIDGE_LINEAGE` default to orchestrator), `3f84782` (OpenRouter balance adapter), `bb6cfc1` (per-provider §4 env config parser), `09bcca7` (wired OpenRouter balance and env budget config into station `defaultBudgetSnapshots`). Future work / runtime gate: keep `BUDGET_AWARE_HEURISTIC=0` by default until the shadow-mode soak and rollout/vetting criteria above complete.
- Related: [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md), [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md), [ADR-0025](0025-deterministic-harness-and-model-routing.md).
