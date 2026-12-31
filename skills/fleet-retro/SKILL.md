---
name: fleet-retro
description: Read-only, zero-LLM retrospective and deterministic prioritizer for fleet orchestration sessions. Use after a session to collect evidence per ADR-0030 or to mechanically rank open action items without LLM guesswork.
---

# fleet-retro

Collect deterministic, read-only retrospective evidence and mechanically rank
open action items per ADR-0030. Zero LLM calls, zero repo/fleet/mailbox
mutations.

## Usage

```sh
# 1. Retrospective evidence report (Markdown or JSON)
python3 skills/fleet-retro/scripts/fleet_retro.py retro \
  --from <base-sha> --to HEAD [--mail-log path/to/events.log] [--json]

# 2. Deterministic mechanical prioritizer ("what next?")
python3 skills/fleet-retro/scripts/fleet_retro.py prioritise [--json]
python3 skills/fleet-retro/scripts/fleet_retro.py next [--exclude-owner] [--json]

# Include extra ADR or TODO checklists
python3 skills/fleet-retro/scripts/fleet_retro.py prioritise \
  --adr packages/fleet/docs/adr/0030-fleet-retro-skill-and-session-lessons.md \
  --todo TODO.md --json
```

## Subcommands

### `retro`

Read-only evidence collector for an orchestration window:

- **Commit & diff census**: lists commits in `<from>..<to>` and groups changed
  paths across `packages/fleet`, `packages/worklog`, `skills`, `docs/adr`, and
  `other`.
- **`build_id` vs `HEAD` skew check** (4 states):
  - `ok`: running `build_id` matches `HEAD`, or no newer `packages/fleet/`
    commits exist between `build_id` and `HEAD`.
  - `stale`: `build_id` is behind `HEAD` with newer `packages/fleet/` commits
    (or station reports `mismatch`).
  - `absent`: `fleet` CLI or station daemon is absent/unavailable.
  - `unknown`: `build_id` is omitted, unparseable, or not an ancestor/commit
    in this repo.
- **`fleet/*` branch collision scan**: compares local `fleet/*` branches
  against live terminal names (read-only) to flag closed branches that
  `nextName` would collide with on `fleet new --worktree`.
- **Duplicate-report tally** (optional `--mail-log`): counts matching
  `(from, summary)` pairs seen in both inline `hc` delivery and a subsequent
  mailbox entry.
- **`lessonscan.py` summary** (optional, read-only): invokes
  `skills/lessons-to-guards/scripts/lessonscan.py packages/fleet` when present
  and reports `STRICT`/`ADVISORY` counts (skip with `--skip-lessonscan`).

Offline/fixture flags: `--doctor-output` / `--doctor-file`, `--live-names`,
`--root`.

### `prioritise` (alias: `next`)

Deterministic mechanical ranker for open action items so "what next?" turns
never require LLM guesswork.

- **Sources**: by default parses
  `packages/fleet/docs/adr/0030-fleet-retro-skill-and-session-lessons.md`. Add
  more with `--adr <path>` or `--todo <path>`. Parses unchecked Markdown
  checkboxes (`- [ ] ...`) and items inside `Action Items` sections.
- **Categories**: `[mechanical | skill | doc | owner]`.
- **Transparent ranking tiers** (tie-broken by `file:line`):
  1. `blocker/bug` (`100`): open blockers, bugs, `[fix]`, `[fix + guard]`,
     `[bug]`, `[blocker]`.
  2. `feedback/skill` (`80`): feedback-loop / skill items (`skill` category).
  3. `guard/drift` (`60`): standing guards, drift checks, hygiene, `[guard]`,
     `[chore]`.
  4. `doc` (`40`): documentation-only items (`[doc]`).
  5. `owner` (`10`): owner-only decisions/approvals (placed last; omit with
     `--exclude-owner`).
- **Output**: compact Markdown table (default) or JSON (`--json`) with exact
  `file:line` citations, category, tier, score, and matched rule reason.

## Safety boundary

Strictly read-only:

- Never edits source, skill, ADR, or config files.
- Never pushes, rebases, amends, or deletes `fleet/*` branches.
- Never acks mail, closes terminals, cycles workers, or reloads the station.
- Hand guard candidates to `/lessons-to-guards` and ADR updates to
  `adr-research` (`skills/adr-research/bin/adr-overlap`).
