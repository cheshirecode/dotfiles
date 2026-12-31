# Agentic development and dotfiles

Use the same skills across Claude Code, Codex, Cursor and OpenCode. For
non-trivial code changes start with [karpathy-guidelines](skills/karpathy-guidelines/SKILL.md).
For a specific workflow choose from [the manifest](manifest/skills.yaml).

[Quick start](#try-one-skill) · [Install](#install-the-environment) · [Contribute](#contribute) · [Repository layout](#ecosystem) · [Guides](#documentation)

## Try one skill

Use Bash and Python 3 with PyYAML. From a stable checkout, run

```bash
bin/install-skills.sh --dry-run karpathy-guidelines
bin/install-skills.sh karpathy-guidelines
```

Start a fresh session and ask for a scoped code-change plan using
karpathy-guidelines. State the constraints and the check the change must pass.

| Host | User skill directory |
| --- | --- |
| Claude Code | `~/.claude/skills` |
| Codex | `~/.agents/skills` |
| OpenCode | Shared `~/.agents/skills` or Claude compatibility directory |
| Cursor | `~/.cursor/skills` |

Keep the checkout in place. For discovery checks see [cross-host skill setup](SETUP-CLAUDE.md).

## Install the environment

Back up local configuration. From the checkout root, use Bash and check
[the Python and PyYAML prerequisite](SETUP-CLAUDE.md#prerequisites) before
`bin/install.sh --dry-run`. Wire the clone's Git hooks with
`bin/install-hooks.sh --write`, then run `bin/install.sh` for dependencies,
default skills, OpenCode agents and Fleet hooks. Go 1.24 or newer is needed
to build Worklog and Fleet. Full Fleet setup needs a running [herdr-core](https://herdr.dev/core/)
and a supported harness such as Codex or OpenCode on PATH. On a fresh shell,
put `$HOME/.local/bin` on PATH
if your shell profile has not added it. Keep credentials
[local](docs/machine-local-secrets.md).

Use `bin/install-skills.sh` alone for default manifest skills. Name an
optional skill to install it, for example `bin/install-skills.sh job-search`.

Build the Worklog CLI with `bin/install-worklog.sh --cli-only`. See the
[Worklog package](packages/worklog/README.md) for setup and compatibility.

Coder workspaces invoke the root `./install.sh` to install home dotfiles and
app configuration. It links every bundled skill, including optional ones,
and removes dangling links into this checkout's `skills/`. For upgrades and
local skill overrides see [skill setup](SETUP-CLAUDE.md#upgrade).

## Contribute

Read [the repo rules](AGENTS.md). Add a skill under `skills/<name>/SKILL.md`
with matching name and description in the manifest. Keep the trigger and
success criteria in the skill. Move task-specific detail to references.
Run `tests/run.sh static`, then the affected lane (`fixtures`, `worklog-skill`
or `packages`). Check `bin/leak-guard.sh --tree`. Install test tools from the
[CI lane setup](.github/workflows/ci.yml), and rerun any required checks that
skipped for missing tools.

## Ecosystem

Root dotfiles, `.config/`, and `.cursor/` are sources for home and app
configuration. Bash and zsh share `.shell_common`. `bin/` holds installers,
launchers, and hooks.
`tools/` holds repository checks and maintenance commands. `tests/run.sh`
runs the repository suites locally and in CI. Repo-wide guides and decisions
live in `docs/`. Package and skill references live with their components.

- `skills/` — agent entry points and their references. `tests/run.sh` checks
  the manifest and discovers available skill fixtures.
- `packages/fleet` — model- and harness-agnostic Go CLI (`fleet`) for managing
  persistent agent sessions through `herdr-core` (`hc`). See
  [packages/fleet/README.md](packages/fleet/README.md) and its
  [ADR index](packages/fleet/docs/adr/README.md).
- `packages/loop-run` — the loop-engineering FSM as a pip package. The skill
  is canonical; the package is a generated render
  (`packages/loop-run/tools/sync-from-skill.py --check` fails CI on drift).
- `packages/worklog` — the Go CLI, vault helpers, schema, and templates.
  See the [package README](packages/worklog/README.md).
- `packages/worklog-memory-mcp` — MCP agent-memory server over a worklog
  vault; wraps the sibling Worklog package's helpers (no cross-repo dependency).

Companion repositories ship through their own channels.

- [evidence-gate-action](https://github.com/cheshirecode/evidence-gate-action)
  publishes the skill's GitHub Marketplace action.
- [transcript-export](https://github.com/cheshirecode/transcript-export)
  provides the pre-commit hook and PyPI package.
- [srt-policy-packs](https://github.com/cheshirecode/srt-policy-packs)
  checks policy drift weekly and supplies the [sandbox](https://github.com/cheshirecode/sandbox)
  `generic-agent` pack.

## Documentation

Decisions:

- [Agent guidance and documentation](docs/decisions/agent-guidance.md) — where
  shared rules, host setup, and historical records live.
- [Portable loop engineering](docs/decisions/portable-loop-engineering.md) —
  ownership split across the skill, `loop-run`, Worklog, and `evidence-gate`.

Guides and lessons:

- [Handback/respawn handover staleness](docs/handback-handover-staleness.md) —
  lesson and four-state preflight guard (`bin/handback-preflight.sh`).
- [Optional MCP servers](docs/mcp-servers.md) — adding search or vault memory
  servers when a task needs them.
- [Windows worker over herdr](docs/windows-wsl.md) — running agents on a
  Windows box through `bin/windows-worker.sh` and `hc`/`fleet`.
- [zsh word splitting (`zsplit`)](docs/zsh-word-split.md) — splitting strings
  into argv arrays without enabling `SH_WORD_SPLIT`.

## License

MIT License - See [LICENSE](LICENSE) file for details

## Author

[cheshirecode](https://github.com/cheshirecode)
