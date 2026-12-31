# 0011: MCP server boundary and vault env isolation

Status: Accepted
Date: 2026-12-30

## Context

Agents running inside `opencode`, Claude, or other MCP hosts frequently launch from a directory whose `direnv` scope belongs to a *different* repo or vault (e.g., `dotfiles` exporting OSS `GIT_AUTHOR_NAME`, `GH_TOKEN`, `WORKLOG_LDAP=oss`). Forwarding `process.env` directly into a work vault writes commits under the wrong author and token, while services spawned without a login shell cannot even resolve `nvm`'s `node` binary. Meanwhile, inventing a second rule surface inside the MCP server would drift from `skills/worklog/bin/` hooks and lint.

## Decision

```mermaid
flowchart TD
  Wrap["bin/worklog-mcp (direnv if unset + nvm node fallback)"] --> Real["server.js: fs.realpathSync(WORKLOG_REPO)"]
  Real --> Scrub["SCRUB identity / credential / DIRENV_* env families"]
  Scrub --> Env{"Vault .envrc?"}
  Env -- "absent" --> ScrubMode["scrubbed:no-envrc (may inherit WORKLOG_LDAP)"]
  Env -- "present + ok" --> DirMode["direnv exec REPO env -0"]
  Env -- "no direnv / failed" --> Fail["blocked:* -> exit 78 (fail-closed)"]
  ScrubMode --> Queue["8 MCP tools + serialized() write queue"]
  DirMode --> Queue
  Queue --> Scripts["skills/worklog/bin/*.sh (stdout+stderr joined; search capped 40L/4KiB)"]
```

1. **Launcher wrapper (`bin/worklog-mcp`).** Locates `dotfiles`, runs `direnv export bash` only when `WORKLOG_REPO` is unset (`795845a`), falls back to `~/.nvm` `node` when login-shell `PATH` is absent, and `exec`s `packages/worklog-memory-mcp/server.js`.
2. **Thin wrapper over `skills/worklog/bin/` (no second rule surface).** Delegates every operation to the skill's scripts and loads vocabulary strictly from `skills/worklog/task-schema.json` (exits `78` if missing).
3. **Fail-closed vault env isolation (`resolveVaultEnv`).** Canonicalizes `WORKLOG_REPO` (`fs.realpathSync`), strips `SCRUB` families, and classifies into four states (`direnv`, `scrubbed:no-envrc`, `blocked:no-direnv`, `blocked:direnv-failed`). Any `blocked:*` exits `78`; ambient `WORKLOG_LDAP` is ignored whenever the vault has its own `.envrc`.
4. **Serialized writes & dual-stream output.** Mutating tools (`memory_task_create`, `memory_checkpoint`, `memory_archive`) serialize through one `serialized()` Promise chain; `run()` joins `stdout` + `stderr` so `lint SKIPPED` / `lint ERROR` never vanish.
5. **Bounded `memory_search` (`795845a` / `031fdd9`).** `truncateSearchOutput` caps grep responses at `40` hits / `4,096 B` by default (optional `active_only`, `max_hits <= 500`) with an explicit `[truncated: showing X of Y hits]` footer.

## Edge Cases & Failure Modes

- **Symlinked vault paths on macOS:** Passing `/var/...` to `direnv exec` when `/private/var/...` was allowed fails with `blocked:direnv-failed`; `fs.realpathSync(RAW_REPO)` eliminates this mismatch.
- **`stdout || stderr` swallowing lint failures:** Earlier code returned `stdout || stderr`, discarding `checkpoint.sh` stderr whenever stdout was non-empty, making `lint SKIPPED` look identical to a clean lint. Fixed by joining both streams.
- **Over-broad `memory_search` context burn:** Before `795845a`, searching `"worklog"` returned 20,227 B (~5,057 tokens) per call. `truncateSearchOutput` preserves `=== <slug> ===` headers and emits exact shown/total/omitted counts.
- **Missing `node` in non-login services:** `opencode` spawns MCP servers without `nvm` on `PATH`; `bin/worklog-mcp` inspects `~/.nvm/alias/default` and latest `~/.nvm/versions/node/*/bin/node` before exiting `1`.
- **`memory_archive` `superseded_by` handling:** Only interpolated when `reason === "superseded"`; ignored for other reasons.

## Alternatives and consequences

- **Implement git/YAML writes directly in Node.js:** Rejected — duplicates `_lint.py`, `okf.py`, `auto-slug-link.py`, and git hooks, guaranteeing rule drift.
- **Warn and continue when `.envrc` fails to load:** Rejected — risks committing under the wrong org/author identity.
- **Consequence:** One server per vault provides strict identity isolation and full parity with CLI hooks; cold start is ~200 ms direct / ~200–375 ms via wrapper (`/tmp/worklog-mcp-audit.md`, reduced in `795845a`).

## Evidence / History

- `bin/worklog-mcp`, `packages/worklog-memory-mcp/server.js`.
- Commits `795845a` / `031fdd9` (cold-start reduction, `memory_search` cap, schema dedup).
- Audit: `/tmp/worklog-mcp-audit.md`; tests: `packages/worklog-memory-mcp/test/{e2e,env-isolation,schema-sync,semantic-states,surface-sync,tool-output}.js`.
