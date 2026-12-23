# 0005: Cross-platform, WSL2, and XDG isolation

Status: Accepted.

## Context

`fleet` runs primarily inside WSL2 Ubuntu alongside macOS and standard Linux hosts. An isolated rehearsal against `herdr-core 0.1.23` and cross-platform audit surfaced six concrete environment nuances that break naive scripts:

1. **Unapproved `.envrc` aborts child launch**: `hc` children inherit no direnv hooks. Calling `direnv exec` blindly on an unapproved `.envrc` exits non-zero and kills the child before the agent starts.
2. **CRLF (`\r\n`) config files**: configs edited on Windows side or synced across OSes leave trailing `\r` characters that break harness lookup and model IDs.
3. **Spaces in `PATH` and repository paths**: WSL2 includes `/mnt/c/Program Files/...` in `PATH`, and user directories may contain spaces.
4. **`git worktree add` stdout/stderr noise**: `"Preparing worktree (new branch ...)"` pollutes combined output and breaks `--json` parsing.
5. **Non-systemd WSL2 (`XDG_RUNTIME_DIR` unset)**: minimal WSL2 distros may omit `XDG_RUNTIME_DIR`.
6. **XDG compliance & Unix socket limit**: tools must respect `XDG_CONFIG_HOME` / `XDG_STATE_HOME`, and isolated test harnesses hit the 107-byte Linux Unix domain socket path limit if `XDG_RUNTIME_DIR` points inside a deep directory.

## Decision

1. Follow XDG Base Directory paths everywhere:
   - Config: `${HERDR_FLEET_CONFIG:-${XDG_CONFIG_HOME:-~/.config}/herdr-fleet/config}`
   - State: `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/`
   - Templates: `${HERDR_TEMPLATE_DIR:-${XDG_CONFIG_HOME:-~/.config}/herdr-core/templates}`
2. Strip trailing `\r` and whitespace cleanly when parsing config lines.
3. Before running `direnv exec`, scrub `DIRENV_DIFF`, `DIRENV_DIR`, `DIRENV_WATCHES`, and `DIRENV_FILE` and inspect `direnv status`. Only wrap with `direnv exec` when output contains `Found RC allowed 0`; otherwise print a warning to stderr and exec the harness directly.
   - Look for `.envrc` in `$PWD`, then the git repository root. For `opencode`, also fall back to `${HERDR_DOTFILES_DIR:-}`, `~/projects/dotfiles`, `~/Documents/oss/dotfiles`, or `~/dotfiles` so `{env:...}` MCP paths resolve.
4. Pass `--quiet` to `git worktree add` and separate stdout from stderr in subprocess calls so `--json` output is always strict JSON.
5. Use argument slices (`os/exec`) everywhere—never shell-interpolate paths, task bodies, or worktree locations.
6. In isolated test rehearsals, allocate a short temporary `XDG_RUNTIME_DIR` (e.g. `/tmp/hfr.XXXXXX`) and short `HC_SESSION` to stay well below the 107-byte socket path limit.

## Alternatives and consequences

- **Hardcoded `~/.config/...` paths**: breaks isolated test sandboxes and custom XDG setups.
- **Blind `direnv exec`**: turns an optional `.envrc` warning into a hard startup crash for the agent.
- **Shell scripts with Bash 4+ syntax**: earlier bash versions failed on macOS `/bin/bash` 3.2 (`${val: -1}`). Moving to Go eliminates shell-dialect drift entirely.

## Evidence / History

- Live isolated `herdr-core 0.1.23` rehearsal (`28 pass, 0 fail`): verified `XDG_CONFIG_HOME`, CRLF config, unapproved `.envrc` fallback, spaces in `PATH`/`--cwd`/worktrees, clean `--worktree --json`, and unset `XDG_RUNTIME_DIR`.
- `AGENTS.md`: `direnv exec` test rule (scrubbing `DIRENV_*` and status codes `0`/`1`/`2`).
