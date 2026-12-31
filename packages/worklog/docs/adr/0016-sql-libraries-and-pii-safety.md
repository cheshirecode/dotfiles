# 0016: Per-slug SQL libraries and PII safety

Status: Accepted
Date: 2026-12-30

## Context

Investigation and design tasks frequently rely on warehouse queries (BigQuery / Spanner via `bq`) whose SQL and result snapshots disappear into ephemeral terminal scrollback or ad-hoc web tabs. Committing raw SQL directly into `_worklog` without guardrails creates two risks: (1) unannotated queries whose target environment (`prod` vs `staging`) and intent are unclear to reviewers; and (2) accidental leaks of literal PII (customer emails or base64-encoded user/org IDs) into a shared git repository.

## Decision

```mermaid
flowchart LR
  SQL["queries/<slug>/<name>.sql (@env, @description)"] --> Gate{"PII regex gate (emails / >=20c base64)"}
  Gate -- "match" --> Reject["Refuse new/run (use bq --parameter=)"]
  Gate -- "clean" --> Cache{".cache/queries/<slug>/<name>.json?"}
  Cache -- "hit (no --no-cache)" --> Out["Return cached JSON"]
  Cache -- "miss / --no-cache" --> BQ["bq CLI -> write .cache/queries/"]
```

1. **Per-slug SQL library (`skills/worklog/bin/sql.sh`).** Manages `queries/<slug>/<name>.sql` via `list`, `show`, `run [--no-cache]`, and `new`.
2. **Required metadata headers.** `-- @env: prod|staging` and `-- @description: <one-liner>` are required; `-- @params:` and `-- @max-rows:` (default `1000`) are optional.
3. **PII safety gate on `run`.** Blocks literal emails and `>=20`-char base64 tokens (`/^[A-Za-z0-9+/=]{20,}$/`). The `new` command writes a fixed scaffold. Parameterized queries require a separate `bq` invocation with `--parameter`.
4. **Path-keyed result cache.** Stores JSON output in gitignored `.cache/queries/<slug>/<name>.json` for reviewer reproducibility; `--no-cache` forces fresh execution.

## Edge Cases & Failure Modes

- **Stale cached numbers after editing a `.sql` file:** Because the cache is keyed only on file path (not a content hash of the SQL), editing a query and running `sql.sh run` without `--no-cache` returns the previous cached JSON. Authors must pass `--no-cache` when refreshing results after SQL edits.
- **Zero automated test coverage & warehouse coupling:** As surfaced in `/tmp/worklog-bin-audit.md` (§2a), `sql.sh` (5,457 B / 149 L) has zero code callers and zero tests in `skills/worklog/tests/`, and is coupled to the `bq` CLI. Its retirement/relocation out of the generic `worklog` skill is evaluated in [ADR-0020](0020-retire-zero-caller-clis-and-lint-warnings.md).
- **Non-email / short-token PII:** The regex gate blocks literal emails and ≥20-char base64 tokens, but cannot catch arbitrary free-text names or numeric IDs; authors remain responsible for parameterizing sensitive predicates.

## Alternatives and consequences

- **Embed query outputs directly inside task Markdown:** Rejected — bloats task files past `WORKLOG_MAX_BYTES=16000` and mixes raw JSON tables into narrative prose.
- **Allow literal user IDs/emails in `.sql` files:** Rejected — commits PII into git history permanently.
- **Consequence:** Keeps analytical SQL structured, documented, and PII-screened while keeping result JSON gitignored.

## Evidence / History

- `skills/worklog/bin/sql.sh`, `skills/worklog/references/protocol.md` (§ Tooling shortlist), `_worklog/AGENTS.md` (§ Helpers & SQL libraries).
- `/tmp/worklog-bin-audit.md` (§2a, §4 Rank 5); disposition tracked in [ADR-0020](0020-retire-zero-caller-clis-and-lint-warnings.md).
