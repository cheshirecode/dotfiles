---
name: worklog
description: Manage the shared _worklog journal across machines. Use /worklog MODE [args] for planning, status, context, sync and handoffs; bare /worklog or unknown args show help.
---

# Worklog

[Help](#help) · [Mode routing](#mode-routing) · [Maintenance](#maintenance)

## Help

Parse the first argument. If it is empty, `help`, `-h`, `--help`, or unknown,
print this menu verbatim and stop. Make no tool calls or file reads.

```
/worklog — shared cross-machine work journal

  init [--full|--light]    onboard this machine/session
  sync [<slug>] [flags]    save state (checkpoint | archive | backfill | autosave)
  status [flags]           standup summary from git log + Worklog-* trailers
  context <slug> [flags]   single-shot context pack for resume/review
  plan <task>              verifiable plan with useful alternatives and recovery triggers
  spawn <task>             self-contained handoff prompt for a fresh session
  export                   sanitized setup prompt → /tmp/worklog-setup-<ts>.txt
  import <path>            merge an export artifact into this machine
  lint [--cross-task]      validate task files; --cross-task adds drift checks
  project <subcommand>     multi-task projects with per-task mutex (new|add-child|next|claim|release|reap|verify|list)
  review                   periodic protocol review (structure / skills / commands / perf)
  help                     this menu

flags detail: see modes/<name>.md
```

## Mode routing

Read only `modes/<mode>.md` for the selected mode. If the mode uses the CLI,
check `command -v worklog` before operating on a vault. If it is missing, use
Go 1.24+ and run `bin/install-worklog.sh --cli-only` from the dotfiles checkout.
If needed, add `export PATH="$HOME/.local/bin:$PATH"` to the shell configuration
for this terminal or agent and open a new shell. Check `worklog help` before
selecting a vault. Read the [preamble reference](references/preamble.md) when
running a preamble or resolving the clone environment.

- `init`: select the `--light` preamble by default or with `--light`.
  An explicit `--full` selects the full preamble.
  Follow the mode's bootstrap path if no vault resolves. Read the vault's `AGENTS.md`.
- `status`, `context`: minimal preamble.
- `sync`: full preamble. [Sync mode](modes/sync.md) selects the save path and task-writing reference.
- `project`: follow the selected subcommand's preamble in [project mode](modes/project.md).
- `review`: no preamble. Read the vault's `AGENTS.md` and `docs/lessons.md`.
- Other modes: no preamble or additional reading unless the selected mode asks.

The vault's `AGENTS.md` owns the protocol. Follow the selected mode's tracker rules.
If a helper fails, report its error verbatim and stop. Sync lint warnings are advisory.

## Maintenance

For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.

Do not invoke it for normal `/worklog` runtime.

Codex agents may invoke this skill directly. Agents without it use the vault's
`README.md` and `AGENTS.md`.
Keep the README's helper list in sync when adding or removing modes.
