# 0003: Vault layout, namespaces, and editing rules

Status: Accepted
Date: 2026-12-30

## Context

Worklog originally co-located scripts inside the data repo (`_worklog/bin/`), causing script fixes to drift across separate personal and work clones. In addition, tool shells (git hooks, MCP servers, agent subshells) frequently run without `direnv`, causing namespace resolution to fall through to the wrong git email or `1631630+cheshirecode`-style GitHub noreply prefixes.

## Decision

```mermaid
flowchart TD
  Code["WORKLOG_BIN (dotfiles/skills/worklog/bin)"] --> Data["WORKLOG_REPO (_worklog clone)"]
  Data --> Guard["pre-commit: bin/ tombstone only"]
  Data --> NS["people/<ns>/ (write own NS only)"]
  NS --> Tasks["active/*.md + archive/*.md (linted)"]
  NS --> Content["artifacts/ + transcripts/ (NON_TASK_DIRS)"]
  E1["1. WORKLOG_LDAP / WORKLOG_NS"] --> E2["2. git config worklog.namespace"]
  E2 --> E3["3. git user.email (strip digits+)"] --> E4["4. $USER fallback"]
  E4 --> Cache["24h /tmp cache + _WORKLOG_LDAP_CACHE"]
```

1. **Strict code vs data repo separation.** Code lives in `dotfiles` (`WORKLOG_BIN`); data lives in per-machine `_worklog` clones (`_lib.sh::resolve_worklog_repo()`). `git-hooks/pre-commit` rejects any staged script under `bin/` except the `bin/README.md` tombstone.
2. **Per-namespace vault layout (`people/<ns>/`).** Only `.md` task files are allowed under `active/` and `archive/` (enforced by `pre-commit`); `artifacts/` and `transcripts/` (`NON_TASK_DIRS` in `_lint.py`) hold non-task content. No stray sibling dirs.
3. **Single-namespace write boundary.** Sessions edit only `people/$LDAP/`; peer namespaces are read-only (append `## Notes from <ns>` at bottom; never rename a peer's file).
4. **Deterministic namespace resolution (`_lib.sh::resolve_ldap()`).** Follows the 4-level precedence above (stripping GitHub noreply `<digits>+` before `@.*`), cached 24h per `repo_hash` and memoized in-process (`3386c14`).
5. **Prior-art & summary hygiene.** Run `related-search.sh <keyword>` before infra edits (`gsutil`, nginx, `proxy_pass`, terraform cache rules, media pipelines). Re-read `## Context` and `next_action` whenever a rules section changes.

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
