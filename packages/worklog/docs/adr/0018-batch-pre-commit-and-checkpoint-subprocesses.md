# 0018: Batch pre-commit and checkpoint subprocesses

Status: Accepted
Date: 2026-12-30

## Context

`skills/worklog/bin/` pays ~20–39 ms cold-start latency per `python3` fork on Linux (vs ~0.9 ms for `jq`). Both `git-hooks/pre-commit` and `checkpoint.sh` execute in the commit/checkpoint hot path, where per-file Python invocations and redundant JSON/integrity forks add avoidable latency.

## Decision

1. **Batched claim arbitration in `git-hooks/pre-commit`.** `_claim.py arbitrate-batch` accepts multiple staged/HEAD pairs and caches `project-stale-after` in-process. `pre-commit` calls it once after scanning staged claimed files (`O(1)` vs `O(2N)` forks), preserving per-file diagnostics, full conflict reporting, and exit `2`.
2. **`jq` fast-path for `lint.sh` JSON.** `git-hooks/pre-commit` and `checkpoint.sh` parse `lint.sh` JSON with `jq`, keeping `python3 -c` as fallback when `jq` is absent. Malformed or empty stdout never collapses silently to `0` errors.
3. **Reduced `checkpoint.sh` forks.** `apply_edit` emits a normalized `FM_PRS` sidecar (overwritten per attempt and removed via `trap`) and combines post-edit structural integrity checking with the edit pass, keeping the pre-edit backup gate fail-closed. Builds on `3386c14` (reused `SID_FOR_TICK`, pure-bash subject truncation, memoized `resolve_ldap()`, batched `_merge_damage()`, single-pass `_lint.py`).

## Non-goals

- Full Python/Go rewrite of `checkpoint.sh` or `git-hooks/pre-commit`.
- Touching frozen `project.sh` / `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)) or `search.sh` (`9bfdbbb`).

## Evidence

- `d9f60b0` (`packages/worklog/bin/{_claim.py,checkpoint.sh,git-hooks/pre-commit}` batched arbitration, `jq` fast-path, `FM_PRS` sidecar, single post-edit integrity pass).
- `3386c14` (`933f882`), `9bfdbbb`, `795845a`.
- Related: [ADR-0005](0005-checkpoint-autosave-and-compaction-durability.md), [ADR-0007](0007-integrity-gate-strict-yaml-and-boundary-lint.md), [ADR-0010](0010-claims-locking-and-project-runner-freeze.md).
