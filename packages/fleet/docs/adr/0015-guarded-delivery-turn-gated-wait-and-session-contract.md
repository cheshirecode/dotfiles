# 0015: Guarded delivery, turn-gated wait, and session contract

Status: Proposed.

## Context

`fleet send`, `fleet await`, and station delivery each type into a child terminal. A raw paste-and-Enter can run a shell command or answer a permission prompt; a wait that ends on the first `idle` can return before the work a send started has even begun. Scripts and other agents consume `fleet` output, so every command also needs one JSON contract, stable exit codes, and a brief/report format that both a person and a machine can rely on. Synthesizes source designs 0005, 0008, 0016, 0017, 0018, 0036, and 0073.

## Decision

1. **One JSON contract, stable exit codes.** Every command prints one JSON value on stdout; `--help` stays text. An error is `{"error": {"code", "message"}}` with exit 1 (usage errors included); a deadline or caller message exits 2; a blocked target exits 3. Across multiple targets, 1 wins over 3, then 2. One resolution path resolves every target form (name, address, `lineage:<id>`); each target gets its own result entry and every target runs even after one fails. *(Exit codes 1-4 and JSON output are implemented in the current CLI; the per-target result array and typed error-code registry are planned.)*
2. **`deliver()` is the only way to type into a terminal** *(implemented in commit `cde2d0b`: `Deliver` checks `Status.State` via `effectiveAgentState`, all CLI/station sends route through `Deliver`, and `TestNoRawHCSendOutsideDeliver` guards against raw `.Send(` outside `internal/hc/deliver.go` and `internal/hc/client.go`)*. It reads the target status first: no agent status is `not_an_agent`, `blocked` is `target_blocked`, and nothing is sent in either case. It never passes a force flag and retries `unavailable` up to 3 times, 1 s apart. A guard test fails on any raw `hc send` outside `deliver`.
3. **Turn-gated wait.** A direct send snapshots the child's finished-turn count (plus one for a running or starting agent) and publishes the baseline only after the send is accepted. A wait ends only when a turn ends at or past that baseline: stale `idle`/`done` answers are re-checked once a second. One shared deadline covers the whole command, rounded up to whole seconds. `fleet await` conditions (`idle:`, `ci:`, `report:`) poll mechanically, never with an LLM; `--then-send` routes every result through `deliver`. *(Turn-gated wait shipped for direct sends in `31be843`: `WaitForTurn` in `internal/hc/deliver.go` behind `fleet send --wait-turn`; `fleet await` still wraps `hc wait` without a turn baseline.)*
4. **Bulk and target safety.** `--state` selects only sessions `fleet` started and never the calling terminal, with an exact state match. `fleet close` ends only fleet-owned terminals without `--force`, and says what a refused terminal runs. A paid remote create carries an idempotency key and is never retried after a network error. *(Ownership guard implemented in `close`/`cycle`; the rest is planned.)*
5. **Session contract: brief and report.** A brief must carry `Goal`, `Done when`, `Report to`, and `Limits` headings; a brief file over 64 KiB is rejected with `bad_brief` before its contents are read. The kept brief is copied into state, carried on respawn, and given to the next generation. `fleet report <progress|blocked|done|failed> "<text>"` files a log line and mails `Report to`; text plus optional summary is capped at 300 characters, with details left to a file path. `done` does not end the tab: the parent reads and closes it. *(Brief headings, the 64 KiB `MaxBriefBytes` / `ErrBadBrief` stat-before-read cap (`cde2d0b`), report verbs (`progress|blocked|done|failed`), the 300-rune report cap, and two-phase lineage mailbox delivery for `fleet report` (uncommitted Wave 1–4, per [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md)) are implemented; lifecycle log line, `Report to` mail routing beyond `fleet.parent_lineage`, and kept-brief copy in state remain planned.)*
6. **Generated schema.** Where a command builds its answer as a JSON value, its shape is described by a checked-in schema generated from the response types, with fixtures validated against it; error codes live in one const table each row of which is exercised by a test. *(Planned.)*

## Alternatives and consequences

- **Per-caller delivery checks**: three callers drifted apart before; one `deliver` keeps them honest.
- **A time grace after a send**: no fixed delay fits every harness; the turn count is exact.
- **Free-text briefs**: a child that never says `done` forces the person to read screens; four headings are enough structure without JSON.
- **Consequence**: a `done` report is evidence a worker reported, not proof its work is published; closing stays a separate, checked action.

## Evidence / History

- Source designs 0005, 0008, 0016, 0017, 0018, 0036, and 0073 (upstream design record, disposition table in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md)).
- Builds on [ADR-0001](0001-herdr-core-transport-and-stateless-labels.md) (transport), [ADR-0003](0003-status-silent-tui-delivery.md) (delivery), [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md) (report contract), and [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) (mail).
- Implemented: `cde2d0b` (`deliver()` guard), `31be843` (`send --wait-turn`), `3668875` (`fleet await` turn-gated `idle`/`report` + `--then-send`), `42b9834` (error-code registry + `error_envelope.schema.json`). Remains `Proposed` pending per-target result array, idempotency key, and full command schemas.
