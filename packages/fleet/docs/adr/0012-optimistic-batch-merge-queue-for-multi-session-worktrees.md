# 0012: Optimistic batch merge queue for multi-session worktrees

Status: Accepted.

## Context

Under `ADR-0004`, parallel worker sessions operate in isolated git worktrees and never commit or push directly. As fleet concurrency grows, landing N completed worker branches back onto `main` creates a latency and token bottleneck:

- Running the full verification suite serially for each branch costs O(N) gate executions and N rebase cycles.
- Asking an LLM coordinator to manually inspect diffs, resolve orderings, and babysit merges burns tokens on deterministic git work.
- Sharing a single mutable working tree avoids merging, but introduces race conditions and clobbered edits.

We need a deterministic, zero-LLM merge pipeline that optimizes for the common case (independent parallel edits) while safely isolating conflicts and broken branches.

## Decision

### 1. Optimistic speculative batch merge queue (`fleet merge`)
- Queue state lives under `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/merge-queue/`, serialized with `flock` for coordinator/parent-only execution.
- Worker and hierarchy policy from `ADR-0004` is amended by Option B (`f753041`, `ccd8731`): isolated `fleet/<name>` worktree lanes may auto-commit **only** to their assigned branch via `fleet merge enqueue --commit` (`internal/merge/autoland.go`, `internal/cli/merge_autoland.go`); direct commits/pushes to `main` remain forbidden. `fleet merge` is allowed for orchestrators in `hooks.go` (`d16eb63`). `fleet merge run` belongs exclusively to the top parent owning the primary checkout of `<base>`.

### 2. Five-stage deterministic pipeline

1. **Stage 1 -- Disjoint-file fast-path**:
   - Compute changed-file sets (`git diff --name-only <base>..<branch>`) for each queued branch.
   - Partition or flag branches with disjoint file sets as low-risk O(1) merge candidates. Overlapping paths remain eligible for Stage 2 rather than being rejected prematurely.
2. **Stage 2 -- Zero-checkout conflict probe**:
   - Run `git merge-tree --write-tree <base> <branch>` in a temporary, index-free pass for each candidate (chaining cumulative checks onto the accumulated tree OID) before touching `<base>` or creating a worktree.
   - Branches that conflict cleanly against `<base>` (or the accumulated tree) are immediately marked `conflicted` with exact conflict output and removed from the current batch without blocking healthy siblings.
3. **Stage 3 -- Single-pass O(1) batch verification**:
   - Create one disposable speculative integration worktree from `<base>` combining all conflict-free branches in deterministic enqueue order.
   - Run the configured gate command (`--check CMD`) **once** for the entire batch instead of N separate runs.
4. **Stage 4 -- Atomic fast-forward**:
   - If the batch gate passes, fast-forward `<base>` atomically using `git merge --ff-only` when `<base>` is checked out in a clean primary checkout; reserve `git update-ref refs/heads/<base> <new-sha> <expected-old-sha>` CAS for unchecked-out refs (since `update-ref` on a checked-out branch leaves the index and working tree out of sync).
   - Verify `<base>` moved from the expected old SHA (aborting safely if `<base>` advanced concurrently), dequeue the merged items, and remove the speculative worktree.
5. **Stage 5 -- Conflict-only / failure isolation**:
   - If the batch gate fails (or an incremental batch merge conflicts), binary-search / bisect the batch to isolate **only** the offending branch(es).
   - Pairwise interaction failures (two branches that each pass individually but fail together) can exceed O(log N) bisect steps and are isolated explicitly in the run report.
   - Mark offending item(s) `failed` or `conflicted` with exact diff or gate output attached to station mail / Worklog, and immediately land the remaining green subset. *(Implemented: isolation diagnostics and `EscalationHint` in `642ba68`; namespaced `fleet-merge` `kind: ask` mail escalation via `internal/cli/merge_escalate.go` in `b9de11c`; Option B `autoland.go` in `f753041`.)*

### 3. Zero-LLM execution
- The entire merge queue runs as deterministic Go + `git`.
- Zero LLM tokens are spent on clean batches, disjointness checks, `merge-tree` probes, speculative worktree builds, gate runs, or bisection.
- An LLM or human is invoked **only** when an isolated semantic conflict or test failure requires code reasoning.

### 4. CLI surface
- `fleet merge enqueue [--commit] <worktree|branch> [--json]`
  - Validates the branch/worktree exists and records its ref, `tip_sha`, changed files, and enqueue timestamp under `merge-queue/` (`tip_sha` implemented on `merge.Item` in `8f01506`).
- `fleet merge list [--json]`
  - Lists queued items with status (`queued` | `merging` | `merged` | `conflicted` | `failed`), `tip_sha`, and changed-file count (`StatusMerging` (`"merging"`) and `tip_sha` implemented in `8f01506`).
- `fleet merge run [--base main] [--check CMD] [--dry-run] [--json]`
  - Executes Stages 1-5 under the queue `flock`. `--dry-run` performs Stages 1-2 and reports the proposed batch without creating a worktree or updating `<base>`.
- `fleet merge drop <id>`
  - Removes a queued or failed item cleanly without touching git history.

### 5. Failure, rollback, and exit-code guarantees
- `<base>` is never modified unless the entire landed subset passes Stage 2 (`merge-tree`) and Stage 3 (`--check`).
- Concurrent updates to `<base>` fail the expected-old-SHA compare-and-swap on `update-ref`; the queue leaves `<base>` untouched so the run can retry safely.
- Disposable speculative worktrees are always cleaned up on exit (success or failure).
- Exit codes:
  - `0`: batch merged cleanly (or empty queue / `--dry-run` succeeded with no errors).
  - `1`: runtime/git/lock error or unexpected repository state.
  - `2`: invalid arguments or unknown queue item ID.
  - `3`: one or more items isolated as `conflicted` or `failed` (remaining green subset, if any, is reported explicitly in output/`--json`).

## Alternatives and consequences

| Approach | Gate runs (clean batch of N) | Gate runs (1 bad branch in N) | LLM tokens (clean batch) | Main-branch risk |
| --- | --- | --- | --- | --- |
| (a) Manual/serial rebase-and-test per session | O(N) | O(N) | High (coordinator turn per branch) | Medium (manual ordering errors) |
| (b) Serial PR merge train | O(N) | O(N) | Low-Medium | Low |
| (c) Shared mutable working tree | 1 | Fails whole tree (manual untangle) | High on collision | High (race / clobber risk) |
| (d) Optimistic speculative batch merge queue (chosen) | **O(1)** (1 run) | **O(log N)** bisect | **0** | Low (atomic `update-ref` CAS) |

- **Consequence**: requires a clean, deterministic `--check CMD` whose runtime is bounded and independent of session state. On repositories with flaky tests, bisection can misattribute a flake to a branch; rerun/quarantine handling belongs in the gate configuration rather than silently dropping checks.
- **Consequence**: preserves `ADR-0004` strictly by centralizing all branch advancement in one `flock`-serialized coordinator command.

## Evidence / History

- Owner architectural directive (2026-12-23): evaluate a serial merge train versus a faster, lower-latency, lower-token multi-session merge design for parallel `fleet` worktrees.
- Builds on `ADR-0004` (isolated worktrees, no-commit workers), `ADR-0005` (XDG state isolation), `ADR-0006` (stdlib Go implementation), and `ADR-0008` (script-first zero-LLM execution).
