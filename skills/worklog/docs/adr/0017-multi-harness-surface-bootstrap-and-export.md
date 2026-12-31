# 0017: Multi-harness surface, bootstrap, and export

Status: Accepted
Date: 2026-12-30

## Context

Worklog operates across multiple machines, operating systems (Linux, WSL2, macOS), and agent harnesses (Claude Code, Codex, Cursor, `opencode`, `agy`). Three integration surfaces repeatedly broke in practice: (1) per-clone settings stored only in `.envrc` vanished inside direnv-free hooks and agent tool shells; (2) setting a repo-local `core.hooksPath` silently disabled system/platform secret scanners (e.g., Coder's global `gitleaks` hook); and (3) command menus drifted between `README.md`, `AGENTS.md`, `modes/registry.md`, and local Codex `SKILL.md` copies, while exporting a setup to a new machine risked leaking org identifiers or secrets.

## Decision

1. **Instance-scoped machine bootstrap (`skills/worklog/bin/bootstrap.sh`).**
   - `bootstrap.sh probe` (read-only): reports four-state tool availability (`ok`, `absent`, `broken`), git identity, `gh` accounts, and discovered local vaults.
   - `bootstrap.sh apply --repo <path> [...]`: clones or initializes a vault, writes clone-local `.git/config` keys (`worklog.namespace`, `worklog.instance` `<host>/<login>`, `worklog.identityDomain`, `user.name`, `user.email`) that are never pushed yet always visible to direnv-free hooks/tools, and verifies them from a clean shell with no `direnv` and no `WORKLOG_*` env vars.
   - If no git identity exists and `--email` is omitted, sets an RFC 2606 reserved placeholder `<ns>@<host>.invalid` (`IDENTITY=placeholder`) so the first local commit works while `preamble.sh` warns visibly (`!! identity: placeholder ...`) before a remote is added.
2. **Outer-hook-preserving git & Claude hook installer (`install-hooks.sh`).**
   - **Git hooks:** checks whether an outer (system or global) `core.hooksPath` is already set.
     - *Outer present → CHAIN:* symlinks `skills/worklog/bin/git-hooks/{pre-commit,commit-msg,post-commit}` into `.git/hooks/` without setting repo-local `core.hooksPath`, so platform scanners (which chain into `.git/hooks/<name>`) and worklog hooks **both** run.
     - *No outer → FALLBACK:* sets repo-local `core.hooksPath` directly to `skills/worklog/bin/git-hooks/`.
   - All hooks resolve `SKILL_BIN` by following symlinks (`while [[ -L "$SELF" ]]; do readlink ...`) so both CHAIN and FALLBACK modes locate sibling scripts.
   - **Claude Code hooks (`~/.claude/settings.json`):** wires `autosave.sh` on `PreCompact`/`SessionEnd`, `autosave-flush.sh` on `SessionEnd`, and `guard-dispatch.py` on `PreToolUse` only when `people/<ns>/guards/` exists (removing legacy `compact-kernels.sh` hook entries).
3. **Multi-harness command surface parity (`codex-surface-check.sh`).** Verifies that `README.md`, `AGENTS.md`, `skills/worklog/modes/registry.md`, and the local Codex `SKILL.md` (`CODEX_SKILL_PATH`) advertise the identical set of worklog commands. Harness-specific tracker rules (`TaskCreate` in Claude, `update_plan` in Codex, canvas/TODO in Cursor) live in `modes/{init,context,sync}.md` and `SKILL.md`.
4. **Sanitized setup export (`export-setup.sh`).** Generates `/tmp/worklog-setup-<ts>.txt` (`--dry-run` prints file list and scrub counts), excluding `people/<ldap>/*`, `config/teams.json`, and `.git/`. Scrubs secrets using the same regex set as `pre-commit-scan.sh` (checked by `pre-commit` D5 advisory and `tests/export/test_scrubber.sh`) and generalizes org identifiers from `WORKLOG_ORG`, `WORKLOG_ORG_DOMAIN`, and `WORKLOG_ORG_REPOS` — explicitly reporting on stderr when all three are unset (never silently passing).

## Edge Cases & Failure Modes

- **Overriding platform `core.hooksPath`:** Verified incident — setting repo-local `core.hooksPath` on a host with a system-level `gitleaks` hook silently disabled `gitleaks` until reverted by hand. `install-hooks.sh` CHAIN mode prevents this permanently.
- **Symlinked hook `$0` resolution:** In CHAIN mode, `.git/hooks/pre-commit` is a symlink; a naive `dirname "$0"` resolves to `.git/hooks` instead of `skills/worklog/bin`. Every hook resolves symlinks before computing `SKILL_BIN`.
- **Unconfigured org scrub in `export-setup.sh`:** When `WORKLOG_ORG`, `WORKLOG_ORG_DOMAIN`, and `WORKLOG_ORG_REPOS` are all unset, `export-setup.sh` prints a loud `NOTE:` to stderr so an operator never mistakes an unconfigured org scrub for a clean generalization.
- **Scrubber regex drift:** Modifying secret regexes in `export-setup.sh` without updating `pre-commit-scan.sh` or `tests/export/test_scrubber.sh` is caught by both `pre-commit` §2 (`test_scrubber.sh`) and advisory D5.

## Alternatives and consequences

- **Store instance config only in `.envrc`:** Rejected — breaks hooks, MCP servers, and tool shells that do not load `direnv`.
- **Always set repo-local `core.hooksPath`:** Rejected — silently disables platform-level secret scanners.
- **Consequence:** One bootstrap/hook/surface contract works consistently across Claude Code, Codex, Cursor, `opencode`, and `agy` on Linux, WSL2, and macOS.

## Evidence / History

- `skills/worklog/bin/{bootstrap.sh,install-hooks.sh,codex-surface-check.sh,export-setup.sh,preamble.sh,git-hooks/*}`.
- `skills/worklog/SKILL.md`, `skills/worklog/modes/registry.md`.
- Tests: `skills/worklog/tests/{bootstrap,hooks,surface,export,help}/`, `packages/worklog-memory-mcp/test/surface-sync.js`.
