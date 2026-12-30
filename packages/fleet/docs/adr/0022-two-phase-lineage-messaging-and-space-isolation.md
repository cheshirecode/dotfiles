# 0022: Two-phase lineage messaging and per-space coordinator isolation

Status: Accepted.

## Context

Three observed coordinator failure modes surfaced during multi-space fleet operation:

1. **Report loss across coordinator respawn.** `fleet report` previously resolved the parent's `fleet.lineage` to a live terminal address and failed with exit 3 whenever the parent had 0 live tabs (mid-restart) or >1 live tabs (during spawn-first respawn cutover), or failed with exit 1 when the parent was blocked. Workers had to fall back to ad-hoc files and reports could be dropped during ordinary cycling.
2. **Cross-space lineage bleed.** Spawning a new coordinator for a separate Herdr space from inside an existing coordinator inherited `fleet.gen`, `fleet.parent_lineage`, `herdr.space`, and `fleet.scope`, coupling independent spaces into one lineage tree and leaking scope budgets across them.
3. **OpenCode v2 `-m` startup crash.** Passing `-m <model>` to the `opencode` root command fails on OpenCode v2, which rejects `-m` on startup.

## Decision

1. **Two-phase (WhatsApp/Signal-style) lineage messaging for `fleet report` and `fleet mail` (implemented for `fleet report`):**
   - Run secret scanning (`hooks.CheckSecrets`) before Phase 1 enqueue; refuse with exit 3 and zero messages stored if secrets are detected.
   - **Phase 1 (stored):** When `fleet.parent_lineage` is set on an independent session (or a bound session with no live `term.Parent`), durably append the message into the recipient `fleet.lineage` mailbox via `mail.Append` (`kind: "status"` by default for `fleet report`; `done`/`ask` kinds carry completion and escalation semantics across the shared mailbox) and obtain its durable message ID before attempting live delivery. Return exit 1 only if durable enqueue fails.
   - **Phase 2 (delivered/read):** List live non-retired terminals matching `fleet.lineage == parentLin`.
     - If exactly 1 live terminal matches and `Deliver` succeeds, call `mail.Ack` (logging a stderr warning on ack error rather than silently discarding it) so `station` does not double-deliver, and return exit 0.
     - Otherwise (0 live tabs, >1 live tabs during respawn cutover, list error, or delivery error), leave the message unread in the parent lineage mailbox for later delivery/re-ring, print a clear notice with the message ID and reason to stderr, and return exit 0.
     - Because `station` may flush concurrently between Phase 1 `mail.Append` and Phase 2 `mail.Ack`, delivery is at-least-once (fail-duplicate, zero-loss holds).
   - Direct-parent delivery remains unchanged when `fleet.parent_lineage` is empty (or a bound session has a direct `term.Parent`).

2. **Per-space coordinator lineage isolation (`fleet new --detached`, implemented):**
   - Each Herdr space coordinator owns a distinct `fleet.lineage` and `fleet.scope`.
   - `fleet new --detached` forces `outlive = true`, sets `fleet.gen=0`, omits `fleet.parent_lineage`, and does not inherit `herdr.space` or `fleet.scope` from the caller terminal (only explicit `--space`, `--scope`, or `--label` values apply).
   - `fleet layout new-space` (`hc.CreateSpace` / `cmdLayoutNewSpace`) creates a named Herdr space entry via the layout document so each detached coordinator can own a dedicated space.
   - Generation cap checks evaluate `0 >= effectiveGenCap`, so only an explicit `limits.toml` `depth = 0` or `--gen-cap 0` refuses detached coordinator creation.
   - Children spawned under that coordinator inherit its space and scope as usual.

3. **Coordinator blocker lessons captured as tested guards:**
   - `agent.BuildCommand` never emits `-m` for `opencode` (or its `oc` alias); `-m` remains for `gemini` and `codex`. Guarded by unit tests in `internal/agent/agent_test.go`.
   - Two-phase `fleet report` durability (live ack, ambiguous >1 tab queue, 0 tab queue, delivery error queue, secret refusal with 0 stored) is guarded by unit tests in `internal/cli/cli_test.go`.
   - `fleet new --detached` isolation (`fleet.gen=0`, omitted `fleet.parent_lineage`, no inherited space/scope) is guarded by unit tests in `internal/cli/cli_test.go`.

## Alternatives and consequences

- **Fail-fast `fleet report` with retry instructions in prompts:** Rejected. Prompts are unreliable during respawn cutover windows; durable storage in the recipient lineage mailbox makes zero-loss reporting a runtime invariant.
- **Keep `fleet report` purely direct-to-terminal and add a separate queue flag:** Rejected. Ordinary workers should not choose between durable and lossy reporting.
- **Allow detached coordinators to inherit caller `herdr.space` / `fleet.scope`:** Rejected. Silent inheritance is how independent spaces accidentally share budgets and lineage routing.

## Evidence / History

- `packages/fleet/internal/cli/cli.go` (`cmdReport`, `cmdNew`, `parseNewArgs`)
- `packages/fleet/internal/cli/cli_test.go` (Wave 2 two-phase report and `--detached` tests)
- `packages/fleet/internal/agent/agent.go` (`BuildCommand`) and `agent_test.go` (`TestBuildCommand_OpencodeOmitsDashM`)
