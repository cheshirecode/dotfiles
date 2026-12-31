#!/usr/bin/env bash
# bin/handback-preflight.sh against fixture fleet/bridge/procedure/automation
# inputs only. Every guard branch provable red: dead automation target,
# over-budget bridge, missing section marker (t7k clobber), board/bridge
# mismatch (named-not-live), surprise live session, procedure referencing a
# missing address, and stale-default-lineage drift (live note under a
# different lineage id — t106 cycle-2 report §5). Absent-state cases are
# their own passes: a machine without
# fleet = absent, not broken; a missing bridge note = absent; an unset
# automations JSON = absent. The live station is never touched — FLEET_LS_JSON
# and the bridge/procedure/automation paths point at fixtures under TMP, and
# FLEET_BIN is pinned to a missing path so the guard never invokes a real
# fleet.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/handback.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

GUARD="$REPO/bin/handback-preflight.sh"
export HERDR_FLEET_STATE="$TMP/state"
export HANDBACK_BRIDGE_LINEAGE="fl0-orchestrator-1"
export FLEET_BIN="/nonexistent-handback-preflight-fleet"   # never invoke a real fleet
BRIDGE="$TMP/state/bridge/$HANDBACK_BRIDGE_LINEAGE.md"
PROC="$TMP/state/handback-procedure.md"
AUTOMATIONS="$TMP/automations.json"
SESSIONS="$TMP/sessions.json"
mkdir -p "$TMP/state/bridge"

# A live fleet session list (state field selects live vs not-live vs absent).
# Names follow the fleet lineage shape fl<gen>-<lane>-<n>; addresses are t<NN>.
write_sessions() {  # write_sessions <json-array-body>
  printf '%s' "$1" > "$SESSIONS"
}
mkbridge() {  # mkbridge <body>  -- writes the bridge note (markers + budget)
  {
    printf '# Bridge: %s\n\n' "$HANDBACK_BRIDGE_LINEAGE"
    printf -- '- updated: 2026-12-24T00:40:00Z\n\n'
    printf '%s\n' "$1"
  } > "$BRIDGE"
}
mkbridge_full() {  # the canonical five-marker bridge note naming every live session
  mkbridge '## COMMITS
- t78: handback guard landed

## OWNER DIRECTIVE
- hand back to agy at the quota boundary

## HANDBACK
- expected-live: t78, t80, t81, fl0-orchestrator-1

## PERSONAL-TASKS
- none open

## WINDOWS
- win worker idle
'
}

run_guard() {  # run_guard -- prints output, returns the guard rc (guard takes no args)
  FLEET_LS_JSON="$SESSIONS" \
  HANDBACK_BRIDGE_PATH="$BRIDGE" \
  HANDBACK_PROCEDURE_FILE="$PROC" \
  HC_AUTOMATIONS_JSON="$AUTOMATIONS" \
  bash "$GUARD"
}

# Three live fleet sessions, one existing-but-not-live (t99), one absent.
LIVE_SESSIONS='[
  {"address":"t78","name":"fl0-orchestrator-1","state":"live"},
  {"address":"t80","name":"fl1-coder-1","state":"live"},
  {"address":"t81","name":"fl1-coder-2","state":"live"},
  {"address":"t99","name":"fl1-reviewer-1","state":"closed"}
]'

# --- 1. green: every check ok -----------------------------------------------
write_sessions "$LIVE_SESSIONS"
mkbridge_full
# Bridge names t78/t80/t81 as expected-live; procedure references t78 (exists);
# automations target t78 (live). No surprises: every live session is named in
# the bridge (t78/t80/t81 all appear).
printf '%s' '[{"name":"watch","target":"t78"},{"name":"handback","target":"fl0-orchestrator-1"}]' > "$AUTOMATIONS"
printf 'hand back to t78 at the quota boundary\n' > "$PROC"
if out=$(run_guard); rc=$?; then
  printf '%s\n' "$out" | grep -q '^ok: bridge note .* within 3072-byte budget' \
    || note "green: no ok line for bridge budget"
  printf '%s\n' "$out" | grep -q '^ok: bridge note contains all required section markers' \
    || note "green: no ok line for required markers"
  printf '%s\n' "$out" | grep -q '^ok: automation watch target t78 exists and is live' \
    || note "green: no ok line for live automation target"
  printf '%s\n' "$out" | grep -q '^ok: board-vs-bridge: every bridge-named session is live' \
    || note "green: no ok line for board-vs-bridge"
  printf '%s\n' "$out" | grep -q '^ok: handback procedure reference t78 exists' \
    || note "green: no ok line for procedure reference"
  printf '%s\n' "$out" | grep -q '^broken:' && note "green: reported a broken line: $out"
else
  note "green: guard exited non-zero: $out"
fi

# --- 2. dead automation target (hazard 1) ----------------------------------
# Automation targets t99 (exists but closed) and t404 (no such session).
mkbridge_full
printf '%s' '[{"name":"watch","target":"t99"},{"name":"handback","target":"t404"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "dead target: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: automation watch targets t99 which exists but is not live' \
  || note "dead target: no broken line for not-live target t99"
printf '%s\n' "$out" | grep -q '^broken: automation handback targets t404 which is not a fleet session' \
  || note "dead target: no broken line for absent target t404"

# --- 3. over-budget bridge (hazard 3 / budget) -----------------------------
write_sessions "$LIVE_SESSIONS"
mkbridge_full
# Pad the bridge note past 3072 bytes by appending a long section under a
# marker that already exists, preserving the five required headings.
{
  cat "$BRIDGE"
  printf '\n%s\n' "$(printf 'x%.0s' {1..3100})"
} > "$BRIDGE.pad"
mv "$BRIDGE.pad" "$BRIDGE"
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "over-budget: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: bridge note .* over 3072-byte budget' \
  || note "over-budget: no over-budget broken line"

# --- 4. missing section marker (hazard 3 / t7k clobber) --------------------
write_sessions "$LIVE_SESSIONS"
mkbridge 't78 clobbered the note: done in one line.
'
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "clobbered: guard exited 0"
# A clobbered note loses all five markers; at least COMMITS must be reported
# missing (one assertion per mutation: prove the marker check fires).
printf '%s\n' "$out" | grep -q '^broken: bridge note missing required section marker: COMMITS' \
  || note "clobbered: no broken line for missing COMMITS marker"
printf '%s\n' "$out" | grep -q '^broken: bridge note missing required section marker: HANDBACK' \
  || note "clobbered: no broken line for missing HANDBACK marker"

# --- 5. board/bridge mismatch: named not live (hazard 1/2) -----------------
mkbridge '## COMMITS
- t78

## OWNER DIRECTIVE
- hand back

## HANDBACK
- expected-live: t78, t404

## PERSONAL-TASKS
- none

## WINDOWS
- none
'
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "named-not-live: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: bridge names t404 as expected-live but it is not in the live board' \
  || note "named-not-live: no broken line for t404"
# t80/t81 are live but the bridge does not name them -> surprise (case 6 also
# covers this, but the mismatch above must not be masked by the surprise check).
printf '%s\n' "$out" | grep -q '^broken: surprise: live fleet session' \
  || note "named-not-live: no surprise line for the un-named live sessions"

# --- 6. surprise live session (hazard 4) ----------------------------------
# Bridge names every live session EXCEPT t81, which is live and unnamed.
mkbridge '## COMMITS
- t78

## OWNER DIRECTIVE
- hand back

## HANDBACK
- expected-live: t78, t80

## PERSONAL-TASKS
- none

## WINDOWS
- none
'
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "surprise: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: surprise: live fleet session t81 (fl1-coder-2) not named in the bridge note' \
  || note "surprise: no broken line naming t81"

# --- 7. procedure references a missing address (hazard 1/2) ---------------
mkbridge_full
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78 and spawn t404\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "procedure-missing: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: handback procedure references t404 which does not exist in fleet' \
  || note "procedure-missing: no broken line for t404"

# --- 8. absent: no fleet (NOFLEET) — exit 0 with absent lines ---------------
mkbridge_full
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
rm -f "$SESSIONS"
out=$(FLEET_LS_JSON="" HANDBACK_BRIDGE_PATH="$BRIDGE" HANDBACK_PROCEDURE_FILE="$PROC" \
  HC_AUTOMATIONS_JSON="$AUTOMATIONS" bash "$GUARD" 2>&1); rc=$?
[ "$rc" = 0 ] || note "absent-fleet: guard exited $rc (a machine without fleet is absent, not broken): $out"
printf '%s\n' "$out" | grep -q '^absent: board-vs-bridge: fleet not installed' \
  || note "absent-fleet: no absent line for board-vs-bridge"
# The bridge-note check itself runs without fleet (it reads the file).
printf '%s\n' "$out" | grep -q '^ok: bridge note .* within 3072-byte budget' \
  || note "absent-fleet: bridge-note check did not run without fleet"

# --- 9. absent: no bridge note — exit 0 with an absent line ----------------
write_sessions "$LIVE_SESSIONS"
rm -f "$BRIDGE"
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" = 0 ] || note "absent-bridge: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^absent: no orchestrator bridge note' \
  || note "absent-bridge: no absent line for the missing bridge note"
printf '%s\n' "$out" | grep -q '^absent: board-vs-bridge: no bridge note' \
  || note "absent-bridge: no absent line for board-vs-bridge without a bridge"

# --- 10. absent: automations JSON unset — exit 0 with an absent line -------
write_sessions "$LIVE_SESSIONS"
mkbridge_full
printf 'hand back to t78\n' > "$PROC"
out=$(FLEET_LS_JSON="$SESSIONS" HANDBACK_BRIDGE_PATH="$BRIDGE" \
  HANDBACK_PROCEDURE_FILE="$PROC" HC_AUTOMATIONS_JSON="" bash "$GUARD" 2>&1); rc=$?
[ "$rc" = 0 ] || note "absent-automations: guard exited $rc: $out"
printf '%s\n' "$out" | grep -q '^absent: automations not enumerable (HC_AUTOMATIONS_JSON unset)' \
  || note "absent-automations: no absent line for unset automations JSON"

# --- 11. unreadable automations JSON — broken -----------------------------
write_sessions "$LIVE_SESSIONS"
mkbridge_full
printf 'not valid json {{{' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "bad-automations: guard exited 0"
printf '%s\n' "$out" | grep -q '^broken: automations JSON unreadable' \
  || note "bad-automations: no broken line for unreadable automations JSON"

# --- 12. drift: configured lineage note missing while the live note exists --
# (t106 cycle-2 report §5: the deployed default fl0-orchestrator-1.md was
# absent while the real note sat at bridge/orchestrator.md; the deployed guard
# read all-absent and exited 0, verifying nothing.) State exists under a
# different lineage id -> broken, not absent.
write_sessions "$LIVE_SESSIONS"
rm -f "$BRIDGE"
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
printf '# Bridge: orchestrator\n\n## COMMITS\n- live note\n' > "$TMP/state/bridge/orchestrator.md"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "drift: guard exited 0 while a live orchestrator note exists"
printf '%s\n' "$out" | grep -q '^broken: bridge note .*fl0-orchestrator-1\.md missing but .*bridge/orchestrator\.md exists' \
  || note "drift: no broken line naming the stale lineage id and the live sibling note"
# The board-vs-bridge check still reports its own absent honestly (no bridge
# at the configured path to cross-check); the drift line is what fails the run.
rm -f "$TMP/state/bridge/orchestrator.md"

# --- 13. non-orchestrator coordinator lineages (personal-tasks, worklog-orchestrator)
# pass without hardcoded orchestrator.md headings, while still enforcing budget.
for coord in personal-tasks worklog-orchestrator; do
  coord_bridge="$TMP/state/bridge/$coord.md"
  cat > "$coord_bridge" <<EOF
# Bridge: $coord

## CURRENT
- live: t78, t80, t81

## NEXT
- keep going
EOF
  printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
  printf 'hand back to t78\n' > "$PROC"
  out=$(FLEET_LS_JSON="$SESSIONS" HANDBACK_BRIDGE_LINEAGE="$coord" \
    HANDBACK_BRIDGE_PATH="$coord_bridge" HANDBACK_PROCEDURE_FILE="$PROC" \
    HC_AUTOMATIONS_JSON="$AUTOMATIONS" bash "$GUARD" 2>&1); rc=$?
  [ "$rc" = 0 ] || note "non-orch ($coord): expected exit 0, got $rc: $out"
  printf '%s\n' "$out" | grep -q '^broken:' && note "non-orch ($coord): unexpected broken line: $out"
  printf '%s\n' "$out" | grep -q "^ok: bridge note for lineage $coord uses non-orchestrator headings" \
    || note "non-orch ($coord): missing non-orchestrator headings ok line: $out"
  rm -f "$coord_bridge"
done

# Non-orchestrator lineage still does not false-trigger orchestrator.md drift when absent.
printf '# Bridge: orchestrator\n\n## COMMITS\n- live note\n' > "$TMP/state/bridge/orchestrator.md"
out=$(FLEET_LS_JSON="$SESSIONS" HANDBACK_BRIDGE_LINEAGE="personal-tasks" \
  HANDBACK_BRIDGE_PATH="$TMP/state/bridge/personal-tasks.md" \
  HANDBACK_PROCEDURE_FILE="$PROC" HC_AUTOMATIONS_JSON="$AUTOMATIONS" bash "$GUARD" 2>&1); rc=$?
[ "$rc" = 0 ] || note "non-orch absent: expected exit 0 even when orchestrator.md exists, got $rc: $out"
printf '%s\n' "$out" | grep -q '^absent: no orchestrator bridge note' \
  || note "non-orch absent: expected absent line: $out"
rm -f "$TMP/state/bridge/orchestrator.md"

# --- 14. non-LLM command tabs (labels['fleet.kind'] == 'cmd') ---------------
# (a) active fleet.kind=cmd tab omitted from bridge -> exit 0 (ok)
write_sessions '[
  {"address":"t78","name":"fl0-orchestrator-1","state":"live"},
  {"address":"t80","name":"fl1-coder-1","state":"live"},
  {"address":"t81","name":"fl1-coder-2","state":"live"},
  {"address":"t88","name":"push-ci","state":"live","labels":{"fleet.kind":"cmd"}}
]'
mkbridge_full
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(run_guard); rc=$?
[ "$rc" = 0 ] || note "cmd-tab (a): expected exit 0 when fleet.kind=cmd tab omitted, got $rc: $out"
printf '%s\n' "$out" | grep -q '^ok: board-vs-bridge: ignoring live command tab t88 (push-ci) \[fleet\.kind=cmd\]' \
  || note "cmd-tab (a): missing ok line for fleet.kind=cmd tab t88: $out"
printf '%s\n' "$out" | grep -q '^broken:' && note "cmd-tab (a): unexpected broken line: $out"

# (b) active LLM session omitted from bridge -> exit 1 (broken: surprise)
write_sessions '[
  {"address":"t78","name":"fl0-orchestrator-1","state":"live"},
  {"address":"t80","name":"fl1-coder-1","state":"live"},
  {"address":"t81","name":"fl1-coder-2","state":"live"},
  {"address":"t88","name":"push-ci","state":"live","labels":{"fleet.kind":"cmd"}},
  {"address":"t89","name":"fl1-rogue-1","state":"live","labels":{"fleet.kind":"worker"}}
]'
mkbridge_full
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "cmd-tab (b): expected exit 1 when LLM session t89 omitted"
printf '%s\n' "$out" | grep -q '^broken: surprise: live fleet session t89 (fl1-rogue-1) not named in the bridge note' \
  || note "cmd-tab (b): missing broken surprise line for t89: $out"
printf '%s\n' "$out" | grep -q '^broken: surprise:.*t88' \
  && note "cmd-tab (b): falsely flagged fleet.kind=cmd tab t88 as surprise: $out"

# (c) active LLM session named in bridge -> exit 0 (ok)
mkbridge '## COMMITS
- t78: handback guard landed

## OWNER DIRECTIVE
- hand back at the quota boundary

## HANDBACK
- expected-live: t78, t80, t81, t89, fl0-orchestrator-1

## PERSONAL-TASKS
- none open

## WINDOWS
- win worker idle
'
out=$(run_guard); rc=$?
[ "$rc" = 0 ] || note "cmd-tab (c): expected exit 0 when LLM session t89 named in bridge, got $rc: $out"
printf '%s\n' "$out" | grep -q '^ok: board-vs-bridge: every bridge-named session is live' \
  || note "cmd-tab (c): missing ok line for board-vs-bridge: $out"
printf '%s\n' "$out" | grep -q '^broken:' && note "cmd-tab (c): unexpected broken line: $out"

# --- 15. default lineage resolves to bridge/orchestrator.md -----------------
# When HANDBACK_BRIDGE_LINEAGE and HANDBACK_BRIDGE_PATH are unset, the guard
# must check $HERDR_FLEET_STATE/bridge/orchestrator.md directly instead of a
# stale lineage id like fl0-orchestrator-1.
write_sessions "$LIVE_SESSIONS"
rm -f "$BRIDGE"
default_bridge="$TMP/state/bridge/orchestrator.md"
cat > "$default_bridge" <<'EOF'
# Bridge: orchestrator

## COMMITS
- t78: handback guard landed

## OWNER DIRECTIVE
- hand back to agy at the quota boundary

## HANDBACK
- expected-live: t78, t80, t81, fl0-orchestrator-1

## PERSONAL-TASKS
- none open

## WINDOWS
- win worker idle
EOF
printf '%s' '[{"name":"watch","target":"t78"}]' > "$AUTOMATIONS"
printf 'hand back to t78\n' > "$PROC"
out=$(env -u HANDBACK_BRIDGE_LINEAGE -u HANDBACK_BRIDGE_PATH \
  FLEET_LS_JSON="$SESSIONS" HANDBACK_PROCEDURE_FILE="$PROC" \
  HC_AUTOMATIONS_JSON="$AUTOMATIONS" bash "$GUARD" 2>&1); rc=$?
[ "$rc" = 0 ] || note "default-lineage: expected exit 0 against bridge/orchestrator.md, got $rc: $out"
printf '%s\n' "$out" | grep -q '^ok: bridge note .*bridge/orchestrator\.md within 3072-byte budget' \
  || note "default-lineage: guard did not read bridge/orchestrator.md by default: $out"
printf '%s\n' "$out" | grep -q '^ok: board-vs-bridge: every bridge-named session is live' \
  || note "default-lineage: board-vs-bridge did not run against bridge/orchestrator.md: $out"
printf '%s\n' "$out" | grep -q '^broken:' && note "default-lineage: unexpected broken line: $out"
rm -f "$default_bridge"

if [ "$fails" -ne 0 ]; then
  echo "FAIL: $fails assertion(s) failed in handback-preflight fixtures"
  exit 1
fi
echo "ok: handback-preflight guard: green, per-branch red naming, absent/invalid separation, surprise detection"