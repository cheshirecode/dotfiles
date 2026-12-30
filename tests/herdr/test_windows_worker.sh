#!/usr/bin/env bash
# bin/windows-worker.sh against stubs: hc, fleet, scp and curl are fake on
# PATH, so a fixture that went wrong fails loudly here instead of touching
# the live Windows box. Pure logic (machine/bridge classification, .cmd
# escaping, launcher content) is exercised by sourcing the script with
# WINDOWS_WORKER_LIB_ONLY=1; the subcommands are exercised by running it.
#
# The stubs record every invocation so tests assert what was CALLED, not the
# wall clock or an exit code alone.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
SCRIPT="$REPO/bin/windows-worker.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/winworker.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

mkdir -p "$TMP/stubbin"
STUBBIN="$TMP/stubbin"

cat > "$STUBBIN/hc" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${HC_STUB_LOG:?}"
case "$1 $2" in
  "machine ls")
    n=$(cat "$HC_STUB_CALLS" 2>/dev/null || echo 0)
    n=$((n + 1))
    echo "$n" > "$HC_STUB_CALLS"
    if [ "$n" = 1 ] && [ -n "${HC_STUB_JSON_FIRST:-}" ]; then
      cat "$HC_STUB_JSON_FIRST"
    else
      cat "${HC_STUB_JSON:?}"
    fi
    ;;
  "machine add")
    cat "${HC_STUB_JSON_AFTER_ADD:?}"
    ;;
  *)
    echo "stub: unexpected hc invocation: $*" >&2
    exit 99
    ;;
esac
STUB

cat > "$STUBBIN/fleet" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${FLEET_STUB_LOG:?}"
exit 0
STUB

cat > "$STUBBIN/scp" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${SCP_STUB_LOG:?}"
# Deposit the launcher where the test can inspect it.
cp "$1" "${SCP_LAUNCHER_CAPTURE:?}"
exit 0
STUB

cat > "$STUBBIN/curl" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${CURL_STUB_LOG:?}"
printf '%s' "${CURL_STUB_CODE:-000}"
exit 0
STUB
chmod +x "$STUBBIN"/*

MACHINE_OK='{"machines":[{"name":"win","target":"win-local","state":"connected"}]}'
MACHINE_WRONG_TARGET='{"machines":[{"name":"win","target":"other-box","state":"connected"}]}'
MACHINE_DISCONNECTED='{"machines":[{"name":"win","target":"win-local","state":"disconnected"}]}'
MACHINE_ABSENT='{"machines":[]}'
MACHINE_GARBAGE='not json'

export PATH="$STUBBIN:$PATH"
export WINDOWS_SSH_HOST="win-local"
export WINDOWS_WORKER_HOME="C:/Users/<user>"

lib() {  # lib <python-expression?  no: just source; run LIB_PROBE
  WINDOWS_WORKER_LIB_ONLY=1 bash -c '
    set -uo pipefail
    source "'"$SCRIPT"'"
    eval "$LIB_PROBE"
  '
}

# --- 1. classify_machine: the four states separate -------------------------
export LIB_PROBE='classify_machine win win-local "$MACHINE_JSON"'
export MACHINE_JSON="$MACHINE_OK"
[ "$(lib)" = "ok" ] || note "classify_machine ok fixture: got '$(lib)'"
export MACHINE_JSON="$MACHINE_WRONG_TARGET"
[ "$(lib)" = "broken" ] || note "classify_machine wrong target: got '$(lib)'"
export MACHINE_JSON="$MACHINE_DISCONNECTED"
[ "$(lib)" = "broken" ] || note "classify_machine disconnected: got '$(lib)'"
export MACHINE_JSON="$MACHINE_ABSENT"
[ "$(lib)" = "absent" ] || note "classify_machine absent: got '$(lib)'"
export MACHINE_JSON="$MACHINE_GARBAGE"
[ "$(lib)" = "unknown" ] || note "classify_machine garbage: got '$(lib)'"

# --- 2. classify_bridge_health: ok / broken / down -------------------------
export LIB_PROBE='classify_bridge_health "$CODE"'
for code in 200 405; do
  export CODE="$code"
  [ "$(lib)" = "ok" ] || note "bridge health $code: expected ok"
done
export CODE=500
[ "$(lib)" = "broken" ] || note "bridge health 500: expected broken"
for code in 000 ""; do
  export CODE="$code"
  [ "$(lib)" = "down" ] || note "bridge health '$code': expected down"
done

# --- 3. cmd_escape + launcher_cmd: the .cmd argv quirk ---------------------
export LIB_PROBE='cmd_escape "say \"hi\" 50% done"'
[ "$(lib)" = 'say \"hi\" 50%% done' ] \
  || note "cmd_escape: got '$(lib)'"
export LIB_PROBE='cmd_escape "multi
line"'
lib >/dev/null 2>&1 && note "cmd_escape: newline prompt accepted"
export LIB_PROBE='launcher_cmd w1 "hello world"'
[ "$(lib)" = 'opencode -p "hello world"' ] \
  || note "launcher_cmd: got '$(lib)'"

# --- 4. register: absent -> add with --install, then re-verify ok -----------
printf '%s\n' "$MACHINE_ABSENT" > "$TMP/absent.json"
printf '%s\n' "$MACHINE_OK" > "$TMP/ok.json"
rm -f "$TMP/hc.log" "$TMP/hc.calls"
rm -f "$TMP/hc.log" "$TMP/hc.calls"
out=$(HC_STUB_LOG="$TMP/hc.log" HC_STUB_CALLS="$TMP/hc.calls" \
  HC_STUB_JSON_FIRST="$TMP/absent.json" HC_STUB_JSON="$TMP/ok.json" \
  HC_STUB_JSON_AFTER_ADD="$TMP/ok.json" \
  bash "$SCRIPT" register 2>&1); rc=$?
[ "$rc" = 0 ] || note "register absent path: exit $rc ($out)"
grep -q "machine add win-local --name win --install" "$TMP/hc.log" \
  || note "register: hc did not get 'machine add win-local --name win --install' (got: $(cat "$TMP/hc.log" 2>/dev/null))"
grep -q '^ok:' <<<"$out" || note "register absent path: no ok line after add"

# --- 5. register: already ok -> no add, no mutation -------------------------
rm -f "$TMP/hc.log" "$TMP/hc.calls"
out=$(HC_STUB_LOG="$TMP/hc.log" HC_STUB_CALLS="$TMP/hc.calls" \
  HC_STUB_JSON="$TMP/ok.json" HC_STUB_JSON_AFTER_ADD="$TMP/ok.json" \
  bash "$SCRIPT" register 2>&1); rc=$?
[ "$rc" = 0 ] || note "register ok path: exit $rc ($out)"
[ "$(grep -c "machine add" "$TMP/hc.log")" = 0 ] \
  || note "register ok path: hc machine add was invoked on an already-registered machine"
grep -q '^ok:' <<<"$out" || note "register ok path: no ok line"

# --- 6. register: broken and unknown are findings, not silent ---------------
HC_STUB_LOG="$TMP/hc.log" HC_STUB_CALLS="$TMP/hc.calls" \
  printf '%s\n' "$MACHINE_WRONG_TARGET" > "$TMP/wrong.json"
rm -f "$TMP/hc.log" "$TMP/hc.calls"
out=$(HC_STUB_LOG="$TMP/hc.log" HC_STUB_CALLS="$TMP/hc.calls" \
  HC_STUB_JSON="$TMP/wrong.json" HC_STUB_JSON_AFTER_ADD="$TMP/ok.json" \
  bash "$SCRIPT" register 2>&1); rc=$?
[ "$rc" -ne 0 ] || note "register broken path: exited 0"
grep -q '^broken:' <<<"$out" || note "register broken path: no broken line"
rm -f "$TMP/hc.calls"
printf '%s\n' "$MACHINE_GARBAGE" > "$TMP/wrong.json"
out=$(HC_STUB_LOG="$TMP/hc.log" HC_STUB_CALLS="$TMP/hc.calls" \
  HC_STUB_JSON="$TMP/wrong.json" HC_STUB_JSON_AFTER_ADD="$TMP/ok.json" \
  bash "$SCRIPT" register 2>&1); rc=$?
[ "$rc" -ne 0 ] || note "register unknown path: exited 0"
grep -q '^unknown:' <<<"$out" || note "register unknown path: no unknown line"

# --- 7. spawn-dumb: default program and fleet arg order ---------------------
rm -f "$TMP/fleet.log"
out=$(FLEET_STUB_LOG="$TMP/fleet.log" bash "$SCRIPT" spawn-dumb t1 2>&1); rc=$?
[ "$rc" = 0 ] || note "spawn-dumb: exit $rc ($out)"
grep -q "^run --name t1 --on win --cwd C:/Users/<user> -- powershell -NoExit -NoProfile$" \
  "$TMP/fleet.log" \
  || note "spawn-dumb: fleet got '$(cat "$TMP/fleet.log" 2>/dev/null)'"

# --- 8. spawn-oc with the bridge down: its own state, no spawn --------------
rm -f "$TMP/fleet.log" "$TMP/curl.log"
out=$(CURL_STUB_CODE=000 CURL_STUB_LOG="$TMP/curl.log" \
  FLEET_STUB_LOG="$TMP/fleet.log" bash "$SCRIPT" spawn-oc w1 "hi" 2>&1); rc=$?
[ "$rc" = 3 ] || note "spawn-oc bridge down: exit $rc, expected 3"
grep -q '^bridge down:' <<<"$out" \
  || note "spawn-oc bridge down: no 'bridge down' line (got: $out)"
[ -e "$TMP/fleet.log" ] && note "spawn-oc bridge down: fleet was invoked anyway"

# --- 9. spawn-oc with the bridge up: launcher scp'd, fleet spawns cmd /c ----
rm -f "$TMP/fleet.log" "$TMP/scp.log"
out=$(CURL_STUB_CODE=405 CURL_STUB_LOG="$TMP/curl.log" \
  SCP_STUB_LOG="$TMP/scp.log" SCP_LAUNCHER_CAPTURE="$TMP/launcher.cmd" \
  FLEET_STUB_LOG="$TMP/fleet.log" \
  bash "$SCRIPT" spawn-oc w1 'fix the "build" 100% now' 2>&1); rc=$?
[ "$rc" = 0 ] || note "spawn-oc: exit $rc ($out)"
[ "$(cat "$TMP/launcher.cmd" 2>/dev/null)" = 'opencode -p "fix the \"build\" 100%% now"' ] \
  || note "spawn-oc: launcher content '$(cat "$TMP/launcher.cmd" 2>/dev/null)'"
grep -q "C:/Users/<user>/w1.cmd" "$TMP/scp.log" \
  || note "spawn-oc: scp did not target the Windows path ($(cat "$TMP/scp.log" 2>/dev/null))"
grep -q "^run --name w1 --on win --cwd C:/Users/<user> -- cmd /c C:/Users/<user>/w1.cmd$" \
  "$TMP/fleet.log" \
  || note "spawn-oc: fleet got '$(cat "$TMP/fleet.log" 2>/dev/null)'"

# --- 10. bridge-smoke: ok and down ------------------------------------------
out=$(CURL_STUB_CODE=200 CURL_STUB_LOG="$TMP/curl.log" bash "$SCRIPT" bridge-smoke 2>&1); rc=$?
[ "$rc" = 0 ] || note "bridge-smoke up: exit $rc ($out)"
out=$(CURL_STUB_CODE=000 CURL_STUB_LOG="$TMP/curl.log" bash "$SCRIPT" bridge-smoke 2>&1); rc=$?
[ "$rc" -ne 0 ] || note "bridge-smoke down: exited 0"
grep -q '^down:' <<<"$out" || note "bridge-smoke down: no down line"

# --- 11b. bridge-install: unit content and enable calls ----------------------
export WORKLOG_REPO="$TMP/vault" WORKLOG_BIN="$TMP/wlbin"
export HOME="$TMP/home"   # pin: the unit must land under $HOME, not the real one
unset XDG_CONFIG_HOME
UNIT_DIR="$TMP/home/.config/systemd/user"

# systemd stub records every call; a failure mode can be forced per test.
cat > "$STUBBIN/systemctl" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${SYSTEMCTL_STUB_LOG:?}"
if [ "${SYSTEMCTL_STUB_FAIL:-0}" = 1 ]; then
  echo "systemctl stub: forced failure" >&2
  exit 1
fi
exit 0
STUB
chmod +x "$STUBBIN/systemctl"

LIB_PROBE='unit_content "$NODE_DIR/supergateway" "$NODE_DIR"'
export NODE_DIR="$TMP/nodedir"
mkdir -p "$NODE_DIR"
unit="$(lib)" || note "unit_content: failed"
# The script's REPO_ROOT is derived from its own location; under lib
# sourcing assert on the shape and the pinned parts, not the absolute root.
grep -q '^ExecStart=[^ ]*/supergateway --stdio "node [^ ]*/packages/worklog-memory-mcp/server.js" --outputTransport streamableHttp --host 127.0.0.1 --port 8327$' \
  <<<"$unit" || note "unit_content: ExecStart wrong (got: $(grep ExecStart <<<"$unit"))"
grep -q '^Environment=WORKLOG_REPO=.*' <<<"$unit" \
  || note "unit_content: no WORKLOG_REPO Environment line"
grep -q '^Environment=WORKLOG_BIN=.*' <<<"$unit" \
  || note "unit_content: no WORKLOG_BIN Environment line"
grep -q '^Restart=on-failure$' <<<"$unit" \
  || note "unit_content: Restart=on-failure missing"
grep -q '^RestartSec=5$' <<<"$unit" \
  || note "unit_content: RestartSec=5 missing"
case "$unit" in
  *"Environment=PATH=$NODE_DIR"*) ;;
  *) note "unit_content: PATH environment does not pin the node dir" ;;
esac

# bridge-install writes the unit and enables it. The node resolution is
# hermetic: fake node/supergateway shims on PATH, so the fixture does not
# depend on the ambient shell having nvm node.
NODE_DIR="$TMP/nodedir"
mkdir -p "$NODE_DIR"
for shim in node supergateway; do
  printf '#!/bin/sh\nexit 0\n' > "$NODE_DIR/$shim"
  chmod +x "$NODE_DIR/$shim"
done
rm -rf "$UNIT_DIR" "$TMP/systemctl.log"
out=$(PATH="$NODE_DIR:$PATH" CURL_STUB_CODE=200 CURL_STUB_LOG="$TMP/curl.log" \
  SYSTEMCTL_STUB_LOG="$TMP/systemctl.log" bash "$SCRIPT" bridge-install 2>&1); rc=$?
[ "$rc" = 0 ] || note "bridge-install: exit $rc ($out)"
[ -f "$UNIT_DIR/herdr-worklog-bridge.service" ] \
  || note "bridge-install: unit file not written to $UNIT_DIR"
grep -q "daemon-reload" "$TMP/systemctl.log" \
  || note "bridge-install: no systemctl --user daemon-reload (got: $(cat "$TMP/systemctl.log" 2>/dev/null))"
grep -q "enable --now herdr-worklog-bridge.service" "$TMP/systemctl.log" \
  || note "bridge-install: no enable --now (got: $(cat "$TMP/systemctl.log" 2>/dev/null))"

# systemd-analyze verify: the static gate — but only meaningful when the
# pinned ExecStart binaries exist, which the fake shims above do not make
# true. Real node dir present: verify. Absent tool or binaries: their own
# SKIP state, never a silent pass.
sg_path="$(grep '^ExecStart=' "$UNIT_DIR/herdr-worklog-bridge.service" | cut -d' ' -f1 | cut -d= -f2)"
if [ ! -x "$sg_path" ]; then
  echo "SKIP: ExecStart pins $sg_path, which does not exist here; systemd-analyze verify not run"
elif command -v systemd-analyze >/dev/null 2>&1; then
  if out=$(systemd-analyze verify "$UNIT_DIR/herdr-worklog-bridge.service" 2>&1); then
    : # verified
  else
    note "systemd-analyze verify rejected the unit: $out"
  fi
else
  echo "SKIP: systemd-analyze absent; unit-verify gate not run"
fi

# bridge-install without node: reported, not guessed. PATH is pinned to a
# minimal set with no node anywhere on it, so the resolution must fail.
NOBIN="$TMP/nobin"
mkdir -p "$NOBIN"
for tool in mkdir cat sed grep rm python3 mktemp dirname readlink env systemd-analyze; do
  src="$(command -v "$tool" 2>/dev/null)" && ln -sf "$src" "$NOBIN/$tool"
done
ln -sf "$STUBBIN/systemctl" "$NOBIN/systemctl"
rm -f "$TMP/systemctl.log"
out=$(env PATH="$NOBIN" SYSTEMCTL_STUB_LOG="$TMP/systemctl.log" \
  /bin/bash "$SCRIPT" bridge-install 2>&1); rc=$?
[ "$rc" -ne 0 ] || note "bridge-install without node: exited 0"
grep -q "no node" <<<"$out" || note "bridge-install without node: no 'no node' line"
[ -e "$TMP/systemctl.log" ] && note "bridge-install without node: systemctl was invoked anyway"

# bridge-uninstall: disable, remove, reload
rm -f "$TMP/systemctl.log"
out=$(SYSTEMCTL_STUB_LOG="$TMP/systemctl.log" bash "$SCRIPT" bridge-uninstall 2>&1); rc=$?
[ "$rc" = 0 ] || note "bridge-uninstall: exit $rc ($out)"
[ ! -e "$UNIT_DIR/herdr-worklog-bridge.service" ] \
  || note "bridge-uninstall: unit file still present"
grep -q "disable --now herdr-worklog-bridge.service" "$TMP/systemctl.log" \
  || note "bridge-uninstall: no disable --now (got: $(cat "$TMP/systemctl.log" 2>/dev/null))"

# --- 11. missing env config is reported, not guessed ------------------------
rm -f "$TMP/fleet.log"
out=$(env -u WINDOWS_SSH_HOST FLEET_STUB_LOG="$TMP/fleet.log" \
  bash "$SCRIPT" spawn-dumb t1 2>&1); rc=$?
[ "$rc" = 2 ] || note "spawn-dumb without WINDOWS_SSH_HOST: exit $rc, expected 2"
out=$(env -u WINDOWS_WORKER_HOME FLEET_STUB_LOG="$TMP/fleet.log" \
  bash "$SCRIPT" spawn-dumb t1 2>&1); rc=$?
[ "$rc" = 2 ] || note "spawn-dumb without WINDOWS_WORKER_HOME: exit $rc, expected 2"
[ -e "$TMP/fleet.log" ] && note "missing env: fleet was invoked anyway"

# --- 12. unknown subcommand: usage error, exit 2 ----------------------------
bash "$SCRIPT" --frobnicate >/dev/null 2>&1; rc=$?
[ "$rc" = 2 ] || note "unknown subcommand: exit $rc, expected 2"

if [ "$fails" -ne 0 ]; then exit 1; fi
echo "ok: windows worker: four-state machine/bridge diagnostics, .cmd escaping, bridge-down gate, stubbed register/spawn/bridge flows"
