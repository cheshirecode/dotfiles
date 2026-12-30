# Protocol — local vault reference

This file is a compact vault-local stub (`<= 16,000 B`). The canonical operational protocol lives in the `worklog` skill to avoid template-vs-vault drift:

- **Canonical quick reference:** `$WORKLOG_BIN/../references/protocol.md` (`skills/worklog/references/protocol.md` in `dotfiles`)
- **Mode & preamble routing:** `$WORKLOG_BIN/../SKILL.md` and `$WORKLOG_BIN/../references/preamble.md`
- **Task schema:** `$WORKLOG_BIN/../task-schema.json`
- **Vault root entrypoint:** [../AGENTS.md](../AGENTS.md)
- **Helper recipes & cheatsheet:** [helpers.md](./helpers.md) · [cheatsheet.md](./cheatsheet.md)

## Ownership boundary (single source of truth)

| Surface | Owns | Does NOT own |
| --- | --- | --- |
| **`worklog` (`_worklog`)** | Durable *why*, architectural decisions, specs, postmortems, multi-day roadmap | Ephemeral worker execution state, branch/CI retries |
| **`fleet board`** | Short-lived execution status, dependencies, ownership, priority | Long design rationale or historical postmortems |
| **`bridge/*.md`** | Thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action; target `<= 1 KiB`, hard cap `3,072 B`) | Durable prose or full diffs/logs |

## Protocol invariants (summary)

Details and edge cases live in `$WORKLOG_BIN/../references/protocol.md`.

- **Slugs:** `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$`. Rename via `"$WORKLOG_BIN/checkpoint.sh" <new> --rename=<old>` (only while `status != archived`).
- **Status FSM:** `draft → ready → in-progress → in-review → shipping → archived`, plus `blocked` (`next_action` must start with `Waiting on`). `archived` is terminal — use `"$WORKLOG_BIN/archive.sh" <slug> --reason=<shipped|declined|abandoned|superseded|merged|obsolete>` and open a new task with `reopens: <old-slug>` for follow-ons.
- **Kinds (Liskov):** `kind:` is additive; never drop required frontmatter (`slug`, `status`, `kind`, `last_updated`, `next_action`) or `## Context` / `## Next`. Check `task-schema.json` for recommended vs legacy-valid kinds.
- **Relations:** single-direction only (`parent_slug`, `related: [{slug, note}]`, `supersedes` / `superseded_by`, `reopens`). Never write both sides.
- **External refs:** keep `external_refs` to canonical `[{platform, url, note?}]` entries. `file://` URLs and Cursor canvas paths are lint errors; put cross-repo lookup notes in an in-repo `kind: runbook` (`*-integration-map`).
- **Commit trailers & hooks:** `Worklog-Slug:`, `Worklog-Status:`, and `Worklog-PR:` trailers are authoritative; `commit-msg` enforces slug resolution and frontmatter/trailer agreement. Never `git rebase` or force-push during normal sync.
- **Vault-specific notes:** record only repository-local conventions below; keep general protocol changes in `dotfiles` `skills/worklog/references/protocol.md`.
