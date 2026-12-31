# 0015: Doc budget, templates, and ownership split

Status: Accepted
Date: 2026-12-30

## Context

Unbounded startup documentation and overlapping state stores silently tax every LLM session: before `1db1811`, `skills/worklog/templates/AGENTS.md` and `templates/docs/protocol.md` had grown by over 1,100 lines, and agents blurred durable worklog notes with ephemeral execution tracking and respawn handoff notes. Every byte loaded at session startup eats into `RESPAWN_TOKENS` ([Fleet ADR-0008](../../../../packages/fleet/docs/adr/0008-script-first-context-budget-and-stateless-respawn.md)), and duplicating status across three surfaces guarantees drift.

## Decision

```mermaid
flowchart LR
  WL["worklog (durable why, ADRs, specs; <= 16,000 B cap)"]
  FB["fleet board (live status, deps, owner, priority; project.sh frozen)"]
  BR["bridge/*.md (thin respawn pointer; <= 1 KiB target, 3,072 B hard cap)"]
  BR -- "worklog_slug" --> WL
  BR -- "card_id" --> FB
  Audit["doc-budget.py + fleet sweep (read-only worklist, no auto-trim)"] -. "audits" .-> WL
  Audit -. "audits" .-> BR
```

1. **Thin skill router & compact templates (`SKILL.md`, `1db1811`).** Bare `/worklog` / `help` prints the menu with zero file reads. Known modes lazy-load only their `modes/<mode>.md` and required preamble level (`none` / `--minimal` / `--full`). `1db1811` trimmed 1,104 lines from `templates/AGENTS.md` and `templates/docs/protocol.md`.
2. **Vault path resolution (`WORKLOG_REPO` / fallback).** `_lib.sh::resolve_worklog_repo()` resolves `$WORKLOG_REPO` → `git rev-parse --show-toplevel` (with `people/`) → explicit error (`help` and `init` exempt).
3. **16,000-byte active markdown cap (`WORKLOG_MAX_BYTES = 16000`).** Audited read-only by `packages/fleet/scripts/doc-budget.py` and `packages/fleet/internal/sweep/sweep.go` (`WorklogCapBytes = 16000`, [Fleet ADR-0019](../../../../packages/fleet/docs/adr/0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)); oversized files go to a trim worklist, never auto-truncated.
4. **Three-way single-source-of-truth split (`1db1811`, `18a1c5a`).** Codified in `SKILL.md` and `modes/project.md`: `worklog` (durable *why*) vs `fleet board` (ephemeral execution, [Fleet ADR-0026](../../../../packages/fleet/docs/adr/0026-internal-fleet-kanban-board.md)) vs `bridge/*.md` (thin respawn pointer `<= 1 KiB` target, `3,072 B` hard cap across `HARNESS_ORDER`, [Fleet ADR-0011](../../../../packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md)).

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
