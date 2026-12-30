# 0002: Model- and harness-agnostic launcher

Status: Accepted.

## Context

The earlier `oc-herdr` fleet harness coupled templates, naming, and launcher logic exclusively to `opencode` and hardcoded OpenRouter model IDs directly inside template frontmatter. It was removed twice (`84d73b2`, `56de86d`).

Meanwhile, real machines run different combinations of interactive coding CLIs (`claude`, `opencode`, `codex`, `gemini`, `agy`, or custom wrappers), and the predecessor `apps/fleet` prototype ([ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md)) targeted only Claude Code and Codex. Hardcoding a single CLI or model ID causes immediate drift and breaks portability across machines, accounts, and budgets.

## Decision

1. All lane templates (`fleet-orchestrator`, `fleet-coder`, `fleet-reviewer`, `fleet-mechanic`) invoke `command: fleet agent-exec` with zero hardcoded harness names or model IDs.
2. Resolve `harness`, `model`, and `lane` with strict, deterministic precedence (highest to lowest):
   1. Explicit CLI flags (`--harness`, `--model`, `--lane`)
   2. `hc` terminal labels on `$HC_TERMINAL_ID` (`fleet.harness`, `fleet.model`, `fleet.lane`)
   3. Safe line-by-line config file (`${HERDR_FLEET_CONFIG:-${XDG_CONFIG_HOME:-~/.config}/herdr-fleet/config}`): `LANE_<UPPER_SHORT_LANE>_HARNESS`/`_MODEL`, `HARNESS_<KEY>_MODEL`, then `DEFAULT_HARNESS`/`_MODEL`, then `HARNESS_ORDER` *(note: `agent.Resolve` reads `HARNESS_<KEY>_MODEL`, whereas `internal/router/router.go` does not — known gap)*
   4. Environment variables (`HERDR_HARNESS`, `HERDR_MODEL`, `HERDR_HARNESS_ORDER`)
   5. First executable found on `PATH` from `HARNESS_ORDER` (default: `opencode agy claude codex gemini`, aligned across `config.DefaultHarnessOrder` and `router.DefaultHarnessOrder` in `aa4166a`)
3. Ship interactive-only harness adapters (never one-shot print mode, so every child stays steerable):
   - `claude`: `claude [--model ID]`
   - `opencode`: `opencode -s <sessionID>` (model applied at spawn time via `opencode api session.create`; OpenCode v2 root command rejects `-m` — see [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md), [ADR-0025](0025-deterministic-harness-and-model-routing.md))
   - `codex`: `codex --no-daemon [-m ID]` (per `hc --skill`)
   - `gemini`: `gemini [-m ID]`
   - `agy`: `agy [--model ID]`
   - `<custom>`: `<custom> [--model ID]`
4. Never `source` the config file; parse plain `KEY=VALUE` lines to prevent arbitrary shell execution.
5. Provide `fleet agent-exec --print-cmd` so users and tests can inspect exact resolution without launching an agent.

## Alternatives and consequences

- **One template per harness (`claude-coder`, `codex-coder`, `oc-coder`)**: multiplies template maintenance by N harnesses x M roles.
- **Hardcoded model IDs in templates**: drifts whenever provider catalogs or budgets change (as seen in `a951655`, `84cd6e2`).
- **Config-only (no label override)**: prevents spawning two siblings in the same lane with different models or harnesses concurrently.

## Evidence / History

- Removals `84d73b2`, `56de86d`: dropped `opencode`-coupled `oc-herdr`.
- Commit `e912e96`: shipped 5-level resolution and interactive adapters, verified across 59 mocked tests and live `herdr-core 0.1.23`.
