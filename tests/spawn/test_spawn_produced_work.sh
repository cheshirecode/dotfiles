#!/usr/bin/env bash
# bin/spawn-produced-work.sh against fixture fleet get/telemetry JSON only.
# Every guard branch provable red against the OLD behavior (delivery evidence
# accepted as proof): the §8 incident fixture (spawn live, first_message
# sent=true, zero model output) must read broken, and the red-proof mutation
# (guard trusts delivery evidence) must flip exactly that case. Absent-state
# cases are their own passes: a machine without fleet = absent; a missing
# session record = absent. The live station is never touched — FLEET_GET_JSON
# and FLEET_TELEMETRY_JSON point at fixture files and FLEET_BIN is pinned to
# a missing path so the guard never invokes a real fleet.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/spawn-pw.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

GUARD="$REPO/bin/spawn-produced-work.sh"
export FLEET_BIN="/nonexistent-spawn-produced-work-fleet"   # never invoke a real fleet
GET="$TMP/get.json"
TEL="$TMP/telemetry.json"

run_guard() {  # run_guard NAME -- prints output, returns the guard rc
  FLEET_GET_JSON="$GET" FLEET_TELEMETRY_JSON="$TEL" bash "$GUARD" "$1"
}

# A live session record with delivery evidence (what the fired automation saw).
printf '%s' '{"address":"t10s","name":"fl0-personal-tasks-2","state":"live","first_message":{"sent":true},"labels":{"fleet":"1","fleet.lane":"fleet-orchestrator"}}' > "$GET"

# --- 1. ok: opencode shape (tokens + turns) ---------------------------------
printf '%s' '{"harness":"opencode","state":"ok","tokens":57500,"has_tokens":true,"turns":1,"has_turns":true,"source":"opencode-footer","threshold":150000,"needs_cycle":false}' > "$TEL"
out=$(run_guard fl1-coder-1); rc=$?
[ "$rc" = 0 ] || note "ok-opencode: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^ok: session state=live produced model output' \
  || note "ok-opencode: no ok line for produced output: $out"

# --- 2. ok: agy shape (steps, no turns yet) ---------------------------------
printf '%s' '{"harness":"agy","state":"ok","tokens":76934,"has_tokens":true,"has_turns":false,"steps":12,"has_steps":true,"source":"agy-transcript","threshold":150000,"needs_cycle":false}' > "$TEL"
out=$(run_guard fl0-orchestrator-1); rc=$?
[ "$rc" = 0 ] || note "ok-agy: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^ok: .*steps=12' \
  || note "ok-agy: no ok line recognizing agy step evidence: $out"

# --- 3. THE §8 incident: delivery recorded, zero model output ---------------
# Spawn live, first_message sent=true, telemetry probe finds no assistant
# output (state=unknown, all evidence flags false) — the 401-death signature.
printf '%s' '{"harness":"agy","state":"unknown","has_tokens":false,"has_turns":false,"has_steps":false,"source":"agy-transcript","threshold":150000,"needs_cycle":false}' > "$TEL"
out=$(run_guard fl0-orchestrator-1); rc=$?
[ "$rc" -ne 0 ] || note "incident-401: guard exited 0 for a spawn with delivery but zero model output"
printf '%s\n' "$out" | grep -q '^broken: spawn accepted but produced no model output' \
  || note "incident-401: no broken line for zero produced output: $out"
printf '%s\n' "$out" | grep -q 'first_message sent=true' \
  || note "incident-401: broken line does not name the delivery evidence it is overriding"

# --- 4. telemetry probe broken ------------------------------------------------
printf '%s' '{"harness":"opencode","state":"broken","has_tokens":false,"has_turns":false,"source":"opencode-footer","threshold":150000,"needs_cycle":false}' > "$TEL"
out=$(run_guard fl1-coder-1); rc=$?
[ "$rc" -ne 0 ] || note "tel-broken: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: telemetry probe reports broken' \
  || note "tel-broken: no broken line for a broken telemetry probe"

# --- 5. absent: session record not found -------------------------------------
printf '%s' '{"error":{"kind":"not_found","message":"no terminal \"t404\""}}' > "$GET"
printf '%s' '{"harness":"opencode","state":"ok","tokens":1,"has_tokens":true,"turns":1,"has_turns":true,"source":"opencode-footer","threshold":150000,"needs_cycle":false}' > "$TEL"
out=$(run_guard t404); rc=$?
[ "$rc" = 0 ] || note "absent-session: guard exited $rc (absent is a state, not a failure): $out"
printf '%s\n' "$out" | grep -q '^absent: session record not found' \
  || note "absent-session: no absent line for a missing session record"

# --- 5b. absent via the REAL CLI path: error envelope arrives on STDERR ------
# A stub fleet emulating the live CLI: `get` prints the error envelope on
# stderr and exits 1. Without the 2>&1 merge in read_fixture_or the guard
# would read this as UNREADABLE (unknown) instead of absent.
FAKE="$TMP/fake-fleet"
cat > "$FAKE" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = "get" ]; then
  printf 'fleet: get: hc get: {"error":{"kind":"not_found","message":"no terminal"}}\n' >&2
  exit 1
fi
if [ "$1" = "telemetry" ]; then
  printf '{"harness":"opencode","state":"ok","tokens":1,"has_tokens":true,"turns":1,"has_turns":true,"source":"opencode-footer","threshold":150000,"needs_cycle":false}\n'
  exit 0
fi
printf 'stub: unexpected args: %s\n' "$*" >&2
exit 2
STUB
chmod +x "$FAKE"
out=$(FLEET_BIN="$FAKE" FLEET_GET_JSON="" FLEET_TELEMETRY_JSON="" bash "$GUARD" t404); rc=$?
[ "$rc" = 0 ] || note "absent-cli-stderr: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^absent: session record not found' \
  || note "absent-cli-stderr: stderr error envelope not classified as absent: $out"

# --- 6. absent: no fleet binary ----------------------------------------------
out=$(bash "$GUARD" fl1-coder-1); rc=$?
[ "$rc" = 0 ] || note "absent-fleet: guard exited $rc (a machine without fleet is absent, not broken): $out"
printf '%s\n' "$out" | grep -q '^absent: no fleet on PATH' \
  || note "absent-fleet: no absent line for a missing fleet binary"

# --- 7. unknown: telemetry JSON unreadable ------------------------------------
printf '%s' '{"address":"t10s","name":"fl0-personal-tasks-2","state":"live","first_message":{"sent":true}}' > "$GET"
printf 'not valid json {{{' > "$TEL"
out=$(run_guard fl0-personal-tasks-2); rc=$?
[ "$rc" = 0 ] || note "unknown-tel: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^unknown: telemetry exists but could not be read' \
  || note "unknown-tel: no unknown line for unreadable telemetry"

# --- 8. unknown: telemetry error envelope for an existing session -------------
printf '%s' '{"error":{"kind":"internal","message":"probe failed"}}' > "$TEL"
out=$(run_guard fl0-personal-tasks-2); rc=$?
[ "$rc" = 0 ] || note "unknown-env: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^unknown: telemetry returned an error envelope' \
  || note "unknown-env: no unknown line for a telemetry error envelope"

# --- 9. usage: no NAME -------------------------------------------------------
out=$(bash "$GUARD" 2>&1); rc=$?
[ "$rc" = 2 ] || note "usage: guard exited $rc, want 2 for a missing NAME"
printf '%s\n' "$out" | grep -q 'usage: spawn-produced-work.sh NAME' \
  || note "usage: no usage line on stderr"

if [ "$fails" -ne 0 ]; then
  echo "FAIL: $fails assertion(s) failed in spawn-produced-work fixtures"
  exit 1
fi
echo "ok: spawn-produced-work guard: produced-work assertion, per-branch red naming, absent/unknown separation, usage"
