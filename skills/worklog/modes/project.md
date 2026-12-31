# Mode: `project`

Multi-task projects with declaration-order sequencing, `depends_on:` dep graph, and per-task advisory mutex (file-based, session-id arbitrated). Design lives in the `worklog-project-mode` task; this file is the dispatch surface.

## Ownership split (`worklog` vs `fleet board` vs `bridge/*.md`)

- **`worklog` (`project` mode):** durable *why*, architectural decisions, specs, postmortems, multi-day roadmap, and standalone non-fleet multi-task coordination.
- **`fleet board`:** short-lived execution status, dependencies, ownership, and priority for fleet-managed work — prefer `fleet board` over `project.sh` claims/mutexes when running inside `fleet`.
- **`bridge/*.md`:** thin respawn pointer (`worklog_slug`, `card_id`, `branch`, `git_head`, 3-line next action — target `<= 1 KiB`, hard cap `3,072 B`).

**Preamble:** skip for supported `--dry-run` requests (`new`, `add-child`,
`claim`); use the configured Worklog environment and explicit LDAP directly.
Even a minimal preamble can create a namespace, and full preamble can autosave.
Otherwise use minimal for `list`, `verify`, `next`; full for `new`, `add-child`,
`claim`, `release`, `reap`. The driver validates its inputs. Follow
`references/preamble.md` for environment and pull-first rules; do not repeat a
preamble already completed in this session.

## Subcommands

| Form | Notes |
|---|---|
| `worklog project new <slug> --goal=... --objective=... [--repos=a,b] [--stale-after=30m] [--dry-run]` | Read tasks-JSON on stdin (preferred) or `--tasks-json=...`. Writes the `kind: project` parent + child stubs. `--dry-run` prints the would-be files. |
| `worklog project add-child <project> <child> [--kind=impl] [--title="..."] [--depends-on=a,b] [--repos=owner/repo] [--dry-run]` | Add child stub and parent membership in one commit; idempotent. `--dry-run` prints the plan without those writes. |
| `worklog project next <slug> [--json]` | Print first claim-eligible child (deps satisfied + not held by a different session). `--json` emits structured JSON. Exit 1 with reason if nothing eligible. |
| `worklog project claim <child-slug> [--dry-run]` | Claim a task. Pre-commit arbitrates: rejects if on-disk claim is non-stale + different session. `--dry-run` returns `CLAIM_OK` / `LOCKED_BY=<holder>` / `STALE=...` without writing. |
| `worklog project claim next <slug>` | Combo: `next` then `claim`. Walks past locked tasks. |
| `worklog project release <child-slug>` | Clear your own claim. Idempotent. |
| `worklog project reap [--session=<id>] [--stale=<dur>]` | Clear claims whose heartbeat is stale (default 30m). With `--session=<id>` cascades — clears every task that session holds. |
| `worklog project verify <slug> \| --all` | Dep cycles, parent_slug ↔ tasks consistency, orphan claims. Exit `0`/`1`/`2` for clean/warnings/errors. |
| `worklog project list` | Projects + child task rollup (`<slug>  [<status>]  (N tasks: <status counts>) held=K`). |

## Tasks-JSON shape

Each task is a `{slug, [title], [kind], [depends_on], [repos]}` object:

```json
[
  {"slug": "foo", "kind": "impl"},
  {"slug": "bar", "kind": "impl", "depends_on": ["foo"]},
  {"slug": "baz", "kind": "impl", "depends_on": ["foo"]}
]
```

Children inherit the project's `--repos` unless they declare their own. `depends_on:` lives only in the parent's `tasks:` block — child stubs do **not** carry a top-level `depends_on:`.

## Workflow

1. `worklog project new <slug> --goal=... --objective=... --repos=<owner>/<repo-a>,<owner>/<repo-b> < tasks.json` — paraphrase a `/stacking-strategy` (`<owner>/<repo>` repo) output into the JSON shape, or hand-write for non-code work.
2. `worklog project next <slug>` — pick the next eligible child.
3. `worklog project claim <child-slug>` — take the lock (one-line commit with `Worklog-Claim:` trailer).
4. Work the task; `worklog checkpoint <child-slug>` advances frontmatter `heartbeat_at:` automatically.
5. `worklog archive <child-slug> --reason=shipped --summary=...` when done (clears the claim, marks status archived).
6. `worklog project next <slug>` again → next eligible.

When the whole conversation dies mid-task, claims clear automatically after `mutex.stale_after` (default 30m) on the next `worklog project reap`.

## Cross-host (Claude Code + Codex + Cursor)

Session ID resolution per host (`bin/_lib.sh::resolve_session_id`):

| Host         | source                                                                                  |
|--------------|-----------------------------------------------------------------------------------------|
| Claude Code  | `$CLAUDE_CODE_SESSION_ID` (propagates to sub-agents unchanged — verified 2026-05-12)    |
| Codex CLI    | `$CODEX_SESSION_ID` / `$OPENAI_SESSION_ID` if set, else machine UUID                    |
| Cursor       | `$CURSOR_SESSION_ID` if set, else machine UUID                                          |
| Fallback     | UUID persisted at `~/.config/worklog/session-id` (per-machine, coarse)                  |

Parent + N Claude Code sub-agents share one session ID — same-session re-claim is idempotent; sub-agents don't collide with their parent. Cross-host (Claude ↔ Codex on the same machine) goes through `flock` + pre-commit arbitration.

## Output / writes

- `new` writes 1 project file + N child stubs in one atomic commit (subject `<slug>: create project`, per-child `Worklog-Slug:` trailers). Auto-syncs `tasks:` → `related:` block on the project so cross-task lint resolves clean.
- `claim` writes a single commit modifying one child task's frontmatter `claim:` block, with a `Worklog-Claim:` trailer.
- `release` / `reap` clear `claim:` and emit `Worklog-Release:` / `Worklog-Reap:` trailers respectively.

## Acceptance / tests

`tests/project/test_phase{1,2,3}.sh` are the canonical e2e harness:

- Phase 1: 3-task A→B→C chain walks via `next` + `archive`.
- Phase 2: two distinct session IDs claim distinct tasks; stale claim reaped after `mutex.stale_after`.
- Phase 3: `verify --all`, `list`, stacking-strategy markdown parser, Cursor fallback UUID.

## Out of scope (deferred)

- Extra work mid-run (a rereview after HEAD moved, a later wave) goes through `worklog project add-child <project> <child> [--kind=] [--depends-on=]`, which writes the child stub and the parent's `tasks:` entry in one commit and is idempotent, so a re-running scheduled job is safe on pass 2. A pre-declared `*-r2` child at `project new`, or a new wave project, remain fine. Do not hand-write a standalone task with `project:` set without declaring it in the parent's `tasks:` block: `verify` checks both directions and exits 2 on either a missing file for a declared entry or an undeclared task pointing at the project.
- Mechanical `/stacking-strategy` markdown parser (`"$WORKLOG_BIN/_stacking_strategy_parser.py"`) is **prompt-invoked** (zero code callers; tested in `tests/project/test_phase3.sh`). Do not rename or delete it while `project.sh` is frozen (ADR-0010). `project new` doesn't invoke it automatically — run it from prompt instructions or paraphrase into JSON. Wire it in when the manual paraphrase step bites.
- Phase 2 mutex acceptance tests pass; real cross-host (Claude ↔ Codex concurrent on one host) hasn't fired yet. Watch for the first contention.
