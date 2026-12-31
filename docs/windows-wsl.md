# Windows worker over herdr

How a fresh session in this checkout runs coding agents on the Windows box
through herdr (`hc`/`fleet`). The wrapper is `bin/windows-worker.sh`; the
machine-specific values arrive through the environment, never through this
repo:

| Variable | Meaning |
| --- | --- |
| `WINDOWS_SSH_HOST` | ssh Host alias reaching the box (`~/.ssh/config`, machine-local) |
| `WINDOWS_WORKER_HOME` | Windows cwd for spawns, e.g. `C:/Users/<user>` |
| `WINDOWS_WORKER_NAME` | machine name inside `hc` (default `win`) |
| `WINDOWS_WORKER_BRIDGE_PORT` | worklog-mcp bridge port (default 8327) |

`bin/env-secret.sh` and `with-secrets.sh` are for credentials; these values
are identifiers, so they belong in the per-clone `.envrc` (untracked), same
split as `WORKLOG_REPO`. `bin/leak-guard.sh --tree` rejects any tracked file
that names the real user or host.

**Staleness statement:** every claim below was true on 2026-12-24 for the
box this checkout was written on (Windows build 26300, hc 0.1.23). Nothing
here is checked automatically; the fixture tests cover only the script's
pure logic. Re-verify each bullet before relying on it.

## Facts outside code

- **`--cwd` must be a Windows path.** `fleet run --on win --cwd <path> --`
  sends the caller's Linux cwd if `--cwd` is not given (or given as a POSIX
  path) and the spawn fails with "os error 267". `spawn-dumb`/`spawn-oc`
  always pass `$WINDOWS_WORKER_HOME`.
- **Dumb terminals:** `powershell -NoExit -NoProfile` stays alive when
  spawned this way; `cmd /K` exits immediately. That is why `spawn-dumb`
  defaults to powershell.
- **The `.cmd` shim splits quoted argv.** A prompt passed as a quoted
  argument through the Windows `opencode` shim gets split. `spawn-oc`
  therefore writes a launcher file (one line: `opencode -p "<prompt>"`,
  with `"` escaped as `\"`, `%` doubled) via scp to
  `$WINDOWS_WORKER_HOME/<name>.cmd` and spawns `cmd /c` on it.
  Non-interactive `opencode run`/`-p` works on the box and can call MCP
  tools (verified 2026-12-24, opencode v2.6.7 on PATH as `oc.cmd`).
- **Spaces are per-core.** A tab spawned `--on win` is adopted into a
  mirrored space with the same id on the win core; that mirrored space was
  renamed "windows" in the win core's herdr-app doc. The WSL-side "windows"
  space that `fleet layout new-space` created is stale and empty — do not
  spawn into it.
- **The quota-modal lesson:** when the provider quota modal is showing,
  agy spawns fail closed. Use `--harness opencode` for spawns until the
  modal is reset. (Source: the 2026-12-24 outage run's spawn-verification
  lesson.)

## worklog-mcp bridge (the fragile part)

The Windows box has no node and no git, so `worklog-mcp` cannot be installed
there. The Windows opencode instead reaches an MCP server served **from
WSL** over streamable HTTP; WSL2 localhost-forwarding makes the WSL
`127.0.0.1` port reachable from Windows.

One-time Windows-side config: the Windows `opencode.json` needs a remote mcp
entry — `{"type":"remote","url":"http://127.0.0.1:8327/mcp","enabled":true}`
(a `.bak` of the file exists on the box). That edit is on the box, not here.

Start/stop/smoke through the script (it owns the pidfile and log):

```
bin/windows-worker.sh bridge-up      # manual path; superseded by the unit
bin/windows-worker.sh bridge-smoke   # ok / broken / down
bin/windows-worker.sh bridge-down
```

### Persistence: the systemd user unit (deployed-fact)

The unsupervised gap is closed by a systemd USER unit,
`~/.config/systemd/user/herdr-worklog-bridge.service`, **deployed and live
on the WSL side as of 2026-12-24** (enabled via `default.target.wants`).
`bin/windows-worker.sh bridge-install` writes and enables exactly this unit;
`bridge-uninstall` disables and removes it.

- ExecStart calls the **global** supergateway binary (installed once with
  `npm i -g`), not `npx`: absolute path under the node bin dir
  (`<node-dir>/supergateway`).
- **The status-127 lesson:** supergateway's bin uses `#!/usr/bin/env node`,
  and the systemd user manager has no nvm shim on PATH — without an
  `Environment=PATH` line carrying the node bin dir the service dies with
  status 127. The unit pins both the ExecStart path and the PATH
  environment to the current node version; **a node upgrade re-pins them**
  (re-run `bridge-install`).
- `systemd-analyze verify` on the unit is the static gate; it passed on
  2026-12-24.
- Verified live: `enable --now` active, health endpoint 200, and a
  `kill -9` of the MainPID was followed by an automatic restart with the
  endpoint 200 again — that restart behavior is the reboot proxy.
- **Honest limit: an actual machine reboot was NOT performed.** The unit is
  expected to survive one because it is enabled, but that expectation is
  untested; treat a first real reboot as the confirmation run.

### The Windows side (deployed-fact)

`HerdrCoreStart`, a scheduled task (`onlogon`), runs
`C:\Users\<user>\herdr-core-start.cmd`, which runs `hc.exe server start`.
Machine-local config on the box; not managed from this repo. With that in
place `register` and a spawn were verified idempotent against the live
core.

What `bridge-up` runs, so nothing is magic:

```
setsid npx -y supergateway \
  --stdio "node <dotfiles>/packages/worklog-memory-mcp/server.js" \
  --outputTransport streamableHttp --host 127.0.0.1 --port 8327
# env: WORKLOG_REPO=<vault clone>  WORKLOG_BIN=<dotfiles>/packages/worklog/bin
```

**The bridge as started by `bridge-up` is NOT supervised and NOT
reboot-persistent** — that is what the systemd unit above replaces. After a
WSL or machine restart, restart the service (or run `bridge-up` again if the
unit is not installed). `spawn-oc` checks bridge health first and refuses
with an explicit `bridge down` state (exit 3) rather than spawning an oc
worker that silently lacks worklog-mcp.

## Registration

`bin/windows-worker.sh register` is idempotent: it reads `hc machine ls`,
classifies ok / broken / absent / unknown, and only runs
`hc machine add $WINDOWS_SSH_HOST --name win --install` in the absent state.
The first install puts hc on the box at
`C:/Users/<user>/AppData/Local/Programs/herdr-core/`; the core runs live
after first use.
