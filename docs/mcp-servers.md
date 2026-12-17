# Optional MCP servers

The agentic-dev workflow works with the repository and a shell. Add a server
only when a task needs its tools.

- For symbol search follow [Serena setup](../skills/serena-rg-search/references/mcp-setup.md).
  Check that the agent can resolve a known symbol in the intended checkout.
  Use [source search](search-tooling.md) if the server is unavailable.
- For vault memory see [worklog-memory-mcp](../packages/worklog-memory-mcp/).
- [Example server entries](../claude-mcp.example.json) illustrate command and
  argument fields. Review each command, package version, mount and permission
  before use. Select only the entry you need. Use your client's current
  configuration location. Keep [credentials](machine-local-secrets.md) local.

Check the launch command in the same environment as the client. For WSL,
use Linux paths and verify Docker integration if the entry starts a container.
Restart the client and try one read-only query. Report a missing tool or
wrong project separately from an empty result.
