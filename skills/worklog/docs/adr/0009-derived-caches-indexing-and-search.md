# 0009: Derived caches, indexing, and semantic search

Status: Accepted
Date: 2026-12-30

## Context

Git is the single source of truth for `_worklog`, so every derived index or summary must be machine-local, gitignored, and regenerable from tracked Markdown. At the same time, scanning 120+ task files on every search or status query is wasteful, and literal `rg` grep misses paraphrases (e.g., searching "lock between concurrent agents" to find a task about mutexes). Conversely, semantic search introduces optional runtime dependencies (`fastembed`) and stale-cache hazards where an unbuilt or broken index could falsely look like "zero matches".

## Decision

```mermaid
flowchart LR
  MD["people/*/{active,archive}/*.md (Git SoT)"] --> Idx["index.sh -> .cache/index.jsonl (300s TTL)"]
  Idx --> RG["search.sh (rg / grep + frontmatter filters)"]
  Idx --> Emb["embed.sh -> .cache/index.embeddings.jsonl (bge-small-en-v1.5)"]
  Emb --> Sem["_semantic_search.py (cosine)"]
  Sem --> States["5 explicit states: ok | stale | absent | broken | unknown"]
```

1. **Gitignored `.cache/` regeneration contract.** All derived files live under `.cache/` (atomic `temp + mv -f`, never committed): `index.jsonl`, `index.embeddings.jsonl`, `compact-kernels.{md,json}`, `claims/`, `sessions/`, and `queries/<slug>/<name>.json`.
2. **On-demand index freshness (`_query.sh::ensure_index()`).** Rebuilds `.cache/index.jsonl` via `index.sh` when older than `WORKLOG_INDEX_MAX_AGE` (300 s), when indexed paths vanish, or on `--refresh`.
3. **`rg`-first body search with frontmatter filters (`search.sh`).** Combines `.cache/index.jsonl` filtering (`--active`/`--archive`, `--kind=`, `--status=`, `--project=`, `--linear=`, `--pr=`, `--repo=`, `--ldap=`) with `rg` (POSIX `grep` fallback; `zg` optional), `--list`, and `--json` (`9bfdbbb`).
4. **Opt-in semantic search (`embed.sh` + `_semantic_search.py`).** Incremental mtime-based embedding (`BAAI/bge-small-en-v1.5`, 384-dim, frontmatter stripped) with cosine ranking over frontmatter-filtered candidates (`--semantic [--top=N]`).
5. **Five-state semantic diagnostics.** Callers (`packages/worklog-memory-mcp/server.js`) separate `ok`, `stale`, `absent`, `broken`, and `unknown` so missing `fastembed` or unbuilt indexes never read as "zero results".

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
