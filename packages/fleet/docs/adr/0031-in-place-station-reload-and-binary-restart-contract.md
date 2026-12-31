# 0031: In-place station reload vs binary restart and `build_id` contract

Status: Accepted.

## Context

**Disposition: AMEND [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) (Accepted)** (`adr-overlap --query` returned `EXTEND` ADR-0027 at score `7.76`, cross-referencing [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md)).

[ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §§3–4 originally overloaded `fleet station reload` as a full stop-and-start daemon replacement and had `fleet doctor` recommend `fleet station reload` on `build_id` skew. That conflated two distinct operational actions:

1. **Config reload** — applying updated respawn thresholds, intervals, or grace periods from `config.toml` without dropping the Unix socket, resetting in-memory state, or disrupting in-flight IPC.
2. **Binary upgrade** — replacing the running daemon process with a newly installed `fleet` binary after an atomic swap (`packages/fleet/scripts/install.sh`) so `GET /health` `build_id` matches the CLI binary.

Treating both as `reload` meant config-only tweaks unnecessarily bounced the socket, while renaming `reload` to in-place config reload without updating `install.sh` and `fleet doctor` would leave upgrades running the stale daemon binary.

## Decision

Split station lifecycle control into two explicit commands and align `packages/fleet/scripts/install.sh` and `fleet doctor` on the binary-restart contract (`b2ea8dd`, `d364b04`).

### 1. In-place config reload: `POST /reload` & `fleet station reload` (`b2ea8dd`)

- **Station endpoint (`packages/fleet/internal/station/station.go`):** Register `POST /reload` (`handleReload` -> `Server.ReloadConfig` -> `Server.applyConfig`), returning `ReloadResponse` with `schema_version: 1` ([ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §5).
  - Validates `config.Load(cfgPath)` before mutating state; invalid config returns HTTP `400` and leaves running state untouched.
  - Updates `auto_respawn`, `respawn_tokens`, `respawn_turns`, `respawn_steps`, `respawn_check_interval`, `respawn_idle_grace`, and `idle_close_grace` under `budgetMu` without closing the Unix socket, waking `budgetReloadCh` when `budgetInterval` changes on an active loop.
  - If `auto_respawn` transitions from `false` to `true` while `budgetLoopActive` is `false`, returns `restart_required: true` with `restart_reason` naming `fleet station restart`.
  - Also reloads idle coordinator nudge settings. Enabling nudges when neither supporting loop is active requires a restart. See [ADR-0034](0034-separate-pending-stores-and-unified-scan-feed.md).
- **CLI (`packages/fleet/internal/cli/cli.go`, `Client.Reload`):**
  - Pre-validates `config.Load(cfgPath)` before contacting the daemon.
  - Serializes under `withStationReloadLock` and checks `GET /health` first; fails cleanly if the station is stopped.
  - Emits a stderr warning naming `fleet station restart` if the running station's `build_id` is omitted or differs from CLI `BuildID`, then calls `POST /reload` (surfacing `restart_reason` if set).

### 2. Binary cutover: `fleet station restart` (`b2ea8dd`)

- If `config.Load(cfgPath)` fails, returns an error before stopping the running daemon.
- Resolves the installed executable via `resolveStationExecutable` ([ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §2), acquires `withStationReloadLock`, and runs `stationStopDaemon` followed by `stationStartDaemon`.

### 3. `install.sh` and `fleet doctor` `build_id` contract (`d364b04`)

- **`packages/fleet/scripts/install.sh`:** After the atomic binary swap, if a station is running, invoke `fleet station restart` to pick up the new binary. Any nonzero exit from restart triggers a fallback to `fleet station stop` followed by `fleet station start`.
- **`fleet doctor` (`doctorStationBuildID` in `packages/fleet/internal/cli/cli.go`):** Preserves the four-state check (`ok`, `mismatch`, `absent`, `unknown`). Both `mismatch` and omitted-`build_id` `unknown` diagnostics direct the operator to `fleet station restart`.

**Open installer issue.** Invalid config makes `restart` return before touching the healthy daemon. The installer fallback then stops it, and the replacement `station serve` process rejects the same invalid config at startup. The installer should preserve the running station and report the validation error when preflight rejects the config.

## Cross-references

- **[ADR-0027](0027-seamless-cross-platform-fleet-updates.md) (Accepted — amended):** §§3–4 specify `fleet station reload` for in-place config reload (`POST /reload`) and `fleet station restart` for binary cutover and BuildID drift.
- **[ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) (Accepted):** Unix-socket station daemon and offline JSONL mail fallback during restart windows.
- **[ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) (Accepted):** supervision design for exited loops.

## Alternatives and consequences

- **Keep `fleet station reload` as stop/start:** forces socket bounces for config-only changes and breaks operator intuition from standard Unix daemons (`reload` = config, `restart` = process).
- **Auto-start the budget goroutine inside `POST /reload`:** avoided to keep `Serve()` goroutine lifecycle and `WaitGroup` ownership simple. The response reports `restart_required` when a newly enabled feature needs a loop that is absent.
- **Consequence:** supported config updates apply in place. Binary upgrades replace the process, so station IPC can be unavailable during cutover.

## Evidence / History

- `b2ea8dd` — `feat(fleet): add in-place station reload and station restart` (`cli.go`, `help.go`, `station.go`, `cli_station_reload_test.go`, `station_reload_test.go`, `cli_adr27_test.go`, `cli_w11_test.go`).
- `d364b04` — `fix(fleet): restart station on install and update doctor hint` (`cli.go`, `cli_adr0027_test.go`, `packages/fleet/scripts/install.sh`).
- Tests:
  - `packages/fleet/internal/station/station_reload_test.go`: `TestServerReloadConfig_ValidatesAndAppliesWithoutDroppingSocket`, `TestServerReloadConfig_InvalidConfigLeavesRunningStateUnchanged`, `TestServerReloadConfig_EnablingAutoRespawnFlagsRestartRequired`.
  - `packages/fleet/internal/cli/cli_station_reload_test.go`: `TestCmdStationReload_ConfigReloadAndBuildIDSkewWarning`, `TestCmdStationReload_StoppedStationFailsCleanly`, `TestCmdStationReload_InvalidConfigRefusesBeforeCallingStation`, `TestCmdStationReload_LegacyStationWithoutReloadEndpoint`, `TestCmdStationRestart_InvalidConfigRefusesBeforeStopping`.
  - `packages/fleet/internal/cli/cli_adr0027_test.go`: `TestDoctorStationBuildIDStates`.
