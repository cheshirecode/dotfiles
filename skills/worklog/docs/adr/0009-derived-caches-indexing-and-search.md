# 0009: Derived caches, indexing, and semantic search

Status: Accepted
Date: 2026-12-30

## Context

Git is the single source of truth for `_worklog`, so every derived index or summary must be machine-local, gitignored, and regenerable from tracked Markdown. At the same time, scanning 120+ task files on every search or status query is wasteful, and literal `rg` grep misses paraphrases (e.g., searching "lock between concurrent agents" to find a task about mutexes). Conversely, semantic search introduces optional runtime dependencies (`fastembed`) and stale-cache hazards where an unbuilt or broken index could falsely look like "zero matches".

## Decision

1. **Gitignored `.cache/` regeneration contract.** All derived files live under `.cache/` (gitignored), are written atomically (`temp + mv -f`), and are never committed:
   - `.cache/index.jsonl` (`index.sh` / `_index.py`): one JSON record per task file (slug, file, state, ldap, kind, status, project, linear, pr, repos, last_updated).
   - `.cache/index.embeddings.jsonl` (`embed.sh` / `_embed.py`): `{slug, file, embedding}` over body text (frontmatter stripped) using `fastembed` (`BAAI/bge-small-en-v1.5`, 384-dim).
   - `.cache/compact-kernels.{md,json}` (`compact-kernels.sh`): active-task resume kernels (1h advisory freshness).
   - `.cache/claims/` & `.cache/sessions/` (`_claim.py`, `_lib.sh`): local claim/session metadata.
   - `.cache/queries/<slug>/<name>.json` (`sql.sh`): cached query outputs.
2. **On-demand index freshness (`_query.sh::ensure_index()`).** `search.sh` and `audit.sh` check `.cache/index.jsonl` against `WORKLOG_INDEX_MAX_AGE` (default 300 s) and missing-file staleness, rebuilding via `index.sh` when expired or `--refresh` is passed.
3. **`rg`-first body search with frontmatter filtering (`search.sh`).** Combines `.cache/index.jsonl` filtering (`--active`, `--archive`, `--kind=`, `--status=`, `--project=`, `--linear=`, `--pr=`, `--repo=`, `--ldap=`) with `rg --no-heading --color=never --line-number` (falling back to POSIX `grep` when `rg` is absent; `zg` is optional and not required on fleet hosts). Supports `--list` (slugs only) and `--json`. Subprocess overhead was reduced in `9bfdbbb`.
4. **Opt-in semantic search (`embed.sh` + `search.sh --semantic` + `_semantic_search.py`).** `embed.sh` embeds incrementally by comparing source file mtime against `.cache/index.embeddings.jsonl` (`--all` or `--refresh` forces full rebuild). `search.sh --semantic [--top=N]` passes frontmatter-filtered candidate paths to `_semantic_search.py` for cosine ranking.
5. **Explicit multi-state semantic diagnostics.** Callers (notably `packages/worklog-memory-mcp/server.js`) never collapse semantic search failures into "zero hits", separating five distinct states: `ok`, `stale`, `absent` (missing index or `fastembed` unimportable), `broken` (unreadable JSONL), and `unknown` (unclassified non-zero exit).

## Edge Cases & Failure Modes

- **Cold-index rebuild latency spike:** Measured in `/tmp/worklog-mcp-audit.md`: when `.cache/index.jsonl` exceeds the 300 s TTL, `memory_search` spikes from **~32 ms** warm to **211.8 ms** cold while `index.sh` rebuilds 123 task files.
- **Unbounded grep output on broad terms:** Measured in `/tmp/worklog-mcp-audit.md`: unfiltered `search.sh` returned 11,954 B (~2,989 tokens) for `"fleet"` and 20,227 B (~5,057 tokens) for `"worklog"`. MCP `memory_search` now caps output at 40 hits / 4,096 B by default (`795845a`), while CLI `search.sh` stays full-output for shell pipelines.
- **Absent `fastembed` under scrubbed MCP env:** Even if `fastembed` is installed in a user's interactive shell, MCP's scrubbed child env may not find it; `server.js` detects `ModuleNotFoundError` / `No module named` and reports `state = "absent"` with `isError: true`.
- **Stale `.cache/` files committed in old history:** Historical commits before `.cache/` was gitignored broke `git rebase` with untracked-file overwrite errors, motivating `cache-purge.sh` ([ADR-0013](0013-history-rewrite-and-recovery-safety.md)).

## Alternatives and consequences

- **Commit `.cache/index.jsonl` to git:** Rejected — causes merge conflicts on every checkpoint across machines.
- **Require `fastembed` unconditionally for search:** Rejected — adds a ~50 MB model download and heavy Python dependency to basic lookups.
- **Consequence:** Fast offline grep works everywhere with zero ML dependencies; semantic search degrades cleanly with explicit state reporting when absent or stale.

## Evidence / History

- `skills/worklog/bin/{index.sh,_index.py,_query.sh,search.sh,embed.sh,_embed.py,_semantic_search.py}`.
- Commits `9bfdbbb` (`search.sh` subprocess reduction) and `795845a` (MCP search truncation).
- Audits: `/tmp/worklog-mcp-audit.md` (§3, §4); tests: `skills/worklog/tests/cache/`, `packages/worklog-memory-mcp/test/semantic-states.js`.
