# Worklog protocol quick reference

Read this file only when the selected mode requires task creation or direct task-file editing. The mode file remains authoritative for its execution order; `_worklog/AGENTS.md` remains authoritative for protocol edge cases.

## Slugs

- Grammar: `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$`. Linear ID known → `eng-<N>-<desc>`. Else bare `<desc>`. No `wip-`.
- Rename: `worklog checkpoint <new> --rename=<old>`. Cross-task rewrites: `worklog refactor <new> --rename=<old>`.

## Status FSM

- Linear: `draft → ready → in-progress → in-review → shipping → archived`.
- Side: `blocked` — `next_action` MUST start with `Waiting on`.
- Flip via `worklog checkpoint <slug> --status=X`. Never edit frontmatter `status:` alongside a separate `Worklog-Status:` trailer.
- `--status=archived` is rejected by checkpoint — use `worklog archive <slug> --reason=<shipped|declined|superseded|abandoned|merged|obsolete>`.

## Editing rules

- Edit only `$WORKLOG_REPO/people/$LDAP/`. Other namespaces read-only.
- Task states are `active/` and `archive/`. Three sibling directories hold
  content rather than tasks and are not linted as such: `transcripts/`,
  **`artifacts/`** (monitor templates, scripts, findings logs and anything else
  a task body links to, e.g. `artifacts/splus-18198-m1-monitor.json`), and
  **`guards/`** (per-namespace `PreToolUse` guard modules; see `## Guards
  (injected)`). Put a file in `artifacts/` when it is referenced by a task but
  is not itself a task.
- Never `git rebase` / `git pull --rebase` / force-push during normal sync. Maintenance ops (`worklog log-compact`, `worklog cache-purge`) are the carve-out — see AGENTS.md.
- Prior-art grep before infra surfaces: `worklog related-search <keyword>`.
- When you add or change a rules section, re-read `## Context` and
  `next_action`. A summary written early accretes contradictions as the task
  grows, and the summary is what a fresh session reads first. Observed
  2026-08-28: a watch task carried a bolded **"Never approves/merges"** in
  Context while its Scope section held the current, looser rules. Absolute
  claims in a summary — never, always, only — are the ones that go stale, so
  prefer pointing at the rules section over restating it.
- `worklog verify-refs [<slug>]` flags unchecked `## Next` items citing
  an MR or ticket that has already merged or closed — the state a resume pack
  otherwise reproduces as live work. Opt-in and network-bound **by design**: it
  is not in the resume path, because `context.sh --for=resume` must work with a
  dead token and no network, which is exactly when a session is recovering. With
  no token every ref reports `unchecked` and the exit stays 0; an unverifiable
  ref is not a passing ref. Exit 3 means stale refs were found — capture the
  output before parsing it.
- When a document *must* restate rules to stand alone — a handover, and anything
  `spawn` or `export` emits, all of which are self-contained by design — say
  which copy wins. Two copies of a rule diverge the moment either changes, and a
  reader with no way to tell which is authoritative will follow the one in front
  of them. Name the source section and mark the copy a dated snapshot.

## Search ladder

`search.sh` is **line-level rg**, not NL Q&A. Climb only as far as needed:

1. **Planted phrase** — maps use `Lookup alias for **…**`; try the human phrase first (`"mini-apps integration"`, `"worklog manager"`).
2. **Keyword / slug fragment** — tokens in filename or body (`integration-map`, `worklog-manager`).
3. **`--project=<slug>`** — list cluster members when the project slug is known.
4. **`--list` / `--json`** — narrow, then `worklog context <slug>`.
5. Dual-LDAP sweeps: **omit `--ldap`** (and don't pin `WORKLOG_LDAP` for that call) so all `people/*` show; pin LDAP only for writes/checkpoints.

## Integration maps

For `kind: runbook`, slug `*-integration-map`:

- **Mandatory** when a project has **≥3** distinct repos and cross-repo lookup is load-bearing.
- **Advisory** when **≥2** repos and NL search (step 1) fails dogfood.
- **Exempt:** single-repo projects.
- Every map's `## Context` MUST start with `Lookup alias for **<phrase>**`.
- No Cursor canvases / `file://` in `external_refs` (lint errors) — in-repo runbooks only.
- Deferred (do not create yet): capability-manifest map; sandwich map (oss LDAP).

## Tooling shortlist

- Save: `worklog checkpoint <slug>` (single) · `worklog checkpoint-batch < json` (atomic multi).
- Archive: `worklog archive <slug> --reason=<…>`.
- Safety: `worklog autosave` (slugless snapshot). Hooks wired by `worklog install-hooks --write`.
- Standup: `worklog status [--since=… --project=… --slug=…]`.
- Per-task pack: `worklog context <slug> [--for=resume|review|compact] [--tracker=none|claude|codex|cursor|all]`. Select a tracker only for resume Markdown. Compact JSON uses `worklog-context/v1`, omits the full body and PR queries, and includes a recovery path and omitted-item count.
- PR reconciliation: `worklog reconcile-pr <slug>` compares authoritative `Worklog-PR:` trailers with live GitHub state and emits read-only JSON; repository resolution uses `pr_repos`, exact GitHub PR URLs in the task body, known repos, or local clone remotes. Keep it read-only and limited to explicit task links; do not infer stale work from direct-to-main changes or missing PR linkage.
- Slug lookup: `worklog slug <fragment>`.
- Search: `worklog search <pattern> [--active|--archive] [--kind= --status= --project= --linear= --pr= --repo= --ldap=]`; `--list` (slugs only), `--json`, `--semantic [--top=N]`.
- Multi-task project: `worklog project new|add-child|next|claim|release|reap|verify|list <slug>`.
- Lint: `worklog lint [--cross-task]`. Boundary guard for split clones: `worklog boundary-lint`. Composite audit: `worklog audit [--section=boundary]`.
- SQL: `worklog sql new|run|list|show <slug> <name>`.
- New data repo: `worklog init-new-data-repo <path> [<ldap>]`.

## Task format

- `kind` ∈ {bug, bugfix, cleanup, debug, design, impl, infra, investigation, ops, perf, plan, postmortem, program, project, proposal, review, runbook, spike, tooling}.
- Notion page IDs → `notion: <id>` (no dashes), NOT `external_refs:`. `init --full` matches against `notion:`.
- Cite cross-task refs in `related[]`, not just prose.
- Bare body slugs auto-wrap to `[[<slug>]]` via `"$WORKLOG_BIN/auto-slug-link.py"`. Frontmatter slugs stay bare.
- Round-trip safe: `grep -l '<slug>' people/` matches both forms.

## Commits and hooks

- `Worklog-Slug:` trailer MUST resolve to an existing task file.
- `Worklog-Status:` trailer MUST match frontmatter `status:` for that slug.
- Both are enforced by `"$WORKLOG_BIN/git-hooks/commit-msg"`. Hand-rolling status flips via trailer alone is rejected.
- Pre-commit checks staged task files, scrubber regressions, and ruff/shellcheck errors. It runs the package helper `pre-commit-scan.sh` on staged additions. Secret findings are advisory by default and block the commit with `WORKLOG_STRICT_SCAN=1`.
- Commit-msg blocks typo `Worklog-Slug:` and trailer-vs-frontmatter drift.
- Post-commit advisory (TTL 1h): cross-task lint warnings, retro prompt on archive.
- Bypass pre-commit/commit-msg hooks (one-shot, last-resort): `WORKLOG_NO_HOOK=1 git commit …`. The identity gate (`pre-commit-identity`) runs first and has its own bypass: `WORKLOG_NO_IDENTITY_HOOK=1`.

## Guards (injected)

- The skill ships the dispatcher, not the rules. Put guard modules in `people/$LDAP/guards/*.py`; `worklog install-hooks --write` then adds one PreToolUse hook that runs them, with the path baked in as `WORKLOG_GUARDS_PATH`. No directory, no hook.
- A module defines `check(event) -> str | None` (deny reason or None) and optionally `TOOLS = ("Bash",)`. `_*.py` and `test_*.py` are skipped, so helpers and tests sit beside the guard.
- First deny wins. A guard that fails to load or raises denies with its error: a broken guard never reads as a pass.
- Guards are code run on every matching tool call: load only your own namespace's directory.

## Sessions

- Multi-session collision warning on `checkpoint.sh` if another session touched the same slug <5min ago. Advisory; never blocks.
- Resume kernels live at `.cache/compact-kernels.{md,json}`. Start with the
  preamble's bounded top-15 roster; it uses fresh `.json` data or a read-only
  raw Markdown fallback when the derived cache is unavailable. Read the `.md`
  (~95KB) only on demand for full detail.
