#!/usr/bin/env bash
# gws-doctor: guards for Google Workspace CLI (`gws`) access and health probes.
#
# Incident it exists for (2026-12-24 personal-tasks session):
#   `gws auth status` printed "Using keyring backend: keyring" (and later
#   "Using keyring backend: file") and hung indefinitely. The first read
#   blamed the OS keyring daemon. A differential control disproved that:
#   `gws gmail users getProfile` WITHOUT GOOGLE_WORKSPACE_CLI_KEYRING_BACKEND
#   printed "Using keyring backend: keyring" and succeeded immediately (exit 0).
#   `/proc` inspection showed `gws auth status` spawns a child process:
#     gcloud.py services list --enabled --project ...
#   and blocks waiting on it.
#
# Class: diagnostic-from-wrong-vantage
# Guard rules codified here:
#   1. Never probe health with `gws auth status`; probe the consumer's real
#      read-only API endpoints (`gmail users getProfile` and `drive files list`)
#      with a bounded timeout.
#   2. Do NOT override GOOGLE_WORKSPACE_CLI_KEYRING_BACKEND — probe from the
#      caller's actual vantage.
#   3. Inventory existing credential files in GWS_CONFIG_DIR before suggesting
#      interactive auth/setup (avoid clobbering working credentials).
#   4. Separate states by exit code (never launder failures into exit 0).
#   5. `gws auth login` on a host without global IPv6 stalls ~60s on the AAAA
#      record for serviceusage.googleapis.com:443 before falling back to
#      IPv4. The stall is expected: wait it out instead of killing the login
#      and blaming the keyring (2026-12-24 personal-tasks session).
#   6. Auth WITHOUT --scopes https://www.googleapis.com/auth/drive (or
#      --full) leaves Drive calls failing 403 appNotAuthorizedToFile; the fix
#      is a re-auth with the scope, not a second setup pass.
#   7. A --scopes re-auth rewrites credentials.enc WITHOUT invalidating
#      token_cache.json; the stale cached access token keeps failing until
#      token_cache.json is removed. Advisory only: it must never change the
#      exit code of a passing probe.
#
# Exit codes:
#   0 ok       — gws on PATH, credentials present, Gmail & Drive both succeed
#   1 broken   — credentials missing/incomplete, or both Gmail & Drive fail/timeout
#   2 partial  — one of Gmail or Drive succeeds and the other fails/times out
#   3 absent   — gws not on PATH (absent is a state, not a pass)

set -uo pipefail

GWS_CONFIG_DIR="${GWS_CONFIG_DIR:-$HOME/.config/gws}"
GWS_DOCTOR_TIMEOUT="${GWS_DOCTOR_TIMEOUT:-10}"
PROG="gws-doctor"

die() { printf '%s: %s\n' "$PROG" "$*" >&2; exit "${2:-1}"; }

# Notes to print whenever the fix we are about to suggest is an interactive
# `gws auth login`: the two personal-tasks traps that otherwise read as
# keyring or credential faults.
auth_login_notes() {
  printf '%s: note — gws auth login may stall ~60s on IPv6 AAAA (serviceusage.googleapis.com:443) before IPv4 fallback on hosts without global IPv6; the stall is expected, let it finish\n' "$PROG" >&2
  printf '%s: note — without --scopes https://www.googleapis.com/auth/drive (or --full), Drive calls fail 403 appNotAuthorizedToFile\n' "$PROG" >&2
}

# --- 1. gws present? Absent is a state, not a pass. ---
if ! command -v gws >/dev/null 2>&1; then
  die "gws not on PATH — Workspace checks skipped, nothing verified" 3
fi

# --- 2. Inventory existing credential files before suggesting setup/login. ---
present_files=()
for f in client_secret.json credentials.enc token_cache.json; do
  if [[ -e "$GWS_CONFIG_DIR/$f" ]]; then
    present_files+=("$f")
  fi
done

if [[ ! -e "$GWS_CONFIG_DIR/credentials.enc" && ! -e "$GWS_CONFIG_DIR/token_cache.json" ]]; then
  if [[ ${#present_files[@]} -gt 0 ]]; then
    auth_login_notes
    die "credentials missing in $GWS_CONFIG_DIR (found: ${present_files[*]}) — run 'gws auth login'" 1
  else
    auth_login_notes
    die "credentials missing in $GWS_CONFIG_DIR — run 'gws auth setup' (or 'gws auth login')" 1
  fi
fi

# --- 2b. Stale token cache advisory: non-fatal, never changes the verdict. ---
# A --scopes re-auth rewrites credentials.enc without invalidating
# token_cache.json, and the stale cached access token then keeps failing
# Drive with 403 appNotAuthorizedToFile until the cache is removed.
if [[ -e "$GWS_CONFIG_DIR/credentials.enc" && -e "$GWS_CONFIG_DIR/token_cache.json" ]] \
   && [[ "$GWS_CONFIG_DIR/credentials.enc" -nt "$GWS_CONFIG_DIR/token_cache.json" ]]; then
  printf '%s: WARNING — credentials.enc is newer than token_cache.json: a --scopes re-auth leaves the cached token stale (403 appNotAuthorizedToFile persists). Run rm -f %s/token_cache.json so the new scopes take effect\n' "$PROG" "$GWS_CONFIG_DIR" >&2
fi

# Helper: extract JSON object from gws output (gws prefixes stdout/stderr with
# "Using keyring backend: ...") and print a required field or return non-zero.
parse_json_field() {
  local raw="$1" field="$2"
  python3 - "$raw" "$field" <<'PY'
import json, sys
text, field = sys.argv[1], sys.argv[2]
start = text.find("{")
if start == -1:
    sys.exit(1)
data, _ = json.JSONDecoder().raw_decode(text[start:])
if not isinstance(data, dict) or field not in data:
    sys.exit(1)
val = data[field]
if isinstance(val, (str, int, float)):
    print(val)
PY
}

run_probe() {
  python3 - "$GWS_DOCTOR_TIMEOUT" "$@" <<'PY'
import subprocess, sys

try:
    result = subprocess.run(
        sys.argv[2:], timeout=float(sys.argv[1]),
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
    )
except subprocess.TimeoutExpired:
    sys.exit(124)
sys.stdout.buffer.write(result.stdout)
sys.exit(result.returncode)
PY
}

# --- 3. Probe Gmail read-only endpoint with bounded timeout. ---
gmail_ok=0
gmail_email=""
gmail_err=""
gmail_out="$(run_probe gws gmail users getProfile --params '{"userId":"me"}' 2>&1)"
gmail_rc=$?
if [[ "$gmail_rc" -eq 0 ]]; then
  if gmail_email="$(parse_json_field "$gmail_out" "emailAddress")"; then
    gmail_ok=1
  else
    gmail_err="exit 0 but response missing JSON field 'emailAddress'"
  fi
elif [[ "$gmail_rc" -eq 124 ]]; then
  gmail_err="timed out after ${GWS_DOCTOR_TIMEOUT}s"
else
  gmail_err="exit ${gmail_rc}: ${gmail_out}"
fi

# --- 4. Probe Drive read-only endpoint with bounded timeout. ---
drive_ok=0
drive_err=""
drive_out="$(run_probe gws drive files list --params '{"pageSize":1,"fields":"files(id,name,mimeType)"}' 2>&1)"
drive_rc=$?
if [[ "$drive_rc" -eq 0 ]]; then
  if parse_json_field "$drive_out" "files" >/dev/null; then
    drive_ok=1
  else
    drive_err="exit 0 but response missing JSON field 'files'"
  fi
elif [[ "$drive_rc" -eq 124 ]]; then
  drive_err="timed out after ${GWS_DOCTOR_TIMEOUT}s"
else
  drive_err="exit ${drive_rc}: ${drive_out}"
fi

# --- 4b. Scope hint: 403 appNotAuthorizedToFile is a missing Drive scope, ---
# not a broken credential. Name the re-auth instead of restating the error.
# grep on a here-string, not `printf | grep -q`: under pipefail, grep -q's
# early exit turns a match into a SIGPIPE failure and inverts the gate.
if grep -q 'appNotAuthorizedToFile' <<<"$drive_out"; then
  printf '%s: hint — 403 appNotAuthorizedToFile means the token lacks the Drive scope; re-auth with gws auth login --scopes https://www.googleapis.com/auth/drive (or --full) instead of rerunning setup\n' "$PROG" >&2
fi

# --- 5. Report separated exit codes. ---
if [[ "$gmail_ok" -eq 1 && "$drive_ok" -eq 1 ]]; then
  printf '%s: ok — gmail=%s drive=ok (config: %s)\n' "$PROG" "$gmail_email" "${present_files[*]}"
  exit 0
fi

if [[ "$gmail_ok" -eq 1 || "$drive_ok" -eq 1 ]]; then
  if [[ "$gmail_ok" -eq 0 ]]; then
    printf '%s: PARTIAL — drive ok, gmail failed (%s)\n' "$PROG" "$gmail_err" >&2
  else
    printf '%s: PARTIAL — gmail ok (%s), drive failed (%s)\n' "$PROG" "$gmail_email" "$drive_err" >&2
  fi
  printf '%s: existing credentials preserved in %s (%s)\n' "$PROG" "$GWS_CONFIG_DIR" "${present_files[*]}" >&2
  exit 2
fi

printf '%s: BROKEN — gmail failed (%s); drive failed (%s)\n' "$PROG" "$gmail_err" "$drive_err" >&2
printf '%s: existing credentials found in %s (%s) — inspect before re-running setup/login\n' "$PROG" "$GWS_CONFIG_DIR" "${present_files[*]}" >&2
exit 1
