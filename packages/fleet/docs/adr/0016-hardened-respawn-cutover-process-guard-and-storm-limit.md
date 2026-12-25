# 0016: Hardened respawn: cutover, process guard, and storm limit

Status: Proposed.

## Context

Stateless respawn ([ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md)) replaces a session near its token ceiling, but a naive replacement creates its own failures: a replacement started while the old session still runs work, a replacement loop that burns a paid start every retry, a storm of respawns nobody notices, and a `/clear` that hides a session from the keeper entirely. Synthesizes source designs 0031, 0058, 0063, 0092, 0094, 0096, 0098, 0112, and 0113.

## Decision

1. **Eligibility and holds.** Respawn only at or over the threshold and in an explicitly resting state (`idle` or `done`, never `working`, `blocked`, or unknown - fail closed). A tick holds a tab whose replacement would cut work or lose mail: `work_running` (an actual background child process under the tab runs), `send_in_flight`, `mail_in_flight` (ring or new message in the last 30 s), and `await_targets_tab` (a live await will send to the tab's address). A `working` turn at or above a hard limit skips as `long_turn` and waits for the boundary. *(Threshold monitoring and fail-closed idle gate implemented per [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md); `station.NewProcWorkProbe()` for `work_running` is wired into `fleet cycle` and `station serve` in uncommitted Wave 4 alongside Waves 1–3; `send_in_flight`, `mail_in_flight`, `await_targets_tab`, and `long_turn` remain planned.)*
2. **Two-phase cutover.** Readiness is permission to recheck, not permission to end. Start the replacement alongside the old tab; if no first status arrives within 60 s, retire the candidate and retry after 10 minutes. Before retiring the old tab, recheck identity, turn, work, and children; any change rolls the replacement back and keeps the old generation. Authority transfers only through the recorded activation after verified retirement; until then the old generation owns pending work. Handoffs are written mechanically by code from the transcript and vcs state - never an LLM summary - and stay lean (bounded sections, protected headings, no typed line into children). *(`station.SnapshotTerminal` and `station.VerifyCutoverUnchanged` are wired into `fleet cycle` in uncommitted Wave 4 alongside Waves 1–3; full candidate-retirement rollback, 60 s/10 min retry timers, and mechanical transcript handoffs remain planned.)*
3. **Storm guard.** A lineage that already respawned 4 times in the last hour is `respawn_storm`: the keeper stops automatically, refuses targeted runs, sends one notice to the parent (else the person) naming the clear command, surfaces in `fleet doctor`, and stays stopped until `fleet cycle --clear` resets it. A cleared session skips the storm guard once; a failed start keeps that waiver. *(`station.StormGuard` and `fleet cycle --clear` implemented in `a0adbeb`; parent notice and `fleet doctor` row remain planned.)*
4. **Startup-size pre-check.** After the handoff is written and before the replacement starts, estimate `first reply + handoff bytes / 3`. Over the startup line, stop with `startup_too_big` immediately - no new tab, no retry loop - with the same notice, hold trace, and doctor row. *(Planned.)*
5. **Live rebind.** The keeper follows the live session, not the start-time label: rebind across `/clear` and resume before measuring, hold as `session_unknown`/`session_pending` when the live session cannot be read yet, and hold a respawn while an owed refusal or stale binding is unresolved. *(Planned.)*
6. **Trace.** Every held tick writes a `keep_held` line (reason, state, tokens) rate-limited per reason; every forced compaction of a watched tab is recorded; `fleet doctor` reports held tabs, stops, and a missing heartbeat - a dead keeper writes no line and must read as broken, never as idle. *(Planned.)*
7. **Revive.** `fleet revive <lineage>` resumes a closed local lineage in a new tab: refuse before launch on a live tab or unverified identity, reuse the last session, cwd, and carried labels, increment the generation, and return `revive_unconfirmed` if readiness cannot be confirmed. No automatic authorization or reassignment follows. *(Planned.)*

## Alternatives and consequences

- **A fixed lower threshold**: helps small-startup lineages and hurts large ones; `min(cap, first reply + growth)` adapts per lineage.
- **End the old tab first**: a failed start would leave no session at all.
- **Stops that clear themselves after a timeout**: a real storm would resume; a person must read the handoff.
- **Consequence**: a person typing a draft into an idle tab loses it when the tab is replaced; the phase-two recheck is the guard, not a cure.

## Evidence / History

- Builds on [ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md), [ADR-0010](0010-non-disruptive-respawn-backoff-and-ready-protocol.md), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (checkpoint pairing), and [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) (lineage-keyed replacement).
- Source designs 0031, 0058, 0063, 0092, 0094, 0096, 0098, 0112, 0113; disposition table in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
