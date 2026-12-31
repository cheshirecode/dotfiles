# 0001: Batch pre-commit and checkpoint subprocesses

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

Before optimization, `skills/worklog/bin/checkpoint.sh` was the highest subprocess fan-out hot path in `skills/worklog/bin/`, spawning 10–13 `python3` processes per normal checkpoint (~280–360 ms of pure interpreter cold-start overhead before any git or network I/O, doubling on push retries).

Commit `3386c14` (merging `933f882`) already landed the first wave of reductions:

- Cut **3 forks** in `skills/worklog/bin/checkpoint.sh`:
  - Reused `SID_FOR_TICK` via `resolve_session_id` without spawning a subshell to re-source `_lib.sh`.
  - Added a `jq` fast-path for parsing `lint.sh --format=json` output (keeping `python3` as fallback when `jq` is absent).
  - Replaced the two `python3 -c` forks for 60-character UTF-8 `next_action` length-check and word-boundary truncation with pure bash.
- Memoized `resolve_ldap()` and batched `_merge_damage()` in `skills/worklog/bin/_lib.sh`.
- Switched `skills/worklog/bin/_lint.py` to single-pass frontmatter parsing.

Two concrete subprocess hot paths remain unaddressed:

1. **`skills/worklog/bin/git-hooks/pre-commit`:**
   - Line 106 forks `python3 -c` (~23.7 ms) solely to parse `lint.sh` JSON errors, where `jq` takes ~0.9 ms.
   - Lines 218 and 227 invoke `python3 "$SKILL_BIN/_claim.py" project-stale-after` and `python3 "$SKILL_BIN/_claim.py" arbitrate` **inside the per-staged-file loop**, costing `2 × ~38.5 ms = ~77 ms` per staged task file carrying a `claim:` block (linear `O(2N)` Python cold starts on multi-file commits).
2. **`skills/worklog/bin/checkpoint.sh`:**
   - `apply_edit` (line 222) runs an inline `python3` script to update frontmatter and body, and line 547 forks another `python3` process (`FM_PRS=...`) just to re-read `pr:` from the same file's frontmatter.
   - `integrity_gate` (`python3 _integrity.py`, ~38.5 ms with `import yaml`) still runs twice in a single checkpoint: once on the pre-edit backup (`integrity_gate "$SAVED"`, line 170) and again post-edit (`integrity_gate "$FILE"`, lines 297/300), even when the edit step itself can validate or emit structural integrity metadata.

## Decision

Finish collapsing the remaining redundant `python3` forks in `git-hooks/pre-commit` and `checkpoint.sh` while preserving fail-closed semantics and `jq`-absent portability.

### 1. Batch `_claim.py` inside `git-hooks/pre-commit` *(planned)*

- Add a batch arbitration entry point to `skills/worklog/bin/_claim.py` (e.g. `arbitrate-batch` accepting multiple staged file paths or newline-delimited stdin records with repo/session context).
- Resolve each file's parent `project-stale-after` value in-process inside `_claim.py` (caching by parent project path within the batch run) instead of forking a separate `project-stale-after` subprocess per file.
- Update `skills/worklog/bin/git-hooks/pre-commit` to collect all staged claimed task files during the loop and invoke `_claim.py arbitrate-batch` **once** after the loop.
- Preserve exact per-file failure diagnostics and non-zero exit codes whenever any file in the batch fails arbitration.

### 2. Replace `git-hooks/pre-commit` JSON parse with `jq` fast-path *(planned)*

- Replace the unconditional `python3 -c` JSON parse at `skills/worklog/bin/git-hooks/pre-commit:106` with a `jq` fast-path mirroring the `3386c14` pattern in `checkpoint.sh`.
- Retain the `python3 -c` branch strictly as a fallback when `command -v jq` fails, so hosts without `jq` keep identical fail-closed lint gating.

### 3. Collapse remaining `checkpoint.sh` `python3` forks *(planned)*

- **Merge `FM_PRS` extraction into `apply_edit`:** have the `apply_edit` Python step (`checkpoint.sh:222`) write the normalized `pr:` list to a dedicated temp/metadata file (or structured output line) so `checkpoint.sh:547` reads it directly in shell without spawning an extra `python3` process.
- **Eliminate duplicate `integrity_gate` work:** keep the pre-edit backup gate (`integrity_gate "$SAVED"`) fail-closed when restoring/verifying, or combine pre-edit and post-edit checks cleanly so `_integrity.py` is not imported twice when the same `python3` process already parsed and wrote `$FILE` (importing `_integrity` in-process inside the post-edit/apply step or passing both paths in one invocation).

## Alternatives and consequences

- **Leave `pre-commit` and `checkpoint.sh` as-is:** keeps ~23 ms of avoidable JSON-parse overhead on every commit, `~77 ms × (N - 1)` scaling on multi-file claimed commits, and ~60–100 ms of redundant Python startup on every checkpoint.
- **Rewrite `checkpoint.sh` and `git-hooks/pre-commit` entirely in Python:** would eliminate all shell glue, but expands diff surface and risk across git plumbing, hook install/upgrade paths, and 30+ shell-based integration tests.
- **Require `jq` unconditionally without a `python3` fallback:** simpler shell code, but breaks portability on minimal containers or hosts lacking `jq`.
- **Consequences:** expected savings of **~23 ms + ~39–78 ms × (N − 1)** in `git-hooks/pre-commit` and **~60–100 ms** (2–3 additional `python3` forks removed) in `checkpoint.sh`, stacked on top of the 3 forks already removed in `3386c14`. Adds a small batch subcommand surface to `_claim.py` that must stay parity-tested against single-file `arbitrate`.

## Non-Goals

- Full rewrite of `checkpoint.sh` or `git-hooks/pre-commit` in Python or Go.
- Changes to `skills/worklog/bin/project.sh` or `_project.py` (frozen in `18a1c5a`) or `search.sh` (already optimized in `9bfdbbb` and `795845a`).
- Altering claim arbitration semantics, stale-claim TTLs, or `_integrity.py` failure conditions.

## Verification

- Unit tests for `_claim.py arbitrate-batch` proving parity with single-file `arbitrate` (single-file pass/fail, mixed pass/fail batch, shared parent `project-stale-after` cache).
- Hook tests under `skills/worklog/tests/hooks/` and `skills/worklog/tests/project/` passing with `jq` present and with `jq` shadowed (`PATH` without `jq`) to exercise the `python3` fallback.
- Checkpoint suites under `skills/worklog/tests/checkpoint/` and `skills/worklog/tests/pipeline/` passing, including `FM_PRS` trailer preservation and integrity-gate failure injection (prove red on malformed file).
- Before/after subprocess-count check (`strace` or wrapper counter) confirming `pre-commit` invokes `_claim.py` at most once per commit and `checkpoint.sh` drops the `FM_PRS` and duplicate `integrity_gate` forks.

## Evidence / History

- `/tmp/worklog-bin-audit.md` (§3 cold-start baselines, §4 Ranks 1 and 3).
- `3386c14` (`933f882`): shipped `-3` forks in `checkpoint.sh`, `_lib.sh` `resolve_ldap()` memoization + batched `_merge_damage()`, and single-pass `_lint.py`.
- `9bfdbbb` and `795845a`: prior subprocess/latency reductions in `search.sh` and `packages/worklog-memory-mcp/`.
