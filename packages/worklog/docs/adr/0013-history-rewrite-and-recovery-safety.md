# 0013: History rewrite and pre-op tag recovery safety

Status: Accepted
Date: 2026-12-30

## Current clone recovery

Use the instructions printed by [the recovery helper](../../bin/post-rewrite-prompt.sh)
for the safety ref associated with the rewrite. Confirm the rewrite completed
and verify the intended tree changes against that ref before resetting a
destination clone. Commit or stash local edits before following the reset instructions.

## Context

Normal `_worklog` synchronization forbids `git rebase` and force-pushing because multiple machines share the journal. However, two real maintenance problems require bounded history rewrites in single-committer windows: (1) high-frequency `<slug>: checkpoint` bursts bloating `git log` noise; and (2) historical `.cache/` files committed before `.cache/` was gitignored, which caused `git rebase` to fail twice on 2026-04-27 with "untracked working tree files would be overwritten". On the same day, an earlier `git filter-repo --commit-callback` path in `log-compact.sh --apply` discarded file changes from 613 unrelated commits, establishing strict safety requirements for every rewrite tool.

## Decision

```mermaid
flowchart TD
  Dry["Default: dry-run -> /tmp plan (exit 0)"] --> Apply{"--apply?"}
  Apply -- "yes" --> Pre["Pre-flight: clean tree + 0 untracked + HEAD==origin/main"]
  Pre -- "fail" --> Exit2["Refuse (exit 2)"]
  Pre -- "pass" --> Tag["git tag pre-<op>-<ts> && git push origin <tag>"]
  Tag --> Rew["log-compact.sh (rebase -i --root) OR cache-purge.sh (filter-repo --invert-paths)"]
  Rew --> Push["Force-push main + restore origin/.cache"]
  Push --> Prompt["post-rewrite-prompt.sh -> cross-machine reset prompt"]
```

1. **Narrow maintenance carve-out (`log-compact.sh`, `cache-purge.sh`).** Both default to dry-run and require `--apply`; normal sync stays strictly merge/fast-forward only.
2. **Pre-flight & remote safety tag.** `--apply` refuses (exit `2`) unless working tree is clean, untracked files are empty, and `HEAD == origin/main`. Always pushes `pre-compact-<ts>` or `pre-cache-purge-<ts>` to `origin` before rewriting.
3. **Rewrite engines.**
   - **`log-compact.sh` (`_log_compact.py`, `_log_compact_apply.py`):** squashes only exact `^<slug>: checkpoint$` bursts (default `4h` window, `>=3` commits) via `git rebase -i --root` + editor shims (no `git-filter-repo` dependency), preserving chronological `next:` bodies.
   - **`cache-purge.sh`:** runs `git filter-repo --force --invert-paths --path .cache/`, backs up and restores live `.cache/`, restores stripped `origin`, and runs `git push --force --set-upstream origin main`.
4. **Templated clone recovery (`post-rewrite-prompt.sh`).** Finds the latest `pre-*` tag (and optional `<tag>-snapshot` branch) on `origin` and prints exact `git fetch origin && git reset --hard origin/main` + `git reflog` recovery instructions.

## Edge Cases & Failure Modes

- **2026-04-27 `filter-repo --commit-callback` data loss:** Replaced in `log-compact.sh` with `git rebase -i --root` + verified end-to-end in `tests/log_compact/test_squash.sh` on a scratch clone. Removing the stale `git-filter-repo` preflight also fixed a bug where even `--dry-run` failed on machines without `git-filter-repo`.
- **Live untracked `.cache/` colliding with historical `.cache/` commits:** `cache-purge.sh` moves `.cache/` aside before running `filter-repo` and restores it afterward; once purged, `log-compact.sh` no longer trips on historical `.cache/` blobs during rebase.
- **`git filter-repo` stripping `origin` and upstream tracking:** `cache-purge.sh` saves `ORIGIN_URL` before rewriting, re-adds `origin`, fetches, and pushes with `--force --set-upstream origin main` (not `--force-with-lease`, which fails when the freshly re-added remote has no lease ref).
- **Multi-committer hazard:** Both scripts assume a single-committer maintenance window; running `--apply` while another user is actively pushing risks overwriting concurrent commits if coordination is skipped.

## Alternatives and consequences

- **Forbid all history rewrites permanently:** Rejected — historical `.cache/` commits would permanently break rebase recovery and checkpoint bursts would permanently clutter `git log`.
- **Rely on manual ad-hoc `git filter-repo` / `rebase` commands:** Rejected — error-prone and omits safety tags and cross-machine recovery prompts.
- **Consequence:** Rewrites are dry-run-first and remote-tagged. The compaction fixture verifies the final tree fingerprint. Cache purge deliberately changes tracked cache paths. The recovery prompt identifies the safety ref so the operator can verify the intended tree changes before syncing another clone.

## Evidence / History

- `skills/worklog/bin/{log-compact.sh,_log_compact.py,_log_compact_apply.py,cache-purge.sh,post-rewrite-prompt.sh}`.
- Tests: `skills/worklog/tests/log_compact/{test_squash.sh,test_no_stale_dependency.sh}`.
