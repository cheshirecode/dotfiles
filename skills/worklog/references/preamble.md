## Environment bootstrap contract

Run helpers from a shell that has the target clone's environment loaded. Prefer `direnv exec "$WORKLOG_REPO" ...` when the clone has `.envrc`; direct `source` is only safe for plain shell exports and may fail on direnv helpers such as `source_up`. Required shape:

- Use `WORKLOG_REPO` to select a vault explicitly, or run from inside a clone
  containing `people/`. If the resolver cannot locate a vault, follow its
  instruction to set `WORKLOG_REPO` or enter the clone. Init can bootstrap one.
- Install the compiled command with `bin/install-worklog.sh --cli-only` from
  the dotfiles root. An explicit `WORKLOG_BIN` can still override its helper directory.
- Namespace resolution uses `WORKLOG_LDAP`, then `WORKLOG_NS`, then the clone's
  `worklog.namespace`, Git email, and `$USER`. Clear inherited overrides when
  switching vaults. Command help needs no vault environment.

## Preamble

With the clone environment loaded through direnv:

```bash
vault=/absolute/path/to/_worklog
(cd "$vault" && direnv exec . worklog preamble --light)
```

Use the resolved clone path. Without `.envrc`, enter the clone and run
`worklog preamble --light` after selecting its environment. Use the mode's flag:

| Flag | Effects |
| --- | --- |
| `--light` | Read the roster from fresh kernels or raw task files. Skip kernel rebuild, autosave and pull. |
| `--minimal` | Also rebuild missing, stale or mismatched kernels. Skip autosave and pull. |
| `--full` | Also check for dirty work before a rate-limited pull. Autosave can commit and push before that pull. |

All flags can create a missing namespace. Output includes `LDAP=`,
`PROJECTS_DIR=`, `NAMESPACE=`, `PULL=` and a roster of up to 15 active tasks.
Skip repeating the preamble in the same session.

### Tracker hydration (after preamble)

If the roster is sufficient, skip hydration. For a selected task, follow
[context mode](../modes/context.md): request `worklog context <slug> --for=resume --tracker=<active-host>`,
verify open items, and deduplicate before updating that host's available tracker.
Use `--tracker=none` when no tracker is available. Do not load the full kernel
cache for one task or assume every context format includes tracker instructions.

Open the vault's `docs/cheatsheet.md` for semantic search filters, project flags, or SQL helper details.
