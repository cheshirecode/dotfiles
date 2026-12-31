# Mode: `status`

Pure dispatch. Read-only.

```bash
cd "$WORKLOG_REPO" && worklog status "$@"
```

Pass-through flags (see `worklog status --help`): `--since=<date>`, `--author=<git-author-local-part>`, `--project=<slug>`, `--slug=<slug>`, `--format=markdown|grouped|json`, `--include-meta`.

Render output verbatim. JSON output → hand back unwrapped.
