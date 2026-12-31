# AGENTS.md — _worklog protocol

Compact vault entrypoint for any session (human or agent) editing `_worklog`.

Keep this vault entry point under 16,000 bytes. The Worklog skill owns the full protocol.

- With the skill installed, use its `SKILL.md` for mode routing and
  `references/protocol.md` for task edits. In a dotfiles checkout those files
  are under `skills/worklog/`.
- With the CLI only, use [the local protocol](docs/protocol.md),
  [helpers](docs/helpers.md) and [cheatsheet](docs/cheatsheet.md).

## What this repo owns (single source of truth)

- **`worklog` (this repo):** durable *why*, architectural decisions, specs, postmortems, and multi-day roadmap synced via git across machines.
- **`fleet board`:** short-lived execution status, dependencies, ownership, and priority for active fleet work.
- **`bridge/*.md`:** thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action — target `<= 1 KiB`, hard cap `3,072 B`).

## Core invariants

- **Namespace boundary:** edit only `people/$LDAP/`. Other `people/*/` namespaces are read-only.
- **Slug is the join key:** `^(eng-\d+-)?[a-z0-9]+(-[a-z0-9]+)*$` (globally unique across `people/*/`). Reference past work by `<slug>` + commit subject prefix, not raw git SHAs.
- **Minimal frontmatter:** `slug`, `status`, `kind`, `project`, `repos`, `last_updated`, `next_action` plus `## Context`, `## Invariants`, `## Next`. Kinds are additive (Liskov); see `task-schema.json` and `references/protocol.md`.
- **Status FSM:** `draft → ready → in-progress → in-review → shipping → archived` (plus `blocked`, where `next_action` starts with `Waiting on`). `archived` is terminal (`worklog archive`).
- **Trailer authority:** `Worklog-Slug:`, `Worklog-Status:`, and `Worklog-PR:` git trailers are authoritative over frontmatter caches. Prefer `worklog checkpoint` and `worklog autosave` over hand-rolled commits.
- **Sync discipline:** never `git rebase`, `git pull --rebase`, or force-push during normal sync (only explicit maintenance ops like `log-compact.sh` / `cache-purge.sh`).

## Paths and environment

Use the installed `worklog` command from this vault or set `WORKLOG_REPO`.
Select the clone's environment before running helpers. Namespace comes from
`WORKLOG_LDAP`, `WORKLOG_NS`, clone Git config, Git email, then `$USER`.
Use `worklog preamble --light` for a local roster without a pull or cache rebuild.
The skill owns when to use the other preamble flags.

## Codex / CLI `worklog` command surface

When the user begins a message with `worklog <subcommand>`, treat it as an agent workflow request. Use compiled commands for deterministic steps. Codex uses `update_plan` for tracker actions:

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

- Save and archive with `worklog checkpoint`, `worklog autosave` and `worklog archive`.
- Read with `worklog context`, `worklog status` and `worklog search`.
- Validate with `worklog lint`; set up hooks with `worklog install-hooks --write`.
