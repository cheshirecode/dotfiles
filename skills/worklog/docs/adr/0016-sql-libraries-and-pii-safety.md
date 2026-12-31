# 0016: Per-slug SQL libraries and PII safety

Status: Accepted
Date: 2026-12-30

## Context

Investigation and design tasks frequently rely on warehouse queries (BigQuery / Spanner via `bq`) whose SQL and result snapshots disappear into ephemeral terminal scrollback or ad-hoc web tabs. Committing raw SQL directly into `_worklog` without guardrails creates two risks: (1) unannotated queries whose target environment (`prod` vs `staging`) and intent are unclear to reviewers; and (2) accidental leaks of literal PII (customer emails or base64-encoded user/org IDs) into a shared git repository.

## Decision

1. **Per-slug SQL library (`queries/<slug>/<name>.sql` via `skills/worklog/bin/sql.sh`).** Provides four subcommands (`list [<slug>]`, `show <slug> <name>`, `run <slug> <name> [--no-cache]`, `new <slug> <name>`) operating on `queries/<slug>/<name>.sql` inside `$WORKLOG_REPO`.
2. **Required metadata headers.** Every query file carries structured SQL comment headers:
   - `-- @env: prod|staging` (required)
   - `-- @description: <one-line question answered>` (required)
   - `-- @params: key=val, ...` (optional)
   - `-- @max-rows: 1000` (optional; default `1000`)
3. **PII safety gate on `new` and `run`.** Rejects queries containing literal email addresses or base64-shaped tokens (`/^[A-Za-z0-9+/=]{20,}$/`, catching pasted encoded user/org IDs). Callers must pass sensitive identifiers at runtime via `bq --parameter=name:STRING:value` rather than embedding literals in tracked `.sql` files.
4. **Path-keyed reproducibility cache (`.cache/queries/<slug>/<name>.json`).** `sql.sh run` caches JSON results under gitignored `.cache/queries/`, keyed strictly on file path so design-doc reviewers can inspect the exact numbers the author saw; `--no-cache` forces a fresh warehouse execution.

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
