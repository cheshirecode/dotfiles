# AGENTS.md — _worklog protocol

Compact vault entrypoint for any session (human or agent) editing `_worklog`.

**Canonical quick reference:** `$WORKLOG_BIN/../references/protocol.md` (shipped by the `worklog` skill in `dotfiles`; usually `~/.claude/skills/worklog/references/protocol.md`). Do not duplicate the full manual here — keep this file a compact skeleton (`<= 16,000 B`) and point to skill-owned references for detail:

- Quick reference (slugs, FSM, editing rules, hooks, search ladder): `$WORKLOG_BIN/../references/protocol.md`
- Mode & preamble routing: `$WORKLOG_BIN/../SKILL.md` and `$WORKLOG_BIN/../references/preamble.md`
- Local vault supplements: [docs/protocol.md](./docs/protocol.md) · [docs/helpers.md](./docs/helpers.md) · [docs/cheatsheet.md](./docs/cheatsheet.md)

## What this repo owns (single source of truth)

- **`worklog` (this repo):** durable *why*, architectural decisions, specs, postmortems, and multi-day roadmap synced via git across machines.
- **`fleet board`:** short-lived execution status, dependencies, ownership, and priority for active fleet work.
- **`bridge/*.md`:** thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action — target `<= 1 KiB`, hard cap `3,072 B`).

## Core invariants

- **Namespace boundary:** edit only `people/$LDAP/`. Other `people/*/` namespaces are read-only.
- **Slug is the join key:** `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$` (globally unique across `people/*/`). Reference past work by `<slug>` + commit subject prefix, not raw git SHAs.
- **Minimal frontmatter:** `slug`, `status`, `kind`, `project`, `repos`, `last_updated`, `next_action` plus `## Context`, `## Invariants`, `## Next`. Kinds are additive (Liskov); see `task-schema.json` and `references/protocol.md`.
- **Status FSM:** `draft → ready → in-progress → in-review → shipping → archived` (plus `blocked`, where `next_action` starts with `Waiting on`). `archived` is terminal (`$WORKLOG_BIN/archive.sh <slug> --reason=...`).
- **Trailer authority:** `Worklog-Slug:`, `Worklog-Status:`, and `Worklog-PR:` git trailers are authoritative over frontmatter caches. Prefer `$WORKLOG_BIN/checkpoint.sh` and `$WORKLOG_BIN/autosave.sh` over hand-rolled commits.
- **Sync discipline:** never `git rebase`, `git pull --rebase`, or force-push during normal sync (only explicit maintenance ops like `log-compact.sh` / `cache-purge.sh`).

## Paths & environment

```bash
WORKLOG_BIN="${WORKLOG_BIN:-$HOME/.claude/skills/worklog/bin}"
WORKLOG_REPO="${WORKLOG_REPO:?per-clone .envrc must export this}"
```

Identity (`$LDAP`) resolves per-clone from `WORKLOG_LDAP`, else clone git config / email, else `$USER`. Run `"$WORKLOG_BIN/preamble.sh" --minimal` (or `--full`) per `SKILL.md` before mutating the vault.

## Codex / CLI `worklog` command surface

When the user begins a message with `worklog <subcommand>`, execute the corresponding `$WORKLOG_BIN` workflow rather than describing it (Codex uses `update_plan` wherever Claude Code uses `TaskCreate`):

- `worklog help`
- `worklog init [--full|--light]`
- `worklog sync [<slug>]`
- `worklog status [--since=... --slug=... --project=... --format=...]`
- `worklog context <slug> [--for=resume|review|compact]`
- `worklog plan <task>`
- `worklog spawn <task>`
- `worklog export`
- `worklog import <path>`
- `worklog lint [--cross-task]`
- `worklog project new|add-child|next|claim|release|reap|verify|list`
- `worklog review`

## Tooling shortlist

- Save / archive: `"$WORKLOG_BIN/checkpoint.sh"`, `"$WORKLOG_BIN/archive.sh"`, `"$WORKLOG_BIN/autosave.sh"`
- Read / search: `"$WORKLOG_BIN/context.sh"`, `"$WORKLOG_BIN/status.sh"`, `"$WORKLOG_BIN/search.sh"` (uses `rg` with POSIX `grep` fallback)
- Validate / hooks: `"$WORKLOG_BIN/lint.sh"`, `"$WORKLOG_BIN/install-hooks.sh" --write`
