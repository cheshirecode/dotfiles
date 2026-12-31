# 0006: Provenance, collisions, and merge-damage recovery

Status: Accepted
Date: 2026-12-30

## Context

Worklog clones are shared across machines, terminals, and concurrent LLM sessions, and operators often run multiple vaults (e.g., personal OSS vs work) on the same host. Three recurring incidents shaped the write-safety layer: (1) 1,042 commits landed under the wrong vault's author identity (measured 2026-09-16); (2) on 2026-12-12, `git pull --no-rebase --autostash` after editing a task file left conflict markers and duplicate top-level YAML keys (`next_action:`) in working files; and (3) `git commit ... ; git push` or swallowed push failures (`|| true`) left commits stranded locally or silently pushed stale HEADs.

## Decision

1. **Two-tier identity & provenance enforcement.**
   - **Pre-commit author domain gate (`skills/worklog/bin/git-hooks/pre-commit-identity`):** Runs first in `pre-commit` before slower lint/test checks. Resolves the effective author email via `git var GIT_AUTHOR_IDENT` (honoring `GIT_AUTHOR_EMAIL` env over config) and verifies it matches `@$WORKLOG_IDENTITY_DOMAIN` (or clone-local `git config worklog.identityDomain`). Unset is explicitly reported on stderr (never silently ok); one-shot bypass via `WORKLOG_NO_IDENTITY_HOOK=1`.
   - **Namespace/email provenance (`_lib.sh::verify_provenance()`):** Rejects empty `git config user.email`, and when no explicit namespace (`WORKLOG_LDAP`, `WORKLOG_NS`, or `git config worklog.namespace`) is set, requires the git email local-part to match the resolved namespace. Cached per `(ldap, git_email)` tuple in `.cache/provenance-verified`; bypass via `WORKLOG_SKIP_PROVENANCE=1`.
2. **Pull-before-edit, never `--autostash` (`_lib.sh::pull_before_edit()`).** Mutating scripts (`checkpoint.sh`, `checkpoint-batch.sh`, `archive.sh`) pull `--no-rebase --no-edit` *before* touching task files. If upstream modified a dirty path or a merge conflict occurs, the merge is aborted (`git merge --abort`) and the script exits non-zero before editing anything.
3. **Bounded push retry with post-merge structural check (`_lib.sh::push_with_retry()`).** Retries up to 3 attempts (1 s backoff). On rejected push, runs `git pull --no-rebase --no-edit` without `--autostash`:
   - If the merge conflicts, aborts cleanly (`git merge --abort`) and reports the local commit SHA on stderr.
   - If the merge succeeds textually, `_merge_damage()` diffs `HEAD^1..HEAD` and `HEAD^2..HEAD` to find Markdown files touched by *both* sides and passes them in one batch to `_integrity.py` (`3386c14`). Any conflict marker or duplicate frontmatter key triggers `git reset --keep ORIG_HEAD`, keeping the caller's commit local and printing exact `path:line` diagnostics.
4. **Verified pathspec commit-and-push (`safe-commit-push.sh`).** Standalone helper committing only named paths (`git commit --only -F <msg> -- <paths>`), asserting `HEAD` actually moved before pushing, refusing merge if another session has unrelated staged paths, and verifying `git merge-base --is-ancestor "$after" '@{u}'` after push.
5. **Advisory multi-session collision detection & cross-platform locking.**
   - `record_session_touch()` appends `{ts, machine, ldap, slug, action}` to gitignored `.cache/sessions.jsonl` (trimmed to 1,000 lines when >1,100). `detect_session_collision()` warns on stderr (never blocks) if a different `(machine, ldap)` touched the same slug within 300 s.
   - `_flock.py <lockfile> -- <cmd>` provides a portable exclusive `fcntl.flock` wrapper because macOS ships without `/usr/bin/flock`.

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
