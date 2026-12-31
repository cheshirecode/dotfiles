# 0021: Tab naming, non-LLM command tabs, and deterministic telemetry

Status: Accepted.

## Context

Live dogfooding of multi-generation fleets exposed three operational gaps: Herdr tabs lacked readable, respawn-aware names; non-LLM utility commands (watchers, builds, servers) had no launcher that kept them out of fleet worker accounting; and `agy` token telemetry relied on a `created_ms` heuristic that left tabs reporting `unknown`. It also surfaced three guard lessons where checks either read the wrong field or left unguarded bypasses open.

## Decision

1. **Herdr tab naming and respawn counters.** `fleet new` sets an initial tab name when empty (`--tab-name NAME`, or default `<base> #1`, with `"coordinator"` for the orchestrator). `fleet cycle` preserves existing or user-renamed tab names and increments `#N` counters via `NextCycleTabName`. `fleet layout rename` supports `--addr --name` on any tab (including non-LLM tabs) and `--all` (skipping retired addresses and preserving existing names unless `--force`).
2. **Non-LLM command tabs.** `fleet run [--tab-name NAME] [--name NAME] [--cwd DIR] [--space ID | --no-space] [--on MACHINE] [--label K=V] [--json] -- <cmd...>` spawns raw commands via `hc run --bg --json ... -- <argv...>` labeled `fleet.kind=cmd` without `fleet=1`, so they never count toward `--max-tabs` and are never touched by `fleet cycle` or `fleet layout rename --all`. Because `fleet run` launches a non-LLM command tab rather than running hands-on shell work inline, it is **allowed** in the `fleet-orchestrator` pre-tool guard (`fleetOrchestratorAllowed`). **Tradeoff (`fleet run` vs `mechanic`):** use `fleet run -- <cmd...>` for deterministic zero-LLM shell commands that either need no wakeup or explicitly end with a reporting/exit signal (no LLM tokens, no orchestrator polling); use a short-lived `fleet new --role mechanic` session (minimum turns, async `fleet report`) whenever you need async completion/error wakeup, output watching, or brief triage on failure.
3. **Deterministic `agy` telemetry binding.** `cli.Run` best-effort records `HC_TERMINAL_ID -> ANTIGRAVITY_CONVERSATION_ID` under `<stateDir>/conv/<addr>` (`0700` dir, `0600` file, atomic temp+rename, idempotent skip, traversal-safe path). `ResolveAgyConversationID` checks this binding ahead of the `created_ms` heuristic.
4. **Standing lessons-to-guards invariants.**
   - `Deliver` inspects `Status.State` via `effectiveAgentState` (falling back to non-lifecycle `term.State`), never raw `term.State` alone (which is always `"live"`/`"exited"` on real `hc get --json`).
   - `TestNoRawHCSendOutsideDeliver` fails if any non-test Go file under `packages/fleet/internal/` calls `.Send(` outside `internal/hc/deliver.go` and `internal/hc/client.go`.
   - `brief.Load` calls `os.Stat` before `os.ReadFile` and rejects files larger than `MaxBriefBytes` (64 KiB) with `ErrBadBrief`.
   - CLI tests isolate `XDG_STATE_HOME` so test runs never leak `.local/` directories into the repo.
   - `TestOrchestratorTemplateMatchesGuard` fails if `templates/fleet-orchestrator.md` forbids `fleet run` or drops the zero-LLM `fleet run` vs LLM `mechanic` contract, or if the orchestrator pre-tool guard stops allowing `fleet run` (including `--help` and `-- <cmd...>`) or stops blocking direct hands-on commands (`bash`, `go test`, `env`, `git commit`).

## Alternatives and consequences

- **Labeling `fleet run` tabs with `fleet=1`**: mixes utility processes into `--max-tabs`, `fleet cycle`, and `fleet layout rename --all`; `fleet.kind=cmd` keeps them observable without treating them as agent workers.
- **Overwriting user-renamed tabs on `fleet cycle` or `layout rename --all`**: destroys operator orientation; preserving existing names (unless `--force`) keeps manual labels stable while still incrementing `#N` counters.
- **Relying solely on `created_ms` for `agy` telemetry**: breaks when multiple sessions start closely together or after restarts; persisting the terminal-to-conversation binding is deterministic while degrading safely if absent.
- **Consequence**: `fleet run` tabs are intentionally excluded from agent lifecycle automation and must be managed or closed explicitly when no longer needed.

## Evidence / History

- Commits: `2e14307` (Herdr tab naming, respawn counters, layout rename), `51d7760` (`fleet run` command tabs), `f2bf8cd` (persistent `agy` conversation binding), `cde2d0b` (`effectiveAgentState`, routing all sends through `Deliver` + `TestNoRawHCSendOutsideDeliver`, and 64 KiB `brief.Load` cap), and `6404b20` (allow `fleet run` in `fleetOrchestratorAllowed` + zero-LLM `fleet run` vs LLM `mechanic` guidance).
- Live dogfood verification: `t2d`/`t2f` `fleet run` tabs, `fl1-coder-1` telemetry flip from `unknown` to `411k`, and Stage 2 respawns (`coder-1 #3`, `reviewer-1 #7`).
- Builds on [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md) (labels), [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md) (XDG isolation), and [ADR-0015](0015-guarded-delivery-turn-gated-wait-and-session-contract.md) (guarded delivery and brief cap).
