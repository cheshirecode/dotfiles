# Set up development skills

[Prerequisites](#prerequisites) · [Verify](#check-the-installation) · [Upgrade](#upgrade)

## Prerequisites

Clone to a stable path and use Bash, Python 3 and PyYAML. On WSL use the
Linux checkout and Linux tools. For both installers' previews run
`python3 -c 'import yaml'`. If PyYAML is missing, install it with your
package manager or into an active Python virtual environment. A dry run
skips dependency installation. For one skill follow the [quick start](README.md#try-one-skill).

## Check the installation

Run these checks from this repository.

```bash
for root in ~/.claude/skills ~/.agents/skills ~/.cursor/skills; do
  cmp skills/karpathy-guidelines/SKILL.md "$root/karpathy-guidelines/SKILL.md" || exit 1
done
```

In Claude Code select karpathy-guidelines from the skill menu. In Codex request
`$karpathy-guidelines`. In OpenCode ask the agent to load karpathy-guidelines with the skill
tool. Ask for a scoped code-change plan and verify that it names a check.
This tests discovery beyond comparing the installed files.

If the skill is missing, check for a project override or a disabled skill.
Inspect links with `ls -ld` before replacing anything. Preserve user-owned
directories. Run the installer again from the intended checkout after a move.
Use `bin/doctor.sh` to inspect the full environment.

[OpenCode agents](.config/opencode/agents/) are separate from skills.
Use `bin/install-opencode.sh` for those agents. Keep provider settings local.
For additional tools see [MCP setup](docs/mcp-servers.md).


## Upgrade

Pull in the same checkout. For a host upgrade, preview with
`bin/install-skills.sh --dry-run` and run `bin/install-skills.sh` without a
skill name. This installs the default set and prunes the dangling managed
`agentic-dev` link. If you only install one skill, inspect the old link
separately. Coder prunes dangling links into its checkout on a normal rerun.

Separate copies and links to other locations stay in place. To deactivate an
intentional copy, move it out of the host's skill roots or disable it in that
host. Use `karpathy-guidelines` for new development work.
