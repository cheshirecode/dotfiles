# 0013: History rewrite and pre-op tag recovery safety

Status: Accepted
Date: 2026-12-30

## Context

Normal `_worklog` synchronization forbids `git rebase` and force-pushing because multiple machines share the journal. However, two real maintenance problems require bounded history rewrites in single-committer windows: (1) high-frequency `<slug>: checkpoint` bursts bloating `git log` noise; and (2) historical `.cache/` files committed before `.cache/` was gitignored, which caused `git rebase` to fail twice on 2026-04-27 with "untracked working tree files would be overwritten". On the same day, an earlier `git filter-repo --commit-callback` path in `log-compact.sh --apply` discarded file changes from 613 unrelated commits, establishing strict safety requirements for every rewrite tool.

## Decision

1. **Narrow maintenance carve-out (`log-compact.sh` and `cache-purge.sh`).** Both tools default to **dry-run** (plan written to `/tmp`, exit `0`) and require explicit `--apply` to mutate history. Normal sync remains strictly fast-forward / merge-only.
2. **Mandatory pre-flight gates before `--apply`.** Both scripts refuse to proceed (exit `2`) unless:
   - Working tree and index are completely clean (`git diff --quiet && git diff --cached --quiet`).
   - Zero untracked files exist (`git ls-files --others --exclude-standard` is empty).
   - `HEAD == origin/main` (preventing loss of unpushed or unpulled commits).
3. **Mandatory remote safety tag (`pre-<op>-<ts>`).** Before rewriting a single commit, `--apply` creates and pushes `pre-compact-<YYYYMMDD-HHMMSS>` or `pre-cache-purge-<YYYYMMDD-HHMMSS>` to `origin` so original commit SHAs remain reachable on the remote for rollback.
4. **Tool-specific rewrite engines.**
   - **`log-compact.sh` (`_log_compact.py` + `_log_compact_apply.py`):** Squashes only exact `^<slug>: checkpoint$` bursts (default `--burst-window=4h`, `--min-burst=3`), preserving chronological `next:` sequences in the squashed body and never squashing meaningful post-Improvement-1 subjects. Uses `git rebase -i --root` with generated `GIT_SEQUENCE_EDITOR` / `GIT_EDITOR` shims (no `git-filter-repo` dependency).
   - **`cache-purge.sh`:** Uses `git filter-repo --force --invert-paths --path .cache/` (never `--commit-callback`), temporarily moves live `.cache/` to `/tmp/cache-purge-backup-<ts>` and restores it afterward, captures and re-adds `origin` (which `filter-repo` strips by default), and runs `git push --force --set-upstream origin main`.
5. **Templated cross-machine recovery (`post-rewrite-prompt.sh`).** Automatically discovers the latest `pre-*` tag (and optional `<tag>-snapshot` branch) on `origin` and prints the exact copy-paste `git fetch origin && git reset --hard origin/main` + `git reflog` / rollback prompt for every other machine/session clone.

## Edge Cases & Failure Modes

- **2026-04-27 `filter-repo --commit-callback` data loss:** Replaced in `log-compact.sh` with `git rebase -i --root` + verified end-to-end in `tests/log_compact/test_squash.sh` on a scratch clone. Removing the stale `git-filter-repo` preflight also fixed a bug where even `--dry-run` failed on machines without `git-filter-repo`.
- **Live untracked `.cache/` colliding with historical `.cache/` commits:** `cache-purge.sh` moves `.cache/` aside before running `filter-repo` and restores it afterward; once purged, `log-compact.sh` no longer trips on historical `.cache/` blobs during rebase.
- **`git filter-repo` stripping `origin` and upstream tracking:** `cache-purge.sh` saves `ORIGIN_URL` before rewriting, re-adds `origin`, fetches, and pushes with `--force --set-upstream origin main` (not `--force-with-lease`, which fails when the freshly re-added remote has no lease ref).
- **Multi-committer hazard:** Both scripts assume a single-committer maintenance window; running `--apply` while another user is actively pushing risks overwriting concurrent commits if coordination is skipped.

## Alternatives and consequences

- **Forbid all history rewrites permanently:** Rejected — historical `.cache/` commits would permanently break rebase recovery and checkpoint bursts would permanently clutter `git log`.
- **Rely on manual ad-hoc `git filter-repo` / `rebase` commands:** Rejected — error-prone and omits safety tags and cross-machine recovery prompts.
- **Consequence:** Rewrites are dry-run-first, remote-tagged, tree-fingerprint-verified, and paired with deterministic multi-machine recovery instructions.

## Evidence / History

- `skills/worklog/bin/{log-compact.sh,_log_compact.py,_log_compact_apply.py,cache-purge.sh,post-rewrite-prompt.sh}`.
- Tests: `skills/worklog/tests/log_compact/{test_squash.sh,test_no_stale_dependency.sh}`.
