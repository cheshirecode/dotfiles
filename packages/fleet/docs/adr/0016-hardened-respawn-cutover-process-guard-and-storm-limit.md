# 0016: Hardened respawn: cutover, process guard, and storm limit

Status: Accepted.

## Context

Stateless respawn ([ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md)) replaces sessions near their token ceiling, but naive replacement risks cutting live work, dropping mail, losing task context, or looping on failed starts. Synthesizes source designs 0031, 0058, 0063, 0092, 0094, 0096, 0098, 0112, and 0113.

## Decision

1. **Eligibility and holds.** Respawn runs only at or over threshold in an explicitly resting state (`idle` or `done`, fail-closed otherwise). `station.NewProcWorkProbe()` (`work_running`), `mail_in_flight` (ring or unread message within 30 s; unverifiable mailbox holds fail-closed), `send_in_flight`, and `long_turn` holds are wired into `fleet cycle` and station `CheckBudgets`/`canStartAutoCycle`.
2. **Checkpoint gate (F1).** `cmdCycle` refuses to launch a replacement or retire the predecessor unless a usable, non-empty, within-budget bridge note (`bridge.ReadRedacted`, `<= bridge.MaxBytes`) or an explicit `--brief` / `--worklog-context` is present (exit `3`; override with `--force`).
3. **Cutover recheck.** `station.SnapshotTerminal` and `station.VerifyCutoverUnchanged` are wired into `fleet cycle` to recheck terminal state before retiring the predecessor.
4. **Storm guard.** `station.StormGuard` blocks a lineage after 4 respawns in 1 hour (`respawn_storm`), sends a one-shot notice to the parent (else self) naming `fleet cycle --clear`, surfaces in `fleet doctor` (absent/ok/broken), and stays stopped until cleared. A cleared session gets a single waiver kept on failed start.
5. **Startup-size pre-check.** `fleet cycle` estimates `FIRST_REPLY_TOKENS` (default `4096`) plus handoff bytes/3 against `STARTUP_TOKENS` (falling back to `RESPAWN_TOKENS`). Over the line, it refuses with `startup_too_big` before spawning, notifies parent or self, records the hold in `respawn/stops.json` for `fleet doctor`, and clears it on the next successful cycle.
6. **Live rebind and revive.** `live session rebind tracker` (`5ea18b3`) and `fleet revive` (`2f63a7a`) are implemented as standalone primitives.

## Open gaps / non-goals

- `await_targets_tab` hold check.
- Full candidate-retirement rollback with 60 s / 10 min retry timers.
- Mechanical transcript/VCS handoff generation.
- Live tick wiring for session rebind and rate-limited `keep_held` trace.
- Fixed lower thresholds and self-clearing storm stops are non-goals; a human must inspect a `respawn_storm` lineage.

## Evidence

- `a0adbeb`, `fde160d` (`StormGuard`, `work_running`, `probe_linux.go` root handling).
- `0ca13a9`, `d5546b2` (`send_in_flight` and `long_turn` holds wired into `station.go`).
- `5ea18b3` (live session rebind tracker), `2f63a7a` (`fleet revive`).
- `8408517` (F1: refuse `cmdCycle` without usable bridge checkpoint or brief).
- Related: [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md), [ADR-0028](0028-generic-provider-quota-and-balance-aware-routing-and-respawn.md), [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
