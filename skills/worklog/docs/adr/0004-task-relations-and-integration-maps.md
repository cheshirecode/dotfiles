# 0004: Task relations and integration maps

Status: Accepted
Date: 2026-12-30

## Context

Multi-task initiatives and cross-repo features need structured navigation between related tasks without turning Markdown files into a fragile bidirectional graph that drifts on every edit. At the same time, line-level `rg` search (`search.sh`) misses cross-repo clusters when human search phrases ("mini-apps integration", "worklog manager") do not literally appear in task filenames.

## Decision

1. **Single-direction bare-slug task relations.** Four typed frontmatter keys encode task links:
   - `parent_slug: <slug>` — child → umbrella/program pointer. Reverse lookup is computed on demand via `skills/worklog/bin/children.sh <slug>`; parents **never** store a `children:` list.
   - `related: [{slug, note}]` — peer links. `note` is required and explains *why* the tasks relate.
   - `supersedes: <slug>` — on a successor replacing an abandoned approach; archiving the old task records `superseded_by: <new-slug>`.
   - `reopens: <slug>` — on a new task addressing a post-archive regression or follow-on.
   All relation fields must use bare slugs (no path, no `.md`, no `[[...]]`), resolve to an existing file in `active/` or `archive/`, and never duplicate links bidirectionally.
2. **Project slug resolution order.** Before creating a task, enumerate existing values via `related-search.sh --projects` (or MCP `memory_related(projects=true)`) to prevent near-duplicate sprawl: (1) Linear `project.url` slug verbatim if `linear:` is set; (2) majority `ENG-\d+` project if >50% agree; (3) deduce 1–3 token kebab slug with human confirmation; (4) `project: none` when explicitly projectless.
3. **Cross-repo integration maps (`kind: runbook`, slug `*-integration-map`).**
   - **Mandatory** when active tasks under a project cite **≥3** distinct `repos:`.
   - **Advisory** when **≥2** repos and step 1 of the search ladder fails dogfood.
   - **Exempt:** single-repo projects.
   - First line of `## Context` **must** start with `Lookup alias for **<human phrase>**` so natural-phrase searches land on the map directly.
   - Link from the project hub via `related[]` / `[[slug]]`.
4. **Structured search ladder (`references/protocol.md`).** Climb only as far as needed: (1) planted phrase (`Lookup alias for **...**`) → (2) keyword/slug fragment → (3) `--project=<slug>` → (4) `--list`/`--json` then `context.sh <slug>`. Dual-namespace sweeps omit `--ldap` and leave `WORKLOG_LDAP` unpinned.

## Edge Cases & Failure Modes

- **Undeclared body slug mentions:** Prose citing another known slug without a relation key causes silent link rot. `_lint.py --cross-task` flags undeclared body mentions as warnings, `post-commit` suggests `lint.sh --fix-related` to auto-stub `related[]` entries with `(auto-added; refine note)`, and those stubs must be refined before archiving.
- **Forbidden `external_refs` targets:** Cursor canvases and `file://` URIs in `external_refs` are rejected as lint errors by `_lint.py` because they are machine-local and non-portable; integration maps must live as in-repo runbooks.
- **Notion ID placement:** Notion page IDs belong in `notion: <id>` (dashes stripped), not `external_refs:`, because `init-scan.sh` / `_init_scan.py` matches against `notion:`.
- **Dangling relation targets:** `_lint.py` validates every `parent_slug`, `related[].slug`, `supersedes`, `superseded_by`, and `reopens` against the full `active/` + `archive/` slug set; archiving a target keeps relations valid, while deleting or typo-ing a slug fails lint.

## Alternatives and consequences

- **Bidirectional `children:` + `parent_slug:` links:** Rejected — double-entry updates break on concurrent edits and renames.
- **Semantic-only search for cross-repo discovery:** Rejected — requires an optional embedding index; planted `Lookup alias for **...**` phrases work with zero-dependency `rg`.
- **Consequence:** Graph integrity is checked mechanically by `_lint.py` and `children.sh` while keeping task edits single-file.

## Evidence / History

- `skills/worklog/references/protocol.md` (§ Search ladder, § Integration maps, § Task format).
- `skills/worklog/bin/_lint.py`, `skills/worklog/bin/children.sh`, `skills/worklog/bin/related-search.sh`.
- Tests: `skills/worklog/tests/lint/`, `skills/worklog/tests/related/`.
