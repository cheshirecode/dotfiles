# Platform notes

Read when the install or connection fails, on Linux/headless/CI, or before a
first connection on a new machine.

## macOS

Enable remote debugging manually at `chrome://inspect/#remote-debugging`.
Approve the connection in Chrome. For `browser-use mac-approve`, the terminal
app needs Accessibility permission. Restart the app after a new grant.

## Linux

For Snap Chromium run `browser-use doctor --fix-snap` and review the fix.
Without a display, use an authorized remote browser via `BU_CDP_WS`.
Keep connection details private.

## Sandbox testing (either OS)

The installer never needs to touch the host:

```bash
export SANDBOX="$PWD/.bu-sandbox"
mkdir -p "$SANDBOX/home"
HOME="$SANDBOX/home" \
UV_TOOL_DIR="$SANDBOX/uv-tools" \
UV_TOOL_BIN_DIR="$SANDBOX/uv-bin" \
bash bin/install-browser-use.sh
PATH="$SANDBOX/uv-bin:$PATH" bin/bu --version
```

Everything — binary, vendor skill registration, browser-harness state — lands
under `$SANDBOX`. Delete the directory to uninstall the test completely.

## Windows

Unsupported natively. Run inside WSL2; the installer refuses with exit 1 and
names WSL.

WSL2 with the browser on the Windows side: Chromium binds CDP to `127.0.0.1`
only (`--remote-debugging-address` is ignored in headful mode), so WSL
reaches it through the gateway. One-time elevated-PowerShell setup on
Windows:

```powershell
netsh interface portproxy add v4tov4 listenaddress=0.0.0.0 listenport=9223 connectaddress=127.0.0.1 connectport=9222
netsh advfirewall firewall add rule name="WSL Brave CDP" dir=in action=allow protocol=TCP localport=9223
```

Then relaunch the browser with `--remote-debugging-port=9222` and use `bu`
normally: the wrapper probes `<gateway>:9223` (portproxy lane), then
`localhost:9222` (mirrored networking), exports `BU_CDP_URL`, and prints one
`wired` line. The gateway IP changes across WSL restarts; the wrapper
re-resolves it per invocation. Remove the proxy with
`netsh interface portproxy delete v4tov4 listenport=9223` when done.

## Still broken

`browser-use --doctor` classifies: `chrome running` FAIL → open Chrome or use
a cloud browser; `daemon alive` FAIL → the toggle above, Chrome closed, or an
unreachable CDP endpoint (check the log under
`${XDG_CONFIG_HOME:-~/.config}/browser-harness/tmp/`). `--doctor` also prints
when an update is available: `browser-use --update -y` (or re-run the
installer, which always upgrades).
