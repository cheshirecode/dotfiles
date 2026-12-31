# 0014: Cold-start external scan order and dedup

Status: Accepted
Date: 2026-12-30

## Current init routing

Default init and explicit `--light` use `worklog preamble --light`, which
skips kernel rebuilds. Explicit `--full` uses `worklog preamble --full`.
See the [current init routing](../../../../skills/worklog/modes/init.md)
and [preamble contract](../../../../skills/worklog/references/preamble.md).

## Context

When onboarding a new machine or running `/worklog init --full`, an agent must reconcile local active tasks with external trackers (Linear, Notion, GitHub) without duplicating already-merged work or burning tool calls on broad fuzzy searches before exact IDs are checked. At the same time, a cold start on a brand-new clone legitimately has zero local tasks, and an occasional task file with slightly malformed YAML frontmatter must not crash the scan seed generator.

## Decision

```mermaid
flowchart TD
  S1["1. init-scan.sh --format=json (0 tasks OK; YAML fallback tolerant)"] --> S2["2. Linear: exact ENG-N first, semantic fallback only"]
  S2 --> S3["3. Notion: direct notion: ID / URL fetch first"]
  S3 --> S4["4. GitHub: explicit pr: numbers -> authored open PRs (forge-prs.sh)"]
  S4 --> S5["5. Dedup: check merged/closed PRs before proposing"]
  S5 --> S6["Read-only proposals -> wait for human confirmation"]
```

1. **Deterministic seed extraction (`init-scan.sh` / `_init_scan.py`).** Scans `people/<ldap>/active/*.md` for `ENG-\d+` (frontmatter `linear:`, slug prefix `^eng-(\d+)-`, body), `notion:` IDs/URLs, Linear URLs, explicit `pr:` numbers, and active `repos:`. Zero tasks is a valid cold start.
2. **Exact-ID-first scan order & merged-PR dedup (`modes/init.md`).** Follows steps 1–5 above so exact links always resolve before broad search, and merged/closed PRs suppress stale Linear/Notion proposals.
3. **Read-only, proposal-only cold start.** Never auto-creates or auto-commits task files during `init --full`; requires explicit human confirmation.
4. **Resilient YAML fallback (`_init_scan.py::parse_frontmatter_fallback()`).** Tolerates `yaml.YAMLError` during seed extraction so onboarding never crashes on one broken file, while `_lint.py` still flags the syntax error strictly.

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
