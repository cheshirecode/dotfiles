# 0025: Deterministic harness and model routing

Status: Proposed.

## Context

**Disposition: AMEND [ADR-0002](0002-model-and-harness-agnostic-launcher.md) (Accepted).**

[ADR-0002](0002-model-and-harness-agnostic-launcher.md) defines the five-level harness and model resolver for `fleet agent-exec` on top of the atomic `fleet.*` terminal labels carried by `herdr-core` ([ADR-0001](0001-herdr-core-transport-and-stateless-labels.md)) and tracked in the phased roadmap ([ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md)). [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) commits `fleet` to script-first execution with lightweight local-first routing while deferring an external router (`ROUTER_CMD`) until unstructured prose requires classification. [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) establishes the `HARNESS_ORDER` contract across memory checks and the four-state `fleet doctor` diagnostic pattern (separating `absent` from `ok`), and [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md) records measured per-harness startup baselines and the updated default `HARNESS_ORDER`.

**Boundary with [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed):** ADR-0016 owns hardened respawn cutover, process guards, storm limits, and startup-size pre-checks. This ADR owns only deterministic harness/model/lane routing prior to launch and does not duplicate or alter respawn eligibility, hold, or cutover policy.

**Boundary with `skills/which-model`:** `skills/which-model` stays a pure model-catalog and advisory skill (no `--route`, no classifier adapter, no automated routing logic). Deterministic routing belongs exclusively to `fleet` (`packages/fleet/internal/router` and `fleet route`).

In practice, two gaps remain when spawning or advising workers across lanes:

1. **No unified zero-LLM routing API.** Operators and coordinators have no single `fleet route` command or `internal/router` package to inspect which harness, model tier, backend, and reason a given lane/task resolves to before spawning.
2. **No subscription-aware default tiers.** Without explicit lane-to-model defaults, callers either drift into ad-hoc overrides or leave `HARNESS_ORDER` to pick an unintended harness or expensive model tier when a Gemini Pro (`agy`) subscription is available.

## Decision

Amend [ADR-0002](0002-model-and-harness-agnostic-launcher.md) by introducing a fast, zero-LLM routing layer exposed as `packages/fleet/internal/router` and `fleet route`, backed by deterministic rules by default and an optional self-hosted local HTTP classifier (`backend: "local"`). Deterministic routing belongs exclusively to `fleet` (`packages/fleet/internal/router` and `fleet route`); `skills/which-model` remains a pure model-catalog and advisory skill with no `--route`, classifier adapter, or automated routing logic.

**Strictly mechanical post-triage rule:**

- Routing **MUST** be strictly mechanical (zero LLM calls inside `internal/router` or `fleet route`), executed after a quick triage by the orchestrator — or with no triage at all when explicit lane, flags, or config already settle the route.
- Automatic task decomposition down to the smallest/cheapest model tier (to minimize or eliminate routing altogether) is explicitly out of scope for this ADR and deferred to a separate future ADR.

**Unchanged [ADR-0002](0002-model-and-harness-agnostic-launcher.md) invariants:**

- Zero hardcoded harness names or model IDs in lane templates (`fleet-orchestrator`, `fleet-coder`, `fleet-reviewer`, `fleet-mechanic`).
- Safe line-by-line `KEY=VALUE` config parsing (never `source` the config file).
- `fleet agent-exec --print-cmd` remains supported for dry-run inspection.
- Strict flags > labels > config > env ordering is preserved untouched.

### 1. Explicit deterministic precedence

Resolution is strictly deterministic from highest to lowest precedence:

1. **Explicit CLI flags** (`--harness`, `--model`, `--lane`)
2. **`hc` terminal labels** on `$HC_TERMINAL_ID` (`fleet.harness`, `fleet.model`, `fleet.lane`; atomic per [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md))
3. **Config file** (`LANE_<UPPER_SHORT_LANE>_HARNESS`/`_MODEL`, `DEFAULT_HARNESS`/`_MODEL`)
4. **Environment variables** (`HERDR_HARNESS`, `HERDR_MODEL`)
5. **`internal/router`** (`rules` default, optional `local` via `FLEET_ROUTER_LOCAL_URL`) for `--lane` / `--task`
6. **`HARNESS_ORDER` / `HERDR_HARNESS_ORDER` `PATH` fallback** (default order per [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md): `opencode`, `agy`, `claude`, `codex`, `gemini`)

This preserves [ADR-0002](0002-model-and-harness-agnostic-launcher.md)'s strict flags, labels, config, and env ordering verbatim and inserts `internal/router` between environment overrides and the `PATH` fallback.

### 2. Gemini Pro subscription bias and lane model tiers

Default routing biases toward the Gemini Pro subscription by selecting `agy` as the primary harness across all four standard lanes, with explicit model tiers per lane:

| Lane | Primary harness | Default model tier(s) | Opt-in cross-harness |
| --- | --- | --- | --- |
| `orchestrator` | `agy` | `Orchestrator (Neon)` | — |
| `coder` | `agy` | `Gemini Helium (Medium)` or `Gemini Neon (Medium)` | — |
| `mechanic` | `agy` | `Gemini Hydrogen (Medium)` or `Gemini Helium (Low)` | — |
| `reviewer` | `agy` | `Gemini Neon (Medium)` or `Gemini Carbon (Medium)` | `opencode` |

Cross-harness `opencode` for `reviewer` is strictly opt-in (via explicit flag, terminal label, or config), never silently selected over `agy` unless `agy` is unavailable on `PATH`. Every model string stays in router/config defaults — never hardcoded in lane templates ([ADR-0002](0002-model-and-harness-agnostic-launcher.md)).

### 3. Two zero-LLM backends

`internal/router` defines a single backend interface with two zero-LLM implementations:

1. **Built-in deterministic rules scorer (default):**
   - Pure Go, zero external dependencies, target latency under `1 ms`.
   - Scores lane name, optional `--task` text (keyword/shape rules), and available executables on `PATH`.
   - Always available offline and serves as the guaranteed fallback.
2. **Optional self-hosted local HTTP classifier (`local`):**
   - Vendor-neutral self-hosted local software queried over HTTP at `FLEET_ROUTER_LOCAL_URL`, restricted to loopback (`127.0.0.1` / `localhost` / `::1`) by default — zero API keys, zero cloud calls.
   - Supported examples include jev-like (`jevos`), Ollama, Laya, or any small local classifier daemon implementing the loopback JSON contract.
   - Strict **`200 ms` request timeout** with zero retries.
   - **Fail-safe fallback to rules:** any connection error, timeout, non-2xx status, malformed JSON, or low-confidence response falls back immediately to the deterministic rules scorer and records `fallback: true` and the reason in the result.
   - Never invoked when `FLEET_ROUTER_LOCAL_URL` is unset.

**Relation to `ROUTER_CMD` deferred in [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md):** ADR-0008 deferred an arbitrary external subprocess router (`ROUTER_CMD`, e.g., Ollama/Laya/OpenJev) until Phase 3 `fleet relay` hits unstructured prose that deterministic rules misroute. `FLEET_ROUTER_LOCAL_URL` does **not** activate or replace `ROUTER_CMD`; it configures only an optional loopback HTTP probe to a self-hosted local classifier daemon with zero API keys, zero cloud calls, a strict `200 ms` timeout, zero retries, and fail-safe fallback to built-in `rules`. `ROUTER_CMD` remains deferred.

### 4. CLI, JSON, and `fleet doctor` contracts

**CLI command:**

```text
fleet route --lane LANE [--task TEXT] [--json]
```

Optional override flags (`--harness`, `--model`) participate at precedence level 1 so callers can dry-run the full resolution stack without launching an agent.

**JSON output (`--json`):**

```json
{
  "lane": "mechanic",
  "harness": "agy",
  "model": "Gemini Hydrogen (Medium)",
  "source": "router",
  "backend": "rules",
  "fallback": false,
  "reason": "default mechanic tier on primary agy",
  "latency_ms": 0.2
}
```

- `source`: one of `flag`, `label`, `config`, `env`, `router`, `fallback`.
- `backend`: `rules` or `local`.
- `fallback`: `true` if `local` was configured and failed over to `rules`, otherwise `false`.
- Exit codes: `0` resolved, `2` invalid arguments (e.g., missing or unknown `--lane`), `1` unexpected runtime error.

**`fleet doctor` router status row:**

`fleet doctor` reports a single `router` row distinguishing three states (never conflating absent with ok):

- `ok`: a self-hosted local classifier is configured at `FLEET_ROUTER_LOCAL_URL` and responds within `200 ms` (built-in `rules` also available as fallback).
- `absent`: `FLEET_ROUTER_LOCAL_URL` is unset; built-in `rules` backend is in use (reported distinctly so operators know no local classifier is configured).
- `broken`: `FLEET_ROUTER_LOCAL_URL` is set but unreachable, times out past `200 ms`, or returns an invalid payload; `fleet route` falls back to `rules` until repaired.

### 5. Dynamic per-harness model-catalog cache

To prevent model-tier drift without launching LLM sessions on every route lookup:

- **Per-harness non-LLM probes:** when refreshing, reuse each harness's native non-LLM probe or local cache (e.g., `opencode models --pure`, Codex/Claude local picker caches, `agy models` and local CLI state), falling back to static tier defaults when a probe is unavailable or offline.
- **Cache path and TTL:** store per-harness catalogs at `$XDG_CACHE_HOME/herdr-fleet/catalog.<harness>.json` (default `~/.cache/herdr-fleet/`) with a 1–2 day TTL (default `48h`, configurable via `FLEET_CATALOG_TTL`).
- **On-demand busting and weird-cache recovery:** support explicit invalidation via `fleet route --refresh-catalog` / `--bust-cache`, and automatically rebuild whenever a cache file is corrupt, unreadable, schema-mismatched, empty, or reports an unknown model ("stale/weird" state).
- **Strict idempotency:** write via a unique temp file in the cache directory followed by atomic rename (`os.replace`-equivalent with cleanup on error), treat fresh cache hits as zero-write no-ops, and ensure repeated refreshes converge to identical normalized output with zero duplicate entries.

## Alternatives and consequences

- **Call an LLM for every routing decision:** Rejected. Violates [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md); adds hundreds of milliseconds to seconds of latency and burns tokens before the worker starts.
- **Hardcode model names in lane templates:** Rejected. Repeats the `oc-herdr` drift removed in [ADR-0002](0002-model-and-harness-agnostic-launcher.md).
- **Require a local classifier daemon (or cloud API key):** Rejected. Adds an operational dependency, credential requirement, and failure mode; keeping the self-hosted `local` backend optional behind loopback-only `FLEET_ROUTER_LOCAL_URL` with zero API keys, zero cloud calls, and a strict `200 ms` timeout preserves zero-dep reliability.
- **Consequence:** `fleet agent-exec` and coordinators can inspect and share one deterministic routing decision via `internal/router` and `fleet route --json`, while operators retain full override control via flags and labels.

## Evidence / History

- Proposed 2026-12-24 (Wave 10); design record only — no `internal/router` implementation or `fleet route` subcommand yet.
- Disposition: **AMEND** [ADR-0002](0002-model-and-harness-agnostic-launcher.md) (Accepted — harness-agnostic launcher, invariants, and strict flags/labels/config/env precedence).
- Related records:
  - [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md) (Accepted — `herdr-core` transport and atomic `fleet.*` labels on `$HC_TERMINAL_ID`).
  - [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted — phased roadmap covering `fleet agent-exec` and `fleet doctor`).
  - [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) (Accepted — script-first local-first routing and deferred `ROUTER_CMD`).
  - [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (Accepted — `HARNESS_ORDER` and four-state `fleet doctor` absent/ok/broken reporting).
  - [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed — respawn cutover/process-guard/storm-limit boundary; no scope duplication).
  - [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md) (Accepted — harness startup baselines and default `HARNESS_ORDER`).
