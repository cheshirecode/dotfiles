# 0010: Non-disruptive respawn backoff and ready protocol

Status: Accepted.

## Context

Commit `54b93a2` added `telemetry`-driven auto-cycling in `packages/fleet/internal/station/station.go`, implementing the threshold monitoring planned in `ADR-0008`. Follow-up inspection revealed a live bug in `collectBudgets`:

- `station.go` read `detail.Labels["status"]` and `detail.Labels["fleet.status"]` instead of `detail.Status.State` from `hc.Get`. Because `hc` reports runtime activity on `Status.State`, `BudgetSnapshot.Status` stayed empty for live peers, leaving auto-respawn unable to reliably distinguish an idle session from an actively working one and risking cycling a working peer mid-task.

Even after fixing the status source, naive auto-respawn creates a second failure mode: polling peers over `RESPAWN_TOKENS` in a tight retry loop wastes CPU/IPC and repeatedly disrupts sessions that are legitimately mid-turn, running tests, or waiting on a long command. Conversely, asking an LLM "are you busy?" burns the very tokens auto-respawn is meant to save.

## Decision

### 1. Fail-closed idle-only gate
- Read runtime state from `detail.Status.State` as the primary source, falling back to `detail.Labels["fleet.status"]` only when `Status.State` is empty (never overriding a non-empty `Status.State`). Bare `detail.Labels["status"]` is explicitly dropped.
- This extends `ADR-0009`'s zero-LLM station with a third mechanical responsibility (fail-closed respawn backoff and ready/busy signaling; still zero LLM and no planning).
- Auto-respawn fires **only** when the peer's status is explicitly `"idle"` or `"done"` *(design note: the proposed `RESPAWN_IDLE_GRACE` `10s` timer is **not currently implemented in code**; auto-respawn evaluates explicit `"idle"`/`"done"` immediately without a grace window)*.
- `"working"`, `"blocked"`, `"unknown"`, or empty string `""` **never** trigger auto-respawn. Missing or unreadable status fails closed.

### 2. Mechanical exponential backoff (zero LLM, zero busy-loop)
- Whenever a peer exceeds `RESPAWN_TOKENS` and is busy, working, leased, or deferred during a cycle attempt, the station advances a per-peer backoff schedule without invoking an LLM or tight-looping:
  - `backoff_step`: `0 -> 30s`, `1 -> 60s`, `2 -> 120s`, `3+ -> 300s` (cap).
  - `next_eligible_at`: `now + backoff_duration(backoff_step)`.
- The station skips auto-respawn evaluation for that peer until `now >= next_eligible_at` (unless cleared by `ready-to-cycle`).
- Reset `backoff_step = 0` and clear `next_eligible_at` when either:
  1. a respawn succeeds for that lineage, or
  2. fresh telemetry drops below `RESPAWN_TOKENS`.

### 3. Push-based ready protocol (zero-loop)
Sessions push lifecycle boundaries directly to the station over its local Unix socket (`ADR-0005`, `ADR-0009`):

- **`fleet ready-to-cycle [--note TEXT]`** (`POST /respawn/ready`)
  - Declares that the session hit a safe boundary (checkpoint written, no in-flight edits) and can be respawned immediately.
  - Sets `ready_flag = true`, clears any active `busy_until` lease and `busy_reason`, resets `next_eligible_at` and `backoff_step`, and triggers an immediate cycle check when over budget (or `--force`).
- **`fleet busy [--ttl DURATION] [--reason TEXT]`** (`POST /respawn/busy`)
  - Sets a mechanical lease preventing auto-respawn until `busy_until = now + ttl` expires or `fleet ready-to-cycle` clears it.
  - Default TTL: `10m`. Bounded maximum TTL (e.g., `60m`); requests exceeding the cap are rejected (exit `2`, HTTP `400`).
- **One-shot advisory mail**:
  - The station emits at most **one** non-repeating advisory mail per threshold crossing or lease expiry (`warned_at` guards deduplication), bounded by a **5m budget-mail cooldown** (`DefaultBudgetMailCooldown = 5 * time.Minute` via `hasRecentBudgetMail` in `station.go`) so telemetry oscillation cannot emit duplicate `"context budget exceeded"` mails within 5 minutes. Tells the busy session that it is over `RESPAWN_TOKENS` and how to run `fleet ready-to-cycle` or `fleet busy --ttl <dur> --reason <text>`.
  - Re-arm `warned_at` only when the peer drops below threshold, rotates to a new generation, or an active `busy_until` lease expires while still over budget.

### 4. Per-peer respawn state schema
Stored by the station keyed by `fleet.lineage` (persisted alongside station state under `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/`):

| Field | Type | Meaning |
| --- | --- | --- |
| `next_eligible_at` | RFC3339 timestamp (nullable) | Earliest time the station may retry auto-respawn |
| `backoff_step` | int (`0..3+`) | Index into `30s -> 60s -> 120s -> 300s` |
| `busy_until` | RFC3339 timestamp (nullable) | Active lease expiry preventing auto-respawn |
| `busy_reason` | string (optional) | Operator/session note for the active lease |
| `ready_flag` | bool | True when session pushed `ready-to-cycle` |
| `warned_at` | RFC3339 timestamp (nullable) | Last advisory mail timestamp for deduplication |

### 5. CLI / HTTP contracts and exit codes

| Command | HTTP endpoint | Request JSON | Success JSON |
| --- | --- | --- | --- |
| `fleet ready-to-cycle [--note TEXT]` | `POST /respawn/ready` | `{"lineage","address","note"}` | `{"schema_version":1,"ok":true,"key":"...","ready_flag":true,"cycle_triggered":bool,"in_flight":bool,"reason":"..."}` *(async cycle initiation; `in_flight` and `reason` omitted when unset)* |
| `fleet busy [--ttl DUR] [--reason TEXT]` | `POST /respawn/busy` | `{"lineage","address","ttl","reason"}` | `{"ok":true,"busy_until":"...","busy_reason":"..."}` |

Request keying and offline asymmetry:
- When both `lineage` and `address` are supplied in request JSON, `lineage` wins as the state key.
- Unlike `fleet mail`, `fleet ready-to-cycle` and `fleet busy` require the live station daemon and have no offline direct-write fallback; they exit `1` when the station is unreachable.

Exit codes:
- `0`: accepted and persisted by station.
- `1`: runtime/transport error (station unreachable, HTTP `5xx`, or `hc` failure).
- `2`: invalid arguments or policy rejection (unparseable duration, TTL over max bound, missing peer identity, HTTP `400`).

## Alternatives and consequences

- **Tight polling loop**: simple to write, but wastes IPC/CPU while repeatedly attempting cycles against busy peers and risks racing a turn transition.
- **LLM ask-if-busy probe**: adds latency and burns tokens on every over-budget peer, defeating `ADR-0008`'s script-first and ~150k budget goals.
- **Fail-closed exponential backoff + push ready/busy lease (chosen)**: zero LLM calls, bounded station load, zero mid-turn disruption, and immediate handoff when a session voluntarily marks a safe boundary.
- **Consequence**: sessions running long multi-step work must run `fleet busy` if they briefly pause in an `"idle"`-looking state between commands; otherwise the grace period allows safe respawn once `"idle"`/`"done"` holds.

## Evidence / History

- Live station bug caught during `ADR-0008`/`ADR-0009` follow-up in commit `54b93a2` (`packages/fleet/internal/station/station.go`, `collectBudgets` reading `detail.Labels["status"]` / `detail.Labels["fleet.status"]` instead of `detail.Status.State`).
- Builds on `ADR-0001` (labels), `ADR-0005` (XDG and Unix socket layout), `ADR-0008` (`RESPAWN_TOKENS` stateless respawn), and `ADR-0009` (dumb station daemon and async mail).
