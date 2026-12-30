# 0025: Deterministic harness and model routing

Status: Accepted (amendment to [ADR-0002](0002-model-and-harness-agnostic-launcher.md)).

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
| `orchestrator` | `agy` | `Gemini Helium (Medium)` → `Gemini Helium (High)` → `Orchestrator (Neon)` | — |
| `coder` | `agy` | `Gemini Helium (Medium)` or `Gemini Neon (Medium)` | — |
| `mechanic` | `agy` | `Gemini Hydrogen (Medium)` or `Gemini Helium (Low)` | — |
| `reviewer` | `agy` | `Gemini Neon (Medium)` or `Gemini Neon (High)` | `opencode` |

**Cost-tiered routing principle:** every lane starts on the cheap tier that fits its routine work and escalates a tier only when the task text matches deterministic complexity keywords — expensive tiers are reached only through keyword escalation, never as a lane default. The `orchestrator` lane runs a three-step ladder (**owner directive 2026-12-25 01:03 supersedes Carbon-first (bd94650): agy orchestrators default to `Gemini Helium (Medium)` → `Gemini Helium (High)` → `Orchestrator (Neon)`** — Helium is the floor; no lane defaults to Carbon): routine coordination starts on `Gemini Helium (Medium)` (the lightest tier suitable for routine coordination — owner directive ruled out Carbon as the default; `skills/which-model/references/routing.md` documents `Gemini Helium` as the default executor model for the Orchestrator agent on all plans, so starting there is suitable), planning/research keywords (`architect`, `research`, `migration`) escalate to `Gemini Helium (High)`, and fleet-scale pressure keywords (`incident`, `storm`, `multi-lane`, `design review`) escalate to `Orchestrator (Neon)` — the expensive tier is still reserved for the pressure set, never handed to routine coordination. `reviewer` starts at the flagship `Gemini Neon (Medium)` tier (high-difficulty lane) and deep-review keywords (`security`, `audit`, `deep`, `thorough`, `threat`, `architect`) escalate effort on the same tier (`Gemini Neon (High)`) — never down to a lighter tier (`Gemini Carbon` is the lighter/faster tier: mechanical search, quick edits, high-volume sweeps).

**OpenCode main-loop model and effort ladder:** the oc LANE determines the main-loop MODEL, not just the effort variant (ids verified against `~/.config/opencode/opencode.jsonc` and the `opencode models` listing):

| Lane | oc model reference | Escalation |
| --- | --- | --- |
| `mechanic` (light) | `openrouter/deepseek/deepseek-v4.1-flash` (the `small_model`) | none — mechanical work stays on the small model |
| `orchestrator` (coordinator) | `openrouter/deepseek/deepseek-v4.1-flash#low` (the `model`) | none — the coordinator tier is `low` fleet-wide, even on pressure keywords |
| `coder` | `openrouter/deepseek/deepseek-v4.1-flash#low` | hard coding keywords (`architect`, `refactor`, `concurrency`, `migration`, `multi-file`, `redesign`, `complex`) and fleet-scale pressure keywords escalate to the heavy model `openrouter/z-ai/glm-5.2` |
| `reviewer` | `openrouter/deepseek/deepseek-v4.1-flash` | keeps the DeepSeek V4.1 Flash effort ladder: `#low` start, `#high` on deep-review keywords (`security`, `audit`, `deep`, `thorough`, `threat`, `architect`), `#max` on pressure keywords (`incident`, `storm`, `multi-lane`, `design review`) |

The DeepSeek V4.1 Flash effort ladder remains `low` / `high` / `max` and has **NO `medium` tier** (a common wrong assumption — do not reference `#medium` in configs); `#variant` is OpenCode's `provider/model#variant` effort suffix. Where the lane keeps DeepSeek V4.1 Flash, the tier is expressed as the effort variant; where the lane escalates by model (`coder` heavy coding), the heavier model id replaces the effort step on the same id.

**Delegation escalation without manual flags:** a coordinator spawning a worker must not hand-pick a tier. `fleet route --lane <lane> --task <task> --json` (§4) resolves the worker's harness, model, and reason deterministically from the task text; the resolved model reference is passed to the spawn (e.g. `fleet new --model`, or the `fleet.model` terminal label) so the tier comes from the router's keyword decision, not a hand-picked flag. **Spawn-path wiring (2026-12-24):** `fleet new`, `fleet cycle`, and `fleet agent-exec --lane <lane>` now consult `router.Resolve` when flags/labels left the harness or model unset, and carry the resolved decision — `fleet new`/`fleet cycle` stamp it as the `fleet.model` terminal label the child's `agent-exec` resolves at level 2 (agy flows onto `--model` in the built argv); `fleet agent-exec --lane <lane>` resolves the lane-default tier directly (the task text is not available at `agent-exec` resolution time — it is delivered as the session's first message by the template mechanism — so the lane default applies, e.g. `Gemini Helium (Medium)` on agy, `#low` on oc). The router carries tier models only for `agy` and `opencode`: for `claude`/`codex`/`gemini` no `fleet.model` label is stamped and the child resolves its own default. **OpenCode remains codified-but-latent at spawn time:** the interactive `opencode` root command exposes no `--model`/`-m` flag and no `OPENCODE_MODEL` environment variable (only the non-interactive `opencode run` subcommand accepts `-m`), and model selection comes from config/session — so the oc ladder resolves and is stamped on `fleet.model` labels, but no spawn-time mechanism applies it to the launched TUI session. Applying it will need an upstream spawn-time model mechanism (flag, env, or per-session config); the `fleet route` subcommand remains pending.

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
- Amended 2026-12-24 (cost-tiered routing): lane table updated to the cost-tiered principle (orchestrator starts at `Gemini Helium (Medium)` and escalates to `Orchestrator (Neon)`; reviewer deep-review escalation corrected to `Gemini Neon (High)` — escalating to `Gemini Carbon (Medium)` moved deep review onto the lightest tier and was inverted); OpenCode GLM Flash Latest effort ladder codified (`low`/`high`/`max`, no `medium`); `internal/router` implementation and lane-escalation tests exist (`packages/fleet/internal/router`); the `fleet route` subcommand and `agent-exec` router wiring remain pending.
- Amended 2026-12-24 (second pass, owner directives A/B + spawn wiring): orchestrator starts at `Orchestrator (Carbon)` (checked against `skills/which-model/references/routing.md` — documented as the lightweight orchestrator for routine coordination, no suitability conflict) with the three-step ladder Carbon → `Gemini Helium (Medium)` (planning/research keywords) → `Orchestrator (Neon)` (pressure keywords); oc lane-determined main-loop models codified with verified ids (`mechanic` → `openrouter/deepseek/deepseek-v4.1-flash`, coordinator → `openrouter/~z-ai/glm-flash-latest#low`, heavy coding escalation → `openrouter/z-ai/glm-5.2`, reviewer keeps the GLM Flash effort ladder); spawn-path wiring landed (`fleet new`/`fleet cycle`/`fleet agent-exec` consult `router.Resolve`, resolved tier carried as the `fleet.model` label, agy onto `--model`); oc spawn-time application recorded precisely as blocked (interactive `opencode` root command has no `--model`/`-m` flag and no `OPENCODE_MODEL` env var; only non-interactive `opencode run -m` accepts a model) — codified-but-latent pending an upstream mechanism.
- Amended 2026-12-25 (oc spawn-time model application unblocked): the "no mechanism" record above is stale — coordinator probe (2026-12-25, opencode v2 CLI) verified a working per-session mechanism: `opencode api session.create --data '{"model":{"providerID":P,"id":M}}'` returns `{"data":{"id":"ses_…","model":…}}` accepting the model id with its `#variant` effort suffix, and the interactive root command accepts `opencode -s <sessionID>` (continue-or-create) plus `--prompt/-p`; no global `OPENCODE_MODEL` env var exists (`opencode service set env` sets server-process env, not a per-session model — not the mechanism). `agent.Exec` now, for harness `opencode` with a non-empty resolved model, creates the session first and launches `opencode -s <sessionID>` with the existing extra args; on any `session.create` failure (server down, malformed reply, malformed model string) it falls back to the plain `opencode` launch with the `model=ignored-for-opencode` diagnostic — never failing the spawn. `--print-cmd` now reports `model=applied-via-opencode-session-create`.
- Amended 2026-12-24 (Wave 15, `fleet route` subcommand shipped): the "the `fleet route` subcommand remains pending" record above is stale — the operator-facing surface now exists as `fleet route --lane LANE [--task TEXT | --task-file PATH] [--harness CMD] [--model ID] [--json]`. It calls `router.Resolve` directly (strictly zero LLM calls, stated in `--help`); with no `--task`/`--task-file` it resolves the lane-DEFAULT tier (exactly what `agent-exec --lane` runs — same path, printed instead of launched); `--harness`/`--model` participate at precedence level 1 so the full stack can be dry-run without launching an agent. Failure reporting names four states, never conflating a resolve failure with "no route": `error` (usage: missing `--lane`, unknown option, `--task` plus `--task-file`, unreadable `--task-file`; exit 2), `absent` (lane unknown to the tier table; exit 2), `unknown` (config unparseable or no harness found on PATH; exit 1), and `ok` (exit 0). `--json` emits the §4 machine shape on success and `{"state":"error|absent|unknown","error":"…"}` on failure; the schema is documented in `--help`. `fleet doctor` gains a `router` row in the existing row style: it verifies the tier table loads all four standard lanes and that a sample `coder` lane (plain task, no keyword escalation) resolves through the same zero-LLM path, reporting ok / broken (missing lanes or failed sample resolution) / absent (tier table yields no standard lanes) / unknown (config unparseable) — the row never prints model ids (repo defaults; leak-guard discipline). This row is distinct from the §4 `FLEET_ROUTER_LOCAL_URL` probe row, which remains as specified there.
- Amended 2026-12-25 (owner directive 2026-12-25 01:03 supersedes Carbon-first (bd94650): agy orchestrators default to `Gemini Helium (Medium)` → `Gemini Helium (High)` → `Orchestrator (Neon)`; Helium is the floor, no Carbon defaults): the three-step agy orchestrator ladder was reset from Carbon → Helium Medium → Neon to **Helium Medium → Helium High → Neon**. The owner ruled Carbon a mistake as the orchestrator default; `Gemini Helium (Medium)` is now the lightest tier (routine coordination), planning/research keywords (`architect`, `research`, `migration`) escalate to `Gemini Helium (High)`, and fleet-scale pressure keywords (`incident`, `storm`, `multi-lane`, `design review`) escalate to `Orchestrator (Neon)` — the expensive tier remains reserved for the pressure set. No lane in `laneSpecs` defaults to Carbon; `DefaultModelsForHarness` still lists `Gemini Carbon (Medium)` as an available agy model (catalog recovery), not a lane default. Tests (`escalation_test.go`, `router_test.go`) and the ADR table/prose were updated. Separately, the agy tier-delivery gap was closed: the machine-local `~/.gemini/antigravity-cli/settings.json` `orchestrator.planner` pin (`Gemini Neon (Medium)`) was removed so the `--model` flag fleet passes (the router-resolved tier) actually governs the running agy Orchestrator-agent session — previously the agent's planner pin overrode `--model` and the session landed on Neon regardless of the router's decision.
- Amended 2026-12-29 (Accepted — §4/§5 CLI wiring shipped): `fleet route --refresh-catalog` / `--bust-cache` wired to `router.LoadOrRefreshCatalog` (`packages/fleet/internal/cli/route_catalog.go`), writing `$XDG_CACHE_HOME/herdr-fleet/catalog.<harness>.json` with zero-write fresh hits, atomic rebuild on bust/corrupt cache, and deduplicated model lists; `fleet doctor` gains the `router-local` row calling `router.ProbeLocal(FLEET_ROUTER_LOCAL_URL)` with four-state reporting (`ok`/`broken`/`absent`/`unknown`) and credential redaction. Status promoted from `Proposed` to `Accepted` as an amendment to [ADR-0002](0002-model-and-harness-agnostic-launcher.md).
- Amended 2026-12-29 (retired floating alias `openrouter/~z-ai/glm-flash-latest`): replaced `openrouter/~z-ai/glm-flash-latest` with the pinned, catalog-verified model `openrouter/deepseek/deepseek-v4.1-flash` (same `$0.13/$0.59` per 1M token tier, 1M context, reasoning + tool calls) in `.config/opencode/opencode.jsonc`, `internal/router`, `internal/station`, `internal/agent`, and tests after the floating alias `#low` tier went unavailable on OpenRouter. The `low` / `high` / `max` (no `medium`) effort ladder is unchanged.
- Disposition: **AMEND** [ADR-0002](0002-model-and-harness-agnostic-launcher.md) (Accepted — harness-agnostic launcher, invariants, and strict flags/labels/config/env precedence).
- Related records:
  - [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md) (Accepted — `herdr-core` transport and atomic `fleet.*` labels on `$HC_TERMINAL_ID`).
  - [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted — phased roadmap covering `fleet agent-exec` and `fleet doctor`).
  - [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) (Accepted — script-first local-first routing and deferred `ROUTER_CMD`).
  - [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (Accepted — `HARNESS_ORDER` and four-state `fleet doctor` absent/ok/broken reporting).
  - [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed — respawn cutover/process-guard/storm-limit boundary; no scope duplication).
  - [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md) (Accepted — harness startup baselines and default `HARNESS_ORDER`).
