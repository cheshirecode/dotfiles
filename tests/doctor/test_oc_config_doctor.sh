#!/usr/bin/env bash
# oc-config-doctor fixture: stubbed opencode, four states separated.
# The stub's daemon model and catalog come from fixture files so each case
# controls one variable.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DOC="$ROOT/bin/oc-config-doctor.sh"
BIN="$(mktemp -d)"
trap 'rm -rf "$BIN"' EXIT
PASS=0; FAIL=0
check() { if [ "$2" -eq 0 ]; then PASS=$((PASS+1)); echo "  PASS  $1"; else FAIL=$((FAIL+1)); echo "  FAIL  $1"; fi; }

cat > "$BIN/opencode" <<'STUB'
#!/usr/bin/env bash
MOCKDIR="$(dirname "$0")"
case "$*" in
  "debug config")
    m="$(cat "$MOCKDIR/daemon-model" 2>/dev/null || echo "")"
    [ -n "$m" ] || exit 1
    p="${m%%/*}"; n="${m#*/}"
    printf '[{"type":"document","path":"stub","info":{"model":{"providerID":"%s","model":"%s"}}}]' "$p" "$n" ;;
  models)
    cat "$MOCKDIR/catalog" 2>/dev/null ;;
  *) exit 98 ;;
esac
STUB
chmod +x "$BIN/opencode"

run_doc() { # run_doc <config-model> <daemon-model> <catalog-contents> -> prints exit code
  local cfg_model="$1" daemon="$2" catalog="$3"
  printf '%s\n' "$daemon" > "$BIN/daemon-model"
  printf '%s\n' "$catalog" > "$BIN/catalog"
  cat > "$BIN/config.jsonc" <<EOF
{
  "model": "$cfg_model",
  "small_model": "$cfg_model",
  "providers": { "prov": { "name": "P", "env": ["K"], "settings": { "baseURL": "http://prov.example/api" } } }
}
EOF
  OC_CONFIG="$BIN/config.jsonc" PATH="$BIN:$PATH" "$DOC" >/dev/null 2>&1
  echo $?
}

# green: file and service agree, ids in catalog
rc="$(run_doc "prov/m1" "prov/m1" $'prov/m1\nprov/m2')"
check "agreeing file+service with known ids exits 0" "$([ "$rc" = 0 ] && echo 0 || echo 1)"

# red: stale service — the 2026-11-29 incident shape
rc="$(run_doc "prov/m1" "prov/old-model" "prov/m1")"
check "service model differing from file exits 2 (stale)" "$([ "$rc" = 2 ] && echo 0 || echo 1)"

# red: drift — config references an id the installed binary does not know
rc="$(run_doc "prov/ghost" "prov/ghost" "prov/m1")"
check "model id absent from catalog exits 1" "$([ "$rc" = 1 ] && echo 0 || echo 1)"

# installed but unreachable: a failed service probe must report unknown
rc="$(run_doc "prov/m1" "" "prov/m1")"
check "unreachable service exits 3" "$([ "$rc" = 3 ] && echo 0 || echo 1)"

# absent: no opencode on PATH is its own state, not a pass
rc="$(OC_CONFIG="$BIN/config.jsonc" PATH="/usr/bin:/bin" "$DOC" >/dev/null 2>&1; echo $?)"
check "opencode absent exits 3" "$([ "$rc" = 3 ] && echo 0 || echo 1)"

echo
echo "oc-config-doctor fixture: $PASS pass, $FAIL fail"
[ "$FAIL" -eq 0 ]
