# 0001: Slug join key and git trailer authority

Status: Accepted
Date: 2026-12-30

## Context

Worklog spans multiple independent surfaces: Markdown task files in `_worklog`, git commit history, source-repo PR descriptions, and branch names. Maintaining a separate bridge database or secondary join table creates sync drift and breaks plain-CLI/agent inspection. Meanwhile, commits also mutate task status and PR links: when frontmatter and commit trailers disagree, or when history rewrites (`log-compact.sh`) change SHAs, naive SHA pointers and dual ledgers silently diverge.

## Decision

1. **Slug as universal join key (grep is the index).** Every task is identified by a globally unique slug across `people/*/` matching `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$` (lowercase kebab, 1–4 tokens, ≤30 chars; optional `eng-<N>-` prefix when a Linear ID is known at creation; no `wip-` placeholder). Literal string search joins all five surfaces:
   - Task file: `people/*/{active,archive}/<slug>.md`
   - Commit subject: `<slug>: <event>` (≤80 chars; meta commits use `protocol:`, `bin:`, `docs:`)
   - Commit trailer: `Worklog-Slug: <slug>`
   - Source-repo PR body: `Worklog-Slug: <slug>`
   - Source-repo branch: `<prefix>/<slug>`
2. **Git trailer authority over frontmatter cache.** `Worklog-PR:` trailers in git log are authoritative for task↔PR linkage; frontmatter `pr:` is a convenience cache for human skimming (`skills/worklog/bin/_reconcile_pr.py`, `_status.py`, `_context.py`). Commits emit structured trailers (`Worklog-Slug:`, `Worklog-Status:`, `Worklog-Kind:`, `Worklog-Linear:`, `Worklog-Project:`, `Worklog-PR:`, `Worklog-Previous-Slug:`) via `checkpoint.sh`, `checkpoint-batch.sh`, and `archive.sh`.
3. **No SHA navigation.** Because maintenance operations (`log-compact.sh`, `cache-purge.sh`) rewrite commit IDs, historical references cite `<slug>` plus commit subject prefix, never raw SHAs.
4. **Commit-time enforcement (`skills/worklog/bin/git-hooks/commit-msg`).** Every commit carrying `Worklog-Slug:` / `Worklog-Status:` trailers is gated before landing:
   - `Worklog-Status:` must be in the documented FSM (`draft|in-progress|in-review|blocked|shipping|archived`).
   - Every `Worklog-Slug:` must resolve to an existing file under `people/*/{active,archive}/<slug>.md` (suggesting close matches via `slug.sh` on typo).
   - Paired `Worklog-Slug:` and `Worklog-Status:` trailers must match frontmatter `status:` in the resolved task file.
5. **Rename trail.** Renaming an active task (`status != archived`) goes through `checkpoint.sh <new> --rename=<old>`, emitting `Worklog-Previous-Slug: <old>` so history stays traceable.

## Edge Cases & Failure Modes

- **Parallel-ledger status drift:** Hand-writing `Worklog-Status: in-review` in a commit message without updating frontmatter `status:` previously stranded 7 tasks in one batch. `git-hooks/commit-msg` now rejects mismatches before commit.
- **Unpaired batch trailer counts:** When a commit has `Worklog-Slug:` without `Worklog-Status:` (e.g., create or evidence-only checkpoints) or mismatched counts in a batch commit, `commit-msg` skips pairwise frontmatter comparison while still validating every `Worklog-Status:` value against the FSM (Check 0 runs unconditionally).
- **`pipefail` on missing `active/` match:** In `commit-msg`, resolving a slug across `active` then `archive` uses `compgen -G ... || true` instead of `ls` so `set -o pipefail` does not abort the loop before checking `archive/`.
- **Global slug collisions:** Because slugs are unique across all `people/*/`, duplicate filenames under two namespaces are flagged by `_lint.py` and rejected by `_reconcile_pr.py` (`multiple task files resolve`).
- **One-shot hook bypass:** Emergency commits may set `WORKLOG_NO_HOOK=1`; this bypass is explicit and never the default.

## Alternatives and consequences

- **SQLite or JSON bridge table:** Rejected — unreadable diffs, merge conflicts across machines, and drift from git log.
- **Frontmatter as sole authority for PR/status history:** Rejected — frontmatter is a point-in-time snapshot and loses historical transition/PR-link timing.
- **Consequence:** Every lookup works with standard `git log` and `rg`/`grep`; `commit-msg` enforces invariants locally before commits push.

## Evidence / History

- `skills/worklog/references/protocol.md` (§ Slugs, § Commits and hooks).
- `skills/worklog/bin/git-hooks/commit-msg`, `skills/worklog/bin/slug.sh`, `skills/worklog/bin/checkpoint.sh`.
- Tests: `skills/worklog/tests/hooks/`, `skills/worklog/tests/status/`, `skills/worklog/tests/checkpoint/`.
