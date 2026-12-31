# 0017: Multi-harness surface, bootstrap, and export

Status: Accepted
Date: 2026-12-30

## Context

Worklog operates across multiple machines, operating systems (Linux, WSL2, macOS), and agent harnesses (Claude Code, Codex, Cursor, `opencode`, `agy`). Three integration surfaces repeatedly broke in practice: (1) per-clone settings stored only in `.envrc` vanished inside direnv-free hooks and agent tool shells; (2) setting a repo-local `core.hooksPath` silently disabled system/platform secret scanners (e.g., Coder's global `gitleaks` hook); and (3) command menus drifted between `README.md`, `AGENTS.md`, `modes/registry.md`, and local Codex `SKILL.md` copies, while exporting a setup to a new machine risked leaking org identifiers or secrets.

## Decision

```mermaid
flowchart TD
  Boot["bootstrap.sh probe/apply"] --> Cfg[".git/config: worklog.{namespace,instance,identityDomain} + RFC 2606 fallback"]
  Inst["install-hooks.sh --write"] --> Outer{"Outer core.hooksPath?"}
  Outer -- "yes (CHAIN)" --> Sym["Symlink into .git/hooks/ (preserve platform gitleaks)"]
  Outer -- "no (FALLBACK)" --> Local["Set repo-local core.hooksPath -> git-hooks/"]
  Inst --> Claude["~/.claude/settings.json: PreCompact/SessionEnd autosave + PreToolUse guards"]
  Surf["codex-surface-check.sh"] --> Par["Parity: README.md == AGENTS.md == modes/registry.md == Codex SKILL.md"]
  Exp["export-setup.sh"] --> Scrub["Scrub secrets (D5 parity) + report unset WORKLOG_ORG* -> /tmp/worklog-setup-*.txt"]
```

1. **Instance-scoped bootstrap (`bootstrap.sh`).** `probe` reports four-state tool availability (`ok`, `absent`, `broken`) and vaults; `apply` persists clone-local `.git/config` keys (`worklog.namespace`, `worklog.instance`, `worklog.identityDomain`, `user.{name,email}`) and verifies them from a direnv-free shell. Absent git identity gets `<ns>@<host>.invalid` (`IDENTITY=placeholder`, flagged by `preamble.sh`).
2. **Outer-hook-preserving installer (`install-hooks.sh`).** Uses CHAIN mode (symlinks into `.git/hooks/`) when an outer `core.hooksPath` exists so platform scanners keep running, else FALLBACK (repo-local `core.hooksPath`). Hooks resolve symlinks on `$0` to find `SKILL_BIN`. Wires Claude `PreCompact`/`SessionEnd` (`autosave.sh`, `autosave-flush.sh`) and conditional `PreToolUse` (`guard-dispatch.py`).
3. **Multi-harness surface parity (`codex-surface-check.sh`).** Checks command-menu parity across `README.md`, `AGENTS.md`, `modes/registry.md`, and Codex `SKILL.md`; harness tracker mappings (`TaskCreate`, `update_plan`, canvas/TODO) live in `modes/{init,context,sync}.md`.
4. **Sanitized setup export (`export-setup.sh`).** Emits `/tmp/worklog-setup-<ts>.txt` (excluding `people/<ldap>/*`, `config/teams.json`, `.git/`), sharing secret regexes with `pre-commit-scan.sh` (D5) and explicitly reporting when `WORKLOG_ORG*` vars are unset.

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
