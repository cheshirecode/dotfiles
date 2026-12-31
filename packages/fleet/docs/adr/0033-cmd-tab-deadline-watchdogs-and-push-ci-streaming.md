# 0033: Cmd-tab deadline watchdogs, report sender prefix, monotonic coalesce clock, and push-CI streaming

Status: Accepted.

## Context

**Disposition: EXTEND [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) (Accepted), [ADR-0029](0029-cpu-first-mail-telemetry-and-worker-pinning.md) (Accepted), and [ADR-0030](0030-fleet-retro-skill-and-session-lessons.md) (Accepted)** (`adr-overlap --query` returned `EXTEND` ADR-0030 at score `5.56` and ADR-0021 at score `4.36`).

Zero-LLM command tabs (`fleet.kind=cmd`, [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md)) are deliberately excluded from `isFleetPeer`, LLM context budgets, idle-close, and auto-respawn. Live use with `bin/fleet-push-ci.sh` and concurrent command tabs exposed four operational gaps:

1. **Silent hangs:** a command tab stuck in `gh run watch` or a stalled command gave the parent orchestrator no deadline signal because cmd tabs bypass LLM budget checks.
2. **Anonymous inline reports:** `cmdReport` delivered a cmd tab's message body without identifying which terminal address sent it, making concurrent cmd-tab reports ambiguous.
3. **Buffered, unbounded push-CI watches:** `bin/fleet-push-ci.sh` buffered `gh run watch` output until exit with no timeout and no early `run_id` notification.
4. **Wall-clock sensitivity in mail coalescing:** `Server.runFlushLoop` called `s.nowFunc().UTC()`, which strips Go's monotonic clock reading and exposed `maxHold` coalescing math to wall-clock steps and timer flakes.

## Decision

Add non-destructive cmd-tab deadline advisories, sender prefixes for cmd-tab reports, monotonic-clock preservation in `runFlushLoop`, and bounded live-streaming push-CI watches (`5f40e0e`, `9c61251`, `5aa35c0`).

### 1. `fleet run --timeout` & `fleet.deadline_ms` (`9c61251`)

- `cmdRun` (`packages/fleet/internal/cli/cli.go`) accepts `--timeout DUR` (validated as a positive Go duration) and stamps `fleet.deadline_ms=<unix-ms>` alongside `fleet.kind=cmd` and `fleet.parent_lineage` unless the caller explicitly passed `--label fleet.deadline_ms=...`.
- Command tabs continue omitting `fleet=1` so they remain outside LLM `--max-tabs`, budgets, idle-close, and auto-respawn.

### 2. Debounced station deadline advisories (`9c61251`)

- `Server.CheckBudgets` (`packages/fleet/internal/station/station.go`) invokes `Server.checkCmdDeadlines(ts, now)` separately from `isFleetPeer`.
- For each live `fleet.kind=cmd` terminal carrying `fleet.parent_lineage` and a valid positive `fleet.deadline_ms` with `nowMs >= deadlineMs`, station appends one `system` advisory mail (`PeerRef: addr`) to `fleet.parent_lineage` and calls `triggerMailNotify()`.
- Advisories are debounced per `(addr, deadline_ms)` in `s.cmdDeadlineWarned` (pruned when the terminal leaves the snapshot). Station **never** kills, closes, or respawns the cmd tab.

### 3. `cmdReport` `[<addr>]` prefix for cmd tabs (`9c61251`)

- In `cmdReport` (`packages/fleet/internal/cli/cli.go`), when `term.Labels["fleet.kind"] == "cmd"`, the inline delivered body is prefixed with `[<addr>] ` (falling back to `termID` when `term.Address` is empty) on both lineage-resolved and direct-parent deliveries.

### 4. Monotonic-clock invariant in `runFlushLoop` (`5aa35c0`)

- `Server.runFlushLoop` (`packages/fleet/internal/station/station.go`) keeps the monotonic clock reading returned by `s.nowFunc()` for `cs.schedule(now, window, maxHold)` and passes `now.UTC()` only to `pendingCoalesceWindow`. Calling `.UTC()` before `cs.schedule` strips the monotonic reading and breaks elapsed-time guarantees under wall-clock adjustments.

### 5. `bin/fleet-push-ci.sh` timeout, live streaming, and `--notify-start` (`5f40e0e`)

- Adds `--notify-start` to emit an early `progress` `fleet report` carrying `run_id` before `gh run watch` begins.
- Wraps `gh run watch` in `timeout "$FLEET_PUSH_WATCH_TIMEOUT"` (default `20m` when `timeout` is available); exit `124` reports `ci-watch-timeout` with the run ID and output tail.
- Streams `gh run watch` live via `tee` (to stdout and optional `--log`) while capturing a 4 KiB tail in a `mktemp` file for failure reports, and decodes report stdin as UTF-8 with `errors="replace"`.

## Cross-references

- **[ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) (Accepted — extended):** preserves `fleet.kind=cmd` exclusion from `isFleetPeer` while layering advisory deadlines and `[<addr>]` report prefixes.
- **[ADR-0029](0029-cpu-first-mail-telemetry-and-worker-pinning.md) (Accepted — extended):** hardens `runFlushLoop` coalescing against wall-clock steps and reuses `triggerMailNotify()` / `PeerRef` for deadline advisories.
- **[ADR-0030](0030-fleet-retro-skill-and-session-lessons.md) (Accepted — extended):** builds on `bin/fleet-push-ci.sh` and zero-LLM command-tab patterns.
- **[ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) & [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md) (Accepted):** `cmdReport` lineage delivery and bound-parent fallback remain unchanged.

## Alternatives and consequences

- **Auto-kill cmd tabs on deadline:** rejected; killing a live push/CI watch or build risks partial state or lost diagnostics. Advisory mail lets the parent inspect and decide.
- **Add cmd tabs to `isFleetPeer`:** rejected; would pollute LLM token/turn telemetry, idle-close gates, and respawn loops.
- **Consequence:** orchestrators receive timely, attributable signals for long-running or stalled cmd tabs without burning LLM turns, and station coalescing stays immune to wall-clock jumps.

## Evidence / History

- `5f40e0e` — `feat(fleet-push-ci): add watch timeout, live tee streaming, and --notify-start` (`bin/fleet-push-ci.sh`, `tests/fleet/test_fleet_push_ci.sh`).
- `9c61251` — `feat(fleet): add cmd-tab deadline advisory and report sender prefix` (`cli.go`, `cli_cmd_watchdog_test.go`, `station.go`, `station_cmd_deadline_test.go`).
- `5aa35c0` — `fix(fleet): preserve monotonic clock in station coalesce loop` (`packages/fleet/internal/station/station.go`).
- Tests:
  - `packages/fleet/internal/cli/cli_cmd_watchdog_test.go`: `TestCmdRun_TimeoutSetsDeadlineLabel`, `TestCmdReport_CmdTabPrefix`.
  - `packages/fleet/internal/station/station_cmd_deadline_test.go`: `TestCheckCmdDeadlines_AdvisoryAndExclusion`.
  - `tests/fleet/test_fleet_push_ci.sh`: stubbed tests covering `--notify-start`, live streaming, and watch timeout exit `124`.
