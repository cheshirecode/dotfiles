# 0030: `fleet-retro` skill and 2026-12-30/31 session lessons

Status: Accepted (core `fleet-retro` skill and primary follow-up fixes implemented on `main`; remaining items tracked below).

## Context

**Disposition: NEW Proposed ADR (extending [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) Accepted as the closest parent).** No existing Accepted or Proposed ADR in `packages/fleet/docs/adr/` (32 pre-existing ADRs scanned) or `docs/decisions/` (3 files: `agent-guidance.md`, `portable-loop-engineering.md`, `two-upstreams-boundary.md`) covers a self-improving orchestrator retrospective loop or `fleet-retro` skill: `ADR-0007` line 148 explicitly deferred `0106 retrospective`, `ADR-0029` only cites a one-off 2026-12-23 session audit as context, and `skills/adr-research/bin/adr-overlap --query "self-improving orchestrator retro lessons-to-guards always-on software factory" --json` returns `disposition: "NEW"` (highest pre-existing match: `ADR-0021`, `score=0.79`). Existing ADR-0021 invariants (`fleet.kind=cmd` command tabs, `fleetOrchestratorAllowed["run"]`, `TestOrchestratorTemplateMatchesGuard`, and the `fleet run` vs `mechanic` tradeoff) remain unchanged; this ADR adds a read-only retrospective workflow proposal (`fleet-retro`) that layers on top of those contracts and captures the operational lessons observed across the `2026-12-30/31` session (`26dc5ac` -> `2caba65`).

### Fleet North-Star Context

The north-star goal of `fleet` development as a whole (recorded in [README.md](README.md)) is to make `fleet` an **automated, always-on software factory** — **self-improving, low-token, non-blocking, and guard-hardened**. `fleet-retro` is **not** that goal itself; it is a **feedback loop serving that broader goal**: **orchestrators (this one and others, across spaces and sessions) run `fleet-retro` to review past mistakes and inefficiencies and convert them into concrete standing improvements via `/lessons-to-guards`** (plus ADR updates when contracts or boundaries evolve).

During that session, live orchestration across `fl1-orchestrator-1` (`t158`) and child lanes surfaced seven concrete operational signals (six friction points and one clear zero-LLM win), plus ten pre-existing `lessonscan.py` findings in `packages/fleet`. Currently, capturing these lessons into ADRs and `/lessons-to-guards` relies on manual orchestrator reconstruction from chat memory and ad-hoc git/log checks.

### Verified Session Evidence (`2026-12-30/31`, `26dc5ac` -> `2caba65`)

| Signal | Kind | Verified Evidence & Code/Commit Reference |
| --- | --- | --- |
| **Pre-tool guard vs zero-LLM `fleet run`** | Friction (resolved) | `fleet run --help` was denied by the `fleet-orchestrator` pre-tool guard. Fixed in `6404b20` (`fleetOrchestratorAllowed["run"] = true` in `packages/fleet/internal/hooks/hooks.go`), recorded in [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) and [ADR-0029](0029-cpu-first-mail-telemetry-and-worker-pinning.md) (`ca860c2`), protected by standing drift guard `TestOrchestratorTemplateMatchesGuard` (`packages/fleet/internal/hooks/hooks_test.go:1543`, `9670eb1`), and refined with the wakeup tradeoff in `3a47a9a`: raw `fleet run` avoids blocking only when no wakeup is needed or it ends with `&& fleet report ...`; otherwise a short-lived `mechanic` session is simpler. |
| **Zero-LLM `fleet run` + `&& fleet report` win** | Win | Command tabs `fl2-push-ci-1` (`t15g`) and `fl2-ci-check-1` (`t15h`) ran `bin/leak-guard.sh` + `git push` and `gh run list` with zero LLM tokens and woke the orchestrator asynchronously via `fleet report`. |
| **Branch/name reuse hazard** | Friction (resolved in `9fceedf`) | `fleet new --role coder --worktree` picked the default name `fl2-coder-1` and failed with `fatal: a branch named 'fleet/fl2-coder-1' already exists` after a previous `fl2-coder-1` was merged and closed; spawning required an explicit `--name fl2-ci-fix-1`. Root cause in code: `nextName` (`packages/fleet/internal/cli/cli.go:4503`) previously checked only `live []hc.Terminal`, ignoring existing `fleet/<name>` git branches, while `worktree.Create` (`packages/fleet/internal/worktree/worktree.go:27`) invokes `git worktree add --quiet -b fleet/<name> <dest> HEAD`. Fixed in `9fceedf` to skip existing `fleet/*` branches and worktree dirs. |
| **Duplicate report delivery (`hc` + mailbox)** | Friction (open) | Every child `fleet report` delivered both an inline `<hc from=...>` prompt and a delayed `[mail from ...]` mailbox copy requiring manual `fleet mail ack` turns (session counts: `fl2-mechanic-1` x2, `fl2-coder-1` x1, `fl2-ci-check-1` x1). Code path: `cmdReport` (`packages/fleet/internal/cli/cli.go:3891-3930`) runs two-phase `mail.Append` -> `Deliver` -> `mail.Ack`. Why the mailbox copy still surfaced after inline delivery was not yet reproduced in isolation and needs a targeted repro test before changing delivery semantics. |
| **Lineage vs terminal-name ambiguity on cycle/respawn** | Friction (open) | `fleet get fl1-orchestrator-3` returned the old killed terminal `t10r`, while the live respawned terminal carrying lineage `fl1-orchestrator-3` was named `fl1-orchestrator-1` (`t158`). Code path: `cmdGet` (`packages/fleet/internal/cli/cli.go:2246`) forwards `args[0]` straight to `deps.Client.Get(ctx, args[0])` without distinguishing terminal-name lookup from live-lineage resolution. |
| **Build-id drift** | Friction (resolved operationally) | `fleet doctor` (`doctorStationBuildID`, `packages/fleet/internal/cli/cli.go:705`) reported running `build_id ab919b8` while `main` (`26dc5ac`) already carried newer `packages/fleet` commits (including the five direct commits `c72057b`, `c3a5362`, `6516efa`, `250811d`, and `68822d7`, plus earlier merges since `ab919b8`). Resolved in-session by rebuilding to `21cf068`, then `3a47a9a`. |
| **CI fixed-`/tmp` regression (`52914685498`)** | Friction (resolved) | `packages/worklog/tests/hygiene/test_no_fixed_tmp_writes.sh` failed on `21cf068` and `3a47a9a` and was caught post-push, then fixed in `2caba65` by introducing `WORKLOG_EXPORT_DIR` / `mktemp` isolation in `packages/worklog/bin/export-setup.sh` and `packages/worklog/tests/export/test_codex_skill_root.sh`. |
| **Unrelated `lessonscan.py` baseline** | Follow-up (triaged in `953b82f`) | Running `python3 skills/lessons-to-guards/scripts/lessonscan.py packages/fleet` originally reported **10 findings** (7 `STRICT machine-path`, 3 `ADVISORY swallow`), listed in [Triaged `lessonscan.py` Findings](#triaged-lessonscanpy-findings-packagesfleet) below. Non-allowlisted test findings were cleared in `953b82f`. |

### Adjacent ADRs & Cross-References

- [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md) (Accepted): phased roadmap covering `fleet doctor`, `fleet get`, `fleet mail`, `fleet new`, and `fleet report` surfaces referenced here.
- [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md) (Proposed): governor scopes, start queue, and supervision (adjacent orchestration surface; unchanged here).
- [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) (Accepted — **parent extended here**): `fleet run` command tabs, `fleetOrchestratorAllowed["run"]`, and `TestOrchestratorTemplateMatchesGuard`.
- [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md) (Accepted): two-phase lineage messaging (`mail.Append` -> `Deliver` -> `mail.Ack`).
- [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) (Accepted): station mail daemon and ack semantics.
- [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md) (Accepted): bound lifecycle vs lineage fallback in `cmdReport`.
- [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md) (Proposed): respawn cutover and lineage continuity (relevant to the `fl1-orchestrator-3` vs `t158` lookup ambiguity).
- [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) (Accepted): `BuildID` drift detection and `fleet doctor` checks.
- [ADR-0029](0029-cpu-first-mail-telemetry-and-worker-pinning.md) (Accepted): mail coalescing, stale-peer auto-ack, and hook allowlist summary.

## Decision

Adopt a read-only **`fleet-retro` skill** (implemented under `skills/fleet-retro/` in `af909db`, extended with auto-dispatch `ActionItem` fields in `9929b5f`) that orchestrators across spaces and sessions run to review past mistakes and inefficiencies and turn a finished orchestration window into an evidence-backed retrospective report, ready to feed `/lessons-to-guards` and follow-up ADRs without mutating repository or production fleet state. It acts as a feedback loop serving the broader `fleet` north-star goal recorded in [README.md](README.md) (automated, always-on software factory: self-improving, low-token, non-blocking, guard-hardened).

### Flexible-Config Provider Invariant

Do **not** treat this machine as the only setup. Across `fleet` templates, skills, diagnostics, and future ADRs:

- Harnesses and lanes are configurable **providers** with pluggable billing modes (`subscription_quota | api_key | credits | local_free`), not hardcoded vendor/plan assumptions.
- Optional probes and tooling checks must treat `absent != error` (four states: `ok`, `broken`, `absent`, `unknown`).
- Machine-local configuration and overrides (credentials, quotas, tab caps such as `MAX_CMD_TABS=16`) stay outside tracked defaults and are overridable per environment.

### `fleet-retro` Skill Design (Implemented in `af909db` + `9929b5f`)

1. **Inputs (read-only):**
   - Commit range (`--from <base-sha> --to <head-sha>`), defaulting to the session start ref through `HEAD`.
   - Optional session identifiers: orchestrator lineage, CI run IDs, and exported mail/event log paths.
   - Live/local diagnostics (read-only): `fleet doctor` output (for `build_id` vs `HEAD`), `git branch --list 'fleet/*'` (for branch reuse hazards), and existing ADRs under `packages/fleet/docs/adr/`.

2. **Deterministic zero-LLM checks (stdlib/CLI script, no LLM required for collection):**
   - **Commit & diff census:** `git log --oneline <from>..<to>` and changed-path grouping (`packages/fleet`, `packages/worklog`, `skills`, ADRs).
   - **Build-id skew check:** compare `fleet doctor`'s reported `build_id` against `git rev-parse --short HEAD` (and report whether newer `packages/fleet` commits exist since `build_id` — four states: `ok`, `stale`, `absent`, `unknown`).
   - **Branch-reuse collision scan:** compare active `fleet/*` branches against live terminal names to flag merged-and-closed names that `nextName` would collide with on the next `fleet new --worktree`.
   - **Guard/hygiene scan:** invoke existing read-only scanners (`skills/lessons-to-guards/scripts/lessonscan.py packages/fleet` and `skills/adr-research/bin/adr-overlap --query ...`) and surface counts separated into new vs baseline findings.
   - **Duplicate-delivery tally (when mailbox/log path is given):** count matching `(from, body/summary)` pairs that triggered both an inline `hc` delivery and a subsequent unread mailbox entry.

3. **Output format:**
   A single compact Markdown report containing:
   - **Window & Scope:** date, SHA range, orchestrator lineage, build IDs.
   - **Verified Wins:** repeatable patterns worth preserving (e.g., zero-LLM `fleet run` + `&& fleet report`).
   - **Friction & Root Causes:** table with kind, verified commit/file/line refs, and confidence level (`reproduced` vs `observed, needs repro`).
   - **Prioritized Action Items:** cheap-first list tagged `[fix]`, `[guard]`, or `[doc]`, with target file/test/ADR.
   - **Handoff Candidates:** bulleted inputs formatted for `/lessons-to-guards` (guard invariants) and `adr-research` (ADR amendments or new proposals).

4. **Integration with `/lessons-to-guards` and ADRs (strictly non-mutating):**
   - `fleet-retro` **only reads** git history, logs, and diagnostics and **never** edits source files, skills, branches, or mailbox state.
   - Guard candidates are handed off to `/lessons-to-guards` to be implemented with prove-red tests on a dedicated branch.
   - Architectural recommendations are routed through `adr-research` (`bin/adr-overlap`) before drafting or amending any ADR.

### Prioritized Action Items from This Retro (Cheap-First)

1. **[doc] Document `fleet get` name-vs-lineage behavior and add `--lineage` hint** — cheap clarification in `usageGet` / `cmdGet` (`packages/fleet/internal/cli/cli.go:2246`) so operators querying a killed terminal's lineage name (e.g., `fl1-orchestrator-3`) are pointed to the live respawned terminal (`fl1-orchestrator-1` / `t158`).
2. **[fix + guard] Skip existing `fleet/<name>` branches (and active worktree names) in `nextName` — Done (`9fceedf`)** — updated `nextName` (`packages/fleet/internal/cli/cli.go:4503`) to skip existing `fleet/<name>` branches and worktree dirs alongside `live []hc.Terminal`.
3. **[guard] Reproduce and fix duplicate `hc` + mailbox delivery in `cmdReport`** — write a targeted failing test covering the `mail.Append` -> `Deliver` -> `mail.Ack` sequence (`packages/fleet/internal/cli/cli.go:3891-3930`) to isolate why delayed `[mail from ...]` copies still surface after inline `<hc from=...>` delivery, then fix and guard the exact failure mode.
4. **[guard] Warn on `build_id` drift before orchestration** — surface a concise stale-binary check in `fleet doctor` / orchestrator preflight when newer `packages/fleet` commits exist on `main` beyond `build_id` (extending [ADR-0027](0027-seamless-cross-platform-fleet-updates.md)).
5. **[guard] Zero-LLM push/CI verification wrapper (`bin/fleet-push-ci.sh`) — Done (`eadba1a` + `2e53f1b` + `89d9196`)** — implemented with stubbed edge-case tests, separated `gh run list` stderr from JSON stdout (`2e53f1b`), and stdin report body piping to avoid `ARG_MAX` (`89d9196`).
6. **[feat] Implement the read-only `fleet-retro` skill — Done (`af909db` + `9929b5f`)** — implemented under `skills/fleet-retro/` with deterministic prioritizer (`af909db`) and auto-dispatch fields on `ActionItem` (`9929b5f`).
7. **[chore] Triage the 10 pre-existing `lessonscan.py` findings — Triaged (`953b82f`)** — non-allowlisted test findings cleared in `953b82f`.

### Triaged `lessonscan.py` Findings (`packages/fleet`)

Verified via `python3 skills/lessons-to-guards/scripts/lessonscan.py packages/fleet` (read-only; **not** auto-fixed here):

- **7 `STRICT machine-path`:**
  - `docs/adr/0005-cross-platform-wsl2-and-xdg-isolation.md:11`
  - `docs/adr/0027-seamless-cross-platform-fleet-updates.md:12`
  - `internal/agent/agent_test.go:660`
  - `internal/agent/agent_test.go:663`
  - `internal/hc/layout_space_resolve_test.go:14`
  - `internal/station/station_quota_http_test.go:66`
  - `internal/station/station_w11_test.go:318`
- **3 `ADVISORY swallow` (`except FileNotFoundError:`):**
  - `internal/cli/cli_adr27_test.go:22`
  - `internal/cli/cli_adr27_test.go:131`
  - `internal/cli/cli_w11_test.go:289`

## Explicit Non-Goals (Out of Scope)

- **No automatic code mutation:** `fleet-retro` never edits Go/shell/skill files, auto-applies fixes, or auto-commits.
- **No unapproved history rewrites:** never rebases, amends pushed commits, deletes `fleet/*` branches, or force-pushes.
- **No production fleet state mutation:** never acks mail, closes terminals, cycles workers, or reloads the station daemon.
- **No auto-fixing unrelated baseline scan findings:** the 10 `lessonscan.py` findings listed above are triaged for a separate task.

## Alternatives and consequences

- **Ad-hoc manual retros in chat vs dedicated read-only `fleet-retro` skill:** manual retros lose exact SHAs/counts across compactions and mix observation with unverified guesses; a deterministic zero-LLM collector makes every finding citeable and reproducible.
- **Auto-fixing friction directly inside a retro pass vs report-only handoff:** coupling diagnosis to mutation risks unrelated diffs, unproved tests, and accidental state changes; separating read-only collection from `/lessons-to-guards` and scoped worker PRs keeps diffs small and reviewable.
- **Consequence:** adopting `fleet-retro` adds one lightweight skill maintenance surface, but reuses existing repo tools (`lessonscan.py`, `adr-overlap`, `fleet doctor`, `git`) with zero new runtime dependencies.

## Evidence / History

- Session range: `26dc5ac` -> `2caba65` (`2026-12-30/31`).
- Key commits verified in this checkout:
  - `6404b20` — `feat(fleet): allow fleet run command tabs in orchestrator guard`
  - `ca860c2` — `docs(fleet): record zero-LLM fleet run guard contract in ADRs`
  - `9670eb1` — `test(fleet): guard orchestrator template against fleet run drift`
  - `3a47a9a` — `docs(fleet): capture fleet run vs mechanic wakeup tradeoff`
  - `21cf068` — `fix: quote generated Worklog hook commands` (CI run `52914685498` red on `test_no_fixed_tmp_writes.sh`)
  - `2caba65` — `fix(worklog): write export fixture artifact into mktemp dir`
- Follow-up implementation commits on `main`:
  - `af909db` — `feat(skills): add read-only fleet-retro skill and prioritizer`
  - `9929b5f` — `feat(fleet-retro): add auto-dispatch fields to ActionItem schema`
  - `eadba1a` — `feat(fleet): add fleet-push-ci.sh with stubbed edge-case tests`
  - `2e53f1b` — `fix(fleet-push-ci): separate gh run list stderr from JSON stdout`
  - `89d9196` — `fix(fleet): feed fleet-push-ci report body via stdin to avoid ARG_MAX`
  - `9fceedf` — `fix(fleet): skip existing fleet branches and worktree dirs in nextName`
  - `953b82f` — `fix(fleet): clear non-allowlisted lessonscan findings in tests`
- Code references verified in this checkout:
  - `packages/fleet/internal/hooks/hooks.go` (`fleetOrchestratorAllowed`)
  - `packages/fleet/internal/hooks/hooks_test.go:1543` (`TestOrchestratorTemplateMatchesGuard`)
  - `packages/fleet/internal/cli/cli.go:705` (`doctorStationBuildID`)
  - `packages/fleet/internal/cli/cli.go:2246` (`cmdGet`)
  - `packages/fleet/internal/cli/cli.go:3891-3930` (`cmdReport` two-phase delivery)
  - `packages/fleet/internal/cli/cli.go:4503` (`nextName`)
  - `packages/fleet/internal/worktree/worktree.go:27` (`Create`)
  - `packages/worklog/tests/hygiene/test_no_fixed_tmp_writes.sh`
- Cross-referenced ADRs: [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md), [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md), [ADR-0014](0014-bound-lifecycles-for-on-demand-subagents-and-common-registry.md), [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md), [ADR-0018](0018-governor-scopes-start-queue-and-supervision.md), [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md), [ADR-0022](0022-two-phase-lineage-messaging-and-space-isolation.md), [ADR-0027](0027-seamless-cross-platform-fleet-updates.md), [ADR-0029](0029-cpu-first-mail-telemetry-and-worker-pinning.md).
