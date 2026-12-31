# 0001: Slug join key and git trailer authority

Status: Accepted
Date: 2026-12-30

## Context

Worklog spans multiple independent surfaces: Markdown task files in `_worklog`, git commit history, source-repo PR descriptions, and branch names. Maintaining a separate bridge database or secondary join table creates sync drift and breaks plain-CLI/agent inspection. Meanwhile, commits also mutate task status and PR links: when frontmatter and commit trailers disagree, or when history rewrites (`log-compact.sh`) change SHAs, naive SHA pointers and dual ledgers silently diverge.

## Decision

```mermaid
erDiagram
  SLUG ||--|| TASK_FILE : "people/*/{active,archive}/<slug>.md"
  SLUG ||--o{ GIT_COMMIT : "Worklog-Slug + Worklog-PR (authoritative)"
  SLUG ||--o{ PR_BODY : "Worklog-Slug: <slug>"
  SLUG ||--o{ GIT_BRANCH : "<prefix>/<slug>"
  TASK_FILE ||--o| COMMIT_MSG_HOOK : "status == Worklog-Status"
```

1. **Slug as universal join key (grep is the index).** Every task carries a globally unique slug across `people/*/` matching `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$` (lowercase kebab, 1–4 tokens, ≤30 chars; optional `eng-<N>-` prefix when Linear ID is known; no `wip-`). Literal grep joins all surfaces without a bridge DB.
2. **Git trailer authority over frontmatter cache.** `Worklog-PR:` trailers in git log win over frontmatter `pr:` (`_reconcile_pr.py`, `_status.py`, `_context.py`). Resume and review context use PR trailers whose `Worklog-Slug:` includes the exact task slug. When no applicable PR trailer exists, they can use the cached frontmatter PR numbers. Checkpoint and archive emit task PR trailers. Batch checkpoint emits slug and status trailers and updates each task's PR cache.
3. **No SHA navigation.** History rewrites ([ADR-0013](0013-history-rewrite-and-recovery-safety.md)) change SHAs; cite `<slug> + commit subject prefix` (≤80 chars; meta commits use `protocol:`, `bin:`, `docs:`).
4. **Commit-time enforcement (`git-hooks/commit-msg`).** Blocks invalid `Worklog-Status:` values, unresolved `Worklog-Slug:` trailers (suggesting close matches via `slug.sh`), and paired `Worklog-Status:` vs frontmatter `status:` mismatches.
5. **Rename trail.** Active renames (`status != archived`) use `checkpoint.sh <new> --rename=<old>`, emitting `Worklog-Previous-Slug: <old>`.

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
