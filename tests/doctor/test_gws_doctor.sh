#!/usr/bin/env bash
# gws-doctor fixture: stubbed gws binary, four states separated plus a trap
# and static guard proving `gws auth status` is never invoked.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DOC="${GWS_DOCTOR_BIN:-$ROOT/bin/gws-doctor.sh}"
TMP="$(mktemp -d)"
BIN="$TMP/bin"
mkdir -p "$BIN"
trap 'rm -rf "$TMP"' EXIT

PASS=0; FAIL=0
check() {
  if [ "$2" -eq 0 ]; then
    PASS=$((PASS+1)); echo "  PASS  $1"
  else
    FAIL=$((FAIL+1)); echo "  FAIL  $1"
  fi
}

cat > "$BIN/gws" <<'STUB'
#!/usr/bin/env bash
MOCKDIR="$(dirname "$0")"
case "${1:-} ${2:-}" in
  "auth status")
    echo "TRAP: gws auth status must never be called" >&2
    echo "called" > "$MOCKDIR/auth-status-called"
    exit 99 ;;
  "gmail users")
    mode="$(cat "$MOCKDIR/gmail-mode" 2>/dev/null || echo ok)"
    case "$mode" in
      ok)
        echo "Using keyring backend: keyring"
        echo '{"emailAddress":"user@example.com","messagesTotal":10,"threadsTotal":5}'
        exit 0 ;;
      sleep)
        exec python3 "$MOCKDIR/hanging-probe.py" "$MOCKDIR" "$1" ;;
      badjson)
        echo '{"unexpected":true}'
        exit 0 ;;
      *)
        echo "gmail stub error" >&2
        exit 1 ;;
    esac ;;
  "drive files")
    mode="$(cat "$MOCKDIR/drive-mode" 2>/dev/null || echo ok)"
    case "$mode" in
      ok)
        echo "Using keyring backend: keyring"
        echo '{"files":[{"id":"1","name":"sample","mimeType":"text/plain"}]}'
        exit 0 ;;
      sleep)
        exec python3 "$MOCKDIR/hanging-probe.py" "$MOCKDIR" "$1" ;;
      forbidden)
        echo "Using keyring backend: keyring"
        echo '{"error":{"code":403,"message":"The user has not granted the app access to the file.","reason":"appNotAuthorizedToFile"}}'
        exit 1 ;;
      *)
        echo "drive stub error" >&2
        exit 1 ;;
    esac ;;
  *)
    echo "unexpected stub call: $*" >&2
    exit 98 ;;
esac
STUB
chmod +x "$BIN/gws"

cat > "$BIN/hanging-probe.py" <<'PY'
import os, signal, sys, time
from pathlib import Path

directory, api = sys.argv[1:]
if os.fork() == 0:
    def terminated(_signum, _frame):
        Path(directory, api + "-child-terminated").touch()
        sys.exit(0)

    signal.signal(signal.SIGTERM, terminated)
    Path(directory, api + "-child-started").touch()
    time.sleep(4)
    sys.exit(0)
os.wait()
PY

make_creds() {
  local dir="$1"
  rm -rf "$dir" && mkdir -p "$dir"
  printf '{}' > "$dir/client_secret.json"
  printf 'enc' > "$dir/credentials.enc"
  printf '{}' > "$dir/token_cache.json"
}

run_doc() {
  local gmail_mode="$1" drive_mode="$2" cfg_dir="$3" timeout_s="${4:-5}"
  printf '%s\n' "$gmail_mode" > "$BIN/gmail-mode"
  printf '%s\n' "$drive_mode" > "$BIN/drive-mode"
  rm -f "$BIN/auth-status-called"
  LAST_OUT="$(GWS_CONFIG_DIR="$cfg_dir" GWS_DOCTOR_TIMEOUT="$timeout_s" PATH="$BIN:$PATH" "$DOC" 2>&1)"
  LAST_RC=$?
}

CFG="$TMP/cfg"

# 1. ok: creds present, Gmail and Drive both succeed, auth status trap untouched
make_creds "$CFG"
run_doc ok ok "$CFG"
check "ok exits 0 when creds present and both probes succeed" "$([ "$LAST_RC" = 0 ] && echo 0 || echo 1)"
check "ok does not trigger gws auth status trap" "$([ ! -e "$BIN/auth-status-called" ] && echo 0 || echo 1)"

# 2. partial: Gmail ok, Drive fails -> exit 2
run_doc ok fail "$CFG"
check "gmail ok + drive fail exits 2 (partial)" "$([ "$LAST_RC" = 2 ] && echo 0 || echo 1)"

# 3. partial-reverse: Gmail fails, Drive ok -> exit 2
run_doc fail ok "$CFG"
check "gmail fail + drive ok exits 2 (partial)" "$([ "$LAST_RC" = 2 ] && echo 0 || echo 1)"

# 4. broken-probes: both Gmail and Drive fail -> exit 1
run_doc fail fail "$CFG"
check "both probes failing exits 1 (broken)" "$([ "$LAST_RC" = 1 ] && echo 0 || echo 1)"

# 5. timeout: bounded timeout kills hanging probes -> exit 1
start_s="$(date +%s)"
run_doc sleep sleep "$CFG" 1
elapsed_s=$(( $(date +%s) - start_s ))
check "hanging probes hit timeout and exit 1" \
  "$([ "$LAST_RC" = 1 ] && [ "$elapsed_s" -le 4 ] && grep -Fq 'gmail failed (timed out after 1s); drive failed (timed out after 1s)' <<< "$LAST_OUT" && echo 0 || echo 1)"

check "both timed-out probes terminate their child processes" \
  "$([ -e "$BIN/gmail-child-started" ] && [ -e "$BIN/drive-child-started" ] && \
    [ -e "$BIN/gmail-child-terminated" ] && [ -e "$BIN/drive-child-terminated" ] && echo 0 || echo 1)"

run_doc ok ok "$CFG" 2s
check "timeout accepts a seconds suffix" "$([ "$LAST_RC" = 0 ] && echo 0 || echo 1)"
run_doc ok ok "$CFG" 0
check "zero disables the timeout" "$([ "$LAST_RC" = 0 ] && echo 0 || echo 1)"

# 6. missing-creds: empty GWS_CONFIG_DIR -> exit 1 without invoking APIs
EMPTY_CFG="$TMP/empty-cfg"
rm -rf "$EMPTY_CFG" && mkdir -p "$EMPTY_CFG"
run_doc ok ok "$EMPTY_CFG"
check "missing credentials exits 1" "$([ "$LAST_RC" = 1 ] && echo 0 || echo 1)"
check "missing credentials does not trigger auth status trap" "$([ ! -e "$BIN/auth-status-called" ] && echo 0 || echo 1)"

# 7. absent: gws not on PATH -> exit 3
NO_GWS_BIN="$TMP/nogws"
mkdir -p "$NO_GWS_BIN"
for cmd in bash python3 dirname; do
  if p="$(command -v "$cmd" 2>/dev/null)"; then
    ln -sf "$p" "$NO_GWS_BIN/$cmd"
  fi
done
GWS_CONFIG_DIR="$CFG" PATH="$NO_GWS_BIN" "$DOC" >/dev/null 2>&1
absent_rc=$?
check "gws absent from PATH exits 3" "$([ "$absent_rc" = 3 ] && echo 0 || echo 1)"

# 8. static guard: no uncommented invocation of `gws auth status`
if grep -v '^[[:space:]]*#' "$DOC" | grep -Eq '\bgws[[:space:]]+auth[[:space:]]+status\b'; then
  check "static guard: no uncommented 'gws auth status' invocation" 1
else
  check "static guard: no uncommented 'gws auth status' invocation" 0
fi

# 9. drive 403 appNotAuthorizedToFile -> exit 2 (partial) AND the output must
#    name the missing-scope re-auth, not just restate the error.
run_doc ok forbidden "$CFG"
check "drive 403 exits 2 (partial)" "$([ "$LAST_RC" = 2 ] && echo 0 || echo 1)"
check "drive 403 output names the drive-scope re-auth" \
  "$(grep -q 'appNotAuthorizedToFile' <<< "$LAST_OUT" && grep -q 'www.googleapis.com/auth/drive' <<< "$LAST_OUT" && echo 0 || echo 1)"

# 10. Stale token cache: credentials.enc newer than token_cache.json means a
#     --scopes re-auth left the cached access token without the new scopes.
#     The advisory must fire AND the exit code must stay 0 on ok probes.
make_creds "$CFG"
touch -t 202601011200 "$CFG/token_cache.json" && touch -t 202601011300 "$CFG/credentials.enc" || exit 1
run_doc ok ok "$CFG"
check "stale token_cache.json warns but exits 0 on ok probes" \
  "$([ "$LAST_RC" = 0 ] && grep -q 'rm -f' <<< "$LAST_OUT" && grep -q 'token_cache.json' <<< "$LAST_OUT" && echo 0 || echo 1)"

# 11. ...and must stay silent when token_cache.json is newer or equal: a
#     fresh cache is not a fault, and the advisory must not nag.
make_creds "$CFG"
touch -t 202601011200 "$CFG/credentials.enc" && touch -t 202601011300 "$CFG/token_cache.json" || exit 1
run_doc ok ok "$CFG"
check "fresh token_cache.json stays silent and exits 0" \
  "$([ "$LAST_RC" = 0 ] && ! grep -q 'rm -f' <<< "$LAST_OUT" && echo 0 || echo 1)"
make_creds "$CFG"
touch -t 202601011200 "$CFG/credentials.enc" "$CFG/token_cache.json" || exit 1
run_doc ok ok "$CFG"
check "equal token_cache.json mtime stays silent and exits 0" \
  "$([ "$LAST_RC" = 0 ] && ! grep -q 'rm -f' <<< "$LAST_OUT" && echo 0 || echo 1)"

# 12. static: the personal-tasks escalation notes live in the script itself,
#     not only in its output, so a reader of bin/gws-doctor.sh sees them.
check "static: IPv6 AAAA stall note (serviceusage.googleapis.com:443) documented" \
  "$(grep -q 'serviceusage.googleapis.com:443' "$DOC" && grep -q 'IPv6' "$DOC" && echo 0 || echo 1)"
check "static: drive scope re-auth guidance documented" \
  "$(grep -q 'www.googleapis.com/auth/drive' "$DOC" && echo 0 || echo 1)"
check "static: stale token_cache.json advisory documented" \
  "$(grep -q 'newer than token_cache.json' "$DOC" && echo 0 || echo 1)"

echo
echo "gws-doctor fixture: $PASS pass, $FAIL fail"
[ "$FAIL" -eq 0 ]
