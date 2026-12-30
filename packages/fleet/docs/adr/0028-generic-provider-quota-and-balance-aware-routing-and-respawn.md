# 0028: Generic provider quota and balance-aware routing and respawn

Status: Proposed.

## Context

`fleet` currently enforces provider quota awareness in only one narrow place: the station's Gemini coordinator failover/handback loop in `packages/fleet/internal/station/station.go` (`Server.CheckQuota`). That implementation has proven the value of a four-state probe, a 5-point hysteresis gap, and a preflight-gated handback, but it leaves three architectural gaps:

1. **Single-provider, single-unit model.** `packages/fleet/internal/quota/quota.go` models only Gemini percentage buckets (`QuotaSnapshot.GeminiMinFraction`, parsed from `agy usage --output-format json`). It cannot represent monetary or credit-balance providers (for example, OpenRouter / `opencode` remaining `$` balance or spend caps) even though `opencode` is already the configured stand-in (`QuotaFailoverHarness = "opencode"`, `QuotaFailoverModel = "openrouter/deepseek/deepseek-v4.1-flash#low"`).
2. **Routing and respawn do not share a budget signal.** `packages/fleet/internal/router/router.go` (`Resolve`) selects harnesses and models purely from the ADR-0025 6-level precedence stack, keyword rules, and `PATH` availability. `fleet route`, `routeSpawn`, and `cmdCycle` (`packages/fleet/internal/cli/cli.go`) do not consult provider budget state before spawning or cycling. When a provider is exhausted, a fresh spawn or respawn can immediately re-enter it, wasting turns and risking a `StormGuard` latch (`packages/fleet/internal/station/storm.go`: `DefaultStormLimit = 4` in `DefaultStormWindow = 1h`).
3. **Orchestrator-only latch.** `Server.CheckQuota` targets only a live `fleet-orchestrator` terminal (`findOrchestratorPeer`) and holds its latch in memory (`quotaFailedOver`). Worker lanes (`coder`, `mechanic`, `reviewer`) and operator-initiated `fleet cycle` calls get no shared exhaustion guard.

Meanwhile, `packages/fleet/internal/config/limits.go` already parses a person-owned `money` cap in `limits.toml`, and `packages/fleet/internal/telemetry/telemetry.go` already models per-session `State` (`ok` / `broken` / `unknown`) separately from token counts. What is missing is a single, generic, **opt-in** provider-budget contract shared by both routing and respawn.

**Boundaries:**

- [ADR-0025](0025-deterministic-harness-and-model-routing.md) (Accepted) owns deterministic zero-LLM routing, lane model tiers, and the 6-level precedence stack. This ADR extends routing with an opt-in budget input without adding LLM calls or altering level 1–4 override authority.
- [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) (Accepted) owns non-disruptive idle-only auto-respawn backoff and `ready-to-cycle` / `busy` leases.
- [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed) owns cutover safety, process guards, and storm limits. This ADR prevents unnecessary re-entry into exhausted providers before a cutover attempt starts.

## Decision

Introduce a **generic, opt-in** provider-budget heuristic backed by a single snapshot contract shared by both routing (`fleet route` / `routeSpawn`) and respawn (`fleet cycle` / station auto-respawn). The heuristic is **off by default** (`BUDGET_AWARE_HEURISTIC=0`).

### Existing primitives (reused unchanged)

- `packages/fleet/internal/quota/quota.go`: `ProbeGeminiQuota`, `QuotaSnapshot`, `Bucket`, `Runner`, `DefaultRunner`, four-state constants (`StateOK`, `StateBroken`, `StateAbsent`, `StateUnknown`), `FailoverThreshold` (`0.10`), `HandbackThreshold` (`0.15`), `HysteresisGap` (`0.05`), and `ProbeTimeout` (`5s`).
- `packages/fleet/internal/station/station.go`: `Server.CheckQuota`, `DefaultQuotaInterval` (`60s`), `ServerOptions.QuotaFunc`, `QuotaCycleFunc`, `HandbackPreflight`, `defaultQuotaCycleFunc`, `defaultHandbackPreflight` (`bin/handback-preflight.sh`), `QuotaFailoverHarness`, `QuotaFailoverModel`, `QuotaHandbackHarness`, and `findOrchestratorPeer`.
- `packages/fleet/internal/station/storm.go`: `StormGuard` (`DefaultStormWindow = 1h`, `DefaultStormLimit = 4`).
- `packages/fleet/internal/router/router.go`: `Resolve`, `Request`, `Result`, `Env`, `LaneSpec`, `RulesBackend`, `LocalBackend`, `DefaultHarnessOrder`, `OpenCodeModelForLane`, and source labels (`SourceFlag`, `SourceLabel`, `SourceConfig`, `SourceEnv`, `SourceRouter`, `SourceFallback`).
- `packages/fleet/internal/cli/cli.go`: `cmdRoute`, `routeSpawn`, and `cmdCycle`.
- `packages/fleet/internal/cli/doctor_quota.go`: `doctorQuota` (consumer-vantage diagnostic sharing `ProbeGeminiQuota`).
- `packages/fleet/internal/config/config.go` and `limits.go`: `Config`, `ConfigFile`, `StateDir`, `AutoRespawn`, `Limits.Money`, and `Budgets`.

### 1. Generic provider-budget interface (planned)

Generalize `internal/quota` with a provider-agnostic snapshot and probe interface while keeping `ProbeGeminiQuota` as the Gemini adapter:

- **Provider identity:** key budgets by logical provider/pool (e.g., `gemini` for `agy`, `openrouter` for `opencode`, `anthropic` for `claude`, `openai` for `codex`) with a mapping table from `(harness, model)` to provider ID so multiple harnesses sharing a backend share one snapshot.
- **Two budget units under one envelope (`BudgetSnapshot`):**
  - `kind: "percent"` — rate-limit window quotas with `remaining_fraction` (`[0.0, 1.0]`), optional `window`, `reset_time`, and underlying `buckets[]` (directly wrapping existing `quota.Bucket` / `GeminiMinFraction`).
  - `kind: "balance"` — monetary or credit balance providers with `remaining_amount`, optional `spend_cap`, `currency` (e.g., `"USD"`), and optional `period_reset`.
- **Two orthogonal state fields (four-state discipline):**
  - `probe_state`: `ok` | `broken` | `absent` | `unknown` — matches `internal/quota` and `fleet doctor` rules so a missing binary/credential (`absent`), non-zero/unparseable/HTTP error (`broken`), or empty/schema-mismatched payload (`unknown`) is never collapsed into `ok`.
  - `budget_state` (valid only when `probe_state == "ok"`): `ok` | `low` | `exhausted` — derived from the provider's configured hysteresis thresholds.
  - **Freshness (`stale`):** snapshots carry `checked_at` and `max_age` (default aligned with `DefaultQuotaInterval`, e.g., `2 × 60s`). A snapshot older than `max_age` is treated as `stale` (effectively non-actionable `unknown` for failover decisions), never silently assumed fresh or `ok`.
- **Safe default on non-`ok` probes:** when `probe_state` is `absent`, `broken`, `unknown`, or the snapshot is `stale`, the heuristic **does not** trigger failover, **does not** block spawns/respawns, and **does not** claim the provider is healthy in diagnostics. `fleet doctor` prints each configured provider's exact `probe_state` and age.
- **Secret discipline:** balance probes read credentials through existing secret/env mechanisms (never printing API keys or raw auth headers in `Detail`, logs, or JSON output).

### 2. Hysteresis thresholds (planned)

Every provider defines **two separate edges** — a lower failover/deprioritize edge and a higher refill/handback edge — to bound flapping to at most one transition per refill cycle:

| Budget kind | Failover / `exhausted` edge | `low` band | Refill / handback edge | Initial default |
| --- | --- | --- | --- | --- |
| `percent` (Gemini / `agy`) | `remaining_fraction <= failover` | `failover < f <= handback` | `remaining_fraction > handback` | `0.10` / `0.15` (matches existing `quota.FailoverThreshold` / `quota.HandbackThreshold`) |
| `balance` (e.g., OpenRouter / `opencode`) | `remaining_amount <= min_balance` | `min_balance < a <= refill_balance` | `remaining_amount > refill_balance` | Unset (opt-in per provider config; no fabricated default dollar floor) |

Thresholds are evaluated per provider and latched in station state (persisted under `config.StateDir`, replacing the in-memory-only `quotaFailedOver` bool once implemented) so daemon restarts do not forget an active failover.

### 3. Shared heuristic across routing and respawn (planned)

Both consumers call one pure, deterministic decision function over an already-collected snapshot map (zero LLM calls, zero live subprocess blocking inside `router.Resolve`):

#### A. Routing (`fleet route` / `routeSpawn` / `router.Resolve`)

- **Cache-fed, non-blocking:** `router.Env` accepts an optional snapshot map (loaded from station state cache or injected in tests). `fleet route` stays fast and strictly zero-LLM; it never shells out to provider usage APIs on every route call.
- **Precedence preserved:**
  - Level 1 explicit CLI flags (`--harness`, `--model`) and Level 2 terminal labels (`fleet.harness`, `fleet.model`) **always win**. If the heuristic is enabled and the explicitly requested provider is `exhausted`, emit a non-fatal warning string in `reason` / stderr rather than silently swapping the operator's choice.
  - Levels 3–6 (config default, env default, router rules, `HARNESS_ORDER` fallback): when `BUDGET_AWARE_HEURISTIC` is enabled and the primary candidate's provider is `exhausted` (or `low` with an eligible `ok` fallback candidate), select the first eligible fallback harness/model whose provider is `ok` (or non-`exhausted` if none are `ok`), recording `fallback: true` and an explicit `fallback_reason` (e.g., `provider gemini exhausted (8% <= 10%); failed over to opencode`).
  - When no eligible fallback exists (all candidates `exhausted`), preserve the router's original selection and record the exhaustion state in `reason` so the caller can decide whether to defer or fail explicitly.
- **JSON contract:** extend `router.Result` with optional `omitempty` budget fields (e.g., `budget_provider`, `budget_state`, `budget_probe_state`) only when the heuristic is active, keeping existing `fleet route --json` consumers backward compatible when disabled.

#### B. Respawn (`fleet cycle` / station auto-respawn)

- **Pre-cycle check:** before cycling a terminal onto target `(harness, model)`, both `cmdCycle` and station auto-respawn consult the same provider-budget decision function.
- **Exhausted target handling:**
  - If the caller passed explicit `--harness` / `--model` overrides, honor them (matching routing Level 1) with an explicit warning.
  - Otherwise, if the target provider is `exhausted` (or latched failed-over):
    1. If an eligible failover `(harness, model)` exists (same provider-eligible selection used by routing), cycle onto that failover lane and stamp the failover reason.
    2. If **no** eligible failover exists, **defer cleanly** with an explicit reason string (e.g., `provider_budget_exhausted:gemini (8% <= 10%, next reset <ts>)`) without spawning a replacement, without advancing `ADR-0010` retry backoff prematurely, and without tripping `StormGuard` via futile respawn loops.
- **Coordinator handback preserved:** returning an orchestrator from a stand-in back to its primary provider still requires both the refill hysteresis edge (`budget_state == "ok"` past the handback threshold) **and** a passing `HandbackPreflight` (`bin/handback-preflight.sh`).

### 4. Opt-in configuration (planned)

Follow `packages/fleet/internal/config/config.go` safe `KEY=VALUE` conventions (never `source`):

- `BUDGET_AWARE_HEURISTIC` — default `"0"` (disabled). Accepted values:
  - `"0"` / `"false"` / `"off"` (default): heuristic completely bypassed; behavior identical to pre-ADR-0028 code.
  - `"shadow"`: evaluate snapshots and log would-have-routed / would-have-deferred decisions (plus `fleet route` diagnostic fields), **without** mutating selected harness/model or blocking respawn.
  - `"1"` / `"true"` / `"on"`: enforce budget-aware failover and respawn deferral.
- Per-provider threshold keys (e.g., `BUDGET_<PROVIDER>_FAILOVER`, `BUDGET_<PROVIDER>_HANDBACK`, `BUDGET_<PROVIDER>_MAX_AGE`) are optional overrides; absent balance thresholds leave that provider unconfigured (`absent`, never `ok`).
- No automatic enablement by presence of credentials or `limits.toml`: `BUDGET_AWARE_HEURISTIC=0` remains the hard gate.

## Alternatives and consequences

- **Keep quota checks only in `station.Server.CheckQuota`:** Rejected. Leaves `fleet route`, `fleet new`, `fleet cycle`, and worker lanes blind to exhausted providers, allowing immediate re-entry and wasted turns.
- **Run live provider probes inline inside `router.Resolve`:** Rejected. Violates ADR-0025's sub-millisecond deterministic routing goal and couples every `fleet route` call to subprocess timeouts (`5s` per probe) or network latency.
- **Treat missing, failed, or stale probes as `ok` (fail-open silently):** Rejected. Violates repository four-state diagnostic rules; hides broken credentials, CLI changes, or outage conditions behind a green status.
- **Treat missing or failed probes as `exhausted` (fail-closed globally):** Rejected. A broken `agy` or OpenRouter probe would halt all spawns and force unnecessary failover during unrelated probe outages.
- **Enable by default immediately:** Rejected. Monetary balance probes and multi-lane failover interact with live billing and `StormGuard`; shadow-mode validation must precede flipping the default.
- **Consequences:**
  - Positive: one shared contract eliminates drift between routing decisions, `fleet cycle`, station failover, and `fleet doctor`.
  - Positive: generic percent/balance envelope avoids duplicating hysteresis and latch logic for each new provider.
  - Tradeoff: snapshot caching introduces up to `max_age` lag before a sudden exhaustion propagates to `fleet route` (mitigated by station polling at `DefaultQuotaInterval` and explicit refresh hooks in `fleet doctor`).

## Rollout / vetting criteria

`BUDGET_AWARE_HEURISTIC` MUST remain `"0"` by default until all of the following gates pass and a follow-up amendment flips the default:

1. **Implementation & unit coverage:** provider-budget snapshot types, percent and balance adapters, four-state probe tests (`ok` / `broken` / `absent` / `unknown` + `stale`), hysteresis edge tests, routing Level 1–6 precedence preservation tests, and `cmdCycle` deferral/failover tests all pass deterministically without live network calls.
2. **Shadow-mode soak:** run `BUDGET_AWARE_HEURISTIC=shadow` for at least one full refill cycle across active coordinator and worker lanes, logging would-have-routed and would-have-deferred decisions with provider, probe state, value, and threshold.
3. **False-positive rate:** zero spurious failover/deferral recommendations triggered by `absent`, `broken`, `unknown`, or `stale` probes, and `< 2%` operator-disputed recommendations across the shadow window.
4. **Hysteresis soak:** confirm at most one failover + handback transition per refill cycle during real quota/balance depletion and refill (zero flapping).
5. **Probe-failure fallback check:** inject `absent`, `broken`, `unknown`, and `stale` snapshots and verify routing continues normally, respawn never loops or halts silently, and `fleet doctor` surfaces the exact non-`ok` state.
6. **Diagnostic parity:** verify `fleet doctor` reads the exact same provider-budget probe/snapshot path consumed by routing and station respawn (matching the existing `doctorQuota` consumer-vantage invariant).

## Evidence / History

- Proposed 2026-12-29 as a design record only; no code changes are part of this ADR.
- Grounded in existing repository files:
  - `packages/fleet/internal/quota/quota.go` (`ProbeGeminiQuota`, `QuotaSnapshot`, `FailoverThreshold = 0.10`, `HandbackThreshold = 0.15`, `HysteresisGap = 0.05`, `ProbeTimeout = 5s`).
  - `packages/fleet/internal/station/station.go` (`Server.CheckQuota`, `DefaultQuotaInterval = 60s`, `QuotaFailoverHarness`, `QuotaFailoverModel`, `QuotaHandbackHarness`, `findOrchestratorPeer`, `defaultHandbackPreflight`).
  - `packages/fleet/internal/station/storm.go` (`StormGuard`, `DefaultStormWindow = 1h`, `DefaultStormLimit = 4`).
  - `packages/fleet/internal/router/router.go` (`Resolve`, `Env`, `LaneSpec`, `DefaultHarnessOrder`, `OpenCodeModelForLane`).
  - `packages/fleet/internal/cli/cli.go` (`cmdRoute`, `routeSpawn`, `cmdCycle`) and `packages/fleet/internal/cli/doctor_quota.go` (`doctorQuota`).
  - `packages/fleet/internal/config/config.go` (`Config`, `AutoRespawn`, `StateDir`) and `packages/fleet/internal/config/limits.go` (`Limits.Money`, `Budgets`).
- Related records:
  - [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) (Accepted — script-first execution, context budget, stateless respawn).
  - [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) (Accepted — idle-only respawn backoff and ready/busy protocol).
  - [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (Accepted — four-state `fleet doctor` absent/ok/broken reporting).
  - [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed — cutover safety and storm limit).
  - [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md) (Accepted — `HARNESS_ORDER` defaults).
  - [ADR-0025](0025-deterministic-harness-and-model-routing.md) (Accepted — deterministic zero-LLM routing and 6-level precedence).
