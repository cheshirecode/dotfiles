# Mode: `context`

Pure dispatch. Read-only.

```bash
(cd "$WORKLOG_REPO" && worklog context <slug> --tracker=<active-host> "$@")
```

Pass-through flags: `--for=resume|review|compact` (default `resume`), `--format=markdown|json`, and `--tracker=none|claude|codex|cursor|all`. Select the current host explicitly; use `none` for an unknown host. Direct script calls default to `none`; `all` retains the multi-host compatibility view. Follows `Worklog-Previous-Slug:` through renames; locates the file under `people/$LDAP/{active,archive}/`.

For resume Markdown with at least three open items, verify linked work before hydrating the selected tracker. Drop completed items and deduplicate against the existing tracker. Claude uses the `TaskCreate` argument objects; Codex uses `update_plan` when available; Cursor uses its native tracker. Hydrate only verified surviving items. Compact, review, JSON and `--tracker=none` do not contain a tracker snippet and require no hydration step.

Compact mode runs offline and emits one evidence commit, at most five current open items, the omitted item count and a recovery path. Both compact formats carry source content identity and generation and expiry timestamps. JSON uses `worklog-context/v1`. Resume and review Markdown cap the task body at 8000 characters and append the omitted character count with the task path. JSON retains the full body and work items.

Resume and review take PR numbers from Git trailers for the exact task slug. Without an applicable PR trailer, they use cached frontmatter links. Enrichment uses `pr_repos`, exact body URLs or one unambiguous task repository. If a link is ambiguous or a provider query fails, the pack still includes local context and reports the enrichment outcome.

Render the script's main output verbatim.

## Reuse and prompt caching

The compact pack is a retrieval index: read the task's accepted decisions and
constraints before dispatch or mutation. An omitted body is not an empty contract.
`content_sha256` identifies the task text; timestamps describe pack generation and
expiry, not when external evidence was verified. Refresh an expired pack and
recheck affected evidence when source, authority or acceptance criteria change.

Keep reusable instructions, tool schemas and shared decisions in a stable order
before task-specific input. Compact projections already put clock fields last;
retain that suffix, including expiry. Do not strip freshness or pad instructions
to pursue cache hits. A matching task hash alone cannot authorize a write or reuse
an old PR verdict. Worklog's derived cache is separate from provider prompt caches.

[OpenAI](https://developers.openai.com/api/docs/guides/prompt-caching) and
[Claude](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
reuse matching prefixes subject to model, settings, boundaries and retention.
Configure breakpoints only through an available, authorized host/API surface;
stable text alone does not prove a cache hit. Preserve host-managed history.
Report provider cache-read/write usage when exposed; otherwise report payload size
and prefix stability as offline checks. Compare total task input/output, retries,
latency and accepted outcomes, not only worker input or cache-hit rate.
