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

In this monorepo, `packages/worklog/SKILL.md` and `packages/worklog/references`
are symlinks to `../../skills/worklog/` so legacy skill-root relative paths
keep resolving. If you copy `packages/worklog/` standalone outside the
monorepo, those two symlinks dangle unless `skills/worklog/` is copied
alongside or resolved from an installed skill root.

Run `bash tests/run.sh fixtures` for routine regressions and
`bash tests/run.sh worklog-skill` for disposable vault bootstrap and E2E
checks. Run `bash packages/worklog/tests/run.sh` for the full shell fixture
suite, or invoke the affected Worklog fixture directly. The `packages`
lane runs `go test` and `go vet` and exercises the installed command in a
disposable home.
