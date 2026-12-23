---
name: fleet
description: "Drive a model- and harness-agnostic fleet of persistent agent sessions through herdr-core (new, ls, read, send, stop, close, report, agent-exec) using fleet-* templates."
---

# fleet

`fleet` (Go binary from `packages/fleet/`) manages persistent child agent
sessions through `herdr-core` (`hc`), regardless of CLI harness (`claude`,
`codex`, `opencode`, `gemini`, `agy`, or custom) or model.

## Commands

| Need | Run |
| --- | --- |
| Check ground | `fleet doctor` |
| Link templates | `fleet setup [--dry-run]` |
| Launch a session | `fleet new [--role NAME] [--harness CMD] [--model ID] [--brief FILE | --worklog-context FILE] [--lineage ID] [--worktree] [--on MACHINE] [--max-tabs N] -- TASK...` |
| List / hierarchy | `fleet ls [--all] [--json]` / `fleet tree [--all] [--json]` |
| Wait without polling | `fleet await [--children all|any | --pr N | --run ID [--repo O/R]]` |
| Context telemetry | `fleet telemetry NAME [--json]` |
| Inspect one | `fleet get NAME` |
| Read output | `fleet read NAME [--lines N]` |
| Steer a session | `fleet send NAME "additional instruction"` |
| Interrupt turn | `fleet stop NAME` |
| Kill and remove | `fleet close NAME` |
| Report (child-side) | `fleet report "result or blocker"` |
| Current depth | `fleet gen` |
| Preview resolution | `fleet agent-exec [--lane NAME] --print-cmd` |
| Respawn ready / busy | `fleet ready-to-cycle [--note TEXT] [--worklog-slug SLUG]` / `fleet busy [--ttl 10m] [--reason TEXT] [--clear]` |
| Bridge note (<= 3 KB) | `fleet bridge write\|read\|check [options]` |

Role templates: `fleet-coder` (default), `fleet-mechanic`, `fleet-reviewer`,
`fleet-orchestrator`. Short aliases (`coder`, `mechanic`, `reviewer`,
`orchestrator`) resolve to `fleet-<name>` when installed.

## Harness and model selection

`fleet agent-exec` resolves harness and model in strict precedence:

1. Explicit CLI flags (`--harness`, `--model`, `--lane`)
2. Herdr terminal labels (`fleet.harness`, `fleet.model`, `fleet.lane`)
3. Config file `${HERDR_FLEET_CONFIG:-${XDG_CONFIG_HOME:-~/.config}/herdr-fleet/config}`:
   - `LANE_<UPPER_SHORT_LANE>_HARNESS` / `LANE_<UPPER_SHORT_LANE>_MODEL`
   - `HARNESS_<KEY>_SETTLE` / `HARNESS_<KEY>_ARGS` (per-harness startup settle seconds and extra flags; defaults: `opencode` 4s, `agy` 12s)
   - `RESPAWN_TOKENS` (default `150000`, reported by `fleet telemetry`)
   - `DEFAULT_HARNESS` / `DEFAULT_MODEL`
   - `HARNESS_ORDER` (default: `claude opencode codex gemini agy`)
   - `MAX_TABS` (optional concurrent `fl*` session cap)
4. Environment variables (`HERDR_HARNESS`, `HERDR_MODEL`, `HERDR_HARNESS_ORDER`)
5. First executable found on `PATH` from `HARNESS_ORDER`

## Rules

- Pass a structured `--brief FILE` (`Goal`, `Done when`, `Report to`, `Limits`) or exact task text after `--`.
- Status-silent TUIs withhold the launch task (`first_message.sent: false`); `fleet new` waits the per-harness settle window (`HERDR_FLEET_SETTLE_<KEY>` > `HARNESS_<KEY>_SETTLE` > `HERDR_FLEET_SETTLE` > default), checks screen fingerprint to avoid duplicate sends, and delivers once via `hc send` only if still missing. Never blind-resend.
- Children never commit or push. Verify results yourself, port changes, and commit by concern.
- `fleet new` refuses at `--gen-cap` (default `2`, exit `3`) and `--max-tabs` (exit `3`).
- Children die with their parent unless launched with `--outlive`.
- Children report back via `fleet report "result or blocker"` (exit `3` if parentless).
- Durable context goes to `worklog-memory`, never chat history. Bridge notes and harness startup memory files are hard-capped at `<= 3072` bytes across every harness in `HARNESS_ORDER` (`opencode`, `agy`, `claude`, `codex`, `gemini`).
- Busy sessions defer auto-respawn via `fleet busy` (bounded lease, default `10m`, max `60m`) and signal safe boundaries via `fleet ready-to-cycle` (pairs with `fleet bridge write` when `--note`/`--worklog-slug` is supplied).
