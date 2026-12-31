# 0012: PR bot and read-only GitHub reconciliation

Status: Accepted
Date: 2026-12-30

## Context

Task status in `_worklog` frequently drifts behind GitHub PR state: PRs open, receive `changes_requested`, or merge while the task file still reads `in-progress` or `in-review`. Automatically mutating task files on every heuristic guess risks corrupting direct-to-main work or mis-linking unrelated PRs, whereas leaving linkage purely manual lets stale `in-review` tasks accumulate unnoticed.

## Decision

```mermaid
flowchart LR
  PR["GitHub PR Event"] --> Res{"Slug: Worklog-Slug body -> branch tail"}
  Res -- "!= 1 active file" --> Noop["Silent no-op"]
  Res -- "exact 1 file" --> Ev{"Event"}
  Ev -- "opened / reopened / review_req" --> IR["status: in-review"]
  Ev -- "changes_requested" --> IP["status: in-progress + next_action"]
  Ev -- "closed + merged" --> SH["status: shipping (human archives)"]
  Ev -- "comment / approved / unmerged" --> Noop
  Rec["reconcile-pr.sh"] -. "read-only JSON (Worklog-PR vs gh)" .-> PR
```

1. **Event-driven PR bot (`worklog-bot`).** Resolves slug from PR body `Worklog-Slug: <slug>` first, else branch tail `<prefix>/<slug>`, acting only when `people/*/active/<slug>.md` matches **exactly one** file.
2. **Read-only PR reconciliation (`reconcile-pr.sh` / `_reconcile_pr.py`).** Compares authoritative `Worklog-PR:` git trailers against live GitHub PR state via `gh` and emits read-only JSON (`draft`/`in-progress`/`blocked`/`in-review` → `OPEN`; `shipping` → `MERGED`; `abandoned`/`declined` archives excluded from shipping expectation). Repo resolution order: `pr_repos:` → body GitHub PR URLs → known repos → local clone remotes.
3. **Explicit-link boundary.** Never infers stale work from direct-to-main commits or missing PR links; companion helpers `forge-prs.sh` and `pr.sh` support forge-aware discovery.

## Edge Cases & Failure Modes

- **Ambiguous or missing slug resolution:** `_reconcile_pr.py::read_task()` fails with exit `2` if zero or multiple task files match `people/*/{active,archive}/<slug>.md`; `worklog-bot` treats 0 or >1 active matches as a silent no-op so it never edits the wrong namespace.
- **Unmerged closed PRs:** Closing a PR without merging does **not** auto-archive or flip the task to `shipping`, because the author may reopen or open a replacement PR.
- **Abandoned/declined archives with closed-unmerged PRs:** `_reconcile_pr.py` tracks `NON_SHIPPING_ARCHIVE_REASONS = {"abandoned", "declined"}` so archived tasks whose PRs were closed without merging are not misreported as state drift.
- **Stale `in-review` without PR linkage:** `_lint.py --cross-task` flags tasks sitting in `in-review` >14 days with no `Worklog-PR:` trailer in git log, catching hand-flipped tasks that never linked a PR.
- **Context PR enrichment:** Resume and review use same-task `Worklog-PR:` trailers, with cached frontmatter links as a fallback when no applicable trailer exists. They attempt `gh pr view` for each link with one resolved repository, with a 10 s timeout per query. Missing, ambiguous, or unavailable enrichment leaves the local context usable. Compact remains offline.

## Alternatives and consequences

- **Auto-archive tasks on PR merge:** Rejected — merge is not deploy verification; `shipping` preserves the post-merge verification gate.
- **Auto-mutate task files inside `reconcile-pr.sh`:** Rejected — keeps reconciliation safe, inspectable, and side-effect-free.
- **Consequence:** Explicit `Worklog-Slug:` / `Worklog-PR:` linkage keeps GitHub and `_worklog` aligned without speculative heuristics.

## Evidence / History

- `skills/worklog/references/protocol.md` (§ Tooling shortlist), `_worklog/AGENTS.md` (§ PR conventions).
- `skills/worklog/bin/{reconcile-pr.sh,_reconcile_pr.py,forge-prs.sh,pr.sh,_context.py}`.
- Tests: `skills/worklog/tests/reconcile_pr/`, `skills/worklog/tests/init/test_forge_aware_drift.sh`.
