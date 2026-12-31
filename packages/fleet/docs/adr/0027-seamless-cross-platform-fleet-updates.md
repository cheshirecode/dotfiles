# 0027: Seamless cross-platform fleet updates

Status: Accepted.

## Context

**Disposition: AMEND [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted).**

`fleet` ships frequent updates across long-running agent sessions on Linux, WSL2, and macOS. In-place binary overwrites (`ETXTBSY`), unlinked `(deleted)` paths from `os.Executable()`, silent CLI/station version skew, and disruptive restarts all break active sessions.

## Decision

1. **Atomic binary swap.** `packages/fleet/scripts/install.sh` builds into a sibling temp file, sets `chmod 0755`, atomically replaces the target via `rename(2)`, and removes the temp file on failure. `bin/install-herdr.sh` delegates to it via `FLEET_INSTALL_BIN`.
2. **Linux `(deleted)` executable guard.** `resolveStationExecutable` prefers the `fleet` binary on `PATH` and falls back to `os.Executable()` only if it does not end in ` (deleted)`.
3. **`BuildID` stamping and drift detection.** `GET /health` exposes `build_id`. `fleet doctor` compares CLI `BuildID` against the running station using four states (`ok`, `mismatch`/`broken`, `absent` when stopped, `unknown` when omitted). Both `mismatch` and omitted `build_id` direct the operator to `fleet station restart`.
4. **Station config reload vs binary cutover.** Defined by [ADR-0031](0031-in-place-station-reload-and-binary-restart-contract.md): `fleet station reload` applies config in place via `POST /reload`; `fleet station restart` validates config and swaps the daemon process under `station-reload.lock`. `Client.doJSON` retries transient `ECONNREFUSED` (50/75/100 ms); `fleet mail send` falls back to JSONL mailbox append when the station is unavailable ([ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md)).
5. **Additive wire and state schemas.** Station HTTP JSON payloads and persisted state files carry `schema_version: 1`, ignore unknown fields, and require a version bump for breaking changes.
6. **Live-session non-disruption.** Hooks, config, and routing are read fresh per invocation; lane templates take effect on next `fleet new` or `ready-to-cycle` boundary ([ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md)). Active agent sessions stay running across station updates.

## Open gaps / non-goals

- In-place binary overwrites and force-restarting active sessions on every update are non-goals.
- Automated recovery of exited/hung background loops belongs to [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) §5.

## Evidence

- `07cdbf1` (atomic swap in `packages/fleet/scripts/install.sh`).
- `b9ab6d9` (`BuildID` drift detection and `schema_version: 1`).
- `07ffed6` (`bin/install-herdr.sh` delegation, `resolveStationExecutable`, `station-reload.lock`, bounded client retries).
- Related: [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md), [ADR-0006](0006-go-implementation-and-package-boundary.md), [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md), [ADR-0031](0031-in-place-station-reload-and-binary-restart-contract.md).
