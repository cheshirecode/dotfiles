# 0004: Task relations and integration maps

Status: Accepted
Date: 2026-12-30

## Context

Multi-task initiatives and cross-repo features need structured navigation between related tasks without turning Markdown files into a fragile bidirectional graph that drifts on every edit. At the same time, line-level `rg` search (`search.sh`) misses cross-repo clusters when human search phrases ("mini-apps integration", "worklog manager") do not literally appear in task filenames.

## Decision

```mermaid
flowchart LR
  Child["Child task"] -- "parent_slug" --> Hub["Umbrella / Project"]
  Hub -. "children.sh (reverse)" .-> Child
  PeerA["Task A"] -- "related: {slug, note}" --> PeerB["Task B"]
  NewT["Successor"] -- "supersedes / reopens" --> OldT["Prior task"]
  OldT -- "superseded_by (on archive)" --> NewT
```

1. **Single-direction bare-slug relations.** All relation keys (`parent_slug`, `related[{slug, note}]`, `supersedes`/`superseded_by`, `reopens`) store bare slugs (no path, `.md`, or `[[...]]`), must resolve in `active/` or `archive/`, and never duplicate links bidirectionally (`children.sh` computes the reverse parent index).
2. **Project slug resolution.** Run `related-search.sh --projects` first to reuse existing slugs; then: (1) Linear `project.url` slug if `linear:` is set → (2) >50% majority `ENG-\d+` project → (3) deduced 1–3 token kebab slug with confirmation → (4) `project: none`.
3. **Cross-repo integration maps (`kind: runbook`, `*-integration-map`).** Mandatory at **≥3** distinct `repos:`, advisory at **≥2** repos when step 1 search misses, exempt for single-repo projects. `## Context` must open with `Lookup alias for **<human phrase>**` and link from the project hub via `related[]` / `[[slug]]`.
4. **4-step search ladder.** (1) planted phrase → (2) keyword/slug → (3) `--project=<slug>` → (4) `--list`/`--json` + `context.sh <slug>`. Dual-namespace sweeps omit `--ldap`.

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
