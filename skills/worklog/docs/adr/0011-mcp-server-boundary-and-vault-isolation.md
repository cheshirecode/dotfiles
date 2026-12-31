# 0011: MCP server boundary and vault env isolation

Status: Accepted
Date: 2026-12-30

## Context

Agents running inside `opencode`, Claude, or other MCP hosts frequently launch from a directory whose `direnv` scope belongs to a *different* repo or vault (e.g., `dotfiles` exporting OSS `GIT_AUTHOR_NAME`, `GH_TOKEN`, `WORKLOG_LDAP=oss`). Forwarding `process.env` directly into a work vault writes commits under the wrong author and token, while services spawned without a login shell cannot even resolve `nvm`'s `node` binary. Meanwhile, inventing a second rule surface inside the MCP server would drift from `skills/worklog/bin/` hooks and lint.

## Decision

1. **Launcher wrapper (`bin/worklog-mcp`).** Discovers the dotfiles checkout (`OC_DOTFILES_DIR` or standard checkout paths), loads `WORKLOG_MCP_SERVER` / `WORKLOG_REPO` via `direnv export bash` only when `WORKLOG_REPO` is unset (`795845a`), resolves `node` with an `~/.nvm` fallback when login-shell `PATH` is absent, and `exec`s `packages/worklog-memory-mcp/server.js`.
2. **Thin wrapper over `skills/worklog/bin/` (no second rule surface).** `server.js` executes the skill's own scripts (`checkpoint.sh`, `archive.sh`, `status.sh`, `search.sh`, `context.sh`, `lint.sh`, `related-search.sh`) so every write passes `_integrity.py`, `lint.sh`, and git hooks. Reads vocabulary exclusively from `skills/worklog/task-schema.json` (exits `78` if missing/unreadable).
3. **Fail-closed vault-scoped child environment (`resolveVaultEnv`).**
   - Canonicalizes `WORKLOG_REPO` via `fs.realpathSync` up front because `direnv` keys its allow store by canonical path (critical on macOS `/var` → `/private/var` symlinks).
   - Strips identity, credential, and direnv families via `SCRUB = /^(WORKLOG_|GIT_AUTHOR_|GIT_COMMITTER_|GIT_USER_|GIT_CONFIG|GH_|GITHUB_|NPM_|NODE_AUTH_|DIRENV_)/`.
   - Classifies `.envrc` resolution into four explicit states: `direnv`, `scrubbed:no-envrc`, `blocked:no-direnv`, `blocked:direnv-failed`. Any `blocked:*` state exits `78` — never silently falling back to an un-direnv'd environment when `.envrc` exists.
   - Only inherits ambient `process.env.WORKLOG_LDAP` when `ENV_MODE` is `scrubbed:no-envrc` (preventing ambient shell leaks from overriding a vault `.envrc`'s `unset WORKLOG_LDAP` or disabling `verify_provenance`).
4. **In-process write serialization & dual-stream output.** All mutating tools (`memory_task_create`, `memory_checkpoint`, `memory_archive`) run through a single `serialized()` Promise chain matching the vault's coarse lock and single git index. `run()` concatenates both `stdout` and `stderr` so `checkpoint.sh` warnings (`lint SKIPPED`, `lint ERROR`) are never dropped.
5. **8-tool surface & bounded search output (`795845a` / `031fdd9`).**
   - Read tools: `memory_search`, `memory_context`, `memory_status`, `memory_related`, `memory_lint`.
   - Write tools: `memory_task_create`, `memory_checkpoint`, `memory_archive`.
   - `memory_search` caps grep responses via `truncateSearchOutput` (`DEFAULT_MAX_SEARCH_LINES = 40`, `DEFAULT_MAX_SEARCH_BYTES = 4096`, optional `active_only` and `max_hits` up to 500) with an explicit `[truncated: showing X of Y hits]` footer, cutting broad-query responses from 12–20 KB (~3,000–5,057 tokens) to `<= 4 KiB`.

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
