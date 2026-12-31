# 0002: Task schema, kinds, and lifecycle FSM

Status: Accepted
Date: 2026-12-30

## Context

Previously, `skills/worklog/bin/_lint.py` and `packages/worklog-memory-mcp/server.js` each hardcoded their own task-vocabulary lists. `_lint.py` accepted 19 `kind` values while `server.js` hardcoded 8, leaving 11 valid vault kinds unreachable through MCP (measured 2026-09-17: 2 of 10 `memory_task_create` calls failed while hiding whether the kind was invalid or merely unexposed). Similarly, `ready` was adopted across 21 committed tasks before the hardcoded status list recognized it, causing false lint errors.

## Decision

1. **Single vocabulary file (`skills/worklog/task-schema.json`).** Both `_lint.py` (committed-file validator) and `packages/worklog-memory-mcp/server.js` (tool-schema generator) read one JSON source of truth. Neither side may fall back to a private hardcoded copy (missing/unreadable schema exits `78` in MCP).
2. **19 lint-valid `kinds` vs 10 `recommended_kinds` (additive Liskov rule).**
   - Full `kinds` (19): `bug`, `bugfix`, `cleanup`, `debug`, `design`, `impl`, `infra`, `investigation`, `ops`, `perf`, `plan`, `postmortem`, `program`, `project`, `proposal`, `review`, `runbook`, `spike`, `tooling`.
   - `recommended_kinds` (10, covering 115/123 = 93.5% of live vault tasks, shipped in `090b5c1`): `impl`, `review`, `plan`, `ops`, `proposal`, `project`, `cleanup`, `tooling`, `bugfix`, `design`.
   - **Additive Liskov contract:** `kind:` may add optional frontmatter keys and body sections, never remove or rename `required_frontmatter` (`slug`, `kind`, `status`, `last_updated`, `next_action`) or `## Context` / `## Next`. Legacy kinds (`bug`, `perf`, `tooling`) remain valid without forcing historical rewrites.
3. **`deprecated_frontmatter` (read-compatible, deprecated on write).** `worklog_id` (duplicates `slug`), `timestamp` (duplicates `created`/`last_updated`), and `type` (duplicates `kind`) remain readable for OKF/legacy compatibility (`090b5c1`), while new writes prefer canonical keys.
4. **Two distinct status sets (`valid` vs `agent_writable`).**
   - `statuses.valid` (7): `draft`, `ready`, `in-progress`, `in-review`, `blocked`, `shipping`, `archived`.
   - `statuses.agent_writable` (6): excludes `archived`.
   - Linear FSM: `draft → ready → in-progress → in-review → shipping → archived`, with side state `blocked` (whose `next_action` **must** start with `Waiting on`).
5. **Terminal `archive/` transition.** Reaching `archived` both updates frontmatter (`status: archived`, clears `next_action`, writes `summary:` and `Archived YYYY-MM-DD: <reason>: ...` opener) and moves the file from `people/<ns>/active/` to `people/<ns>/archive/`. Only `archive.sh` / `memory_archive` performs this transition (`--reason` ∈ `shipped|declined|abandoned|superseded|merged|obsolete`).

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
