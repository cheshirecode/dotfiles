#!/usr/bin/env bash
# Windows worker operations for herdr: register, spawn, and the worklog-mcp
# bridge that a Windows opencode worker needs. See docs/windows-wsl.md for
# everything that cannot live in code (supergateway is unsupervised, the box
# has no node, the .cmd shim splits quoted argv, spaces are per-core).
#
# Every machine-local value arrives through the environment; nothing here
# names a real host, user or alias (bin/leak-guard.sh would reject it, and a
# clone on another machine would be wrong):
#   WINDOWS_SSH_HOST            ssh Host alias reaching the Windows box
#                               (required for register/spawn; the real value
#                               lives in the per-clone .envrc)
#   WINDOWS_WORKER_NAME         machine name inside hc (default: win)
#   WINDOWS_WORKER_HOME         Windows cwd for spawns, e.g. C:/Users/<user>
#                               (required for spawn-*)
#   WINDOWS_WORKER_BRIDGE_PORT  worklog-mcp bridge port (default: 8327)
#   HC_BIN / FLEET_BIN / SCP_BIN / CURL_BIN  tool overrides (tests stub these)
#
# States follow the repo rule that a diagnostic must separate absent from ok:
#   machine:  ok / broken / absent / unknown
#   bridge:   ok / broken / down / unknown ("down" is its own state; spawn-oc
#             refuses to run without the bridge rather than silently skipping
#             worklog-mcp)
#
# Tests: tests/herdr/test_windows_worker.sh stubs every tool on PATH; the
# live box is never touched from a test.

set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"

HC_BIN="${HC_BIN:-hc}"
FLEET_BIN="${FLEET_BIN:-fleet}"
SCP_BIN="${SCP_BIN:-scp}"
CURL_BIN="${CURL_BIN:-curl}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
MACHINE_NAME="${WINDOWS_WORKER_NAME:-win}"
BRIDGE_HOST="${WINDOWS_WORKER_BRIDGE_HOST:-127.0.0.1}"
BRIDGE_PORT="${WINDOWS_WORKER_BRIDGE_PORT:-8327}"
BRIDGE_URL="http://${BRIDGE_HOST}:${BRIDGE_PORT}/mcp"
BRIDGE_PID="${WINDOWS_WORKER_BRIDGE_PID:-${TMPDIR:-/tmp}/windows-worker-bridge.pid}"
BRIDGE_LOG="${WINDOWS_WORKER_BRIDGE_LOG:-${TMPDIR:-/tmp}/windows-worker-bridge.log}"

usage() {
  cat >&2 <<'USAGE'
usage: bin/windows-worker.sh <command>
  register                   idempotent hc machine add (four-state diagnostic)
  spawn-dumb <name> [prog]   spawn a durable terminal (default: powershell
                             -NoExit -NoProfile; cmd /K dies at spawn)
  spawn-oc <name> <prompt>   scp a launcher .cmd and run opencode with it
                             (refuses when the worklog-mcp bridge is down)
  bridge-up                  start the supergateway worklog-mcp bridge
  bridge-smoke               classify bridge health
  bridge-down                stop the bridge
  bridge-install             install + enable the systemd user unit (persistence)
  bridge-uninstall           disable + remove the unit
  status                     machine + bridge states in one line each
USAGE
  exit 2
}

# --- classification (pure; tests source them via WINDOWS_WORKER_LIB_ONLY) ---

# classify_machine <json-on-stdin> <name> <target> -> ok|broken|absent|unknown
#   ok      machine found, target matches, state connected
#   broken  machine found but wrong target or not connected
#   absent  no machine with that name (register's trigger to add)
#   unknown unparseable JSON or unexpected shape
classify_machine() {
  # The JSON arrives as an argument, not stdin: a heredoc body would
  # redirect stdin away from the caller's pipe.
  python3 -c '
import json
import sys

name, target, raw = sys.argv[1], sys.argv[2], sys.argv[3]
try:
    doc = json.loads(raw)
except ValueError:
    print("unknown")
    raise SystemExit
machines = doc.get("machines") if isinstance(doc, dict) else None
if not isinstance(machines, list):
    print("unknown")
    raise SystemExit
matches = [m for m in machines if isinstance(m, dict) and m.get("name") == name]
if not matches:
    print("absent")
    raise SystemExit
entry = matches[0]
if entry.get("target") == target and entry.get("state") == "connected":
    print("ok")
else:
    print("broken")
' "$1" "$2" "$3"
}

# classify_bridge_health <http-code> -> ok|broken|down
#   ok      endpoint answered (streamable HTTP answers 405 on a plain GET, so
#           any 2xx-4xx means something is listening and speaking HTTP)
#   broken  reachable but the server reports an error (5xx)
#   down    nothing listening or curl could not classify the response
classify_bridge_health() {
  case "$1" in
    ""|000) echo "down" ;;
    2??|4??) echo "ok" ;;
    5??) echo "broken" ;;
    *) echo "down" ;;
  esac
}

# cmd_escape <prompt> -> prompt safe inside a .cmd double-quoted argument.
# The Windows .cmd shim splits quoted argv, so the prompt travels inside a
# generated launcher file, one level of quoting: escape " as \" (the CRT sees
# a literal quote) and double % so cmd does not expand variables out of the
# prompt. A newline cannot be carried on one launcher line, so refuse it.
cmd_escape() {
  case "$1" in
    *$'\n'*|*$'\r'*)
      echo "cmd_escape: prompt contains a newline; pass a single-line prompt" >&2
      return 1
      ;;
  esac
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/%/%%/g'
}

# launcher_cmd <name> <prompt> -> the .cmd file body on stdout, rc 1 if the
# prompt cannot be carried.
launcher_cmd() {
  local escaped
  escaped="$(cmd_escape "$2")" || return 1
  printf 'opencode -p "%s"\n' "$escaped"
}

# --- live helpers ---

# machine_state -> ok|broken|absent|unknown (classify_machine over hc output)
machine_state() {
  local json
  if ! json="$("$HC_BIN" machine ls 2>/dev/null)"; then
    echo "unknown"
    return 0
  fi
  classify_machine "$MACHINE_NAME" "$WINDOWS_SSH_HOST" "$json"
}

require_host() {
  if [ -z "${WINDOWS_SSH_HOST:-}" ]; then
    echo "error: WINDOWS_SSH_HOST is not set; the ssh Host alias is" \
      "machine-local, set it in the per-clone .envrc" >&2
    exit 2
  fi
}

require_home() {
  if [ -z "${WINDOWS_WORKER_HOME:-}" ]; then
    echo "error: WINDOWS_WORKER_HOME is not set; it must be a Windows path" \
      "(e.g. C:/Users/<user>) or the spawn fails with os error 267" >&2
    exit 2
  fi
}

cmd_register() {
  require_host
  local state
  state="$(machine_state)"
  case "$state" in
    ok)
      echo "ok: machine '$MACHINE_NAME' registered (target $WINDOWS_SSH_HOST, connected)"
      return 0
      ;;
    broken)
      echo "broken: machine '$MACHINE_NAME' exists with the wrong target or is not connected; fix it by hand (hc machine ls)" >&2
      return 1
      ;;
    unknown)
      echo "unknown: could not read 'hc machine ls'; is hc installed and logged in?" >&2
      return 1
      ;;
  esac
  # absent: the one state register acts on. Re-verify after the add; the exit
  # code is the state the machine list actually reads back as. The add's own
  # output is captured so it cannot be mistaken for this script's report.
  if ! add_out="$("$HC_BIN" machine add "$WINDOWS_SSH_HOST" --name "$MACHINE_NAME" --install 2>&1)"; then
    echo "broken: hc machine add failed: $add_out" >&2
    return 1
  fi
  state="$(machine_state)"
  case "$state" in
    ok) echo "ok: machine '$MACHINE_NAME' registered (target $WINDOWS_SSH_HOST, connected)"; return 0 ;;
    *) echo "broken: add ran but the machine list now reads '$state'" >&2; return 1 ;;
  esac
}

cmd_bridge_state() {
  local code state
  code="$("$CURL_BIN" -s -o /dev/null -w '%{http_code}' --max-time 5 "$BRIDGE_URL" 2>/dev/null)"
  state="$(classify_bridge_health "$code")"
  printf '%s' "$state"
}

cmd_bridge_smoke() {
  local state
  state="$(cmd_bridge_state)"
  case "$state" in
    ok) echo "ok: bridge answering at $BRIDGE_URL"; return 0 ;;
    broken) echo "broken: bridge at $BRIDGE_URL returned a server error (5xx)" >&2; return 1 ;;
    down) echo "down: nothing answering at $BRIDGE_URL; run 'bin/windows-worker.sh bridge-up'" >&2; return 1 ;;
  esac
}

cmd_bridge_up() {
  if [ "$(cmd_bridge_state)" = "ok" ]; then
    echo "ok: bridge already up at $BRIDGE_URL"
    return 0
  fi
  if [ -z "${WORKLOG_REPO:-}" ] || [ -z "${WORKLOG_BIN:-}" ]; then
    echo "error: bridge-up needs WORKLOG_REPO and WORKLOG_BIN (exported by the per-clone .envrc)" >&2
    return 1
  fi
  : > "$BRIDGE_LOG"
  env WORKLOG_REPO="$WORKLOG_REPO" WORKLOG_BIN="$WORKLOG_BIN" \
    setsid npx -y supergateway \
    --stdio "node $REPO_ROOT/packages/worklog-memory-mcp/server.js" \
    --outputTransport streamableHttp \
    --host "$BRIDGE_HOST" --port "$BRIDGE_PORT" \
    >>"$BRIDGE_LOG" 2>&1 &
  echo $! > "$BRIDGE_PID"
  echo "note: supergateway started (pid $(cat "$BRIDGE_PID"), log $BRIDGE_LOG);" \
    "it is unsupervised and does not survive a reboot - see docs/windows-wsl.md"
  cmd_bridge_smoke
}

cmd_bridge_down() {
  local pid
  if [ -f "$BRIDGE_PID" ]; then
    pid="$(cat "$BRIDGE_PID")"
    if kill "$pid" 2>/dev/null; then
      echo "stopped: bridge pid $pid"
    else
      echo "note: pid $pid from $BRIDGE_PID was not running"
    fi
    rm -f "$BRIDGE_PID"
  else
    echo "absent: no pidfile at $BRIDGE_PID; nothing this script started"
  fi
}

# --- systemd persistence (bridge-install) -----------------------------------
# The systemd USER unit is the persistence mechanism: Restart=on-failure
# replaces the unsupervised gap, and restarting the service is the reboot
# proxy (docs/windows-wsl.md). systemd-analyze verify is the static gate.

UNIT_NAME="herdr-worklog-bridge.service"
UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"

# resolve_node -> prints "<supergateway-bin>\n<node-dir>" or fails with a
# "no node" line. The systemd user manager has no nvm shim on PATH, so the
# unit pins the absolute node paths; a node upgrade re-pins them (re-run
# bridge-install). supergateway comes from `npm i -g` (the deployed shape):
# its bin uses #!/usr/bin/env node, which is why the unit also sets
# Environment=PATH with the node bin dir — without it the service dies with
# status 127.
resolve_node() {
  local node_bin node_dir sg_bin
  node_bin="$(command -v node 2>/dev/null)" || {
    echo "no node on PATH; bridge-install cannot resolve the absolute node path" >&2
    return 1
  }
  node_dir="$(dirname "$(readlink -f "$node_bin")")"
  sg_bin="$(command -v supergateway 2>/dev/null)" || {
    echo "no node: supergateway not on PATH; install it once with npm i -g supergateway" >&2
    return 1
  }
  printf '%s\n%s\n' "$(readlink -f "$sg_bin")" "$node_dir"
}

# systemd_exec_args -> the supergateway arguments, quoted the way systemd
# wants ExecStart: only arguments containing spaces are double-quoted.
systemd_exec_args() {
  local arg
  for arg in \
    "--stdio" "node $REPO_ROOT/packages/worklog-memory-mcp/server.js" \
    "--outputTransport" "streamableHttp" \
    "--host" "$BRIDGE_HOST" "--port" "$BRIDGE_PORT"; do
    case "$arg" in
      *" "*) printf ' "%s"' "$arg" ;;
      *) printf ' %s' "$arg" ;;
    esac
  done
}

# unit_content <npx-bin> <node-dir> -> the unit file on stdout (pure; tests
# assert its content)
unit_content() {
  cat <<EOF
[Unit]
Description=herdr worklog-mcp bridge for the Windows opencode worker
After=network.target

[Service]
Environment=WORKLOG_REPO=${WORKLOG_REPO:-}
Environment=WORKLOG_BIN=${WORKLOG_BIN:-}
Environment=PATH=$2:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ExecStart=$1$(systemd_exec_args)
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF
}

cmd_bridge_install() {
  local resolved npx_bin node_dir unit
  resolved="$(resolve_node)" || return 1
  { read -r npx_bin; read -r node_dir; } <<<"$resolved"
  unit="$(unit_content "$npx_bin" "$node_dir")"
  mkdir -p "$UNIT_DIR"
  printf '%s\n' "$unit" > "$UNIT_DIR/$UNIT_NAME"
  echo "wrote: $UNIT_DIR/$UNIT_NAME"
  echo "note: ExecStart pins $npx_bin; a node upgrade re-pins it (re-run bridge-install)"
  if ! "$SYSTEMCTL_BIN" --user daemon-reload; then
    echo "unknown: systemctl --user daemon-reload failed; no systemd user manager? The unit file is written but not enabled" >&2
    return 1
  fi
  if ! "$SYSTEMCTL_BIN" --user enable --now "$UNIT_NAME"; then
    echo "broken: enable --now failed; see systemctl output above" >&2
    return 1
  fi
  echo "enabled: $UNIT_NAME (user); restarting the service is the reboot proxy"
  cmd_bridge_smoke
}

cmd_bridge_uninstall() {
  if [ ! -e "$UNIT_DIR/$UNIT_NAME" ]; then
    echo "absent: no unit file at $UNIT_DIR/$UNIT_NAME; nothing to uninstall"
    return 0
  fi
  if ! "$SYSTEMCTL_BIN" --user disable --now "$UNIT_NAME" 2>/dev/null; then
    echo "note: systemctl disable failed (no user manager?); removing the unit file anyway"
  fi
  rm -f "$UNIT_DIR/$UNIT_NAME"
  "$SYSTEMCTL_BIN" --user daemon-reload 2>/dev/null || true
  echo "removed: $UNIT_DIR/$UNIT_NAME"
  echo "note: the bridge itself keeps running until the next restart; use bridge-down to stop it now"
  return 0
}

cmd_spawn_dumb() {
  require_host
  require_home
  [ "$#" -ge 1 ] || usage
  local name="$1"; shift
  if [ "$#" -eq 0 ]; then
    set -- powershell -NoExit -NoProfile
  fi
  "$FLEET_BIN" run --name "$name" --on "$MACHINE_NAME" \
    --cwd "$WINDOWS_WORKER_HOME" -- "$@"
}

cmd_spawn_oc() {
  require_host
  require_home
  [ "$#" -eq 2 ] || usage
  local name="$1" prompt="$2"
  # The bridge is a precondition, not an optimization: worklog-mcp silently
  # missing is the failure this state exists to prevent.
  local state
  state="$(cmd_bridge_state)"
  if [ "$state" != "ok" ]; then
    echo "bridge down: worklog-mcp not reachable at $BRIDGE_URL (state: $state);" \
      "run 'bin/windows-worker.sh bridge-up' first; not spawning" >&2
    return 3
  fi
  local launcher
  launcher="$(mktemp "${TMPDIR:-/tmp}/win-launcher.XXXXXX")"
  launcher_cmd "$name" "$prompt" > "$launcher" || { rm -f "$launcher"; return 1; }
  if ! "$SCP_BIN" "$launcher" "$WINDOWS_SSH_HOST:$WINDOWS_WORKER_HOME/${name}.cmd"; then
    echo "broken: could not copy the launcher to $WINDOWS_SSH_HOST" >&2
    rm -f "$launcher"
    return 1
  fi
  rm -f "$launcher"
  echo "note: launcher at $WINDOWS_WORKER_HOME/${name}.cmd"
  "$FLEET_BIN" run --name "$name" --on "$MACHINE_NAME" \
    --cwd "$WINDOWS_WORKER_HOME" -- cmd /c "$WINDOWS_WORKER_HOME/${name}.cmd"
}

cmd_status() {
  require_host
  local mstate bstate
  mstate="$(machine_state)"
  bstate="$(cmd_bridge_state)"
  case "$mstate" in
    ok) echo "machine: ok ($MACHINE_NAME -> $WINDOWS_SSH_HOST, connected)" ;;
    broken) echo "machine: broken ($MACHINE_NAME wrong target or disconnected)" ;;
    absent) echo "machine: absent (run 'bin/windows-worker.sh register')" ;;
    *) echo "machine: unknown (hc machine ls unreadable)" ;;
  esac
  case "$bstate" in
    ok) echo "bridge: ok ($BRIDGE_URL)" ;;
    broken) echo "bridge: broken ($BRIDGE_URL returned 5xx)" ;;
    down) echo "bridge: down ($BRIDGE_URL; run 'bin/windows-worker.sh bridge-up')" ;;
  esac
  [ "$mstate" = "ok" ] && [ "$bstate" = "ok" ]
}

if [ "${WINDOWS_WORKER_LIB_ONLY:-}" = 1 ]; then
  return 0 2>/dev/null || exit 0
fi

case "${1:-}" in
  register) shift; cmd_register "$@" ;;
  spawn-dumb) shift; cmd_spawn_dumb "$@" ;;
  spawn-oc) shift; cmd_spawn_oc "$@" ;;
  bridge-up) shift; cmd_bridge_up "$@" ;;
  bridge-smoke) shift; cmd_bridge_smoke "$@" ;;
  bridge-down) shift; cmd_bridge_down "$@" ;;
  bridge-install) shift; cmd_bridge_install "$@" ;;
  bridge-uninstall) shift; cmd_bridge_uninstall "$@" ;;
  status) shift; cmd_status "$@" ;;
  *) usage ;;
esac
