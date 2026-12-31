## Environment bootstrap contract

Run helpers from a shell that has the target clone's environment loaded. Prefer `direnv exec "$WORKLOG_REPO" ...` when the clone has `.envrc`; direct `source` is only safe for plain shell exports and may fail on direnv helpers such as `source_up`. Required shape:

- `WORKLOG_REPO` points at the live data repo (`.../_worklog`). **Required for all modes except `help` and `init`.** If no vault resolves (env unset and cwd not inside a clone), `init` runs its bootstrap path ([init bootstrap](../modes/init.md#bootstrap--no-vault-on-this-machine-or-login)); every other mode errors with: `WORKLOG_REPO not set — run from a worklog clone or set it explicitly.`
- `worklog` is the compiled command from `packages/worklog`. Install it with `bin/install-worklog.sh --cli-only`. Existing `WORKLOG_BIN` overrides still select the helper directory.
- `WORKLOG_LDAP` is optional but authoritative when set; otherwise helpers read the clone's `git config worklog.namespace`, then git email, then `$USER`. The clone config is what a shell without direnv (hook, agent tool call) sees.
- `--help` paths must not require any of those variables to be set.

## Preamble — single call

```bash
vault=/absolute/path/to/_worklog
(cd "$vault" && direnv exec . worklog preamble --minimal)
```

Use the resolved clone path and substitute `--full` when the mode requires it.
For a clone without `.envrc`, run `worklog preamble --minimal` from that
clone after loading its environment.

The command emits `LDAP=`, `PROJECTS_DIR=`, `NAMESPACE=`, `PULL=` key/value lines plus a `### roster` block (top 15 active tasks by `last_updated`, one tab-separated line each). Both paths resolve LDAP and inspect the namespace/roster. Full mode additionally handles the rate-limited pull and dirty-tree autosave.

Skip re-invocation within the same session — preamble.sh is idempotent but the tool turns aren't free.

### Tracker hydration (after preamble)

If the roster is sufficient, skip hydration. For a selected task, follow
[context mode](../modes/context.md): request `worklog context <slug> --for=resume --tracker=<active-host>`,
verify open items, and deduplicate before updating that host's available tracker.
Use `--tracker=none` when no tracker is available. Do not load the full kernel
cache for one task or assume every context format includes tracker instructions.

Open the vault's `docs/cheatsheet.md` for semantic search filters, project flags, or SQL helper details.
