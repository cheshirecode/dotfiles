# Mode: `sync`

One command handles every save path. Pick the first applicable in order; stop there.

## Non-interactive guard

An explicit slug always takes step 1. If `$CLAUDE_CODE_SESSION_ID`, `$CODEX_SESSION_ID`, `$CURSOR_SESSION_ID`, or `$OPENAI_SESSION_ID` is set, or stdin lacks a TTY, skip conversation-WIP detection in step 2. Continue to the dirty-tree or clean check.

## Precedence

1. **Explicit slug.** If the user said `/worklog sync <slug>` (or named a slug in the accompanying message), route to `worklog checkpoint <slug>` with any flags they passed (`--status=X`, `--next="..."`, `--pr=N`, `--rename=OLD`). **Archive intent** ("archive", "shipped", "merged", "done", "superseded") → `worklog archive <slug> [--pr=N] [--reason="..."] [--summary="..."]` instead.

   On archive: **always generate a 2–3 line `--summary`** before invoking the script. Scan the task body for the outcome, the key invariant, and what's left open; collapse into prose. The script **refuses with exit 2** if `--summary` is absent (bypass: `WORKLOG_ARCHIVE_NO_SUMMARY=1`; orphan-children bypass: `WORKLOG_ARCHIVE_FORCE=1`). The field lands in frontmatter as `summary:` — grep-browsable without opening the file.

   **After the checkpoint or archive succeeds**, hydrate the in-session tracker for the touched slug's still-unchecked `## Next` items (per AGENTS.md § In-session progress visibility): `TaskCreate` for Claude Code, `update_plan` for Codex, canvas todo for Cursor. Skip if there are ≤2 unchecked items remaining (single-step or trivial) or if the slug just got archived (terminal). Request resume Markdown with the active host's explicit `--tracker` flag and follow [context mode](context.md). A bare context call omits the snippet.

   Done.

2. **Conversation WIP with no task file.** Survey:
   - Conversation context: what task(s) is this session mid-way through? Is there a clear slug candidate?
   - Sibling repo (`$PROJECTS_DIR/<repo>` for each repo in scope): `git status`, `git diff --stat`, `gt log` on non-default branches.
   - `gh pr list --author @me --state open` — any PR whose URL doesn't appear in any active task file.

   Classify each finding:
   - `[new]` — no task file; code/diff/PR exists.
   - `[existing]` — tracked; only needs a frontmatter refresh.
   - `[proposal]` — idea in conversation with no code; `kind: proposal`, `status: draft`.

   **Report and wait for confirmation** before writing. Never silently create task files.

   On confirmation:
   - Before creating or hand-editing a task, read the [task protocol](../references/protocol.md). Check the vault's `AGENTS.md` if the reference leaves an edge case unresolved. Skip this read for an existing-slug checkpoint that only invokes a helper.
   - For `[new]`: **prior-art grep first.** Before writing the task body for any new task that locks decisions on a shared surface (GCS paths, nginx config patterns, skill-flow conventions, worklog protocol changes), run `worklog related-search <surface-keyword>...` and `worklog related-search --projects`. Declare matches in `related[]`; reuse an existing `project:` value if one fits. A 5-second grep here prevents minutes-to-days of unwinding a wrong-by-disagreement decision later. Then write `people/$LDAP/active/<slug>.md` per AGENTS.md template; commit `<slug>: create (backfilled)`. Slug per the grammar in AGENTS.md (`eng-<N>-<desc>` if Linear ID known, else bare `<desc>`; no `wip-` prefix).
   - For `[existing]`: `worklog checkpoint <slug> [--status=X] [--next="..."]`.
   - For `[proposal]`: create with `kind: proposal`, `status: draft`, Context opening `Follow-on from <parent-slug>.`; append a `## Notes from cheshirecode` pointer to the parent if active.

3. **Uncommitted `_worklog` edits.** If `git -C $WORKLOG_REPO status --porcelain` is non-empty and the above produced nothing actionable, run `worklog autosave`.

4. **Clean.** Report "nothing to sync" and exit.

## Output

Terse. One line per action taken, plus the short SHA pushed.

```
sync:
  checkpoint   eng-1515-stack   (status → in-review)
  backfilled   pillbutton-style-merge  (new)
  autosave     _worklog         snapshot 2026-04-19T14:22:01-0700
pushed at <short-sha>
```

## Lint warnings during sync

`worklog checkpoint` runs `worklog lint --file=<path>` softly on every save and prints any errors / warnings to stderr (it never blocks the checkpoint; bypass with `WORKLOG_NO_LINT=1`). Treat that output as **advisory**:

- Surface the warnings to the user briefly (don't swallow them) — they often point at FSM drift, missing relations, or YAML shape problems that future tooling will trip on.
- Do **not** retry, revert, or block the sync because of lint output. The commit is already pushed by the time you see it.
- **Advisory lint output is not the same as a checkpoint refusal.** `checkpoint.sh` has two hard pre-commit exits, and on either one *nothing was committed or pushed* — fix and re-run: **exit 1** = staged paths outside the slug's scope (re-run with `--include=<path>` per path that belongs with this slug, or `git restore --staged <path>`); **exit 2** = `--status=blocked` without a `Waiting on ...` next_action (supply `--next="Waiting on <who or what>"`). Never read a non-zero exit as advisory.
- **`WORKLOG_CHECKPOINT_FORCE=1` is the one-shot bypass for the exit-1 guard, and the last resort.** Use it only for a deliberately multi-purpose commit, as an explicit, stated-reason override — reach for separate commits, `--include=<path>`, or `git restore --staged <path>` first, in that order (`checkpoint.sh`'s own refusal message lists them that way). Callers must not present the forced form as their default. This skill owns these semantics; other skills route here rather than restating them.
- For deeper drift checks (stale review, undeclared body refs), suggest `worklog lint --cross-task` — opt-in, slower, intended as a periodic sweep before archive.
