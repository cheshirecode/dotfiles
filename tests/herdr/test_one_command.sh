#!/usr/bin/env bash
# bin/herdr fixture: the one-command setup+open path, fully stubbed.
# States controlled: hc present/absent (installer stubbed), service
# up/down, WSL vs Linux (proc version override), app found/absent
# (Windows apps dir override).
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
HERDR="$ROOT/bin/herdr"
SB="$(mktemp -d)"
PASS=0; FAIL=0
check() { if [ "$2" = "$3" ]; then PASS=$((PASS+1)); echo "  PASS  $1"; else FAIL=$((FAIL+1)); echo "  FAIL  $1 (want [$3] got [$2])"; fi; }

# hc stub: present, service healthy.
cat > "$SB/hc" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
  server) echo '{"live":1}' ;;
  templates) echo '{"templates":[{"name":"oc-coder"},{"name":"oc-mechanic"},{"name":"oc-reviewer"},{"name":"oc-orchestrator"}]}' ;;
  *) : ;;
esac
STUB
chmod +x "$SB/hc"
# opencode + oc-opencode stubs for the doctor leg.
for b in opencode oc-opencode; do printf '#!/usr/bin/env bash\nexit 0\n' > "$SB/$b"; chmod +x "$SB/$b"; done
# installer stub: pretends to install hc into the sandbox bin.
cat > "$SB/install-core.sh" <<'STUB'
#!/usr/bin/env bash
printf '#!/usr/bin/env bash\nexit 0\n' > "$(dirname "$0")/hc-installed"
chmod +x "$(dirname "$0")/hc-installed"
STUB
chmod +x "$SB/install-core.sh"
# fake Windows apps dir containing the herdr app.
mkdir -p "$SB/win/AppData/Local/Programs/herdr-app"
printf 'binary\n' > "$SB/win/AppData/Local/Programs/herdr-app/Herdr.exe"
# fake WSL proc version.
mkdir -p "$SB/proc"
printf 'Linux version 5.15 (MicrosoftWSL2)\n' > "$SB/proc/version"

env_run() { # env_run <extra env assignments...> -- args...
  local envs=() ; while [ "$1" != "--" ]; do envs+=("$1"); shift; done; shift
  env -i HOME="$SB" PATH="$SB:/usr/bin:/bin" "${envs[@]}" "$HERDR" "$@" 2>&1
}

out="$(env_run \
  OC_HERDR_INSTALLER="$SB/install-core.sh" \
  OC_PROC_VERSION="$SB/proc/version" \
  OC_WIN_APPS_DIR="$SB/win/AppData/Local/Programs" \
  OC_WIN_LAUNCH_DIR="$SB/win-launch" \
  --)"
check "WSL with everything present exits 0" "$?" "0"
printf '%s' "$out" | grep -qi "launched\|start" && check "found app is launched" 0 0 || check "found app is launched" 1 0

# hc missing -> installer runs, command still completes.
mv "$SB/hc" "$SB/hc.bak"
out="$(env_run \
  OC_HERDR_INSTALLER="$SB/install-core.sh" \
  OC_PROC_VERSION="$SB/proc/version" \
  OC_WIN_APPS_DIR="$SB/win/AppData/Local/Programs" \
  --)"
check "missing hc triggers the installer and completes" "$?" "0"
[ -f "$SB/hc-installed" ] && check "installer was invoked" 0 0 || check "installer was invoked" 1 0
mv "$SB/hc.bak" "$SB/hc"

# app absent on WSL -> still exit 0, download URL printed.
rm -rf "$SB/win/AppData/Local/Programs/herdr-app"
out="$(env_run \
  OC_HERDR_INSTALLER="$SB/install-core.sh" \
  OC_PROC_VERSION="$SB/proc/version" \
  OC_WIN_APPS_DIR="$SB/win/AppData/Local/Programs" \
  --)"
check "app absent on WSL still exits 0" "$?" "0"
printf '%s' "$out" | grep -q "herdr.dev/download" && check "download URL printed for the app" 0 0 || check "download URL printed for the app" 1 0

# non-WSL Linux without app -> same behavior via the Linux path.
printf 'Linux version 6.1 (plain)\n' > "$SB/proc/linux-version"
out="$(env_run OC_HERDR_INSTALLER="$SB/install-core.sh" OC_PROC_VERSION="$SB/proc/linux-version" --)"
check "linux without app exits 0 with URL" "$?" "0"
printf '%s' "$out" | grep -q "herdr.dev/download" && check "linux path prints URL" 0 0 || check "linux path prints URL" 1 0

# doctor subcommand: delegates and exits 0 with stubs present.
out="$(env_run OC_HERDR_INSTALLER="$SB/install-core.sh" -- doctor)"
check "doctor subcommand exits 0" "$?" "0"

echo
echo "bin/herdr fixture: $PASS pass, $FAIL fail"
rm -rf "$SB"
[ "$FAIL" -eq 0 ]
