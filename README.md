# Agentic development and dotfiles

Use the same skills across Claude Code, Codex, Cursor and OpenCode. For
non-trivial code changes start with [karpathy-guidelines](skills/karpathy-guidelines/SKILL.md).
For a specific workflow choose from [the manifest](manifest/skills.yaml).

[Try one skill](#try-one-skill) · [Install the environment](#install-the-environment) · [Contribute](#contribute) · [Ecosystem](#ecosystem) · [Documentation](#documentation)

## Try one skill

Use a stable checkout and install the skill with Bash, Python 3.10+ and PyYAML.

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

If the preview asks for Python or PyYAML, run `bin/install-runtime-deps.sh`
and retry. For noninteractive provisioning, set `INSTALL_RUNTIME_DEPS_YES=1`.

Keep the checkout in place. See [cross-host skill setup](SETUP-CLAUDE.md) for
discovery checks.

## Install the environment

For host setup, choose a `bin/` command from the checkout root. Root
`./install.sh` is the Coder entry point.

| Goal | Command |
| --- | --- |
| Prepare development tools and default manifest skills | `bin/install.sh --core` |
| Preview core setup with existing Python and PyYAML | `bin/install.sh --core --dry-run` |
| Add one skill | `bin/install-skills.sh <name>` |
| Configure Git hooks for this clone | `bin/install-hooks.sh --write` |
| Run the legacy automation, including Worklog and client setup | `bin/install.sh` |

The legacy route needs Go 1.24+ for Worklog and Fleet and an explicit
Worklog vault selection when joining a vault. Use `--no-worklog` or
`--no-gws` to skip those stages. Coder uses root `./install.sh` to project
bundled skills and home configuration and repair links on later starts.

For platform verification, Python recovery and the optional commands each
skill needs, see [development skill setup](SETUP-CLAUDE.md).

## Contribute

Read [the repo rules](AGENTS.md). Add a skill under `skills/<name>/SKILL.md`
with matching name and description in the manifest. Keep the trigger and
success criteria in the skill. Move task-specific detail to references.
Run `tests/run.sh static`, then the affected lane (`fixtures`, `worklog-skill`
or `packages`). Check `bin/leak-guard.sh --tree`. Install test tools from the
[CI lane setup](.github/workflows/ci.yml), and rerun any required checks that were
skipped for missing tools. `fixtures` covers routine regressions. Run other
tests from their component's test directory when changing that component.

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
- `packages/loop-run` — the loop-engineering finite state machine as a pip package. The skill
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

MIT License. See [LICENSE](LICENSE).

## Author

[cheshirecode](https://github.com/cheshirecode)
