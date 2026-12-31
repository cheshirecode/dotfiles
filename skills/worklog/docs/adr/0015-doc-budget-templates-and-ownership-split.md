# 0015: Doc budget, templates, and ownership split

Status: Accepted
Date: 2026-12-30

## Context

Unbounded startup documentation and overlapping state stores silently tax every LLM session: before `1db1811`, `skills/worklog/templates/AGENTS.md` and `templates/docs/protocol.md` had grown by over 1,100 lines, and agents blurred durable worklog notes with ephemeral execution tracking and respawn handoff notes. Every byte loaded at session startup eats into `RESPAWN_TOKENS` ([Fleet ADR-0008](../../../../packages/fleet/docs/adr/0008-script-first-context-budget-and-stateless-respawn.md)), and duplicating status across three surfaces guarantees drift.

## Decision

1. **Thin skill router & lazy mode loading (`skills/worklog/SKILL.md`).** `SKILL.md` is a thin routing table. Bare `/worklog`, `help`, or unknown args print the menu and stop with zero preamble or file reads. Known modes load only their specific `modes/<mode>.md` and run only the preamble level (`none`, `--minimal`, or `--full`) required by the mode table, loading `references/protocol.md` and `_worklog/AGENTS.md` only when required.
2. **Compact templates (`1db1811`).** `skills/worklog/templates/AGENTS.md` and `templates/docs/protocol.md` were shrunk by 1,104 lines (`1db1811`), keeping canonical rules concise and moving long-tail examples into on-demand docs (`templates/docs/{cheatsheet,helpers,lessons,rag-format}.md`).
3. **Vault path resolution (`WORKLOG_REPO` / fallback).** Scripts resolve the data repo via `_lib.sh::resolve_worklog_repo()` (`$WORKLOG_REPO` env → `git rev-parse --show-toplevel` when `people/` exists → explicit error). `SKILL.md` and `references/preamble.md` require `WORKLOG_REPO` for all modes except `help` and `init`.
4. **16,000-byte active markdown ceiling (`WORKLOG_MAX_BYTES = 16000`).** Active worklog markdown files are audited read-only against a 16,000-byte cap by `packages/fleet/scripts/doc-budget.py` (`WORKLOG_MAX_BYTES = 16000`) and `packages/fleet/internal/sweep/sweep.go` (`WorklogCapBytes = 16000`, per [Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)). Oversized files appear on a human/session trim worklist — never auto-truncated.
5. **Three-way single-source-of-truth ownership split (`1db1811`, `18a1c5a`).** Codified in `skills/worklog/SKILL.md` and `skills/worklog/modes/project.md`:
   - **`worklog`:** durable *why*, architectural decisions, specs, postmortems, multi-day roadmap.
   - **`fleet board`:** short-lived execution status, dependencies, ownership, priority ([Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md); `project.sh` mutex/DAG features frozen in `18a1c5a`).
   - **`bridge/*.md`:** thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action) — target **`<= 1 KiB`**, hard cap **`3,072 B`** across all harnesses in `HARNESS_ORDER` ([Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md)).

## Edge Cases & Failure Modes

- **Silent truncation vs loud worklist:** Auto-truncating a >16 KB task file or >3,072 B bridge note would silently drop constraints or open blockers. Both `doc-budget.py` / `fleet sweep` (worklist) and `fleet bridge write` (exit `3` refusal) refuse silent truncation.
- **Unset `WORKLOG_REPO` on `--help` paths:** `references/preamble.md` requires `--help` paths on scripts and `/worklog help` to succeed without `WORKLOG_REPO`, `WORKLOG_BIN`, or `WORKLOG_LDAP` set.
- **Copy divergence in self-contained handoffs:** When `spawn` or `export` must restate rules to stand alone, `references/protocol.md` requires naming the authoritative source section and marking the copy as a dated snapshot so readers know which copy wins.

## Alternatives and consequences

- **Inline all protocol rules into `SKILL.md`:** Rejected — forces every `/worklog status` or `/worklog help` call to pay full protocol token overhead.
- **Store live worker board state inside `_worklog` task files:** Rejected — creates commit churn and duplicates `fleet board`.
- **Consequence:** Predictable startup token budgets across harnesses and clear separation of durable knowledge, live execution, and respawn pointers.

## Evidence / History

- Commits `1db1811` (Batch C template shrink & ownership split), `18a1c5a` (`project.sh` freeze).
- `skills/worklog/{SKILL.md,modes/project.md,references/preamble.md}`, `packages/fleet/scripts/doc-budget.py`, `packages/fleet/internal/sweep/sweep.go`.
- Cross-references: [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md), [Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md), [Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md).
