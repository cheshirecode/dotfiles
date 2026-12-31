# 0014: Cold-start external scan order and dedup

Status: Accepted
Date: 2026-12-30

## Context

When onboarding a new machine or running `/worklog init --full`, an agent must reconcile local active tasks with external trackers (Linear, Notion, GitHub) without duplicating already-merged work or burning tool calls on broad fuzzy searches before exact IDs are checked. At the same time, a cold start on a brand-new clone legitimately has zero local tasks, and an occasional task file with slightly malformed YAML frontmatter must not crash the scan seed generator.

## Decision

1. **Deterministic seed extraction (`init-scan.sh` / `_init_scan.py`).** Runs first (`init-scan.sh --format=json`), scanning `people/<ldap>/active/*.md` to emit structured seeds: `ENG-\d+` Linear identifiers (from frontmatter `linear:`, slug prefix `^eng-(\d+)-`, and body), `notion:` IDs and Notion URLs, Linear URLs, and explicit `pr:` numbers + active task repos. Zero tasks is a normal cold-start result, not an error.
2. **Exact-ID-first external scan order (`modes/init.md` and `_worklog/AGENTS.md`).**
   1. Run `init-scan.sh --format=json`.
   2. **Linear:** look up exact `identifier: ENG-<N>` seeds first; use semantic search only as a fallback.
   3. **Notion:** fetch directly from `notion:` frontmatter IDs or explicit URLs first.
   4. **GitHub:** inspect explicit `pr:` numbers first, then query authored open PRs in active task repos (`forge-prs.sh`).
   5. **De-dupe before proposing:** search merged/closed PRs before proposing a new task from Linear or Notion hits so finished work is never re-opened as a fresh task.
3. **Read-only, proposal-only cold start.** `init --full` never auto-creates or auto-commits task files during external discovery; it presents proposed tasks and waits for human confirmation before writing.
4. **Resilient frontmatter fallback (`_init_scan.py::parse_frontmatter_fallback()`).** If `yaml.safe_load` raises `yaml.YAMLError` on a task file during seed extraction, `_init_scan.py` falls back to a line-oriented parser so the scan still extracts seeds, while `_lint.py` remains strict and flags the broken YAML separately.

## Edge Cases & Failure Modes

- **Malformed YAML blocking onboarding:** Without `parse_frontmatter_fallback()`, a single broken task file would crash `init-scan.sh` and halt `/worklog init --full`. The fallback keeps onboarding moving while `_lint.py` surfaces the syntax error for repair.
- **Duplicate proposals for already-shipped tickets:** Linear issues or Notion docs frequently lag behind merged GitHub PRs; checking merged/closed PRs in step 5 prevents proposing duplicate tasks for completed work.
- **Notion IDs hidden in `external_refs:`:** Because `_init_scan.py` indexes `notion:` frontmatter and `https://www.notion.so/...` URLs directly, storing bare Notion IDs in `external_refs:` causes `init --full` to miss them (enforced as protocol guidance in `references/protocol.md`).
- **Default `--light` vs explicit `--full`:** `/worklog init` defaults to `--minimal` preamble without external network scans; external Linear/Notion/GitHub scans run only on explicit `/worklog init --full`.

## Alternatives and consequences

- **Run semantic Linear/Notion search first:** Rejected — noisy, slow, and misses exact `ENG-N` / `notion:` links already recorded in task files.
- **Auto-create draft tasks for every open PR/ticket:** Rejected — pollutes `active/` with stale or out-of-scope items without human confirmation.
- **Consequence:** Cold-start and refresh scans stay fast, deterministic, deduplicated, and read-only until confirmed.

## Evidence / History

- `skills/worklog/bin/{init-scan.sh,_init_scan.py,forge-prs.sh}`, `skills/worklog/modes/init.md`, `skills/worklog/SKILL.md`.
- Tests: `skills/worklog/tests/init/` (including `test_forge_aware_drift.sh`).
