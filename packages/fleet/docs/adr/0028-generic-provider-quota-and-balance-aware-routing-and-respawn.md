# 0028: Generic provider quota and balance-aware routing and respawn

Status: Accepted design. The Gemini coordinator loop, provider-budget contract,
OpenRouter balance probe, and parts of the routing and deferral policy shipped.
Generic live-task handover and handback are pending.
`BUDGET_AWARE_HEURISTIC` defaults to off.

## Observed behavior at `48add4ffac0064d53adef09636386dafd56dcc25`

The sandbox used the built Fleet CLI and station, disposable state, a mock
`hc` transport and separate mock harness processes. It exercised actual
`fleet new`, station-driven `fleet cycle`, `fleet agent-exec`, and
`fleet bridge write`. These results describe the supplied mock signals and
make no assumptions about a provider's billing plan or production response.

| Input at the production boundary | Observed result |
| --- | --- |
| Gemini usage from `agy usage --output-format json` | With `HERDR_QUOTA_LOOP=1`, the station checks every 60 seconds. An `ok` fraction at or below 10% cycles an idle or done coordinator to the first configured alternative. An `ok` fraction above 15% and a successful preflight permit return to Agy when Agy is in the order. A reset timestamp alone causes no transition. |
| Agy with OpenCode, Claude, Codex, or Gemini as the stand-in | All four Agy → stand-in → Agy pairs launched both replacements under the original lineage. Each stand-in received the first inventory action in the bridge. The returning Agy process received both previous actions and performed the third once. |
| Working terminal, threshold band, or preflight refusal | `--allow-below-threshold` bypasses the context-size gate. A working terminal still blocks either cutover. The loop reevaluates on a later tick. Fractions above 10% through 15%, a broken or unknown probe, and preflight refusal held the stand-in. Restart preserved the recorded failover. |
| Repeated threshold crossings | Alternating 9% and 16% for three cycles produced six cutovers and seven distinct actions under one lineage. The threshold band suppresses smaller changes. This path showed no additional cooldown for repeated full crossings. |
| Missing bridge checkpoint | The replacement received the lineage prompt without the original task or its progress. Fleet accepted the transport's delivery acknowledgment and retired the predecessor. The replacement detected the missing context and did no work. |
| Harness errors and recovery | Mock transient throttling, API authentication and insufficient quota, and a Gemini CLI subscription limit produced no provider-driven handover or handback. An Agy request error with healthy usage also left its session in place. Clearing a mock error let a manually issued turn proceed in the same session. |
| OpenRouter credits | The shadow loop could consume the loopback balance probe and recommend a switch. It made no cutover. The enforcing coordinator loop used the Gemini fraction, and the CLI `GET /quota` consumer had no OpenRouter balance snapshot. |
| Failed stand-in with more harnesses in the order | The first stand-in accepted delivery and then failed with exhausted credits. Fleet retired Agy and kept the failed stand-in through further low-usage ticks. No second fallback launched. Gemini refill returned to Agy using the previous checkpoint. |
| Optional and pinned initial routing | In enforce mode, the station cache marked Agy exhausted. The optional and explicit Agy route both retained Agy when the alternatives had no qualifying budget snapshots. The coordinator quota loop excludes coder sessions. |
| Explicit non-Agy coordinator selection | The initial flag selected Claude. The station then inferred failover from Claude's live label and moved the same lineage to Agy on healthy Gemini usage. A healthy Claude control did the same, so the move did not depend on a Claude error. |

The first-message acknowledgment certifies transport delivery. The
replacement's provider request and completion can still fail. The cycle
brief comes from an explicit brief, the lineage bridge, child and mail
references, and Git status. It does not copy the provider transcript or
checkpoint the current task automatically. See
[`cmdCycle` and `buildCycleBrief`](../../internal/cli/cli.go),
[`CheckQuota` and `quotaResponse`](../../internal/station/station.go), and
[`collectDefaultBudgetSnapshots`](../../internal/station/budget_providers.go).

Provider-neutral cutover would need a signal for the active budget pool,
observable recovery for that pool, a persisted original route and pin policy,
and fallback selection that can continue after a failed candidate. Cross-harness
continuation also needs a current task checkpoint and an acknowledgment that
the replacement can act on it. A backend with no recovery signal needs an
explicit recovery policy before it can support automatic handback.

## Context

`fleet` enforces provider quota awareness in the station's coordinator failover/handback loop (`packages/fleet/internal/station/station.go`, `Server.CheckQuota`). Recent landings (`d16027c`, `aa4166a`) closed the original wiring bugs in that loop:

- `cmdStation serve` wires `serveOpts.QuotaFunc` when opted in via `HERDR_QUOTA_LOOP=1` (`cli.go`).
- `GET /quota` exposes live quota/failover status (`station.go`).
- `fleet cycle` accepts `--harness`, `--model`, and `--allow-below-threshold` (`cli.go`).
- `QuotaFailoverModel` derives from `router.OpenCodeModelForLane("orchestrator", "")` (`station.go`) rather than a hardcoded duplicate.
- `handbackPreflightScript` resolves via `HERDR_HANDBACK_PREFLIGHT`, `PATH`, `<home>/bin`, or repo walk (`station.go`).
- Cross-harness failover order aligns with `config.DefaultHarnessOrder` / `router.DefaultHarnessOrder` (`aa4166a`).

The initial proposal identified three architectural gaps:

1. **Single-provider, single-unit model.** `packages/fleet/internal/quota/quota.go` models only Gemini percentage buckets (`QuotaSnapshot.GeminiMinFraction`, parsed from `agy usage --output-format json`), not credit/balance providers (e.g., OpenRouter / `opencode`).
2. **Routing and respawn do not share a budget signal.** `router.Resolve` (`packages/fleet/internal/router/router.go`) selects purely from ADR-0025 precedence, keywords, and `PATH`. `fleet route`, `routeSpawn`, and `cmdCycle` do not consult a shared provider budget cache before spawning or cycling.
3. **Orchestrator-only latch.** `Server.CheckQuota` targets only a live `fleet-orchestrator` terminal (`findOrchestratorPeer`) and keeps its latch in memory (`quotaFailedOver`). Worker lanes (`coder`, `mechanic`, `reviewer`) and manual `fleet cycle` lack a shared exhaustion guard.

`packages/fleet/internal/config/limits.go` already parses a person-owned `money` cap in `limits.toml`, and `telemetry.go` separates probe `State` from token counts. What remains is a single generic, **opt-in** provider-budget contract shared by routing and respawn.

**Boundaries:**
- [ADR-0025](0025-deterministic-harness-and-model-routing.md) (Accepted): zero-LLM routing, lane tiers, 6-level precedence. The target contract adds an opt-in budget input and preserves explicit flags and labels.
- [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) (Accepted): idle-only auto-respawn backoff and `ready-to-cycle`/`busy` leases.
- [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Accepted): cutover safety, process guards, and storm limits.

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

- **Provider identity.** Key budgets by logical provider and pool. Example
  associations include `gemini` for `agy`, `openrouter` for `opencode`,
  `anthropic` for `claude`, and `openai` for `codex`. A harness and model
  pair alone cannot identify the active account, budget pool, or payment plan.
  The generic design needs a way to identify that billing context for each
  session.
- **Two budget units under `ProviderBudgetSnapshot`:**
  - `kind: "percent"` — `remaining_fraction` (`[0.0, 1.0]`), optional `window`, `reset_time`, `buckets[]` (wrapping `quota.Bucket` / `GeminiMinFraction`).
  - `kind: "balance"` — `remaining_amount`, optional `spend_cap`, `currency` (e.g., `"USD"`), optional `period_reset`.
- **Four-state discipline (two orthogonal fields):**
  - `probe_state`: `ok` | `broken` | `absent` | `unknown` — missing binary/cred (`absent`), error/HTTP/parse failure (`broken`), or empty/schema-mismatch (`unknown`) is never collapsed into `ok`.
  - `budget_state` (valid only when `probe_state == "ok"`): `ok` | `low` | `exhausted`.
  - **Freshness:** `checked_at` and `max_age` (default `2 × 60s`). Older snapshots are `stale` (non-actionable `unknown` for failover).
- **Safe default on non-`ok` probes:** `absent`, `broken`, `unknown`, or `stale` never trigger failover, never block spawns/respawns, and never read healthy in `fleet doctor`.
- **Secret discipline:** balance probes read credentials through existing secret/env helpers and never print API keys or auth headers in logs, `Detail`, or JSON.

### 2. Hysteresis thresholds

Two separate edges per provider bound flapping to at most one transition per refill cycle:

| Budget kind | Failover / `exhausted` edge | `low` band | Refill / handback edge | Initial default |
| --- | --- | --- | --- | --- |
| `percent` (`gemini` / `agy`) | `remaining_fraction <= failover` | `failover < f <= handback` | `remaining_fraction > handback` | `0.10` / `0.15` |
| `balance` (e.g., `openrouter` / `opencode`) | `remaining_amount <= min_balance` | `min_balance < a <= refill_balance` | `remaining_amount > refill_balance` | Unset (opt-in; no fabricated dollar floor) |

The active coordinator failover is persisted by lineage under `config.StateDir`
and reconciled from live harness labels. Generic per-provider cutover and
handback latches remain part of the design.

### 3. Target contract for the shared routing and respawn heuristic

The design specifies one deterministic decision function over provider snapshots.
`router.Resolve` consumes cached snapshots with no live probe or LLM call.
Cycle and worker auto-respawn have exhausted-budget deferral paths. An explicit
cycle target can still defer when its provider is exhausted. The rules below
describe the target contract. Applying a generic switch decision to the live
task remains pending.

- **Routing (`fleet route` / `routeSpawn` / `router.Resolve`):**
  - Cache-fed via optional snapshot map on `router.Env`.
  - Level 1 flags (`--harness`, `--model`) and Level 2 labels (`fleet.harness`, `fleet.model`) always win; emit a non-fatal warning if the requested provider is `exhausted`.
  - Levels 3–6: when enabled and primary provider is `exhausted` (or `low` with an eligible `ok` fallback), pick the first eligible fallback with `fallback: true` and explicit `fallback_reason`. If all candidates are `exhausted`, keep the original selection and record exhaustion in `reason`.
  - Extend `router.Result` with `omitempty` fields (`budget_provider`, `budget_state`, `budget_probe_state`) only when active.
- **Respawn (`fleet cycle` / station auto-respawn):**
  - Explicit `--harness`/`--model` overrides win with a warning.
  - Otherwise, if target provider is `exhausted` (or latched failed-over): cycle to an eligible failover `(harness, model)`, or **defer cleanly** with an explicit reason (`provider_budget_exhausted:<provider>`) without advancing ADR-0010 backoff or tripping `StormGuard`.
  - Coordinator handback still requires both refill past the handback threshold **and** passing `handbackPreflightScript`.

### 4. Target contract for opt-in configuration

`ParseBudgetMode` shipped in `78f4571`. Commit `9b809a0` wired the mode into
`station GET /quota` and `fleet doctor`. Enforce mode currently applies
provider-budget deferral. Generic coordinator failover remains pending.

Safe `KEY=VALUE` config (never `source`):

- `BUDGET_AWARE_HEURISTIC` — default `"0"` (`BudgetModeOff`, bypassed). `"shadow"` (`BudgetModeShadow`) logs would-have-routed/deferred decisions without mutating choice or blocking respawn. `"1"`/`"true"`/`"on"` (`BudgetModeEnforce`) enforces failover and deferral.
- Optional per-provider keys: `BUDGET_<PROVIDER>_FAILOVER`, `BUDGET_<PROVIDER>_HANDBACK`, `BUDGET_<PROVIDER>_MAX_AGE`. Absent balance thresholds leave that provider `absent` (never `ok`).
- Credentials or `limits.toml` presence never auto-enables the heuristic.

## Alternatives and consequences

- **Keep quota checks only in `station.Server.CheckQuota`:** rejected (leaves routing, `fleet cycle`, and worker lanes blind to exhaustion).
- **Run live probes inside `router.Resolve`:** rejected (violates ADR-0025 sub-ms routing and couples lookups to `5s` probe timeouts).
- **Fail-open silently or fail-closed globally on probe failure:** rejected (violates four-state discipline; either hides breakage or halts all spawns on one broken probe).
- **Enable by default immediately:** rejected (shadow-mode soak must precede flipping the default).
- **Expected consequences:** a shared contract would align routing, `fleet cycle`, station failover, and `fleet doctor`. A cache can delay signal propagation up to `max_age`.

## Rollout / vetting criteria

Keep `BUDGET_AWARE_HEURISTIC=0` by default until:

1. Unit coverage passes offline for `ProviderBudgetSnapshot`, percent/balance adapters, four-state + `stale` handling, hysteresis edges, Level 1–6 precedence, and `cmdCycle` deferral/failover.
2. Shadow-mode soak (`BUDGET_AWARE_HEURISTIC=shadow`) completes at least one full refill cycle across coordinator and worker lanes.
3. Zero spurious recommendations from `absent`/`broken`/`unknown`/`stale` probes, and `< 2%` operator-disputed recommendations.
4. At most one failover + handback transition per refill cycle (zero flapping).
5. Probe-failure fallback verified with injected non-`ok` snapshots and `fleet doctor` parity.

## Evidence / History

The entries below record implementation milestones as of their listed commits.
See the observed behavior above for the audited runtime.

- 2026-12-29: proposed the design pending the provider-budget contract and shadow-mode soak.
- 2026-12-30 (`d16027c`): wired `serveOpts.QuotaFunc` behind `HERDR_QUOTA_LOOP=1`, added `GET /quota`, and added `fleet cycle --harness/--model/--allow-below-threshold`.
- 2026-12-30 (`aa4166a`): derived `QuotaFailoverModel` from `router.OpenCodeModelForLane("orchestrator", "")`, fixed `handbackPreflightScript` resolution, and aligned `config.DefaultHarnessOrder` with `router.DefaultHarnessOrder` for dynamic cross-harness failover.
- 2026-12-30 (`78f4571`): added `packages/fleet/internal/quota/heuristic.go` with `ProviderBudgetSnapshot`, `BudgetModeOff`/`BudgetModeShadow`/`BudgetModeEnforce`, `ParseBudgetMode`, `BudgetDecision`, and `EvaluateBudgetSwitch`.
- 2026-12-30 (`9b809a0`): wired `BUDGET_AWARE_HEURISTIC` into `station GET /quota` and `fleet doctor`.
- 2026-12-30 (`75b8047`): added `SnapshotToProviderBudget` adapter helper in `internal/quota/heuristic.go`.
- 2026-12-30 (`94d240f`): wired opt-in ADR-0028 budget heuristic into `router.Resolve`.
- 2026-12-30 (`caa9cdc`): wired ADR-0028 budget snapshots into `cmdRoute` and `routeSpawn` via cached station `GET /quota`.
- Implemented (2026-12-31): `38f793c` (budget staleness + exhausted deferral), `d9893c2` (balance snapshot model + provider mapping), `8f80920` (`HANDBACK_BRIDGE_LINEAGE` default to orchestrator), `3f84782` (OpenRouter balance adapter), `bb6cfc1` (per-provider §4 env config parser), `09bcca7` (wired OpenRouter balance and env budget config into station `defaultBudgetSnapshots`). Future work / runtime gate: keep `BUDGET_AWARE_HEURISTIC=0` by default until the shadow-mode soak and rollout/vetting criteria above complete.
- Related: [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md), [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md), [ADR-0025](0025-deterministic-harness-and-model-routing.md).
