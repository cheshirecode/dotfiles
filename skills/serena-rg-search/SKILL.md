---
name: serena-rg-search
description: Choose tools for multi-faceted code investigation across symbols, text, history and logs. Skip simple literal searches and known-file lookups.
---

# serena-rg-search

Skip when one literal or known-file lookup is sufficient.

Use `zg query --rg` for text when available. Check its output because a miss
can exit zero. Fall back to `rg`. Ranked queries require an index and cannot
prove absence. Do not build an index for an ordinary lookup.

## Decision Rule

Match the question to the facet, then the tool:

| Facet | Tool |
|---|---|
| Literal text, regex, filenames, broad discovery | `zg query --rg` (fallback `rg` / `rg --files`) |
| Concept or behavior, exact terms unknown | `zg query "natural language"` (semantic; `--fts` for keyword-ranked) |
| Known symbol, references, file structure | Serena (`find_symbol`, `find_referencing_symbols`, `get_symbols_overview`) |
| Cross-file callers, dependencies, or an unfamiliar change boundary | Scoped source search → resolve symbols/references with Serena → verify each relevant hop in source |
| Structured JSON (OpenAPI, package.json, API payloads) | `jq` (often piped from `rg --files`) |
| "When did this appear / disappear / change" | `git log -S` (pickaxe), `git log -G` (regex), `git log -p -- path` |
| Logs, traces, time-windowed events | `rg` on the file, `journalctl` (linux), `log show` (mac) |

## Verify

Narrow by path and resolve the containing module before matching repeated
names. Inspect each call site and cite file and line. Imports alone do not
prove execution. Flag dynamic dispatch or unsupported languages.

Look for Serena in the host's MCP tools. If unavailable, use source search.
Check binaries separately. Preserve stderr and exit status to distinguish
a failed search from a miss. Report gaps from stale or truncated results.

Read [command examples](references/commands.md) for the selected tool only.
For setup requests see [Serena setup](references/mcp-setup.md). For indexed
search install `@zvec/zvec-grep` with Node 22+ and confirm Git ignores
`.zvec-grep/` before running `zg index`.
