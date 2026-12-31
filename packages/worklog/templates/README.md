# Worklog vault

A Git-backed journal shared across machines and agent sessions. The
[local protocol](AGENTS.md) defines task state and editing rules.

[Quickstart](#quickstart-fresh-machine-or-login) · [Agent commands](#agent-commands) · [Vault and sync](#vault-and-sync)

## Quickstart (fresh machine or login)

Install the CLI from the dotfiles checkout with `bin/install-worklog.sh --cli-only`.
Make sure `$HOME/.local/bin` is on PATH. On the new machine, run the read-only
`worklog bootstrap probe` to find tools, local vaults and the configured author.

To join an existing vault, use `worklog bootstrap apply --repo PATH --remote URL
--ns NAMESPACE --email AUTHOR_EMAIL` with the intended values. Apply records the
clone's identity in its own Git configuration. Load the selected clone's
environment before running Worklog commands. Set `WORKLOG_REPO` in the
clone-specific `.envrc` when commands need to run from another directory.

Start a fresh Claude Code session with `/worklog init`, or ask Codex to run
`worklog init`. See [Codex setup](docs/codex-setup.md) for its skill installation
and manual session-end steps. With no local skill, follow [AGENTS.md](AGENTS.md)
and use the installed CLI for the deterministic steps. Use `worklog init-scan
--format=json` for a read-only scan seed. A result with zero tasks means there
is no local task history for the selected namespace. Confirm new tasks with the
user and check for matching shipped work before writing.

## Agent commands

Bare `/worklog` or `worklog help` in the agent shows the skill menu. The shell
CLI's `worklog help` lists its deterministic subcommands.

- `worklog init` onboards a session. Add `--full` for the external scan.
- `worklog sync` selects checkpoint, archive, backfill or autosave.
- `worklog status` summarizes recorded progress.
- `worklog context` reads one task's context.
- `worklog plan` drafts a verifiable plan.
- `worklog spawn` writes a handoff prompt.
- `worklog export` writes a sanitized setup artifact.
- `worklog import` reads and merges a setup artifact.
- `worklog lint` validates tasks. Add `--cross-task` for drift checks.
- `worklog project` runs the multi-task workflow.
- `worklog review` reviews the protocol and tooling.

## Vault and sync

Active work lives in `people/<namespace>/active/` and terminal work in
`people/<namespace>/archive/`. Work directly on `main` in the data vault.
For normal sync use `git pull --no-rebase`, without autostash. Authorized
history-rewriting maintenance records a recovery tag. Run the package helper
`post-rewrite-prompt.sh` from the Worklog helper directory for other clones.

The vault opens in Obsidian without a checked-in workspace. Use
[Dataview queries](docs/dataview.md) for frontmatter views. Relations use bare
slugs so Git and search can look them up. Obsidian's link graph requires a
plugin or query that resolves those slugs.
