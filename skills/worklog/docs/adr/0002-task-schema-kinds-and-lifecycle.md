# 0002: Task schema, kinds, and lifecycle FSM

Status: Accepted
Date: 2026-12-30

## Context

Previously, `skills/worklog/bin/_lint.py` and `packages/worklog-memory-mcp/server.js` each hardcoded their own task-vocabulary lists. `_lint.py` accepted 19 `kind` values while `server.js` hardcoded 8, leaving 11 valid vault kinds unreachable through MCP (measured 2026-09-17: 2 of 10 `memory_task_create` calls failed while hiding whether the kind was invalid or merely unexposed). Similarly, `ready` was adopted across 21 committed tasks before the hardcoded status list recognized it, causing false lint errors.

## Decision

```mermaid
stateDiagram-v2
  [*] --> draft
  draft --> ready : scope settled
  ready --> in_progress : start work
  draft --> in_progress : start directly
  in_progress --> in_review : PR opened
  in_review --> in_progress : changes requested
  in_review --> shipping : PR merged
  in_progress --> blocked : Waiting on X
  blocked --> in_progress : unblocked
  shipping --> archived : archive.sh (active/ to archive/)
  draft --> archived : archive.sh (declined/abandoned)
  archived --> [*]
```

1. **Single vocabulary file (`skills/worklog/task-schema.json`).** Both `_lint.py` and `packages/worklog-memory-mcp/server.js` read one JSON source of truth; missing/unreadable schema exits `78` in MCP with no private fallback.
2. **19 lint-valid `kinds` vs 10 `recommended_kinds` (additive Liskov rule).** Full `kinds` (19) remain valid for lint and creation; `recommended_kinds` (10, covering 115/123 = 93.5% of live vault tasks, `090b5c1`) are surfaced by `memory_task_create`. Kinds may add optional fields/sections, never remove `required_frontmatter` (`slug`, `kind`, `status`, `last_updated`, `next_action`) or `## Context` / `## Next`.
3. **`deprecated_frontmatter` (read-compatible, deprecated on write).** `worklog_id`, `timestamp`, and `type` remain readable for OKF/legacy compatibility (`090b5c1`, [ADR-0008](0008-okf-sync-and-auto-slug-link.md)), while new writes prefer `slug`, `last_updated`, and `kind`.
4. **Two status sets (`valid` 7 vs `agent_writable` 6).** `archived` is excluded from `agent_writable` because reaching it must also move the file from `active/` to `archive/` via `archive.sh` / `memory_archive` (`--reason` ∈ `shipped|declined|abandoned|superseded|merged|obsolete`). `blocked` requires `next_action` starting with `Waiting on`.

## Edge Cases & Failure Modes

- **Setting `status: archived` via `checkpoint.sh`:** Explicitly rejected; writing frontmatter alone strands the file in `active/`, violating state/directory consistency (`_lint.py` warns on `archive/` files whose `status != archived` and vice versa).
- **Editing an archived task via MCP:** `memory_checkpoint` resolves across both `active/` and `archive/` and refuses edits to `archive/` files (`archived tasks are a closed record`). Post-ship regressions open a new task with `reopens: <old-slug>`.
- **`commit-msg` vs `task-schema.json` `ready` gap:** Note that `git-hooks/commit-msg` currently hardcodes a 6-value `valid_status` case statement omitting `ready`; any commit emitting `Worklog-Status: ready` would hit `commit-msg` rejection unless synchronized with `task-schema.json`.
- **Missing `summary:` on archive:** `archive.sh` warns when `--summary` is omitted (five historical archived tasks lacked summaries), while MCP `memory_archive` requires a non-empty `summary` string.
- **Schema resolution in tests:** `server.js` checks `WORKLOG_TASK_SCHEMA`, then `WORKLOG_BIN/../task-schema.json`, then sibling `skills/worklog/task-schema.json`, allowing test harnesses to point `WORKLOG_BIN` at a probe directory without duplicating the schema.

## Alternatives and consequences

- **Merge `valid` and `agent_writable` into one list:** Rejected — lets agents set `status: archived` without moving the file.
- **Force-migrate legacy kinds (`bug`, `perf`, `tooling`):** Rejected — churns git history and breaks older readers.
- **Consequence:** One schema governs lint and MCP; `packages/worklog-memory-mcp/test/schema-sync.js` pins parity.

## Evidence / History

- `skills/worklog/task-schema.json`, `skills/worklog/bin/_lint.py`, `skills/worklog/bin/archive.sh`, `packages/worklog-memory-mcp/server.js`.
- Commit `090b5c1` (`recommended_kinds` and `deprecated_frontmatter`).
- Tests: `packages/worklog-memory-mcp/test/schema-sync.js`, `skills/worklog/tests/lint/`, `skills/worklog/tests/archive/`.
