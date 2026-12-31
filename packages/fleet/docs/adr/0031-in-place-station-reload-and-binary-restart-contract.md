# 0031: In-place station reload vs binary restart and `build_id` contract

Status: Accepted.

## Context

**Disposition: AMEND [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) (Accepted).**

Config tweaks (respawn thresholds, intervals, grace periods, idle coordinator nudge settings) and binary upgrades (replacing the running daemon after an atomic swap) have different risk profiles. Separating them avoids bouncing the Unix socket for config-only changes while ensuring binary upgrades replace stale daemons.

## Decision

1. **In-place config reload (`POST /reload`, `fleet station reload`).**
   - Server (`handleReload` -> `Server.ReloadConfig` -> `Server.applyConfig`) validates `config.Load(cfgPath)` before mutating state; invalid config returns HTTP `400` and leaves running state untouched.
   - Applies `auto_respawn`, `respawn_tokens`, `respawn_turns`, `respawn_steps`, `respawn_check_interval`, `respawn_idle_grace`, `idle_close_grace`, and idle coordinator nudge settings ([ADR-0034](0034-separate-pending-stores-and-unified-scan-feed.md)) under `budgetMu` without closing the Unix socket.
   - Returns `ReloadResponse` (`schema_version: 1`). When enabling `auto_respawn` or idle coordinator nudges requires a background loop that is not active, sets `restart_required: true` and `restart_reason` naming `fleet station restart`.
   - CLI pre-validates config, locks via `withStationReloadLock`, checks `GET /health` (fails cleanly if stopped), warns on stderr if `build_id` is omitted or skewed, and calls `POST /reload`.
2. **Binary cutover (`fleet station restart`).**
   - Validates `config.Load(cfgPath)` before stopping the running daemon.
   - Resolves the installed binary via `resolveStationExecutable` ([ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §2), locks via `withStationReloadLock`, and executes `stationStopDaemon` followed by `stationStartDaemon`.
3. **Installer and `fleet doctor` contract.**
   - `packages/fleet/scripts/install.sh` runs `fleet station restart` after atomic swap when a station is running, falling back to `stop`/`start` on nonzero exit.
   - `doctorStationBuildID` preserves four states (`ok`, `mismatch`, `absent`, `unknown`) and directs `mismatch` and omitted-`build_id` `unknown` to `fleet station restart`.

## Open gaps / non-goals

- On invalid config, `fleet station restart` exits before stopping the healthy daemon, but the `install.sh` fallback then runs `stop`/`start` and hits the same validation error. The installer should preserve the running station and surface the validation error.
- Auto-starting absent background loops inside `POST /reload` is a non-goal (keeps `Serve()` goroutine ownership simple).

## Evidence

- `b2ea8dd` (`POST /reload`, `fleet station reload`, `fleet station restart`, reload/restart unit tests).
- `d364b04` (`install.sh` restart-on-install and `fleet doctor` `build_id` hint).
- Related: [ADR-0027](0027-seamless-cross-platform-fleet-updates.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md), [ADR-0034](0034-separate-pending-stores-and-unified-scan-feed.md).
