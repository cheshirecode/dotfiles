# Worklog

Worklog reads and updates a Git-backed journal. The Go command in
`cmd/worklog` dispatches to the Bash and Python helpers in `bin/`. It passes
their arguments, input, output and exit status through unchanged. The package
also owns the task schema, vault templates, Git hooks and runtime tests.

## Install and run

```sh
bin/install-worklog.sh --cli-only
worklog help
direnv exec "$WORKLOG_REPO" worklog status
direnv exec "$WORKLOG_REPO" worklog project next my-project --json
```

The installer requires Go 1.24 or newer and puts the command in
`~/.local/bin` by default. It links the executable to the package helper path
at build time. Rerun the installer after moving the checkout. Runtime
dependencies include Bash, Git, Python 3.10+ and PyYAML. Some commands use
`jq`, `rg`, `direnv`, forge CLIs, SQLite tooling, or optional semantic
search dependencies.

Load the target clone's environment before invocation. The helpers continue to
resolve the vault from `WORKLOG_REPO` or a vault working directory, and use the
clone's existing namespace and author settings. The package contains no
journal data or identity configuration.

## Agent skill and existing integrations

[The Worklog skill](../../skills/worklog/SKILL.md) routes agent modes,
collects user decisions, and hydrates the session's tracker. It uses the
binary for deterministic steps. For example, the skill's `sync` mode
chooses among `worklog checkpoint`, `worklog archive` and `worklog autosave`.
The CLI runs without the skill.

The old `skills/worklog/bin` path resolves to this package, including through
existing skill-root symlinks. Existing hook settings and shells can continue
using that path. A caller can still set `WORKLOG_BIN` to a specific helper
directory. Direct integrations such as the MCP server and Git hooks use
package helpers where they need the script or hook interface. This preserves
the existing read, write and dry-run semantics and supports existing vaults
without rewriting their files.

Run `bash tests/run.sh fixtures` (or `bash packages/worklog/tests/run.sh`) for
Worklog's full fixture suite, and `bash tests/run.sh worklog-skill` for the
E2E and context checks. The `packages` lane runs `go test`/`go vet` on
`cmd/worklog` and exercises the installed command in a disposable home.
