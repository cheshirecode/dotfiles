# 0003: Vault layout, namespaces, and editing rules

Status: Accepted
Date: 2026-12-30

## Context

Worklog originally co-located scripts inside the data repo (`_worklog/bin/`), causing script fixes to drift across separate personal and work clones. In addition, tool shells (git hooks, MCP servers, agent subshells) frequently run without `direnv`, causing namespace resolution to fall through to the wrong git email or `1631630+cheshirecode`-style GitHub noreply prefixes.

## Decision

1. **Strict code vs data repo separation.**
   - **Code (`WORKLOG_BIN`):** lives in `dotfiles` (`skills/worklog/bin/`), defaulting to `$HOME/.claude/skills/worklog/bin`.
   - **Data (`WORKLOG_REPO`):** per-machine `_worklog` clone resolved by `_lib.sh::resolve_worklog_repo()` (`$WORKLOG_REPO` env → `git rev-parse --show-toplevel` if `people/` exists → fail loudly).
   - **Empty-`bin/` tombstone guard:** `git-hooks/pre-commit` rejects any staged file under `bin/*.sh`, `bin/*.py`, `bin/git-hooks/*`, or `bin/__pycache__/*` in a data repo, allowing only the `bin/README.md` tombstone.
2. **Per-namespace vault layout (`people/<ns>/`).** Each owner has four allowed subdirectories:
   - Task-bearing: `active/` and `archive/` (only `.md` files allowed; `git-hooks/pre-commit` rejects non-`.md` payloads under `people/*/{active,archive}/`).
   - Content-bearing (`NON_TASK_DIRS` in `_lint.py`): `artifacts/` (referenced scripts/monitors/logs) and `transcripts/` (session dumps). Not linted as task files; no stray sibling directories permitted.
3. **Single-namespace editing boundary.** Sessions edit only `people/$LDAP/`. Other namespaces are read-only; cross-owner contributions append a `## Notes from <ns>` section at the bottom and never rename a peer's file.
4. **Deterministic namespace resolution (`_lib.sh::resolve_ldap()`).** Precedence:
   1. `$WORKLOG_LDAP` (then `$WORKLOG_NS`)
   2. Clone-local `git config --local worklog.namespace` (written by `bootstrap.sh`, visible to direnv-free hooks and tool shells)
   3. `git config user.email` local-part with GitHub noreply `<digits>+` prefix stripped (`s|^[0-9]+\+||; s|@.*||`)
   4. `$USER` fallback
   Results are cached per `(repo_hash, explicit_ns)` in `${TMPDIR:-/tmp}/worklog-ldap-*` (24h TTL) and memoized in-process (`_WORKLOG_LDAP_CACHE`, landed in `3386c14`).
5. **Prior-art & summary hygiene rules.** Run `related-search.sh <keyword>` before editing infra surfaces (`gsutil`, nginx, `proxy_pass`, terraform cache rules, media pipelines). Re-read `## Context` and `next_action` whenever a rules section changes so absolute claims ("never", "always") do not silently contradict updated scope.

## Edge Cases & Failure Modes

- **GitHub noreply email prefix:** Without stripping `^[0-9]+\+` before `@.*`, `1631630+cheshirecode@users.noreply.github.com` resolved to `1631630+cheshirecode`, breaking `people/<ns>/` lookups. Fixed in `_lib.sh::resolve_ldap()`.
- **Direnv-free tool shells:** A tool shell inside an `oss` vault without `worklog.namespace` in `.git/config` fell through to git email and wrote to the wrong namespace. `bootstrap.sh apply` persists `worklog.namespace` in clone-local `.git/config`.
- **Non-`.md` files in `active/` or `archive/`:** Blocked at pre-commit (`BAD_TASK_PAYLOAD`); non-task files belong in `people/<ns>/artifacts/` (documented 2026-08-20 after a lint failure revealed `artifacts/` was undocumented).
- **Multi-vault cache collision:** Keying the 24h `/tmp/worklog-ldap-*` cache by a hash of `repo_key` prevents two clones on the same machine from poisoning each other's resolved namespace.

## Alternatives and consequences

- **Keep scripts in `_worklog/bin/`:** Rejected — duplicates code across every data clone and causes version skew.
- **Allow arbitrary subdirectories under `people/<ns>/`:** Rejected — breaks glob assumptions in `_lint.py`, `_index.py`, and `search.sh`.
- **Consequence:** Data repos stay pure markdown/config; script upgrades propagate immediately from `dotfiles`.

## Evidence / History

- `skills/worklog/SKILL.md` (§ Paths, § Slug & shared boundaries), `skills/worklog/references/protocol.md` (§ Editing rules).
- `skills/worklog/bin/_lib.sh` (`resolve_worklog_repo`, `resolve_ldap`), `skills/worklog/bin/git-hooks/pre-commit`, `skills/worklog/bin/_lint.py` (`NON_TASK_DIRS`).
- Commit `3386c14` (`933f882`) in-process `_WORKLOG_LDAP_CACHE`; tests: `skills/worklog/tests/identity/`, `skills/worklog/tests/hooks/`.
