# Search tooling

`zg` (zvec-grep) replaces bare `rg` for shell-level search in this repo. One
CLI, three lanes; results keep file:line locations:

- `zg query --rg <rg-args>` — managed ripgrep, with one difference that bites:
  **it exits 0 when it finds nothing, where `rg` exits 1.** So
  `rg X || echo absent` fires and the `zg` form never does; it prints
  `No matches.` instead. Read the output, not `$?`, and do not drop it into an
  existing script that branches on rg's exit status.
- `zg query --fts "terms"` — BM25 keyword ranking when literal hits are noisy.
  Needs the workspace index, same as the semantic lane.
- `zg query "natural language"` — semantic + FTS hybrid when you don't know
  the exact terms. Requires the workspace index (`zg index`; stored in
  `.zvec-grep/`; rebuild after large refactors). **`.zvec-grep/` is
  gitignored in THIS repo only.** Verified 2026-09-03: it is not ignored
  in /workspace/example-repo or /workspace/worklog, so indexing there drops a
  ~15M untracked directory into `git status`, one `git add -A` from being
  committed. Before `zg index` in any other repo, check
  `git check-ignore .zvec-grep` and add it (or set a global
  `core.excludesfile`) first. Without one, both
  this and `--fts` fail `WORKSPACE_INDEX_NOT_FOUND`; only `--rg` works
  unindexed.

**The ranked lanes cannot say "not here."** `--fts` and the semantic form
return the top N by ranking, so a query for something absent still comes back
full — `zg query --fts "xyzzy plugh frotz nitfol"` returns 10 hits. Use them to
find candidates; confirm an absence with `--rg` or `rg`, which can express one.
(Measured against zvec-grep 0.2.1.)

Gate on availability and fail open: if `command -v zg` is empty, use `rg` and
continue — never block on setup mid-task. Install: `npm install -g
@zvec/zvec-grep` (Node 22+). This governs Bash searches only; the harness
Grep/Glob tools are unchanged. Use `rg --files` for file lists and `rg -l`
for matching filenames. The managed `zg query --rg` lane rejects those flags
because they change its output format. Check `zg status` if ranked results
look stale, and use literal search when an index is unavailable.

## Choose the search for the question

| Question | First step |
|---|---|
| Where is a known symbol defined or used? | Search the exact name, scoped to the relevant module. Inspect the declaration and each relevant call site. |
| How does an entry point reach a dependency? | Follow each call in source, verifying its target and any callback registration or configuration. Imports alone do not prove execution. |
| Which Markdown sections match a heading? | Anchor the heading in a literal search, for example `rg -n -A5 '^## Invariants' docs/`. Read the full section when it extends past the preview. |
| Which operations are defined for a specific API path? | Query that key with `jq`, for example `jq '.paths["/health"]' openapi/spec.json`. |
| When was a string added or removed? | Use `git log -S 'parse_record' -- path/`, `git log -G 'parse_[[:alnum:]_]+' -- src/` for matching diff lines, or `git log -p -- path/to/file` for file history. |
| What happened at runtime? | Search the log directly with `rg`, or use time filters with `journalctl` on Linux or `log show` on macOS. |

Preserve search errors and exit status so a failed query is distinguishable
from a miss. Cite file and line for verified call sites and flag any
unresolved dispatch, stale index, or truncated result.

