# 0018: Batch pre-commit and checkpoint subprocesses

Status: Proposed
Date: 2026-12-30

## Context

A read-only audit of `skills/worklog/bin/` (`/tmp/worklog-bin-audit.md`) measured per-process cold-start latency on the target Linux host (5 runs, median):

| Command | Median | Min | Max |
| --- | ---: | ---: | ---: |
| `python3 -c "pass"` | **19.8 ms** | 18.3 ms | 23.5 ms |
| `python3 -c "import json"` | **23.7 ms** | 22.4 ms | 25.8 ms |
| `python3 -c "import yaml"` | **38.5 ms** | 29.5 ms | 40.4 ms |
| `jq --version` | **0.9 ms** | 0.8 ms | 1.6 ms |

Before optimization, `skills/worklog/bin/checkpoint.sh` was the highest subprocess fan-out hot path, spawning 10–13 `python3` processes per normal checkpoint (~280–360 ms of pure cold-start overhead before git/network I/O, doubling on push retries).

Commit `3386c14` (merging `933f882`) already landed the first wave of reductions:
- Cut **3 forks** in `checkpoint.sh` (reusing `SID_FOR_TICK` without re-sourcing `_lib.sh`, `jq` fast-path for `lint.sh` JSON, pure-bash 60-char UTF-8 subject truncation).
- Memoized `resolve_ldap()` and batched `_merge_damage()` in `_lib.sh`.
- Switched `_lint.py` to single-pass frontmatter parsing.

Two concrete subprocess hot paths remain:
1. **`skills/worklog/bin/git-hooks/pre-commit`:** line 106 forks `python3 -c` (~23.7 ms) solely to parse `lint.sh` JSON errors where `jq` takes ~0.9 ms; lines 218 and 227 fork `python3 _claim.py project-stale-after` and `python3 _claim.py arbitrate` **inside the per-staged-file loop** (`2 × ~38.5 ms = ~77 ms` per staged claimed file).
2. **`skills/worklog/bin/checkpoint.sh`:** `apply_edit` (line 222) edits frontmatter in Python, yet line 547 forks a separate `python3` (`FM_PRS=...`) to re-read `pr:` from the same file; `integrity_gate` (`python3 _integrity.py`, ~38.5 ms) still runs twice (`integrity_gate "$SAVED"` at line 170 and `integrity_gate "$FILE"` at lines 297/300).

## Decision

1. **Batch `_claim.py` inside `git-hooks/pre-commit` *(planned)*.** Add `arbitrate-batch` to `skills/worklog/bin/_claim.py` accepting multiple staged/HEAD file pairs (resolving and caching each parent's `project-stale-after` in-process). Collect staged claimed files during the `pre-commit` loop and invoke `_claim.py arbitrate-batch` once, preserving exact per-file diagnostics and exit `2` on conflict.
2. **Replace `git-hooks/pre-commit:106` JSON parse with `jq` fast-path *(planned)*.** Mirror the `3386c14` `checkpoint.sh` pattern: use `jq` when available, keeping the `python3 -c` branch strictly as a fallback when `jq` is absent.
3. **Collapse remaining `checkpoint.sh` forks *(planned)*.**
   - Emit normalized `FM_PRS` from the `apply_edit` Python step (via a sidecar tempfile or structured output) so line 547 never spawns a second `python3` to re-read `pr:`.
   - Combine post-edit structural integrity verification with the edit pass (or invoke `_integrity.py` once over the relevant paths) while keeping the pre-edit backup gate fail-closed.

## Edge Cases & Failure Modes

- **Hosts without `jq`:** Dropping the `python3 -c` fallback would silently skip or crash lint gating on minimal containers; both `pre-commit` and `checkpoint.sh` must keep the fallback tested with `jq` shadowed off `PATH`.
- **Mixed pass/fail batches in `_claim.py arbitrate-batch`:** Stopping at the first passing file or failing to clean up temporary staged/HEAD snapshots on error would misreport claim conflicts or leak `/tmp` files; batch arbitration must check every staged claimed file and report every conflicting path.
- **Invalid/empty JSON from `lint.sh`:** Under `jq`, malformed or empty `lint.sh` stdout must never collapse to `0` errors silently (preserving the explicit `SKIPPED` / error reporting from `3386c14`).
- **Push retry re-running `apply_edit`:** Because `checkpoint.sh` re-runs `apply_edit` on retry paths, any `FM_PRS` sidecar file must be overwritten cleanly per attempt and removed via `trap`.

## Alternatives and consequences

- **Leave `pre-commit` and `checkpoint.sh` as-is:** Retains ~23 ms JSON-parse overhead, `~77 ms × (N − 1)` multi-file claim scaling, and ~60–100 ms redundant checkpoint forks.
- **Rewrite both scripts in Python:** Expands diff surface and risk across git plumbing and 30+ shell tests.
- **Consequence:** Saves ~23 ms + ~39–78 ms × (N − 1) in `pre-commit` and ~60–100 ms (2–3 fewer forks) in `checkpoint.sh`, stacked on top of `3386c14`.

## Non-Goals

- Full Python/Go rewrite of `checkpoint.sh` or `git-hooks/pre-commit`.
- Touching frozen `project.sh` / `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)) or `search.sh` (`9bfdbbb`).

## Verification

- Unit tests for `_claim.py arbitrate-batch` proving parity with single-file `arbitrate`.
- `skills/worklog/tests/{hooks,project,checkpoint,pipeline}/` passing both with `jq` present and with `jq` removed from `PATH`.
- Subprocess-count check confirming `pre-commit` invokes `_claim.py` at most once per commit and `checkpoint.sh` drops `FM_PRS` and duplicate `integrity_gate` forks.

## Evidence / History

- `/tmp/worklog-bin-audit.md` (§3 cold-start baselines, §4 Ranks 1 and 3).
- `3386c14` (`933f882`), `9bfdbbb`, `795845a`.
- Builds on [ADR-0005](0005-checkpoint-autosave-and-compaction-durability.md), [ADR-0007](0007-integrity-gate-strict-yaml-and-boundary-lint.md), [ADR-0010](0010-claims-locking-and-project-runner-freeze.md).
