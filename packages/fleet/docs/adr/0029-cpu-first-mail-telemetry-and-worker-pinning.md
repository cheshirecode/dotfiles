# 0029: CPU-first mail coalescing, WAL telemetry, and worker pinning

Status: Accepted (core pillars shipped: Pillar A `POST /mail/notify` `f54d2ab`, `Client.NotifyMail` `e48ab82`, `FormatDigest` `4edcb00`, `AutoAckStalePeers`/`AgyTranscriptCache` `fdffd5f`, `handleMailSend` guard `9b88eeb`, `cmdSweep` `LivePeers` wiring `500557b`, `mail.CoalesceWindow` in `Serve()` + internal `notifyCh` triggers `cfdcb4f` (merged via `40452ea`) — `10s` tick, `(mtime, size, read_offset)` cache, and optional mail fields remain planned/unimplemented; Pillar B `OpenCodeTurnCount` `db590c4`/`f1db8da`; Pillar C single-model worker pinning and target-lane isolation in `internal/router/router.go` `823fbc9`).

## Context

**Disposition: AMEND [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted).** This trimmed ADR captured the then-unshipped CPU-first pillars from the 7-day `agy` (`n=111`, 3,966 turns) and `opencode` (`n=106`, 4,988 turns) session audit (2026-12-23 retrospective; the scratch analysis file was ephemeral and is deleted — the figures below are the durable record); all pillars have since shipped, and the impacts below are the audit-time baseline.

### Already Landed (Explicitly Excluded from Scope)

The following items from the earlier draft have shipped and are out of scope here:

- **Wave 2 mail & CLI defaults** (`823fbc9`, `d592184`): `fleet mail inbox` defaults to `--unread --limit 20`, active mailbox `<4 KiB` compaction, bridge 80% soft warn (`2457 B`), uniform CLI `--help`, `fleet list` alias, and actionable hints.
- **Retired `opencode` model & harness order** (`82dd17b`, `aa4166a`): replaced `openrouter/~z-ai/glm-flash-latest`, aligned `DefaultHarnessOrder`, and added dynamic cross-harness failover.
- **Launcher PATH/MCP isolation** (`9a68a5e`): stripped host `PATH` and MCP env in the `opencode` worker launcher (`agent.go`).
- **Hook allowlist & sweep guards** (`f442c27`, `d16eb63`, `6404b20`): allowed `board`, `help`, `merge`, `ready-to-close`, and `run` (zero-LLM command tabs; see [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) §2 & §4) in `fleetOrchestratorAllowed` (`hooks.go`), fixed `cli_tiers2_test.go` state leak, and fixed `sweep.go` `mail/bodies` audit path.
- **`ADR-0027` §§3 & 5** (`b9ab6d9`): `BuildID` drift detection and `station.SchemaVersion = 1` contract (`CheckSchemaVersion`).

### Audit-Time Problems (all now shipped)

| Pillar | Quantified Impact (7d) | Verified Root Cause |
| --- | --- | --- |
| **A: Mail storms & ghost alerts** | 1:1 wakeups multiply LLM turns; stale peer alerts wake idle orchestrators | `FlushPending` (`station.go:2674`) and `handleMailSend` (`station.go:2986`) ring 1:1 with no coalescing timer, no `POST /mail/notify` push endpoint, and no live-peer verification in `maybeNotifyPeerState` (`station.go:2644`) |
| **B: Blind context & turn caps** | **0 compactions** on `opencode` (12/106 >=150k, max **290k / 601 turns**); `agy` bursts hit **564k / 521 turns** | `applyTurnCap` (`telemetry.go:569`) reads `hc` delivery count (`term.Turn`); `ParseOpenCodeFooter` (`telemetry.go:106`) scrapes 40 TUI lines; `matchTranscriptByCreatedMS` (`telemetry.go:471`) returns `StateUnknown` on burst spawns and rescans 1 MB JSONL |
| **C: Cache cliff & route bleed** | 652 `agy` switches: cache hit **92.7%->82.7%**, uncached input **4.5x** (**~12.1M tok**); cross-lane `fleet route --lane` inherits caller labels | Worker/reviewer lanes can run dual-model ping-pong instead of pinned single execution models; `router.Resolve` (`router.go:590`) applies caller `fleet.harness`/`fleet.model` labels across different target lanes |

### ADR Boundaries & Exact Amendments

- **Unchanged:** [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md), [ADR-0006](0006-go-implementation-and-package-boundary.md) (pure Go, `CGO_ENABLED=0`, zero external Go deps), [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md), [ADR-0027](0027-seamless-cross-platform-fleet-updates.md).
- **Supersedes [ADR-0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md) §1 re-ring ladder:** replaces the unshipped 5/10/20/40m per-item re-ring backoff ladder (`ReRingDelay`, 0 production callers) with debounced coalescing digests plus stale-peer suppression/auto-ack (Pillar A).
- **Additive amendments:** [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) §1 (`RESPAWN_TURNS` counts real `opencode.db` assistant turns); [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md) (keeps existing `<4 KiB` compaction); [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) §3 (turn-1 `conv/<addr>`, incremental `agy` tail, read-only `opencode.db`); [ADR-0025](0025-deterministic-harness-and-model-routing.md) & [ADR-0028](0028-generic-provider-quota-and-balance-aware-routing-and-respawn.md) (single-model worker pinning, target-lane label isolation).

## Decision

Move the remaining deterministic mail-delivery, telemetry, and routing checks into bounded pure-Go CPU work across all harnesses (`opencode`, `agy`, `claude`, `codex`, `gemini`). *(All pillars shipped: A in `f54d2ab`/`e48ab82`/`4edcb00`/`fdffd5f`, B in `db590c4`/`f1db8da`, C single-model pinning and target-lane isolation (`reqLaneNorm != lblLaneNorm`) in `internal/router/router.go` `823fbc9`.)*

### 1. Pillar A — Coalescing Digest, `POST /mail/notify`, & Stale-Peer Auto-Ack

1. **Zero-LLM coalescing, debouncing & digest delivery (`internal/mail/coalesce.go`, `internal/station/station.go`):**
   - `mail.CoalesceWindow` is implemented in `internal/mail/coalesce.go` using `DefaultAskCoalesce = 250ms` and `DefaultBurstCoalesce = 2500ms` (`DefaultCoalesceWindow` and `FLEET_MAIL_COALESCE_MS` were doc-only names, not implemented). Wiring `mail.CoalesceWindow` and internal `notifyCh` triggers into `station.Serve()` shipped in `cfdcb4f` (merged via `40452ea`).
   - `handleMailSend` is now guarded with `canDeliverStatus` and `ShouldRingKind` (`9b88eeb`); `FormatDigest` is wired into `FlushPending` (`4edcb00`).
   - **Fast path (shipped `cfdcb4f`):** a lone `kind=ask` for an idle peer uses a `250 ms` micro-debounce (`< 350 ms` end-to-end); burst `status`/`done`/`system` arrivals merge into **one** digest wakeup.
   - Fold identical `(from, kind, summary_or_body)` entries as `(xN)` into one digest (`[fleet-mail digest: N unread (A ask, D done, S status) — run fleet mail inbox --text]` + up to 5 `<=120`-char previews), marking all coalesced IDs `Delivered = true` once `Deliver` succeeds.
   - **Explicit supersession:** this replaces [ADR-0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md) §1's 5/10/20/40m per-item re-ring ladder. Unread mail is surfaced via coalesced wakeup and `fleet mail inbox --text`, never re-rung indefinitely on a per-item timer.
2. **Push-first `POST /mail/notify` *(shipped `f54d2ab`; `Client.NotifyMail` callers `e48ab82`, `FormatDigest` in `FlushPending` `4edcb00`, `AutoAckStalePeers` in `sweep.Run` `fdffd5f`, `LivePeers` in `cmdSweep` `500557b`; incremental cache and `10s` tick unimplemented)*:**
   - Station exposes `POST /mail/notify` (`handleMailNotify`, `NotifyMailRequest`/`NotifyMailResponse` with `schema_version: 1`, `Client.NotifyMail`) backed by a 1-slot non-blocking `notifyCh` that wakes `FlushPending` immediately (`f54d2ab`), with best-effort caller invocation wired in `e48ab82`.
   - *(Planned / unimplemented)* Track per-mailbox `(mtime, size, read_offset)` in memory: skip unchanged files via `os.Stat`, tail-read appended bytes from `read_offset` (full read only on truncation/compaction), backed by a `10s` safety-net tick. On `3a21771`, `DefaultFlushInterval` is still `2s` with full `mail.Inbox` reads.
   - **Latency & CPU budgets:** single-`ask` push-to-`Deliver` `< 100 ms` target (`< 350 ms` with micro-debounce); burst digest `<= 3.0 s`; station tick CPU `< 5 ms` p95 (20 peers, excl. `hc` I/O); zero TUI scraping on the hot path.
3. **Zero-LLM stale-peer filtering & auto-ack (`maybeNotifyPeerState`, `station.go:2644`):**
   - Station peer alerts (`maybeNotifyPeerState`, budget/storm notices) stamp `peer_ref` (subject address or lineage). `mail.AutoAckStalePeers` runs in `sweep.Run` (`fdffd5f`) and receives `LivePeers` from `cmdSweep` (`500557b`) in production.
   - Before enqueuing or delivering any `system` alert with `peer_ref`, station verifies live state via tick snapshot / `hc get` + `lineage.RetiredAddresses`: if **absent**, **exited**, or **retired**, suppress enqueue or auto-ack (`acked=true`). *(Planned / unimplemented: the `auto_acked_reason="peer_absent"` field on `mail.Message` does not exist on `3a21771`.)* If `hc` is unreachable (`unknown`), hold without auto-acking — never conflate `unknown` with `absent`.

### 2. Pillar B — `opencode.db` WAL Telemetry Probe & `AgyTranscriptCache`

1. **`opencode` direct read-only SQLite probe — strict [ADR-0006](0006-go-implementation-and-package-boundary.md) zero-dep:**
   - `packages/fleet/go.mod` retains zero external Go deps and `CGO_ENABLED=0`.
   - **Live-verified schema invariants:** `session_v2.tokens_*` is a **cumulative session sum** (measured 2.0M–10.6M vs 46k–117k context). Current context MUST come from the latest assistant row in `session_message` (`WHERE session_id=? AND type='assistant' ORDER BY seq DESC LIMIT 1`: `tokens.input + tokens.cache.read + tokens.cache.write`), and real turn count (`RESPAWN_TURNS=25`) MUST come from `SELECT COUNT(*) FROM session_message WHERE session_id=? AND type='assistant'` — fixing the `hc` `term.Turn` delivery-vs-assistant-turn mismatch in `applyTurnCap` (`telemetry.go:569`).
   - **WAL safety:** `opencode.db` runs WAL mode (`-wal` observed at 4.8 MB). Readers MUST open `file:<path>?mode=ro` (`busy_timeout=500`) and MUST NEVER pass `?immutable=1` (skips uncommitted WAL frames).
   - **Reader hierarchy (`OpenCodeTurnCount` shipped `db590c4` in `internal/telemetry/opencode_turns.go`):**
     1. `sqlite3 -readonly -json` (`500 ms` timeout) when `sqlite3` is on `PATH`.
     2. Portable fallback: `python3 -I` (isolated stdlib `sqlite3`, parameterized query, `500 ms` timeout; measured **19.1 ms**). Station ticks **batch all live `opencode` session IDs into one invocation**.
     3. Absent-only fallback: `ParseOpenCodeFooter` (`telemetry.go:106`) runs ONLY on `absent` (`opencode.db` missing or neither `sqlite3`/`python3` on `PATH`), setting `source: "opencode-footer-fallback"` and `HasTurns: false` (never substituting `hc` `term.Turn`).
   - *(Turn-count probe `OpenCodeTurnCount` shipped `db590c4` and wired into `telemetry.go` `f1db8da`; `AgyTranscriptCache` wired into `telemetry.go` `fdffd5f`.)*
   - **Session ID resolution order:** (1) `fleet.session` label, (2) `-s`/`--session` in `term.Foreground.Argv`, (3) `<stateDir>/conv/<addr>` stamped on `session.create`, (4) unambiguous `session_v2` match on `directory == term.Cwd` and `time_created` within `[-5s, +60s]` of `term.CreatedMS` (>1 match -> `StateUnknown`).
   - **Four-state contract:** `ok` (resolved + assistant row parsed) | `absent` (DB or both `sqlite3`/`python3` missing) | `broken` (corrupt/locked >500 ms/schema mismatch/bad JSON) | `unknown` (unresolved/ambiguous session or 0 assistant rows).
2. **`agy` turn-1 binding & incremental `AgyTranscriptCache`:**
   - Stamp `<stateDir>/conv/<addr>` on turn 1 inside `cmdHook` and `cli.Run` when `HC_TERMINAL_ID` + `ANTIGRAVITY_CONVERSATION_ID` exist, eliminating `matchTranscriptByCreatedMS` (`telemetry.go:471`) burst ambiguity.
   - Add `AgyTranscriptCache` tracking `(inode, size, offset, steps, last_tokens, has_tokens)`: unchanged reads 0 B (`< 0.05 ms`); growth seeks `offset` and parses only appended bytes (`< 0.5 ms`); shrink/inode change resets to 0.
3. **Normalized summary:** `fleet telemetry --summary [--json]` emits `{address, lineage, harness, state, tokens, turns_or_steps, cache_hit_pct, needs_cycle, reason, source}`.

### 3. Pillar C — Single-Model Worker Pinning & Target-Lane Isolation

1. **`fleet route` target-lane isolation (`router.Resolve`, `router.go:590`):**
   - Level-2 caller terminal labels (`fleet.harness`, `fleet.model`) apply ONLY when `req.Lane == ""` or `NormalizeLane(req.Lane) == NormalizeLane(lblLane)`.
   - Targeting another `--lane` ignores caller labels so Levels 3–5 resolve cleanly; Level-1 explicit flags always win.
2. **Single-model worker/reviewer pinning:**
   - `coder`, `mechanic`, and `reviewer` lanes on `agy` MUST resolve and pass a single execution model — never dual-model `Orchestrator (Neon)`.
   - Escalation stays single-model (`coder`: `Gemini Helium (Medium)` -> `Gemini Neon (Medium)`; `mechanic`: `Gemini Hydrogen (Medium)` -> `Gemini Helium (Low)`; `reviewer`: `Gemini Neon (Medium)` -> `Gemini Neon (High)`).
   - `Orchestrator (Neon)` remains restricted to `orchestrator` pressure escalation ([ADR-0025](0025-deterministic-harness-and-model-routing.md) §2) or explicit `--model`.

### 4. Schema Version Compatibility (`ADR-0027` §5 Resolution)

The earlier draft proposed `schema_version: 2` on compact mail envelopes, which clashes with the shipped outer station contract (`station.SchemaVersion = 1` in `station.go:227`, enforced by `CheckSchemaVersion` at `station.go:232` — any non-zero value `!= 1` is explicitly rejected).

To preserve zero-downtime mixed-version rollovers under [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §5:

- **Outer station HTTP RPC & state files remain `schema_version: 1`.** `POST /mail/notify` and any new optional fields on existing responses (e.g., `GET /mail/inbox`) are strictly additive under `schema_version: 1`. Unknown fields are ignored by older decoders.
- **Inner mail records (`internal/mail/mail.go`) MUST NOT set or bump `schema_version: 2`.** `peer_ref` is shipped as an additive optional field (`omitempty`); other planned optional fields (`ref_id`, `summary` `<= 280` runes, `artifact_path`, `auto_acked_reason`) are **not yet implemented** on `3a21771` and must likewise be strictly additive (`omitempty`), keeping v1 readers compatible without migration.
- **Future breaking changes** to inner mail records, if ever required, MUST introduce a separate field name (e.g., `record_version`) rather than overloading the outer station RPC `schema_version`.

## Alternatives and consequences

- **CGo (`mattn/go-sqlite3`) or `modernc.org/sqlite` vs batched `sqlite3`/`python3` subprocess:** CGo breaks [ADR-0006](0006-go-implementation-and-package-boundary.md) cross-compilation; `modernc.org/sqlite` adds ~40 external Go modules for one read-only query. Batched `sqlite3 -readonly` / `python3 -I` stays zero-dep, honors WAL mode, and costs ~20 ms/tick across all `opencode` peers.
- **Reading `session_v2` totals or `?immutable=1`:** rejected; live checks proved WAL mode (4.8 MB `-wal`) and cumulative `session_v2` sums (2M–10M), not per-turn context.
- **Keeping [ADR-0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md) §1 re-ring ladder vs coalescing digest:** per-item re-ring timers wake idle peers repeatedly without bounding bursts; micro-debounced lone `ask`s (250 ms) + 2.5 s burst digests eliminate turn storms while keeping interactive wakeups `< 350 ms`.
- **Dual-model `Orchestrator (Neon)` on workers vs single-model pinning:** rejected on workers/reviewers; the 4.5x uncached-input penalty outweighs planning gains on scoped tasks.
- **Bumping mail `schema_version: 2` vs additive `schema_version: 1`:** bumping `schema_version` triggers `CheckSchemaVersion` rejections during mixed-version rollovers. Additive optional fields preserve [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §5 safety.
- **`fsnotify` vs Unix-socket push + `os.Stat`:** `fsnotify` adds an external dep and WSL2 quirks; `POST /mail/notify` + `(mtime, size, offset)` stays pure stdlib Go across Linux, WSL2, and macOS.

## Evidence / History

- **Retrospective:** 7-day session audit, 111 `agy` and 106 `opencode` sessions (2026-12-23; scratch analysis file since deleted, figures recorded in this ADR).
- **Live measurements (2026-12-29):** `sqlite3` CLI absent on Linux/WSL2 host; `python3` stdlib `sqlite3 3.45.1` queried WAL `opencode.db` (4.8 MB `-wal`) in **19.1 ms** vs `opencode api session.list` in **110.6 ms**; confirmed cumulative `session_v2` (2.0M–10.6M) vs per-turn `session_message` context (46.5k–117.2k).
- **Deduplication audit:** planning-session review of worklog records against already-shipped ADR work, batch 4 (scratch review file since deleted); excluded shipped commits `823fbc9`, `d592184`, `82dd17b`, `aa4166a`, `9a68a5e`, `f442c27`, `d16eb63`, and `b9ab6d9`.
- **2026-12-30 shipped slices:** `f54d2ab` (`POST /mail/notify`), `e48ab82` (`Client.NotifyMail` callers), `4edcb00` (`FormatDigest` in `station.FlushPending`), `db590c4`/`f1db8da` (`OpenCodeTurnCount` probe & telemetry wiring), `fdffd5f` (`AutoAckStalePeers` in `sweep.Run`, `AgyTranscriptCache` in `telemetry.go`), `9b88eeb` (`handleMailSend` guarded with `canDeliverStatus` and `ShouldRingKind`), `500557b` (`LivePeers` wired in `cmdSweep` so `mail.AutoAckStalePeers` executes in production), and `cfdcb4f` (merged via `40452ea`; `mail.CoalesceWindow` and internal `notifyCh` triggers wired into `station.Serve()`). Pillar C followed in `823fbc9`: target-lane label isolation (`reqLaneNorm != lblLaneNorm`) in `router.Resolve` alongside the [ADR-0025](0025-deterministic-harness-and-model-routing.md) single-model lane ladder. Remaining Pillar A items (`10s` tick, `(mtime, size, read_offset)` mailbox cache, `auto_acked_reason`, `ref_id`/`summary`/`artifact_path`) remain planned/unimplemented as of `40452ea`.
- **Cross-references:** [ADR-0006](0006-go-implementation-and-package-boundary.md), [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md), [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0017](0017-mail-triage-long-bodies-secret-guards-and-hook-deadlines.md), [ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md), [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md), [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md), [ADR-0025](0025-deterministic-harness-and-model-routing.md), [ADR-0027](0027-seamless-cross-platform-fleet-updates.md), [ADR-0028](0028-generic-provider-quota-and-balance-aware-routing-and-respawn.md).
