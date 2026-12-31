# Worklog command reference

Run the installed `worklog` command in the selected vault environment.
Use `worklog <command> --help` for flags. Rows naming `packages/worklog/bin/`
are maintainer helpers in the dotfiles checkout. Run those by their full path
with `WORKLOG_REPO` set to the selected vault.

[Commands](#when-to-use-which) · [Maintainer helpers](#maintainer-and-internal-helpers) · [Effects](#what-each-script-writes)

## When to use which

| Want to…                                         | Use                                                                 |
| ------------------------------------------------ | ------------------------------------------------------------------- |
| Bootstrap a machine / clone a worklog vault      | `worklog bootstrap probe\|apply --repo <path> [--remote <url> --ns <ldap> ...]` |
| Scaffold a fresh worklog data repo from templates | `worklog init-new-data-repo <path> [<ldap>]`                        |
| Run the session preamble (env + pull + roster)   | `worklog preamble [--light\|--minimal\|--full]`                     |
| Update one task (status / next / PR / rename)    | `worklog checkpoint <slug> [--status=X --next="..." --pr=N --include=PATH]` |
| Atomic multi-task checkpoint (one push for N flips) | `worklog checkpoint-batch < json` (reads `[{slug,status?,next?,...}]` from stdin) |
| Archive a shipped/superseded task                | `worklog archive <slug> [--pr=N --reason="..."]`                     |
| Closest-match slug lookup (typo / fuzzy)         | `worklog slug [--all] <fragment>` (exact → substring → Levenshtein)  |
| Multi-task projects with per-task mutex          | `worklog project new\|add-child\|next\|claim\|release\|reap\|verify\|list` |
| Search task corpus (rg-first + frontmatter filters) | `worklog search <pattern> [--active --archive --kind= --status= --project= --linear= --pr= --repo= --ldap=] [--list] [--json]` |
| Pre-write prior-art probe / list project slugs   | `worklog related-search <keyword>... \| --projects`                 |
| Semantic search over corpus (cosine over embeddings) | `worklog search <query> --semantic [--top=10] [filters...]` (build embeddings first with `worklog embed`) |
| Build / refresh the embeddings cache              | `worklog embed [--refresh] [--all]` (writes `.cache/index.embeddings.jsonl`; fastembed + BAAI/bge-small-en-v1.5, local-only) |
| Snapshot the current Claude session into a task's transcript | `worklog transcript-dump <slug>` (writes `people/<ldap>/transcripts/<slug>.md`; watermarked append; auto-fires from `worklog archive` and from `worklog checkpoint --status=in-review\|shipping`; bypass via `WORKLOG_NO_TRANSCRIPT=1`) |
| Safety snapshot of uncommitted worklog edits     | `worklog autosave` (default: `people/$LDAP/`; `WORKLOG_AUTOSAVE_WIDE=1` for full tree) |
| Push debounced autosave commits                  | `worklog autosave-flush` (SessionEnd hook; also after checkpoint/archive) |
| Standup-shaped summary across tasks              | `worklog status [--since=... --project=... --author=...]`            |
| Single-task chronological history                | `worklog status --slug=<slug>`                                       |
| Context pack for one task (resume / review)      | `worklog context <slug> [--for=resume\|review\|compact]`             |
| Exact Linear / Notion / PR scan seeds for init   | `worklog init-scan [--ldap=<ldap> --format=json]`                    |
| List or check PR/MR state across local clones    | `worklog forge-prs list\|state [...]`                                |
| Flag open `## Next` items citing closed PRs/tickets | `worklog verify-refs [<slug>]`                                    |
| Reconcile `Worklog-PR:` trailers vs live GitHub state | `worklog reconcile-pr <slug>`                                   |
| Export sanitized setup prompt (repo + skills + config) | `worklog export-setup [--dry-run]`                             |
| Build resume kernel cache (`.cache/compact-kernels.*`) | `worklog compact-kernels`                                      |
| Print bounded top-N active task roster           | `worklog kernels-roster`                                             |
| Per-slug SQL query library (`bq`)                | `worklog sql list\|show\|run\|new <slug> <name>`                     |
| Validate every task file's frontmatter           | `worklog lint [--format=json]` (lint the whole tree in one call) |
| Guard split clones from foreign-domain content   | `worklog boundary-lint [--format=json]`                              |
| Rebuild the derived cross-reference index        | `worklog index` (writes `.cache/index.jsonl`)                        |
| Find active tasks gone stale                     | `worklog stale [--days=14] [--ldap=X] [--status=X]`                  |
| Composite health report (stale + blocked + drift) | `worklog audit [--ldap=X] [--section=stale\|blocked\|in-review\|drift\|boundary\|surface]` |
| Cross-task slug rename (also rewrites references) | `worklog refactor <new-slug> --rename=<old-slug> [--apply]`          |
| Wire Claude Code (`PreCompact`, `SessionEnd`, `PreToolUse`) + Git hooks | `worklog install-hooks [--write] [--uninstall] [--data-root=<path>] [--git-hooks-only]` |
| Burst-folded read-only view of `git log`         | `worklog log-digest [--slug=X --since=DATE --format=md\|json --obsidian-links]` |
| Compact same-slug checkpoint bursts in `git log` | `worklog log-compact [--slug=X --since=DATE --apply]` (single-committer only; rewrites history; tags `pre-compact-<ts>` for safety) |
| Remove `.cache/`-prefixed paths from history (one-shot) | `worklog cache-purge [--apply]` (single-committer only; rewrites history; tags `pre-cache-purge-<ts>`. Run once if rebases trip on historical autosaves of `.cache/index.jsonl`.) |

### Maintainer and internal helpers

These 12 top-level scripts under `packages/worklog/bin/` are **not** dispatched
by the `worklog` Go CLI; invoke them directly by path (with `WORKLOG_REPO` set)
or let hooks/other helpers invoke them:

| Want to…                                         | Helper (`packages/worklog/bin/…`)                                   |
| ------------------------------------------------ | ------------------------------------------------------------------- |
| Find children / cross-refs of a task             | `packages/worklog/bin/children.sh <slug> [--include-refs]`          |
| Find tasks referencing a PR number               | `packages/worklog/bin/pr.sh <N>`                                    |
| Check Codex command-menu drift                   | `packages/worklog/bin/codex-surface-check.sh`                       |
| Print "history was force-pushed; sync your clone" prompt | `packages/worklog/bin/post-rewrite-prompt.sh [<safety-tag>] [--reason="..."]` (read-only; defaults to most recent `pre-*` tag on origin) |
| Scan staged additions for secret tokens          | `packages/worklog/bin/pre-commit-scan.sh` (invoked by `pre-commit`) |
| Commit named paths and push, refusing a rejected commit | `packages/worklog/bin/safe-commit-push.sh <repo> <msgfile> <path>...` (merges upstream, never rebases; confirms remote holds commit) |
| Guard task-scoped writes from foreign dirty task files | `packages/worklog/bin/task-guard.sh --slug=<slug> [--format=json]` |
| Run end-to-end fixture suite on a disposable vault | `packages/worklog/bin/e2e.sh`                                     |
| Run `e2e.sh` inside Debian + Alpine containers   | `packages/worklog/bin/e2e-docker.sh [--serial] [debian\|alpine]`    |
| Wrap bare body slug mentions as `[[<slug>]]`     | `packages/worklog/bin/auto-slug-link.py [--apply] [--file=PATH\|--slug=SLUG]` |
| Sync OKF compatibility fields (`worklog_id`, `timestamp`, `type`) | `packages/worklog/bin/okf.py sync-task <file> --repo <root> --date <YYYY-MM-DD>` (called by `checkpoint` / `archive`) |
| Dispatch per-namespace Claude `PreToolUse` guards | `packages/worklog/bin/guard-dispatch.py` (wired via `WORKLOG_GUARDS_PATH` by `worklog install-hooks`) |

## What each script writes

- `checkpoint.sh` — bumps `last_updated`, optionally updates `status`/`next_action`/`pr:`, commits + pushes. Auto-emits `Worklog-Status|Kind|Linear|PR|Project|Previous-Slug` trailers on transitions. `--include=<path>` (repeatable) stages sibling files (README, AGENTS.md, code) alongside the task file so a slug's task-file change and its repo edits land in one commit.
- `archive.sh` — moves the task file `active/` → `archive/`, sets `status: archived`, clears `next_action`, prepends `Archived YYYY-MM-DD: <reason>.` to `## Context`, commits + pushes. **Orphan-check:** refuses to archive if any active task still points at this slug via `parent_slug` / `supersedes` / `reopens` (directional, structural relations). `related[]` is a peer link and resolves fine to an archived target per AGENTS.md § Task relations, so it does **not** block archive. Reparent the children first, or set `WORKLOG_ARCHIVE_FORCE=1` to proceed anyway.
- `autosave.sh` — snapshot commit of anything dirty under your namespace; no-op if tree is clean.
- `status.sh` — **read-only**, emits markdown (standup-shape by default) or json. The default view groups by lifecycle bucket — shipped · in-review · in-flight · blocked — with shipped collapsed to a single slug/PR line and `next_action:` capped at the first sentence. `--format=grouped` switches to the legacy per-project × per-status view when an archive-heavy audit is the point. `--format=json` is machine-readable.
- `context.sh` — **read-only**, emits a per-slug pack with frontmatter + recent commits + live PR states (queries GitHub for each PR in `pr:`).
- `reconcile-pr.sh` — **read-only**, resolves PR linkage from authoritative `Worklog-PR:` trailers, fetches current GitHub state, and emits JSON with expected state, observed state/time/source, and mismatches. Repository resolution prefers `pr_repos`, then exact GitHub PR URLs already present in the task body, `WORKLOG_KNOWN_REPOS`, and matching local clone remotes under `PROJECTS_DIR`; it never edits or checkpoints the task.
- `init-scan.sh` — **read-only**, emits exact Linear issue identifiers, Notion targets, and PR numbers from active task files so `/worklog init --full` can prefer direct fetches over fuzzy semantic scans. Cold-start safe: returns zero tasks when `people/<ldap>/active/` does not exist yet.
- `lint.sh` — **read-only**, validates every task file: strict-YAML frontmatter (warn on block-scalar drift), kind ∈ documented set, status ∈ FSM, project grammar, last_updated format, relation resolution, related[] notes, archive/status consistency. Exit 1 on errors. `--cross-task` adds opt-in FSM/stale-review/undeclared-ref drift checks (see `docs/protocol.md § Cross-task checks`). `checkpoint.sh` calls per-file mode softly on each save (stderr warnings only; bypass with `WORKLOG_NO_LINT=1`).
- `boundary-lint.sh` — **read-only**, scans task/project markdown for clone-boundary drift declared in `.worklog-boundary.json`. This is for split-source hygiene (for example: OSS tracker terms appearing in a work tracker, or work task vocabulary appearing in an OSS tracker), not schema correctness. Profile shape: `schema`, `label`, `include`/`exclude` globs, `deny: [{pattern,note}]`, optional `allow: [{path,pattern}]`, and `ignore_case` (default true). Use `allow` for narrow, intentional provenance exceptions such as an OSS port task citing the work source it extracted from; do not delete useful provenance just to make the guard pass. Exit 1 on matches. `worklog audit --section=boundary` runs it automatically when a profile exists.
- `task-guard.sh` — **read-only**, classifies dirty task files against claimed slug(s). `--slug=<slug>` may repeat; `--include=<path>` explicitly allows an additional dirty task path; `--format=json` emits `{claimed_slugs, dirty_task_paths, foreign_task_paths, dirty_tasks}`. Exits 2 when a dirty task file belongs to another slug, so Codex/skill write paths can treat it as a mutex held by another session and avoid broad autosave/staging.
- `git-hooks/pre-commit` — path-filtered blocking hook. Runs `pre-commit-identity` first (bypass: `WORKLOG_NO_IDENTITY_HOOK=1`), then per-file lint on staged task files and secret scanning. ~95% of commits skip via path-filter. Bypass non-identity checks with `WORKLOG_NO_HOOK=1`.
- `git-hooks/post-commit` — TTL'd cross-task advisory. Fires after every commit; runs `"$WORKLOG_BIN/lint.sh" --cross-task` at most hourly (mtime gate on `.cache/cross-task.stamp`); emits warning/error counts to stderr. Never blocks. Inspect details with `worklog lint --cross-task`.

Wire the vault hooks with `worklog install-hooks --write --git-hooks-only`. The installer records the absolute hook directory in the vault’s Git configuration (or symlinks into `.git/hooks/` when an outer `core.hooksPath` is already set).
- `index.sh` — writes `.cache/index.jsonl` — one JSON record per task with flattened frontmatter + `body_refs.{prs,linear,slugs}`. **Derivative, never committed** (see `.gitignore`). Regenerate any time; `children.sh`, `pr.sh`, `stale.sh` auto-refresh when stale (>5 min by default; override with `WORKLOG_INDEX_MAX_AGE`).
- `children.sh` — reverse-index lookup for `parent_slug`, `supersedes`, `reopens`, and (with `--include-refs`) `related[]` + body mentions. Replaces hand-rolled `grep parent_slug: …` recipes.
- `pr.sh` — find every task referencing a PR number in frontmatter `pr:` or body `#N`.
- `stale.sh` — active tasks whose `last_updated` is ≥ N days old. Sorted oldest first.
- `audit.sh` — **read-only** composite health report. Sections: stale (`worklog stale`), blocked ≥7d, in-review ≥14d, cross-task drift (`worklog lint --cross-task`), boundary drift (`worklog boundary-lint` when configured), and command-surface drift. Always exits 0 — report, not gate. Use `--section=<name>` to scope.
- `refactor.sh` — preview an active task rename and its references across active and archived tasks. The preview includes `parent_slug`, `related[].slug`, `supersedes`, `superseded_by`, `reopens`, and body mentions. With a clean tracked tree on `main` at `origin/main`, `--apply` commits the rename and reference edits together with `Worklog-Previous-Slug`. A commit refusal restores the affected paths and staging. A rejected push leaves the complete local commit. If the remote has not advanced, retry with `git push origin HEAD:refs/heads/main`. If it has advanced, reconcile the changes and check for new references before publishing.
- `pre-commit-scan.sh` — staged-additions scan for typed-prefix secret tokens (`ghp_`, `sk-`, `github_pat_`, `xox*`, `AIza`, `AKIA`, etc.). Mirrors the regex set in `packages/worklog/bin/export-setup.sh::scrub()`. Advisory by default; `WORKLOG_STRICT_SCAN=1` to block; `WORKLOG_NO_SCAN=1` to bypass. Wired into `packages/worklog/bin/git-hooks/pre-commit` so checkpoint, archive, and hand-commits all flow through it.
- `_lib.sh::verify_provenance` — first-commit-per-clone guard: compares `resolve_ldap` against `git config user.email`'s local part. Match → emit `.cache/provenance-verified` sentinel (steady-state cost is zero). Mismatch → exit 1 with the suggested `git config` fix. Bypass: `WORKLOG_SKIP_PROVENANCE=1`. Called by `worklog checkpoint` and `worklog archive`.
- `checkpoint-batch.sh` — atomic multi-task frontmatter update. Reads JSON array from stdin (`[{slug, status?, next?, pr?}, ...]`); rewrites every touched task's frontmatter; emits a single `worklog-batch: N tasks updated` commit with one Worklog-Slug: trailer per touched slug + Worklog-Status: per status flip. One push instead of N. Saves log noise when flipping many tasks at once (e.g. closing out a sprint or graduating in-review tasks). Sibling to `worklog checkpoint` (Unix one-script-one-job — see AGENTS.md § Helpers).
- `slug.sh` — closest-match slug lookup. `worklog slug <fragment>` returns the best match across `people/*/{active,archive}/`; `--all <fragment>` lists scored matches. Match policy: exact → substring → Levenshtein (capped at 50% fragment-length distance). Used by `packages/worklog/bin/git-hooks/commit-msg` to suggest fixes for typo'd `Worklog-Slug:` trailers; ready for any future tooling.
- `sql.sh` — per-slug SQL library. `list [<slug>]` enumerates committed queries; `show <slug> <name>` cats the SQL; `run <slug> <name> [--no-cache]` executes via `bq` against `<work-project>-prod` (or `<work-project>-staging` per `-- @env:`) and caches JSON response to `.cache/queries/<slug>/<name>.json`; `new <slug> <name>` scaffolds a header. Refuses to run queries containing literal email or long base64-shaped tokens (PII guard). Cache exists so design-doc reviewers read the same numbers the author saw. See AGENTS.md § Per-slug SQL libraries.
- `log-digest.sh` — burst-folded **read-only** projection of `git log`. Collapses ≥`--min-burst` (default 3) consecutive same-slug `<slug>: checkpoint` commits within `--burst-window` (default 4h) into a single digest entry showing the `next_action` trail. Status / create / archive commits split bursts. Filters: `--slug=<slug>`, `--since=<git-date>`, `--until=<git-date>`. Output: `--format=md` (default) or `--format=json`. `--obsidian-links` emits body slug refs as `[[slug]]` for vault use. Never rewrites history — that's `worklog log-compact`. Use git-date syntax (`7.days.ago`, `2026-04-01`); bare `Nd` / `Nh` shortcuts do NOT work.
- `auto-slug-link.py` — body-only Obsidian wikilink converter. Walks task files, replaces bare `<slug>` body mentions with `[[<slug>]]`. Frontmatter byte-identical (bare-slug there is load-bearing per AGENTS.md:175 — `_index.py`, `_lint.py`, `children.sh`, `archive.sh` parse bare slugs). Skips fenced code, inline code, and already-wrapped slugs. Idempotent. Dry-run by default; `--apply` to write; `--file=PATH` / `--slug=SLUG` to scope. Grep-as-index invariant holds because `<slug>` is a substring of `[[<slug>]]`.
- `install-hooks.sh` — idempotently wires Claude Code hooks into `~/.claude/settings.json` (`PreCompact` → `autosave.sh`; `SessionEnd` → `autosave.sh` + `autosave-flush.sh`; `PreToolUse` → `guard-dispatch.py` when `people/<ns>/guards/` exists) and wires Git hooks (`pre-commit`, `commit-msg`, `post-commit`, chaining `.git/hooks/` symlinks when an outer `core.hooksPath` is set, otherwise setting repo-local `core.hooksPath`). Dry-run by default; `--write` applies; `--uninstall` reverses; `--data-root=<path>` targets a specific vault clone; `--git-hooks-only` skips `~/.claude/settings.json`.
- `okf.py` — syncs OKF compatibility frontmatter fields (`worklog_id`, `timestamp`, `type`) on task files; invoked automatically by `worklog checkpoint` and `worklog archive`.
- `guard-dispatch.py` — Claude Code `PreToolUse` dispatcher for user-injected guard modules in `people/<ns>/guards/*.py` (configured via `WORKLOG_GUARDS_PATH` by `worklog install-hooks --write`).
- `e2e.sh` — image-agnostic end-to-end fixture: 18 steps that seed tasks, exercise checkpoint/lint/archive, round-trip export, run regression tests, and verify the git-hooks (pre-commit + post-commit) fire correctly. Asserts on exit code or substring; first failure dumps last 30 lines of context. Designed for `Dockerfile.{debian,alpine}`; can also run on a fresh clone outside docker once `USER` and a local bare origin are set.
- `e2e-docker.sh` — parallel build/run wrapper around `Dockerfile.debian` (glibc + GNU coreutils) and `Dockerfile.alpine` (musl + busybox + apk coreutils). Default: parallel both. `--serial` for debugging; `debian` or `alpine` to scope. Per-image logs at `/tmp/e2e-${label}.log`. Warm: ~6s. Layer-cached cold: ~3s. Fully cold (apt/apk fetch): 45–90s per image.

## Query tools — `rg` (ripgrep) vs. `grep`

For **ad-hoc interactive queries**, prefer `rg` (ripgrep):

```bash
rg --type md '^parent_slug: eng-1515' people/         # fast, gitignore-aware, smart case
rg --type md --json 'status: in-review' people/       # structured output
rg -l 'ENG-1515' people/                              # list matching files
```

Why: `rg` is meaningfully faster on large corpora, respects `.gitignore` (skips `.cache/`), has smart-case and `--type md` built in, and emits JSON output for piping into `jq`.

**`rg` is NOT a runtime dependency of `bin/*`.** Scripts under `bin/` use `python3`, `grep`, `awk`, `jq` only — this keeps the repo runnable on any machine with a POSIX shell + Python, including CI runners without extra installs. If you write a new `bin/*` script, do not reach for `rg`; use `grep` / `python3` / `jq` so the dependency surface stays minimal.

Install ripgrep locally for ad-hoc use: `brew install ripgrep` (macOS) or `apt install ripgrep` (Debian/Ubuntu).
