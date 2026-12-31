# Claude Code in a Worklog vault

Read [AGENTS.md](AGENTS.md) for the shared protocol. Invoke the installed
`/worklog` skill for agent workflows, or use the compiled `worklog` command
for deterministic actions. Bare `/worklog` prints the agent menu.

`worklog install-hooks --write` configures the Claude Code autosave hooks.
The preamble refreshes the compact task cache when stale. See
[setup](README.md) for installation and [protocol details](docs/protocol.md)
for task and sync rules.
