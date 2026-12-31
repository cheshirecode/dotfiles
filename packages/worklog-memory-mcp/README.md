# worklog-memory-mcp

Expose a Git-backed Worklog vault to an MCP client. The server uses the
[sibling Worklog package](../worklog/README.md) for task operations.

[Use](#use) · [Tools](#tools) · [Identity](#identity-comes-from-the-vault-not-from-your-shell) · [Checks](#keeping-the-two-in-step)

## Tools

| Tool | Use |
| --- | --- |
| `memory_status` | Find current work when the task slug is unknown. |
| `memory_related` | Find prior work and project slugs before creating a task. |
| `memory_search` | Find a task by phrase. |
| `memory_context` | Resume a known task. The client owns tracker hydration. |
| `memory_task_create` | Create a task from the vault schema and checkpoint it. |
| `memory_checkpoint` | Save typed evidence and update an active task. |
| `memory_archive` | Close a task with a summary and move it to the archive. |
| `memory_lint` | Validate a task or sweep the vault without writing. |

Run one server per vault. The server serializes writes and uses Worklog's
lint and commit checks. Archive is terminal. Checkpoint refuses archived tasks.

## What still needs the worklog skill

These tools cover the task lifecycle. They are not the whole skill, and are not
meant to be. Some of the skill's public modes stay out, each for a
stated reason in `coverage.json`:

| Mode | Why it is not a tool |
|---|---|
| `plan`, `spawn`, `review` | Reasoning and text generation. The model does this work; there is no vault operation to wrap |
| `init`, `export`, `import` | Machine and session setup, not task memory. `memory_status` covers the part a cold agent actually needs |
| `help` | The MCP client lists tools itself |
| `project` | **Deferred, not rejected.** Multi-task projects need a `depends_on` graph and a per-task advisory mutex arbitrated by session id. This server serializes every write through one in-process queue, so `claim`/`release` needs its own design before it is safe to expose |

## Keeping the two in step

`test/surface-sync.js` reads the [skill mode registry](../../skills/worklog/modes/registry.md) and the
sibling Worklog package's helpers,
compares it with `coverage.json` and the live MCP tools, and checks helper flags:

| Drift | Caught by |
|---|---|
| the skill adds a mode | it is unclassified in `coverage.json` |
| the skill drops a mode | `coverage.json` still classifies it |
| a tool named here does not exist | checked against the live `tools/list` |
| the server grows a tool nothing explains | same check, other direction |
| a script renames a flag this server passes | each flag must still appear in that script's `--help` |

Flag drift is the one that matters most in practice. A name check cannot see
it: the tool keeps building its argv right up to the moment the script rejects
it, and the failure lands in someone's session instead of in CI.

Each exemption names **one literal mode** and carries its reason. A glob or a
prefix would quietly exempt whatever the skill adds next, which is the failure
this file exists to prevent.

When the check fails, the fix is a decision, not a silence: wrap the new mode
in a tool, or exempt it by name and write down why.

If the skill's `bin/` or `modes/registry.md` cannot be found, the suite reports
`NOT RUN` / `NOT CHECKED` and exits 2. It never reports a pass for something it
did not assert.

## Use

Use the checkout directly. Install dependencies from the dotfiles root
with `npm ci --prefix packages/worklog-memory-mcp`. `WORKLOG_BIN` defaults
to the sibling Worklog package. Set `WORKLOG_REPO` to the intended vault:

```json
{
  "mcpServers": {
    "worklog-memory": {
      "command": "node",
      "args": ["/path/to/dotfiles/packages/worklog-memory-mcp/server.js"],
      "env": {
        "WORKLOG_REPO": "/path/to/your/worklog-vault"
      }
    }
  }
}
```

One server per vault. Give each one its own entry and its own name.

Vault conventions (task file format, FSM, slug grammar) come from the
[worklog skill](https://github.com/cheshirecode/dotfiles/tree/main/skills/worklog).

## Identity comes from the vault, not from your shell

A person usually has more than one vault — a personal one and a work one —
with a different git author, a different forge token and a different
`people/` namespace each. direnv normally keeps them apart per directory.
An MCP server breaks that assumption: the client starts it once, with the
environment of whatever directory the session began in, and it then writes
to a vault somewhere else.

So this server does not forward its own environment to the worklog scripts.
It drops every variable that carries identity, namespace or credentials
(`WORKLOG_*`, `GIT_AUTHOR_*`, `GIT_COMMITTER_*`, `GIT_USER_*`, `GIT_CONFIG*`,
`GH_*`, `GITHUB_*`, `NPM_*`, `NODE_AUTH_*`, `DIRENV_*`), then runs
`direnv exec <vault>` so the vault's own `.envrc` chain puts back the right
ones. `DIRENV_*` is dropped too, so the result does not depend on the
caller's direnv state — a client launched from a desktop icon has none.

The startup line reports whether the vault environment loaded, was scrubbed,
or was blocked:

| `env:` | Meaning |
|---|---|
| `direnv` | the vault's `.envrc` was loaded; its values are in force |
| `scrubbed:no-envrc` | the vault has no `.envrc`; the scrub alone applies |
| `blocked:no-direnv` | a vault `.envrc` exists and direnv is unavailable. The server exits 78. |
| Other `blocked:*` | the vault `.envrc` could not be loaded. The server exits 78. |

`blocked` is usually an un-approved file: run `direnv allow` in the vault.
Note that direnv keys its approvals by the *canonical* path, so the server
resolves symlinks in `WORKLOG_REPO` before asking.

**`WORKLOG_LDAP` is not defaulted.** It used to default to `oss`, which wrote
every task under `people/oss/` whatever the vault, and — because
`verify_provenance` in the worklog skill only compares namespace against git
email when no explicit namespace is set — switched the vault's own identity
gate off. The namespace now comes from the vault's `resolve_ldap`, the same
resolver the scripts use. A client's configured `WORKLOG_LDAP` is honoured
only for a vault that has no `.envrc` of its own; where an `.envrc` exists,
that file wins, because a value arriving in the process environment cannot
be told apart from one a sibling directory leaked.

`test/env-isolation.js` asserts all of this against a probe `bin/` that
prints the environment it was handed. It needs no vault and no network.

## Proven round trip

`test/e2e.js` clones a vault to scratch (with a local bare origin — no real
remote is ever touched), then: session A creates a task and checkpoints
typed evidence; a **separate server process** (session B) hydrates that
context and finds the evidence by search. It runs in CI against a synthetic vault.

## Publishing (not done yet)

`server.json` is committed and validated against the MCP Registry schema
`2025-12-11`. Nothing is published. Two steps remain, and both need
credentials this repo does not hold:

1. **npm.** `server.json` points at the npm package `worklog-memory-mcp`
   at version `0.1.0`. That package is not on npm yet. Publish it first
   (`npm publish`), or the registry cannot resolve it.
2. **MCP Registry.** Then:

   ```bash
   mcp-publisher login github   # opens a browser device-code flow
   mcp-publisher publish
   ```

   The `io.github.cheshirecode/` namespace is claimed by proving you own
   the matching GitHub account, so the login step is required.

Validation itself needs no login and is safe to run at any time:

```bash
mcp-publisher validate   # ✅ server.json is valid
```

Keep the three versions in step when you cut a release: `package.json`
`version`, the top-level `version` in `server.json`, and the `version`
inside its `packages[0]` entry.
