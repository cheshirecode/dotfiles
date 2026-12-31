# 0019: Bounded storage, lifecycle log, deslop, and sweep

Status: Accepted.

## Context

Every file that only grows is a future incident: a track log of 46 KB/day, a reports folder at 540 MB, docs whose cost lands in every session's context, and a worklog whose startup memory silently inflates every respawn. Nothing may be allowed to grow without a bound, and what trims must be found by a script - the judgment stays with a person or session. Synthesizes source designs 0032, 0041, 0050, 0072, 0077, 0079, 0085, 0088, 0093, and 0105.

## Decision

1. **One state layout, stable keys.** Configuration belongs to the person (`~/.config` tree), runtime state to the component that writes it (`${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/` per [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md)). Every path comes from one paths module - never hand-built - and each item is found from a stable key (lineage id, message id, task name) independent of layout. *(Layout per [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md) implemented; the single paths module and migration with compatibility aliases are planned.)*
2. **No file only grows.** Every append-only record rotates with a bound and retention: the lifecycle log rotates at 1 MiB with a carry window so lookups survive the seam; active mailboxes compact under `<4 KiB` (`DefaultCompactBytes = 4096`, `823fbc9`); read mail is kept 14 days; kept bodies and briefs 30 days; handoffs are removed by age, never while live. A tracked text file with no cap and no rule is itself a failure. *(`mail.PruneOlderThan` is wired into `internal/sweep/sweep.go`, and `<4 KiB` compaction/archive rotation shipped in `823fbc9`; lifecycle log rotation wiring and brief/handoff age pruning remain planned.)*
3. **Lifecycle log.** One append-only log records each session event (start, respawn, report, end, park, adopt) keyed by lineage, so the family tree with ended generations stays queryable after `hc ls` forgets a terminal. It is authoritative history; a fresh live inventory is always checked before acting - history never replaces a lookup. *(Lineage labels implemented per [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md); `sweep.AppendTrack` wired into `cmdClose` in `08d743b`.)*
4. **Doc budget checker.** `packages/fleet/scripts/doc-budget.py --check` (stdlib Python, wired into `tests/run.sh static`) enforces: every ADR starts `# NNNN: <title>` with its own number, carries a `Status:` line in lines 2-6 matching its [README](README.md) row, every README row stays at or under 45 tokens (characters / 4) and non-row prose at or under 300 tokens, and every local relative markdown link under `packages/fleet/docs/` resolves. *(Implemented this wave.)*
5. **Deslop worklist, no auto-trim.** `--trim` prints what code can find - near-cap docs, every Proposed ADR, oversized bridge notes, oversized worklog markdown - and a session judges each line: cut, move to the owning doc and link, or keep. There is no LLM auto-trim: trimming is judgment, and measurement is code. *(Implemented this wave.)*
6. **`fleet sweep`.** A mechanical deslop auditor runs over notes, bridge notes, worklog, and startup memory: bridge notes at or under 3,072 bytes ([ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md)), worklog markdown audited read-only against a 16,000-byte cap, and a note's own `## Done [archive]`-marked sections trimmed content-addressed into the archive so the active note stays short without shortening prose. Sections holding open work, dates, lineage ids, or fences are kept. *(Wired in `a0adbeb` via `internal/sweep/sweep.go`, with `mail.PruneOlderThan` wired, the `sweep.go:563` `mail/bodies` audit path fixed in `d16eb63`, and `AutoAckStalePeers` wired into `sweep.Run` in `fdffd5f`.)*
7. **Keep no file nothing names.** A reference graph over tracked files reports orphans, dead guard records, and merged worktrees as a worklist for a person - a list, never an automatic delete. *(Word-boundary reference matching (`containsToken` in `staleCandidate`) shipped in `08d743b`; the tracked-file reference graph remains planned.)*

## Alternatives and consequences

- **An embedded database for records**: no readable diff and no merge across branches; text files stay reviewable.
- **A literal total cap on a growing index**: it goes stale by one row per ADR; caps belong on rows and prose, not on the count of rows.
- **Consequence**: trimming is a worklist plus judgment, so a check can fail loudly but never silently rewrite prose.

## Evidence / History

- Builds on [ADR-0005](0005-cross-platform-wsl2-and-xdg-isolation.md) (XDG layout), [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (bridge cap), and [ADR-0013](0013-ephemeral-sessions-independent-lifecycles-and-lineage-hierarchy.md) (lineage identity).
- Source designs 0032, 0041, 0050, 0072, 0077, 0079, 0085, 0088, 0093, 0105; disposition table in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
- Implemented: `a0adbeb`/`d16eb63`/`fdffd5f` (`fleet sweep`, prune, stale-peer auto-ack), `823fbc9` (mailbox compaction), `08d743b` (`cmdClose` track event, `containsToken`), `15f1de3` (`start`/`report` events to `track.jsonl`), `8852f75` (read-only `fleet track` lifecycle log query command). Future work / separate follow-ups: single paths module migration, 1 MiB track rotation wiring, brief/handoff age pruning, and §7 tracked-file reference graph.
