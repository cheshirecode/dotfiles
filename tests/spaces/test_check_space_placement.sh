#!/usr/bin/env bash
# bin/check-space-placement.sh against fixture docs.json + fleet ls JSON only.
# Every guard branch provable red: wrong-space spawn (incident 6a: the
# personal-tasks coordinator sitting in the dotfiles space while an expect
# rule names personal-tasks), a herdr.space id absent from the registry (the
# blind-copy signature, incident 6b), an expected terminal missing or not
# live, an unresolvable expected space, and a malformed expect pair. The
# name-resolution contract is load-bearing: the red-proof mutation (naive
# id-only expect comparison) must flip the green by-name case. Absent-state
# cases are their own passes: no registry file = absent; no fleet = absent.
# The live station and the real registry are never touched — DOCS_JSON and
# FLEET_LS_JSON point at fixtures and FLEET_BIN is pinned to a missing path.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/space-pl.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

GUARD="$REPO/bin/check-space-placement.sh"
export FLEET_BIN="/nonexistent-space-placement-fleet"   # never invoke a real fleet
export DOCS_JSON="$TMP/docs.json"
SESSIONS="$TMP/sessions.json"

# Registry mirrors the live shape: dotfiles space has an EMPTY name (name
# resolution is by folder basename there), personal-tasks has a name.
# Ids are fixture-shaped, not the real ones.
cat > "$DOCS_JSON" <<'JSON'
{"herdr-app":{"value":{"spaces":[
  {"id":"spdotfiles00000000000000000000000000001","name":"","folder":"/home/user/projects/dotfiles","tabs":[]},
  {"id":"sppersonaltasks0000000000000000000000002","name":"personal-tasks","folder":"","tabs":[]}
]}}}
JSON

# Live fleet sessions: every live session named in the bridge-free sweep.
# t-orc = dotfiles coordinator; t-pt = the personal-tasks coordinator;
# t-w1  = a dotfiles worker. t-pt starts CORRECTLY placed.
write_sessions() { printf '%s' "$1" > "$SESSIONS"; }
GOOD='[
 {"address":"t-orc","name":"fl1-orchestrator-1","state":"live","labels":{"herdr.space":"spdotfiles00000000000000000000000000001"}},
 {"address":"t-pt","name":"fl0-personal-tasks-2","state":"live","labels":{"herdr.space":"sppersonaltasks0000000000000000000000002"}},
 {"address":"t-w1","name":"fl1-coder-1","state":"live","fleet_labels":{"herdr.space":"spdotfiles00000000000000000000000000001"}}
]'
run_guard() {  # run_guard [EXPECT] -- prints output, returns the guard rc
  if [ -n "${1:-}" ]; then
    FLEET_LS_JSON="$SESSIONS" SPACE_PLACEMENT_EXPECT="$1" bash "$GUARD"
  else
    FLEET_LS_JSON="$SESSIONS" bash "$GUARD"
  fi
}

# --- 1. green: correct placements + a by-name expect rule --------------------
write_sessions "$GOOD"
out=$(run_guard "fl0-personal-tasks-2=personal-tasks"); rc=$?
[ "$rc" = 0 ] || note "green: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^ok: terminal fl0-personal-tasks-2 (t-pt) landed in space .*personal-tasks' \
  || note "green: no ok line for the correctly placed personal-tasks coordinator: $out"
# The dotfiles space has an EMPTY name; the sweep must say so honestly
# (registry-mirror visibility that `fleet ls` lacks) instead of printing ''.
printf '%s\n' "$out" | grep -q "^ok: terminal fl1-orchestrator-1 (t-orc) landed in space '(unnamed)' folder=dotfiles" \
  || note "green: unnamed dotfiles space not displayed with its folder: $out"
printf '%s\n' "$out" | grep -q '^ok: terminal fl0-personal-tasks-2 is in expected space' \
  || note "green: by-name expect rule did not match: $out"

# --- 2. incident 6a: wrong-space spawn ---------------------------------------
# The personal-tasks coordinator sits in the DOTFILES space; the expect rule
# demands personal-tasks -> broken naming both sides.
write_sessions '[
 {"address":"t-orc","name":"fl1-orchestrator-1","state":"live","labels":{"herdr.space":"spdotfiles00000000000000000000000000001"}},
 {"address":"t-pt","name":"fl0-personal-tasks-2","state":"live","labels":{"herdr.space":"spdotfiles00000000000000000000000000001"}}
]'
out=$(run_guard "t-pt=personal-tasks"); rc=$?
[ "$rc" -ne 0 ] || note "wrong-space: guard exited 0 for the coordinator in the dotfiles space"
printf '%s\n' "$out" | grep -q "^broken: terminal t-pt is in space .* but expected .* wrong-space spawn" \
  || note "wrong-space: no broken line naming the resolved wrong space and the expectation: $out"

# --- 3. incident 6b: space id not in the registry (blind copy) ----------------
write_sessions '[
 {"address":"t-orc","name":"fl1-orchestrator-1","state":"live","labels":{"herdr.space":"spdotfiles00000000000000000000000000001"}},
 {"address":"t-pt","name":"fl0-personal-tasks-2","state":"live","labels":{"herdr.space":"spdeadbeefnotarealspaceid00000000001"}}
]'
out=$(run_guard "t-orc=dotfiles"); rc=$?
[ "$rc" -ne 0 ] || note "stale-id: guard exited 0 for a herdr.space id missing from the registry"
printf '%s\n' "$out" | grep -q '^broken: terminal fl0-personal-tasks-2 (t-pt) is in space spdeadbeefnotarealspaceid00000000001 which is not in the registry' \
  || note "stale-id: no broken line for the unregistered space id: $out"

# --- 4. expected terminal missing / not live ---------------------------------
write_sessions "$GOOD"
out=$(run_guard "t-404=personal-tasks,t-orc=dotfiles,t-w1=dotfiles"); rc=$?
[ "$rc" -ne 0 ] || note "expect-missing: guard exited 0 while the expected terminal does not exist"
printf '%s\n' "$out" | grep -q '^broken: expected terminal t-404 not found in fleet ls' \
  || note "expect-missing: no broken line for the missing expected terminal: $out"
write_sessions '[
 {"address":"t-orc","name":"fl1-orchestrator-1","state":"live","labels":{"herdr.space":"spdotfiles00000000000000000000000000001"}},
 {"address":"t-pt","name":"fl0-personal-tasks-2","state":"closed","labels":{"herdr.space":"sppersonaltasks0000000000000000000000002"}}
]'
out=$(run_guard "t-pt=personal-tasks"); rc=$?
[ "$rc" -ne 0 ] || note "expect-dead: guard exited 0 while the expected terminal is closed"
printf '%s\n' "$out" | grep -q '^broken: expected terminal t-pt exists but is not live (state=closed)' \
  || note "expect-dead: no broken line for the not-live expected terminal: $out"

# --- 5. unresolvable + malformed expectations --------------------------------
write_sessions "$GOOD"
out=$(run_guard "t-orc=no-such-space-xyz"); rc=$?
[ "$rc" -ne 0 ] || note "expect-unresolved: guard exited 0"
printf '%s\n' "$out" | grep -q "^broken: expected space 'no-such-space-xyz' for terminal t-orc is unresolvable" \
  || note "expect-unresolved: no broken line for an unresolvable expected space: $out"
out=$(run_guard "t-pt"); rc=$?
[ "$rc" -ne 0 ] || note "expect-malformed: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: malformed SPACE_PLACEMENT_EXPECT pair' \
  || note "expect-malformed: no broken line for the malformed pair"

# --- 6. unknown: live terminal without a herdr.space label --------------------
write_sessions '[
 {"address":"t-orc","name":"fl1-orchestrator-1","state":"live","labels":{}},
 {"address":"t-pt","name":"fl0-personal-tasks-2","state":"live","labels":{"herdr.space":"sppersonaltasks0000000000000000000000002"}}
]'
out=$(run_guard "t-pt=personal-tasks"); rc=$?
[ "$rc" = 0 ] || note "no-label: guard exited $rc (an unlabeled terminal is unknown, not broken): $out"
printf '%s\n' "$out" | grep -q '^unknown: terminal fl1-orchestrator-1 (t-orc) has no herdr.space label' \
  || note "no-label: no unknown line for the unlabeled terminal: $out"

# --- 7. absent: no registry file ----------------------------------------------
mv "$DOCS_JSON" "$DOCS_JSON.away"
write_sessions "$GOOD"
out=$(run_guard); rc=$?
[ "$rc" = 0 ] || note "absent-registry: guard exited $rc (a machine without the registry is absent, not broken): $out"
printf '%s\n' "$out" | grep -q '^absent: space registry not found' \
  || note "absent-registry: no absent line for the missing registry"
mv "$DOCS_JSON.away" "$DOCS_JSON"

# --- 8. unknown: registry unreadable ------------------------------------------
printf 'not valid json {{{' > "$DOCS_JSON"
out=$(run_guard); rc=$?
[ "$rc" = 0 ] || note "unknown-registry: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^unknown: space registry at .* is unreadable' \
  || note "unknown-registry: no unknown line for an unreadable registry"

# --- 9. absent: no fleet binary -----------------------------------------------
# Restore the good registry: case 8 corrupted it and absence of the fleet
# binary is a DIFFERENT absent-state than an unreadable registry.
cat > "$DOCS_JSON" <<'JSON'
{"herdr-app":{"value":{"spaces":[
  {"id":"spdotfiles00000000000000000000000000001","name":"","folder":"/home/user/projects/dotfiles","tabs":[]},
  {"id":"sppersonaltasks0000000000000000000000002","name":"personal-tasks","folder":"","tabs":[]}
]}}}
JSON
write_sessions "$GOOD"
out=$(FLEET_LS_JSON="" bash "$GUARD"); rc=$?
[ "$rc" = 0 ] || note "absent-fleet: guard exited $rc (a machine without fleet is absent, not broken): $out"
printf '%s\n' "$out" | grep -q '^absent: fleet not installed' \
  || note "absent-fleet: no absent line for a missing fleet binary"

if [ "$fails" -ne 0 ]; then
  echo "FAIL: $fails assertion(s) failed in check-space-placement fixtures"
  exit 1
fi
echo "ok: check-space-placement guard: placement sweep, expect rules, registry-membership red naming, absent/unknown separation"
