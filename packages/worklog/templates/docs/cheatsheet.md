# Cheatsheet — imperative-only

Derived view of `AGENTS.md`. Imperatives only; no rationale. Consult `AGENTS.md` for the *why* and the long-tail; consult this for fast reference.

## Slugs

- `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$`. No `wip-`. Linear ID known → `eng-<N>-<desc>`. Else bare `<desc>`.
- Rename: `worklog checkpoint <new> --rename=<old>`. Cross-task references: `worklog refactor <new> --rename=<old>`.

## Status FSM

- Linear: `draft → ready → in-progress → in-review → shipping → archived`.
- Side: `blocked` — `next_action` MUST start with `Waiting on`.
- Flip status with `worklog checkpoint <slug> --status=X`. Never edit frontmatter `status:` by hand alongside a separate `Worklog-Status:` trailer.
- `--status=archived` is rejected by checkpoint — use `worklog archive`.

## Editing rules

- Edit only `people/<ldap>/`. Other namespaces are read-only.
- Never `git rebase`, `git pull --rebase`, or force-push during normal sync.
- Maintenance ops (`worklog log-compact`, `worklog cache-purge`) rewrite history deliberately and emit a recovery prompt via the dotfiles checkout's `packages/worklog/bin/post-rewrite-prompt.sh`. They are the carve-out.
- Prior-art grep before editing infrastructure surfaces (gsutil, nginx, terraform): `worklog related-search <surface-keyword>`.

## Tooling

Use the [command reference](helpers.md) for task commands, flags and
maintainer helpers. Use `/worklog plan <task>` in the agent for a plan.
`packages/worklog/bin/_stacking_strategy_parser.py` is **prompt-invoked** (zero
code callers; used from `modes/project.md` and tested in `tests/project/test_phase3.sh` —
do not rename or delete while `project.sh` is frozen per ADR-0010).

## Frontmatter reference

- Valid `kind` values: `bug` `bugfix` `cleanup` `debug` `design` `impl` `infra` `investigation` `ops` `perf` `plan` `postmortem` `program` `project` `proposal` `review` `runbook` `spike` `tooling`
- Notion page IDs belong in `notion: <id>` (no dashes) — not in `external_refs:`. The `notion:` field is what `init --full` matches against.

## Body conventions

- Cite cross-task references in `related[]` not just body prose.
- Bare body slug references auto-wrap to `[[<slug>]]` via `packages/worklog/bin/auto-slug-link.py` (Obsidian backlinks). Frontmatter slugs stay bare (load-bearing per AGENTS.md § Slug as join key).
- Round-trip safe: `grep -l '<slug>' people/` matches both forms.

## Commits

- Trailer `Worklog-Slug:` MUST resolve to an existing task file. Trailer `Worklog-Status:` MUST match frontmatter `status:` for that slug. Both enforced by `packages/worklog/bin/git-hooks/commit-msg`.
- Hand-rolling `git commit -m "...Worklog-Status: in-review"` without flipping frontmatter via `--status=` is rejected.

## Hooks

- Pre-commit blocks: lint errors on staged task files, scrubber/round-trip regressions, ruff/shellcheck errors, secret leaks via `packages/worklog/bin/pre-commit-scan.sh`.
- Commit-msg blocks: typo `Worklog-Slug:`, trailer-vs-frontmatter status drift.
- Post-commit advisory (TTL 1h): cross-task lint warnings, retro prompt on archive.
- Bypass pre-commit/commit-msg hooks: `WORKLOG_NO_HOOK=1 git commit ...` (one-shot, last-resort). The identity gate (`pre-commit-identity`) runs first and has its own bypass: `WORKLOG_NO_IDENTITY_HOOK=1`.

## Sessions

- Multi-session collision warning fires on `worklog checkpoint` when another session touched the same slug <5min ago. Advisory; never blocks.
- Resume kernels: `.cache/compact-kernels.{md,json}`. Run `worklog preamble --light`
  first; it emits a bounded roster from fresh `.json` data or a read-only raw
  fallback. Read `.md` only for full detail, then dedupe `TaskList` against
  existing subjects before `TaskCreate`.
