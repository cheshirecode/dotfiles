# 0012: PR bot and read-only GitHub reconciliation

Status: Accepted
Date: 2026-12-30

## Context

Task status in `_worklog` frequently drifts behind GitHub PR state: PRs open, receive `changes_requested`, or merge while the task file still reads `in-progress` or `in-review`. Automatically mutating task files on every heuristic guess risks corrupting direct-to-main work or mis-linking unrelated PRs, whereas leaving linkage purely manual lets stale `in-review` tasks accumulate unnoticed.

## Decision

1. **Event-driven PR bot (`worklog-bot`) transitions.** On GitHub PR events, the bot resolves the target slug in strict order:
   1. Explicit `Worklog-Slug: <slug>` trailer in the PR body.
   2. Branch tail `<prefix>/<slug>` (e.g., `oss/<slug>`).
   It then globs `people/*/active/<slug>.md` and proceeds **only** if exactly one file matches (0 or >1 matches → silent no-op). Event-to-FSM mapping:
   - `opened` / `reopened` / `review_requested` → `in-review`
   - `changes_requested` → `in-progress` (setting `next_action = "address review on PR #N"`)
   - `approved` / `commented` / `closed` (unmerged) → no-op
   - `closed` (merged) → `shipping` (humans verify deploy before running `archive.sh`)
2. **Read-only PR state reconciliation (`reconcile-pr.sh` / `_reconcile_pr.py`).** Compares authoritative `Worklog-PR:` git trailers (supplemented by task frontmatter links) against live GitHub PR state via `gh`, emitting read-only JSON without mutating task files.
   - Expected GitHub states by task status: `draft`/`in-progress`/`blocked`/`in-review` expect `OPEN`; `shipping` expects `MERGED`; `archived` tasks with `NON_SHIPPING_ARCHIVE_REASONS` (`abandoned`, `declined`) are distinguished from shipped merges.
   - Repository resolution order: `pr_repos:` frontmatter map → exact GitHub PR URLs in the task body → known repos → local clone remotes.
3. **Explicit-link boundary.** Reconciliation never guesses stale work from direct-to-main commits or missing PR linkage; it operates strictly on explicit task↔PR links. Companion helpers `forge-prs.sh` and `pr.sh` provide forge-aware PR discovery and inspection.

## Edge Cases & Failure Modes

- **Ambiguous or missing slug resolution:** `_reconcile_pr.py::read_task()` fails with exit `2` if zero or multiple task files match `people/*/{active,archive}/<slug>.md`; `worklog-bot` treats 0 or >1 active matches as a silent no-op so it never edits the wrong namespace.
- **Unmerged closed PRs:** Closing a PR without merging does **not** auto-archive or flip the task to `shipping`, because the author may reopen or open a replacement PR.
- **Abandoned/declined archives with closed-unmerged PRs:** `_reconcile_pr.py` tracks `NON_SHIPPING_ARCHIVE_REASONS = {"abandoned", "declined"}` so archived tasks whose PRs were closed without merging are not misreported as state drift.
- **Stale `in-review` without PR linkage:** `_lint.py --cross-task` flags tasks sitting in `in-review` >14 days with no `Worklog-PR:` trailer in git log, catching hand-flipped tasks that never linked a PR.
- **Sequential `gh pr view` timeouts in `_context.py`:** `_context.py:83` invokes `gh pr view` sequentially per linked PR (10 s timeout each); tasks linking many PRs incur additive network wait during `context.sh --for=resume` (whereas `--for=compact` omits PR queries entirely).

## Alternatives and consequences

- **Auto-archive tasks on PR merge:** Rejected — merge is not deploy verification; `shipping` preserves the post-merge verification gate.
- **Auto-mutate task files inside `reconcile-pr.sh`:** Rejected — keeps reconciliation safe, inspectable, and side-effect-free.
- **Consequence:** Explicit `Worklog-Slug:` / `Worklog-PR:` linkage keeps GitHub and `_worklog` aligned without speculative heuristics.

## Evidence / History

- `skills/worklog/references/protocol.md` (§ Tooling shortlist), `_worklog/AGENTS.md` (§ PR conventions).
- `skills/worklog/bin/{reconcile-pr.sh,_reconcile_pr.py,forge-prs.sh,pr.sh,_context.py}`.
- Tests: `skills/worklog/tests/reconcile_pr/`, `skills/worklog/tests/init/test_forge_aware_drift.sh`.
