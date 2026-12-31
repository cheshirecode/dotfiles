# Mode: `lint`

Pure dispatch. Read-only (except `--fix-related`).

**Env prerequisite (no-preamble mode):** requires `WORKLOG_REPO` (cwd or env) and the installed `worklog` command. Prefer `direnv exec "$WORKLOG_REPO" worklog lint …`.

```bash
cd "$WORKLOG_REPO" && worklog lint "$@"
```

Pass-through flags (see `worklog lint --help`): `--cross-task`, `--fix-related`, `--file=<path>`, `--format=markdown|json`, `--okf`.

`--fix-related` writes (auto-stubs `related:` entries from body slug mentions); everything else is read-only. Render output verbatim. Exit code propagates.

Schema + check details live in `docs/protocol.md` § Lint rules — only consult when a check fails and you need to understand *why*.
