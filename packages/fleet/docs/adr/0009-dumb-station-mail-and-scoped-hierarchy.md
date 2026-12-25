# 0009: Dumb station mail daemon and scoped coordinator hierarchy

Status: Accepted (station, mail, and bridge notes implemented; hierarchical `fleet.scope` `FilterScope`/`CanReachScope` implemented per [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md)).

## Context

Two scaling problems appear as a fleet grows beyond one coordinator and two workers:

1. **Blocking `await` friction**: calling `fleet await` ties up a shell/agent turn waiting for responses. When a recipient session is busy, restarting, or cycling at ~150k tokens (`ADR-0008`), direct `hc send` risks lost or badly timed deliveries.
2. **Flat coordinator overload**: a single coordinator watching every terminal in a flat `fleet ls` hits context bloat quickly. Splitting into nested coordinators (`C -> C2 -> [W1, W2]` and `C -> [W3]`) only helps if each coordinator's default view is scoped to its own subtree—while still allowing cross-coordinator queries and direct worker-to-worker messaging.

## Decision

### 1. Dumb station daemon (`fleet station serve|start|stop|status`)
- A tiny, zero-LLM Go daemon (stdlib `net` + `encoding/json` + `os/exec`) with **no planning, routing, or orchestration logic**. It owns exactly two responsibilities:
  1. **Message dispatch & durable mailboxes**: accepts messages on a local Unix socket (`${XDG_RUNTIME_DIR:-/tmp}/herdr-fleet/station.sock`, kept under Linux's 107-byte socket path limit per `ADR-0005`), appends them atomically to per-lineage JSONL mailboxes (`${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/mail/<lineage>.jsonl`), and watches `hc events` to push a lightweight delivery notice when the recipient is idle/ready.
  2. **Discovery directory**: indexes live `hc` terminals (`address`, `name`, `parent`, `fleet.lineage`, `fleet.gen`, `fleet.lane`, `fleet.harness`, `herdr.space`, `status`) so any session can look up another without shelling out N+1 times or polluting its context.

> Extended by `ADR-0010`: the zero-LLM station also owns a third mechanical responsibility -- fail-closed respawn backoff and ready/busy lease signaling (still zero LLM, no planning, no routing).

### 2. Async WhatsApp/Signal-style mail (`fleet mail send|inbox|ack`)
- `fleet mail send <to> "<msg>"` (addressed by `fleet.lineage`, terminal name, or address) writes to the recipient's durable mailbox and returns **immediately** (non-blocking; no `fleet await` required).
- Messages survive recipient crashes, restarts, and ~150k `fleet cycle` respawns because mailboxes are keyed by stable `fleet.lineage` rather than ephemeral terminal addresses (`t1c`, `t1f`).
- `fleet mail inbox [--unread] [--json]` reads queued messages deterministically; `fleet mail ack <id>` marks delivery handled so duplicate wakes cannot replay finished work.
- For urgent live interrupts, `fleet send` / `fleet stop` remain available alongside async mail.

### 3. Scoped coordinator hierarchy (`fleet who`, `fleet discover`)
For a tree `C -> C2 -> [W1, W2]` and `C -> [W3]`:
- **Default scoped visibility**:
  - Coordinator `C` sees only direct children: `[C2, W3]`.
  - Sub-coordinator `C2` sees only its direct children: `[W1, W2]`.
  - Workers (`W1`, `W2`, `W3`) see their parent coordinator and direct siblings (by default).
- **Cross-subtree discovery (on demand)**:
  - `fleet discover [query]` / `fleet who --all` queries the station directory across subtrees so `C` can ask `C2` about status and any worker can locate another worker by role/lineage/name.
- **Direct peer-to-peer messaging**:
  - `fleet mail send` is **not** restricted to parent-child edges: `W1` can message `W2` or `W3` directly, and `C` can ask `C2` without traversing intermediate prompts.
- **Safety boundary unchanged**:
  - Scoping is a **visibility and context-budget boundary**, not a security sandbox; `ADR-0004` rules (no-commit workers, `--gen-cap`, parent-serialized Worklog writes) remain enforced.

## Alternatives and consequences

- **Rely solely on `fleet await` + `hc send`**: keeps zero background processes, but forces manual turn blocking and drops messages aimed at a cycling/offline recipient.
- **Full message broker (Redis/NATS/SQLite server)**: violates minimalism and zero-external-dep portability (`ADR-0006`). A single-binary Unix socket daemon with append-only JSONL mailboxes requires zero external installs.
- **Hard-isolate workers so they cannot message peers**: forces every minor cross-worker question through two coordinators, burning tokens and latency. Scoped *discovery* + direct *mail* keeps contexts small without adding relay hops.
- **Consequence for `ADR-0007`**: lifts `fleet mail` into the next Phase 2/3 deliverable alongside `fleet station` and scoped `fleet who`/`fleet discover`, while keeping `fleet task` deferred to Worklog (single source of truth).

## Evidence / History

- Owner architectural directive (2026-12-23): replace manual `fleet await` with a dumb WhatsApp/Signal-style station daemon for async mail + discovery, and scope nested coordinator visibility (`C -> C2 -> [W1, W2]`, `C -> [W3]`) while allowing cross-coordinator queries and peer-to-peer worker messaging.
- Builds on `ADR-0001` (atomic `fleet.*` labels), `ADR-0005` (107-byte Unix socket limit), `ADR-0006` (stdlib Go binary), and `ADR-0008` (stateless respawn around ~150k tokens).
