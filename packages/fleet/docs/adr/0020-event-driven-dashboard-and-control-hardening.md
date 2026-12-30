# 0020: Event-driven dashboard and control hardening

Status: Accepted (Phase 1 MVP shipped `ce8f33e`; Phase 2 deferred).

## Context

A person supervising a fleet needs a live view that never polls, and the server that provides it can also send paid messages and close sessions - so every route must be authenticated, every action must be allowlisted and grounded in what the page actually listed, and a hostile web page must not be able to reach the loopback server by rebound DNS. Synthesizes source designs 0014, 0022, 0023, 0024, 0097, and 0115.

## Decision

1. **Event-driven snapshots.** `fleet serve` listens on loopback only and updates from events, never a timer: host event lines, long-poll answers for open remote sessions, and finished page actions each mark the list dirty; after the burst settles (150 ms quiet, at most 1 s) the server lists once and pushes an SSE snapshot only when it differs from the last. *(Phase 1 implemented in `ce8f33e`: `HCEventsWatcher` streams `hc events --json` with capped backoff, unlike the station daemon which polls every 2 s.)*
2. **Token through a refresh page.** The server makes a random token and prints its URL once. `GET /?t=TOKEN` answers 200 with a tiny meta-refresh page that sets an `HttpOnly`, `SameSite=Strict` cookie named for the port - no `Location` header, so the cookie survives the same-origin refresh and leaves the address bar and logs. Every route requires the token, by cookie or `Authorization: Bearer` for command-line clients, compared in full. *(Phase 1 implemented in `ce8f33e`.)*
3. **Host check first.** Every request must name this server as its Host (`127.0.0.1:<port>` or `localhost:<port>`), checked before the token, blocking DNS rebinding. HTTP input is bounded: 8 KiB head, 16 KiB body, malformed lengths and any `Transfer-Encoding` rejected, and a content security policy ships with the page. *(Phase 1 implemented in `ce8f33e`.)*
4. **Allowlisted actions.** `POST /api/act` accepts only known verbs (`send`, `stop`, `close`, `read`, ...), each target validated as a row id of the last snapshot - never a free-form address - and each run as this same binary with an argv list, never a shell. Destructive closes need explicit confirmation; a refused close repeats its reason. *(Phase 2 — deferred; Phase 1 is read-only.)*
5. **Read-only diagnostics.** `GET /api/settings` runs only a fixed read-only command list, each killed after 20 s, with the answer cached 60 s (5 s with `?fresh=1`); no login, fix, or update runs from the page - the drawer names the command instead. A test pins the read-only list so a state-changing command cannot slip in. *(Phase 2 — deferred.)*
6. **Keeper and board on the page.** The snapshot carries the keeper's marks per session (stop reason, hold, last compaction) and serves the work board read-only, so a stopped lineage reads as stopped, not as a nearly-full meter. *(Phase 1 implemented in `ce8f33e` via `board.ReadSnapshotOnly`.)*
7. **Wait notifications.** A cached `/waits` route (cached events only; no new upstream request) reports open asks to the person, blocked tabs, and explicit close refusals; the desktop shell checks it and raises a native notification whose click opens the inbox item. Done reports and turns that end without questions stay quiet. *(Phase 2 — deferred.)*

## Alternatives and consequences

- **A 303 redirect for the token**: a cross-site navigation does not carry the `SameSite=Strict` cookie - the meta-refresh page is the fix.
- **Interval polling in the page**: wastes requests and lags; events are the contract.
- **A generic action endpoint**: any verb/target pair becomes a remote-control hole; the allowlist plus last-snapshot grounding bounds the blast radius.
- **Consequence**: the page can do nothing a logged-in CLI cannot; it just does it with the same guards in a browser.

## Evidence / History

- Builds on [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) (discovery directory), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md) (station events), and [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (keeper state).
- Source designs 0014, 0022, 0023, 0024, 0097, 0115; disposition table in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
