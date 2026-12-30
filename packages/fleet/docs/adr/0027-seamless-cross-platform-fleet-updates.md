# 0027: Seamless cross-platform fleet updates

Status: Accepted.

## Context

**Disposition: AMEND [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted)** (`adr-overlap --query` returned `NEW` at score `1.43`; `--draft` returned `AMEND` ADR-0007, score `17.94`, detailing Phase 4 `fleet update` and live station reload rollover).

During active iteration, `fleet` ships 10–30 updates per day across 10–30 long-running agent sessions on Linux, WSL2, and macOS. Naive binary rebuilds (`go build -o ~/.local/bin/fleet ./cmd/fleet`) and uncoordinated restarts trigger four recurring failure modes:

1. **In-place overwrite corruption (`ETXTBSY` / truncated exec):** writing directly over a running `fleet` binary fails on Linux/WSL2 with `text file busy` or leaves concurrent callers executing a partially written file.
2. **Linux `(deleted)` executable hazard:** once an atomic rename replaces the binary underneath a long-running station daemon, `os.Executable()` on Linux/WSL2 returns `/home/user/.local/bin/fleet (deleted)`. Any subprocess spawned from that path fails or re-runs stale unlinked code.
3. **Silent CLI/station version skew:** a freshly installed CLI talks to an older running station daemon with no `BuildID` check, causing subtle behavior drift that looks like a bug rather than a stale daemon.
4. **Disruptive restarts:** killing the station or active sessions mid-turn drops in-flight IPC requests, loses transient state, or forces unnecessary LLM restarts across healthy workers.

## Decision

Establish six mechanical rules so `fleet` can be rebuilt and rolled out 10–30 times per day on Linux, WSL2, and macOS with zero disruption to active turns. *(Shipped: §1 atomic swap via `packages/fleet/scripts/install.sh` in `07cdbf1` and `bin/install-herdr.sh` delegation in `07ffed6`; §2 `cmdStation start` `resolveStationExecutable` in `07ffed6`; §3 `BuildID` drift and §5 `schema_version: 1` contract in `b9ab6d9`; §4 `reload` `flock` and `Client.doJSON` `ECONNREFUSED` retry in `07ffed6`.)*

### 1. Atomic binary swap *(shipped `07cdbf1`, `07ffed6`)*

`packages/fleet/scripts/install.sh` implements atomic swap (`07cdbf1`), and `bin/install-herdr.sh` delegates to it via `FLEET_INSTALL_BIN` (`07ffed6`). Any future `fleet update` command ([ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md)) must never overwrite the installed binary in place:

1. Build into a sibling temporary file in the same directory/filesystem as the target (e.g., `~/.local/bin/.fleet.tmp.<pid>`).
2. Set permissions explicitly (`chmod 0755`).
3. Atomically replace `~/.local/bin/fleet` via `rename(2)` (POSIX atomic within one directory/mount).
4. On build failure, remove the temp file and leave the existing `~/.local/bin/fleet` untouched.

### 2. Fix Linux `(deleted)` executable hazard *(shipped `07ffed6`)*

Long-running daemon processes (including `fleet station`) must resolve child `fleet` invocations via `exec.LookPath("fleet")` rather than raw `os.Executable()`:

- On Linux/WSL2, `os.Executable()` tracks the unlinked inode and returns a `(deleted)` path after an atomic swap.
- `exec.LookPath("fleet")` resolves the newly renamed binary on `PATH` (falling back to the known install path only if `PATH` lacks it), ensuring every spawned helper or restarted loop runs the current installed binary.

### 3. BuildID stamping and drift detection *(shipped `b9ab6d9`)*

Stamp a deterministic `BuildID` (e.g., git short commit plus dirty/build marker, or content hash) into the binary via Go `-ldflags`:

- Expose `build_id` in station `GET /health` responses.
- Check `build_id` inside `fleet doctor`, comparing the CLI binary's `BuildID` against the running station's reported `build_id`.
- Preserve four-state diagnostic clarity (`ok`, `mismatch`/`broken`, `absent` when station is stopped, `unknown` when an older station omits `build_id`). A mismatch flags a warning naming `fleet station reload`.

### 4. Zero-downtime `fleet station reload` *(shipped `07ffed6`)*

Add `fleet station reload` to cut over the running station without losing mail or dropping commands:

- Acquire a cross-process `flock` (`withStationReloadLock` on `station-reload.lock`) so concurrent reloads serialize cleanly.
- Drain in-flight station operations up to a bounded deadline before exiting/re-execing from the installed `fleet` binary (`resolveStationExecutable` / `exec.LookPath("fleet")`).
- CLI clients talking to the station retry transient `ECONNREFUSED` briefly with bounded backoff (`Client.doJSON` `connRefusedBackoffs`: 50/75/100 ms) during the sub-second swap window.
- Operations with durable offline paths (specifically `fleet mail send`, per [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md)) fall back directly to appending to the recipient's JSONL mailbox if the station remains unreachable after retries.

### 5. Additive wire and state schema compatibility *(shipped `b9ab6d9` — `schema_version: 1`)*

During rollover, an older CLI may call a newer station or vice versa, and a newer binary will read state written by an older one:

- Every station HTTP JSON payload and persisted state file carries `schema_version` and checks it explicitly.
- Decoders ignore unknown fields so additive fields never break mixed-version peers.
- Breaking changes require a version bump and an explicit migration or graceful rejection—never silent field zeroing (consistent with [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) unknown-key safety).

### 6. Live-session non-disruption

Updates never kill or interrupt active agent turns:

- **Hooks, config, and routing:** read from disk / invoked fresh per call (preserving the low-overhead hook/config contract in [ADR-0023](0023-harness-startup-overhead-token-budgets-and-script-first-loops.md)), so updates take effect on the very next invocation automatically.
- **Lane templates:** read at launch time, so template changes take effect on the next `fleet new` or when an existing session hits a safe `fleet ready-to-cycle` boundary ([ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md)).
- **Background loops:** [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) section 5 restarts exited or reloaded supervisor loops from the installed binary using the same `exec.LookPath("fleet")` rule.

## Cross-references

- **[ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md) (Accepted):** cross-platform Linux, WSL2, and macOS path and XDG isolation rules.
- **[ADR-0006](0006-go-implementation-and-package-boundary.md) (Accepted):** single static Go binary built and installed via `bin/install-herdr.sh`.
- **[ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) (Accepted):** dumb station daemon, Unix socket IPC, and durable JSONL mail fallback.
- **[ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) (Accepted):** non-disruptive `ready-to-cycle` and busy lease boundaries for safe template pick-up.
- **[ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) section 5 (Proposed):** service supervision restarting loops from the installed binary and reporting health in `fleet doctor`.

## Alternatives and consequences

- **Overwrite binary in place:** fails with `ETXTBSY` on Linux/WSL2 and risks corrupting concurrent invocations.
- **Force-restart all active sessions on every update:** unacceptable at 10–30 updates/day; wastes tokens and breaks in-flight edits.
- **Strict exact-match wire rejection on every field addition:** turns routine additive updates into hard outages during rollover.
- **Consequence:** operators can deploy updates continuously while long-running sessions stay alive; `fleet doctor` surfaces any lingering CLI/station `BuildID` skew until `fleet station reload` runs.

## Evidence / History

- `07cdbf1`: atomic binary swap in `packages/fleet/scripts/install.sh` (§1).
- `b9ab6d9`: `BuildID` drift detection in `GET /health` and `fleet doctor` (§3) and `schema_version: 1` envelope contract with unknown-field tolerance (§5).
- `07ffed6`: closed remaining gaps — `bin/install-herdr.sh` delegates to `packages/fleet/scripts/install.sh` (§1), `cmdStation start` uses `resolveStationExecutable` (§2), and `cmdStation reload` acquires `withStationReloadLock` (`flock`) while `Client.doJSON` retries transient `ECONNREFUSED` with bounded backoff (§4).
- `skills/adr-research/bin/adr-overlap --query` returned `Disposition: NEW` (highest overlap: [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), score `1.43`).
- Builds on [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md), [ADR-0006](0006-go-implementation-and-package-boundary.md), [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), and [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) section 5.
