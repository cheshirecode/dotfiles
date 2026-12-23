---
name: herdr-fleet
description: "Drive a model- and harness-agnostic fleet of persistent child agents through herdr-core (spawn, steer, wait, read, kill, report) using fleet-* templates and herdr-agent."
---

# herdr-fleet

One herdr session controls a fleet of persistent child agents regardless of
which CLI harness (`claude`, `opencode`, `codex`, `gemini`, `agy`, or custom)
or model runs in each lane. `bin/herdr-fleet` owns naming (`fl*`), worktrees,
atomic `fleet.*` labels, and the recursion cap; `bin/herdr-agent` resolves the
harness and model per child.

## Commands

| Need | Run |
| --- | --- |
| Check ground | `herdr-fleet doctor` |
| Delegate one task | `herdr-fleet spawn [--lane NAME] [--harness CMD] [--model ID] [--worktree] [--on MACHINE] -- TASK...` |
| Steer a child | `herdr-fleet send NAME "additional instruction"` |
| Wait for helpers | `herdr-fleet wait --children all` (or `any`; never sleep/poll) |
| Collect output | `herdr-fleet read NAME --lines 100` |
| Fleet status | `herdr-fleet ls [--all] [--json]` |
| Stop / forget | `herdr-fleet kill NAME` / `herdr-fleet rm NAME` |
| Report (child-side) | `herdr-fleet report "result or blocker"` |
| Current depth | `herdr-fleet gen` |

Lane templates: `fleet-coder` (default), `fleet-mechanic`, `fleet-reviewer`,
`fleet-orchestrator`. Short aliases (`coder`, `mechanic`, `reviewer`,
`orchestrator`) resolve to `fleet-<name>` when installed.

## Harness and model selection

`herdr-agent` resolves harness and model in strict precedence order:

1. Explicit CLI flags (`--harness`, `--model`, `--lane`)
2. Herdr terminal labels (`fleet.harness`, `fleet.model`, `fleet.lane`)
3. Config file `${HERDR_FLEET_CONFIG:-~/.config/herdr-fleet/config}`:
   - `LANE_<UPPER_SHORT_LANE>_HARNESS` / `LANE_<UPPER_SHORT_LANE>_MODEL`
   - `DEFAULT_HARNESS` / `DEFAULT_MODEL`
   - `HARNESS_ORDER` (default: `claude opencode codex gemini agy`)
4. Environment variables (`HERDR_HARNESS`, `HERDR_MODEL`, `HERDR_HARNESS_ORDER`)
5. First executable found on `PATH` from `HARNESS_ORDER`

Config uses plain `KEY=VALUE` lines (never sourced). Examples:

```ini
DEFAULT_HARNESS=claude
LANE_REVIEWER_HARNESS=gemini
LANE_REVIEWER_MODEL=gemini-2.5-pro
HARNESS_ORDER=claude opencode codex gemini agy
```

Built-in interactive adapters:

- `claude`: `claude [--model ID]`
- `opencode`: `opencode [-m ID]` (reloads `.envrc` from cwd/git root or dotfiles checkout)
- `codex`: `codex --no-daemon [-m ID]`
- `gemini`: `gemini [-m ID]`
- `agy`: `agy [--model ID]`
- custom `<cmd>`: `<cmd> [--model ID]`

Inspect resolution without launching: `herdr-agent --lane reviewer --print-cmd`.

## Rules

- Put the full task in `spawn` with exact spec and definition of done.
- Status-silent TUIs withhold the initial launch task (`first_message.sent: false`); `herdr-fleet spawn` waits up to `HERDR_FLEET_SETTLE` seconds (default 8) and delivers once via `hc send` if still live and unsent. Never blind-resend.
- Children never commit or push. Verify results yourself, port changes, and commit by concern.
- `spawn` refuses at `--gen-cap` (default 2, exit 3). At the cap, do the work yourself instead of retrying.
- Children end when their parent ends unless spawned with `--outlive`.
- Children report back via `herdr-fleet report "result or blocker"` (exit 3 if parentless).
