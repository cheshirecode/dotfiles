# Set up development skills

Follow the [quick start](README.md#try-one-skill). The manifest installer
needs Python 3 with PyYAML. Check it with `python3 -c 'import yaml'`.
Use a virtual environment if the system Python blocks package installs.
On WSL run the installer from the Linux checkout with Linux tools.

## Check the installation

Run these checks from this repository.

```bash
for root in ~/.claude/skills ~/.agents/skills ~/.cursor/skills; do
  cmp skills/agentic-dev/SKILL.md "$root/agentic-dev/SKILL.md" || exit 1
done
```

In Claude Code select agentic-dev from the skill menu. In Codex request
`$agentic-dev`. In OpenCode ask the agent to load agentic-dev with the skill
tool. Ask for a read-only plan and verify that it names a project check.
A matching file alone proves only the installation.

If the skill is missing, check for a project override or a disabled skill.
Inspect links with `ls -ld` before replacing anything. Preserve user-owned
directories. Run the installer again from the intended checkout after a move.
Use `bin/doctor.sh` to inspect the full environment.

[OpenCode agents](.config/opencode/agents/) are separate from skills.
Use `bin/install-opencode.sh` for those agents. Keep provider settings local.
For additional tools see [MCP setup](docs/mcp-servers.md).
