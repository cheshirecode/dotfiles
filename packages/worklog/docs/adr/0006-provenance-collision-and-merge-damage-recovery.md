# 0006: Provenance, collisions, and merge-damage recovery

Status: Accepted
Date: 2026-12-30

## Context

Worklog clones are shared across machines, terminals, and concurrent LLM sessions, and operators often run multiple vaults (e.g., personal OSS vs work) on the same host. Three recurring incidents shaped the write-safety layer: (1) 1,042 commits landed under the wrong vault's author identity (measured 2026-09-16); (2) on 2026-12-12, `git pull --no-rebase --autostash` after editing a task file left conflict markers and duplicate top-level YAML keys (`next_action:`) in working files; and (3) `git commit ... ; git push` or swallowed push failures (`|| true`) left commits stranded locally or silently pushed stale HEADs.

## Decision

```mermaid
flowchart TD
  Start["Mutating script"] --> Prov["verify_provenance + pre-commit-identity"]
  Prov --> Pull["pull_before_edit (no --autostash)"]
  Pull -- "conflict" --> Abort1["git merge --abort; exit 1 (nothing edited)"]
  Pull -- "clean" --> Commit["Edit + git commit"]
  Commit --> Push["push_with_retry (max 3 attempts)"]
  Push -- "ok" --> Done["record_session_touch (.cache/sessions.jsonl)"]
  Push -- "rejected" --> Merge["git pull --no-rebase --no-edit"]
  Merge -- "conflict" --> Abort2["git merge --abort; keep local commit"]
  Merge -- "textual merge" --> Dmg{"_merge_damage -> _integrity.py"}
  Dmg -- "markers / dup keys" --> Undo["git reset --keep ORIG_HEAD; keep local commit"]
  Dmg -- "clean" --> Push
```

1. **Two-tier identity & provenance enforcement.**
   - **`git-hooks/pre-commit-identity`:** runs first in `pre-commit`; checks `git var GIT_AUTHOR_IDENT` against `@$WORKLOG_IDENTITY_DOMAIN` (or `git config worklog.identityDomain`). Unset is reported on stderr; bypass via `WORKLOG_NO_IDENTITY_HOOK=1`.
   - **`_lib.sh::verify_provenance()`:** rejects empty `user.email` and requires email local-part == resolved namespace when no explicit namespace (`WORKLOG_LDAP`, `WORKLOG_NS`, `worklog.namespace`) is set; cached in `.cache/provenance-verified` (`WORKLOG_SKIP_PROVENANCE=1` bypass).
2. **Pull-before-edit & bounded push retry (`pull_before_edit`, `push_with_retry`).** Never uses `--autostash`. Conflicting merges abort cleanly; clean textual merges run `_merge_damage()` (batched `_integrity.py` over `.md` files touched by both parents, `3386c14`) and roll back via `git reset --keep ORIG_HEAD` on any conflict marker or duplicate frontmatter key.
3. **Verified pathspec push (`safe-commit-push.sh`).** Commits only named paths (`git commit --only`), verifies `HEAD` moved, refuses merge if unrelated paths are staged, and asserts `git merge-base --is-ancestor "$after" '@{u}'`.
4. **Advisory collision warning & portable lock.** `.cache/sessions.jsonl` (capped at 1,000 lines) feeds `detect_session_collision()` (warns on another `(machine, ldap)` within 300 s, never blocks). `_flock.py` wraps `fcntl.flock` for macOS portability.

## Edge Cases & Failure Modes

- **Clean textual merge producing duplicate YAML keys:** Two sessions adding `next_action:` at different frontmatter lines merge without git conflict markers; `yaml.safe_load` silently drops the first value. `_merge_damage()` + `_integrity.py` catches this immediately after merge and rolls back via `git reset --keep ORIG_HEAD`.
- **Unrelated staged changes blocking `safe-commit-push.sh`:** Because `git merge` refuses *any* staged change even in untouched paths, `safe-commit-push.sh` explicitly checks `git diff --cached --quiet` and names the staged paths instead of printing a generic merge error.
- **Explicit namespace with distinct git author:** An `oss` vault writing to `people/oss/` while committing as `cheshirecode` is intentionally permitted by `verify_provenance()` whenever `WORKLOG_LDAP` / `WORKLOG_NS` / `worklog.namespace` is explicitly configured.
- **Missing upstream branch:** `pull_before_edit()` checks `git rev-parse -q --verify '@{upstream}'` and returns `0` cleanly on local-only clones without failing.

## Alternatives and consequences

- **Use `git pull --rebase --autostash`:** Rejected — violates shared-journal no-rebase invariant and directly caused the 2026-12-12 marker-corruption incident.
- **Swallow push errors (`git push || true`):** Rejected — left commits stranded locally for hours with callers assuming sync succeeded.
- **Consequence:** Every push failure, identity mismatch, or structural merge defect surfaces loudly while preserving local commits intact.

## Evidence / History

- `skills/worklog/bin/_lib.sh` (`verify_provenance`, `pull_before_edit`, `_merge_damage`, `push_with_retry`, `record_session_touch`, `detect_session_collision`).
- `skills/worklog/bin/git-hooks/pre-commit-identity`, `safe-commit-push.sh`, `_flock.py`, `_integrity.py`.
- Commit `3386c14` (`933f882`) batched `_merge_damage()`; tests: `skills/worklog/tests/{identity,push,checkpoint,hooks}/`.
