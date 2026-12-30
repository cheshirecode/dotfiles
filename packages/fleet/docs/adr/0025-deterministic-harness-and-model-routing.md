# 0025: Deterministic harness and model routing

Status: Accepted (amendment to [ADR-0002](0002-model-and-harness-agnostic-launcher.md)).

## Context

**Disposition: AMEND [ADR-0002](0002-model-and-harness-agnostic-launcher.md) (Accepted).**

[ADR-0002](0002-model-and-harness-agnostic-launcher.md) defines the harness and model resolver for `fleet agent-exec` over atomic `fleet.*` labels ([ADR-0001](0001-herdr-core-transport-and-stateless-labels.md)). [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) commits `fleet` to script-first, local-first routing while deferring an external subprocess router (`ROUTER_CMD`). [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) sets the `HARNESS_ORDER` contract and four-state `fleet doctor` reporting (separating `absent` from `ok`), and [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md) records startup baselines and the updated default `HARNESS_ORDER`.

**Boundaries:**
- [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed) owns respawn cutover, process guards, and storm limits. This ADR owns only pre-launch deterministic harness/model/lane routing.
- `skills/which-model` remains a pure model catalog and advisory skill (no `--route`, no classifier adapter, no automated routing logic). Deterministic routing lives exclusively in `packages/fleet/internal/router` and `fleet route`.

Without this layer, callers lacked a unified zero-LLM routing API and drifted into ad-hoc overrides instead of subscription-aware lane defaults.

## Decision

Amend [ADR-0002](0002-model-and-harness-agnostic-launcher.md) with a fast, zero-LLM routing layer (`packages/fleet/internal/router` and `fleet route`), backed by deterministic rules by default and an optional loopback HTTP classifier (`backend: "local"`).

**Strictly mechanical post-triage rule:** routing **MUST** perform zero LLM calls inside `internal/router` or `fleet route`. Automatic task decomposition to the smallest/cheapest tier is out of scope and deferred.

**Unchanged [ADR-0002](0002-model-and-harness-agnostic-launcher.md) invariants:**
- Zero hardcoded harness names or model IDs in lane templates (`fleet-orchestrator`, `fleet-coder`, `fleet-reviewer`, `fleet-mechanic`).
- Safe line-by-line `KEY=VALUE` config parsing (never `source` the config file).
- `fleet agent-exec --print-cmd` dry-run inspection preserved.
- Strict flags > labels > config > env ordering preserved untouched.

### 1. Explicit deterministic precedence

Highest to lowest:

1. **Explicit CLI flags** (`--harness`, `--model`, `--lane`)
2. **`hc` terminal labels** on `$HC_TERMINAL_ID` (`fleet.harness`, `fleet.model`, `fleet.lane`; atomic per [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md))
3. **Config file** (`LANE_<UPPER_SHORT_LANE>_HARNESS`/`_MODEL`, `DEFAULT_HARNESS`/`_MODEL`)
4. **Environment variables** (`HERDR_HARNESS`, `HERDR_MODEL`)
5. **`internal/router`** (`rules` default, optional `local` via `FLEET_ROUTER_LOCAL_URL`) for `--lane` / `--task`
6. **`HARNESS_ORDER` / `HERDR_HARNESS_ORDER` `PATH` fallback** — `config.DefaultHarnessOrder` aligns with `router.DefaultHarnessOrder` (`aa4166a`): `opencode`, `agy`, `claude`, `codex`, `gemini` ([ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md)).

### 2. Gemini Pro subscription bias and lane model tiers

Default routing selects `agy` across all four standard lanes with cost-tiered escalation: every lane starts on the cheapest tier fitting routine work and escalates only on deterministic keywords.

| Lane | Primary harness | Default / escalation tier(s) | Opt-in cross-harness |
| --- | --- | --- | --- |
| `orchestrator` | `agy` | `Gemini Helium (Medium)` → `Gemini Helium (High)` → `Orchestrator (Neon)` | — |
| `coder` | `agy` | `Gemini Helium (Medium)` or `Gemini Neon (Medium)` | — |
| `mechanic` | `agy` | `Gemini Hydrogen (Medium)` or `Gemini Helium (Low)` | — |
| `reviewer` | `agy` | `Gemini Neon (Medium)` or `Gemini Neon (High)` | `opencode` |

- **`orchestrator` ladder (owner directive 2026-12-25):** Helium is the floor (no lane defaults to Carbon). Routine coordination uses `Gemini Helium (Medium)`, planning/research keywords (`architect`, `research`, `migration`) escalate to `Gemini Helium (High)`, and pressure keywords (`incident`, `storm`, `multi-lane`, `design review`) escalate to `Orchestrator (Neon)`.
- **`reviewer` ladder:** starts at `Gemini Neon (Medium)` and deep-review keywords (`security`, `audit`, `deep`, `thorough`, `threat`, `architect`) escalate effort to `Gemini Neon (High)` — never down to a lighter tier.
- **Cross-harness `opencode` for `reviewer`** is strictly opt-in (flag, label, or config), never silently chosen over `agy` while `agy` is on `PATH`.

**OpenCode main-loop model and effort ladder:** ids verified against `opencode models` (the floating alias retired in 2026-12-29 is replaced by pinned `openrouter/deepseek/deepseek-v4.1-flash`):

| Lane | `opencode` model reference | Escalation |
| --- | --- | --- |
| `mechanic` | `openrouter/deepseek/deepseek-v4.1-flash` | none — stays on small model |
| `orchestrator` | `openrouter/deepseek/deepseek-v4.1-flash#low` | none — coordinator tier is `low` fleet-wide |
| `coder` | `openrouter/deepseek/deepseek-v4.1-flash#low` | heavy coding (`architect`, `refactor`, `concurrency`, `migration`, `multi-file`, `redesign`, `complex`) and pressure keywords escalate to `openrouter/z-ai/glm-5.2` |
| `reviewer` | `openrouter/deepseek/deepseek-v4.1-flash` | effort ladder: `#low` start, `#high` on deep-review keywords, `#max` on pressure keywords |

The DeepSeek V4.1 Flash effort ladder is `low` / `high` / `max` and has **no `medium` tier** (do not reference `#medium`).

**Spawn-path wiring:** `fleet new`, `fleet cycle`, and `fleet agent-exec --lane <lane>` consult `router.Resolve` when flags/labels leave harness or model unset, stamping the resolved model on `fleet.model`. For `claude`/`codex`/`gemini` no `fleet.model` label is stamped. For `opencode`, `agent.Exec` applies the resolved model per session via `opencode api session.create --data '{"model":{"providerID":P,"id":M}}'` and launches `opencode -s <sessionID>` (falling back to plain `opencode` with `model=ignored-for-opencode` on error; `--print-cmd` reports `model=applied-via-opencode-session-create`).

### 3. Two zero-LLM backends

1. **Built-in deterministic rules scorer (default):** pure Go, zero external deps, `< 1 ms` target. Scores lane, optional `--task` keywords, and `PATH` availability; always available offline.
2. **Optional loopback HTTP classifier (`local`):** vendor-neutral self-hosted daemon at `FLEET_ROUTER_LOCAL_URL` (loopback only: `127.0.0.1` / `localhost` / `::1`; zero API keys, zero cloud calls). Strict `200 ms` timeout, zero retries. Any error, timeout, non-2xx, malformed JSON, or low confidence falls back immediately to `rules` with `fallback: true`. Never invoked when unset.

**Relation to `ROUTER_CMD` ([ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md)):** `FLEET_ROUTER_LOCAL_URL` does not activate or replace `ROUTER_CMD` (an external subprocess router, still deferred).

### 4. CLI, JSON, and `fleet doctor` contracts

```text
fleet route --lane LANE [--task TEXT | --task-file PATH] [--harness CMD] [--model ID] [--refresh-catalog | --bust-cache] [--json]
```

- `--harness`/`--model` participate at precedence level 1 for dry-runs.
- With no `--task`/`--task-file`, resolves the lane-default tier (matching `agent-exec --lane`).
- **JSON output (`--json`):**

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

- `source`: `flag` | `label` | `config` | `env` | `router` | `fallback`. `backend`: `rules` | `local`.
- **States / exit codes:** `ok` (`0`), usage `error` or `absent` unknown lane (`2`), `unknown` config/PATH failure (`1`). On failure, `--json` emits `{"state":"error|absent|unknown","error":"..."}`.

**`fleet doctor` router rows (four-state, never conflating `absent` with `ok`):**

- **`router`:** verifies the tier table loads all four standard lanes and resolves a sample `coder` lane (plain task) through the zero-LLM path — reports `ok` / `broken` (missing lanes or failed sample) / `absent` (no standard lanes) / `unknown` (unparseable config). Never prints model IDs.
- **`router-local`:** calls `router.ProbeLocal(FLEET_ROUTER_LOCAL_URL)` with credential redaction — reports `ok` (responds within `200 ms`), `absent` (`FLEET_ROUTER_LOCAL_URL` unset; built-in `rules` active), `broken` (unreachable, timeout `> 200 ms`, or invalid payload; falling back to `rules`), or `unknown`.

### 5. Dynamic per-harness model-catalog cache

- **Live probes with static fallback:** refresh reuses each harness's native non-LLM probe or local cache (e.g., `opencode models --pure`, Codex/Claude picker caches, `agy models`). When a probe is unavailable or offline, `router.LoadOrRefreshCatalog` falls back to the static tier defaults (`DefaultModelsForHarness`).
- **Cache path & TTL:** `$XDG_CACHE_HOME/herdr-fleet/catalog.<harness>.json` (default `~/.cache/herdr-fleet/`), default TTL `48h` (`FLEET_CATALOG_TTL`).
- **Bust & recovery:** `fleet route --refresh-catalog` / `--bust-cache` (`packages/fleet/internal/cli/route_catalog.go`) forces invalidation; corrupt, unreadable, schema-mismatched, empty, or unknown-model caches rebuild automatically.
- **Idempotency:** unique temp file + atomic rename; fresh hits are zero-write no-ops with deduplicated model lists.

## Alternatives and consequences

- **Call an LLM per route decision:** rejected (violates [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md); adds latency and token cost).
- **Hardcode models in lane templates:** rejected (repeats drift removed in [ADR-0002](0002-model-and-harness-agnostic-launcher.md)).
- **Require a local classifier or cloud API key:** rejected (optional loopback-only `FLEET_ROUTER_LOCAL_URL` preserves zero-dep reliability).
- **Consequence:** `agent-exec`, `fleet new`, `fleet cycle`, and coordinators share one deterministic routing decision while keeping full flag/label overrides.

## Evidence / History

- 2026-12-24: drafted (Wave 10), implemented `internal/router`, cost-tiered lane tables, spawn-path wiring, and `fleet route` CLI (Wave 15).
- 2026-12-25: owner directive reset `agy` orchestrator default to `Gemini Helium (Medium)` → `Gemini Helium (High)` → `Orchestrator (Neon)` (no Carbon default); unblocked `opencode` spawn-time model application via `opencode api session.create` + `opencode -s <sessionID>`; removed machine-local `agy` `orchestrator.planner` pin so `--model` governs sessions.
- 2026-12-29: promoted to `Accepted` after wiring `fleet route --refresh-catalog`/`--bust-cache` (`route_catalog.go`) and `fleet doctor` `router-local` row; retired floating OpenRouter alias in favor of pinned `openrouter/deepseek/deepseek-v4.1-flash`.
- 2026-12-30 (`aa4166a`): aligned `config.DefaultHarnessOrder` with `router.DefaultHarnessOrder` (`opencode`, `agy`, `claude`, `codex`, `gemini`) and eliminated remaining non-test references to the retired floating alias.
- Related: [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md), [ADR-0002](0002-model-and-harness-agnostic-launcher.md), [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md), [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md), [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md).
