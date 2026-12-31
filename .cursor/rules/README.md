# Cursor configuration

Coder's root `install.sh` copies these rules and the [MCP configuration](../mcp.json)
into `~/.cursor`. The checkout's `bin/install-skills.sh` maintains the
separate `~/.cursor/skills` directory.

## Rules

- [Development guidelines](01-development-guidelines.mdc)
- [Git analysis](04-git-analysis.mdc)
- [TypeScript](04-typescript.mdc)
- [Automated development](05-auto-dev.mdc)
- [GitHub MCP](06-github-mcp.mdc)
- [Unit testing](07-unit-testing-guidelines.mdc)
- [Vercel deployment](08-vercel-deployment.mdc)
- [Verification](09-comprehensive-verification.mdc)

## MCP servers

See [MCP configuration](../mcp.json) for the server definitions. Review the
commands and permissions before enabling servers. Keep credentials local.
For setup, open `docs/mcp-servers.md` in the dotfiles checkout.
