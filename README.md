# Agentic development and dotfiles

Use one set of skills in Claude Code, Codex and OpenCode. Start with
[agentic-dev](skills/agentic-dev/SKILL.md) for a task that needs a plan,
a change and evidence. For a specific job, choose a skill directly from
[the manifest](manifest/skills.yaml).

## Try one skill

Use Bash and Python 3 with PyYAML. From a stable checkout, run

```bash
bin/install-skills.sh --dry-run agentic-dev
bin/install-skills.sh agentic-dev
```

Start a fresh session in the project. Ask “Use agentic-dev to trace a failing
test. Show the cause and a regression check. Stop before editing.” For an
implementation, specify the behavior to change and what must stay the same.
The skill resolves facts first, asks about open decisions and reports the
checks it ran. It grants no permission to publish.

| Host | User skill directory |
| --- | --- |
| Claude Code | `~/.claude/skills` |
| Codex | `~/.agents/skills` |
| OpenCode | Shared `~/.agents/skills` or Claude compatibility directory |

The installer also maintains Cursor links. Keep the checkout in place.
If discovery fails, open the installed `agentic-dev/SKILL.md` directly and
check the host's skill settings. See [setup](SETUP-CLAUDE.md) for details.

## Install the environment

Back up local configuration first. Review `bin/install.sh --dry-run`, then
run `bin/install.sh` for the supported setup with runtime dependencies,
default skills, hooks, OpenCode agents and diagnostics. Keep credentials
[local](docs/machine-local-secrets.md).

Use `bin/install-skills.sh` alone for default manifest skills. Name an
optional skill to install it, for example `bin/install-skills.sh job-search`.

Build the Worklog CLI with `bin/install-worklog.sh --cli-only`. See the
[Worklog package](packages/worklog/README.md) for setup and compatibility.
The separate root script `./install.sh` links every local skill, including
optional ones. It removes dangling links that point into this repo's `skills/`.

## Contribute

Read [the repo rules](CLAUDE.md). Add a skill under `skills/<name>/SKILL.md`
with matching name and description in the manifest. Keep the trigger and
success criteria in the skill. Move task-specific detail to references.
Add a regression test, run `tests/run.sh all` and check `bin/leak-guard.sh --tree`.

## Ecosystem

In this repo:

- `skills/` — agent skills (loop-engineering, worklog, evidence-gate, council,
  ship-hygiene, …), each with tests wired into `tests/run.sh all`.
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

Satellite repos (each exists because its channel requires a standalone repo):

- [evidence-gate-action](https://github.com/cheshirecode/evidence-gate-action)
  — GitHub Actions Marketplace requires a dedicated repo with root
  `action.yml`. Shares the evidence-kind contract with `skills/evidence-gate`.
- [transcript-export](https://github.com/cheshirecode/transcript-export)
  — pre-commit.com hooks pin rev tags on the hook repo; PyPI package. Its
  scrubber findings flow back here (worklog `scrub()` gained JWT/PEM from its
  red-proof).
- [srt-policy-packs](https://github.com/cheshirecode/srt-policy-packs)
  — weekly fence-replay cron plus consumer drift wiring; the
  [sandbox](https://github.com/cheshirecode/sandbox) vendors its
  `generic-agent` pack.

## Shell Configurations

### Features

- **Shared configuration**: Common functions and aliases in `.shell_common`
- **SSH agent management**: Automatic SSH agent setup
- **Git integration**: Enhanced git aliases and helpers
- **NVM support**: Node Version Manager integration
- **Docker helpers**: Cleanup and management aliases
- **WSL compatibility**: Works seamlessly in WSL environments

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
