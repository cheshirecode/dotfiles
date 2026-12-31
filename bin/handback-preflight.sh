#!/usr/bin/env bash
# Guard: handback/respawn handover staleness. Run before a handback/respawn
# automation fires; a handback firing on stale handover state is a silent
# failure.
#
# Incidents (2026-12-24 fleet coordinator takeover/handback cycle):
#   1. Both automations (watch + handback) targeted the PREVIOUS dogfood
#      session, not the acting root — retargeting was a takeover-checklist
#      step that could have been skipped; firing into a dead session = silent.
#   2. The watch prompt referenced a worker (t76/fl1-mail-dedup) that no longer
#      matched the board (t77 existed) — prompt drift vs the live board.
#   3. A worker CLOBBERED the orchestrator bridge note with a one-line
#      completion note (t7k incident) — the handover state was destroyed and
#      only a manual restore saved the handback.
#   4. Workers spawned mid-stint (t80/t81) were invisible to the handback
#      prompt, which was written pre-stint ("stray workers" only vaguely).
#   5. America/Vancouver is permanently UTC-7 since tzdata 2026b (BC permanent
#      DST); wall-clock labels ("00:40") mislead across stale-tz processes.
#   6. An oc model tier went unavailable (flash#low on OpenRouter) and hung
#      spawned sessions idle — recovery was respawn with an explicit different
#      model.
#
# Class: diagnostic-from-wrong-vantage — handover state read from a stale
# snapshot while the stint mutated the board. No scanner sees this (it is a
# procedure shape, not a code smell); checked by procedure, like the other
# "diagnostic from the wrong vantage" guards in this tree.
#
# States (a diagnostic must separate absent from ok):
#   ok      the check read live state and found nothing broken -> one "ok:" line
#   broken  the check read live state and found a staleness hazard -> one
#           "broken:" line; the guard exits 1
#   absent  the platform does not expose the state this check needs (no fleet,
#           no bridge note, no automations JSON) -> one "absent:" line; exit 0.
#           A machine without the stack cannot verify, and failing there gets
#           the guard deleted.
#   unknown the state exists but could not be read (fleet errored, JSON
#           unreadable) -> one "unknown:" line; exit 0.
#
# Fast (<5s): one `fleet ls --json --all` call, no LLM, POSIX bash + python3.
#
# Inputs (env, overridable for tests):
#   FLEET_BIN                fleet CLI (default: fleet)
#   HERDR_FLEET_STATE        fleet state dir (default: ~/.local/state/herdr-fleet)
#   HANDBACK_BRIDGE_LINEAGE  orchestrator lineage id (default: fl0-orchestrator-1)
#   HANDBACK_BRIDGE_PATH     override the bridge-note path directly
#   HANDBACK_PROCEDURE_FILE  handback procedure text (default:
#                            <state>/handback-procedure.md)
#   HC_AUTOMATIONS_JSON      JSON array of {name,target} automations (optional)
#   FLEET_LS_JSON            override `fleet ls --json --all` output (tests)
#
# Tests: tests/handback/test_handback_preflight.sh pins FLEET_LS_JSON and the
# bridge/procedure/automations paths to fixture files; the live station is
# never touched.

set -uo pipefail

FLEET_BIN="${FLEET_BIN:-fleet}"
STATE_DIR="${HERDR_FLEET_STATE:-$HOME/.local/state/herdr-fleet}"
BRIDGE_LINEAGE="${HANDBACK_BRIDGE_LINEAGE:-fl0-orchestrator-1}"
BRIDGE_PATH="${HANDBACK_BRIDGE_PATH:-$STATE_DIR/bridge/$BRIDGE_LINEAGE.md}"
PROCEDURE_FILE="${HANDBACK_PROCEDURE_FILE:-$STATE_DIR/handback-procedure.md}"
AUTOMATIONS_JSON="${HC_AUTOMATIONS_JSON:-}"
FLEET_LS_JSON="${FLEET_LS_JSON:-}"

BRIDGE_MAX_BYTES=3072

# True when BRIDGE_LINEAGE names a primary fleet orchestrator coordinator
# (orchestrator or fl<gen>-orchestrator-*). Non-orchestrator coordinators
# (e.g. personal-tasks, worklog-orchestrator) carry their own domain headings
# and are not bound to the five orchestrator.md headings.
is_orchestrator_lineage() {
  case "$BRIDGE_LINEAGE" in
    orchestrator|fl[0-9]*-orchestrator-*) return 0 ;;
    *) return 1 ;;
  esac
}

# Required section markers in the orchestrator bridge note. Derived from the
# note's current `## <HEADING>` section headings; update both together when the
# note evolves (registry-mirror honesty — this list is the second copy).
required_markers() {
  if is_orchestrator_lineage; then
    printf '%s\n' \
      "COMMITS" \
      "OWNER DIRECTIVE" \
      "HANDBACK" \
      "PERSONAL-TASKS" \
      "WINDOWS"
  fi
}

rc=0
emit_broken()  { printf 'broken: %s\n'  "$1"; rc=1; }
emit_absent()  { printf 'absent: %s\n'  "$1"; }
emit_unknown() { printf 'unknown: %s\n' "$1"; }
emit_ok()      { printf 'ok: %s\n'      "$1"; }

# --- live + existing sessions -----------------------------------------------
# Read `fleet ls --json --all` once; emit TSV
# `address<TAB>name<TAB>state<TAB>kind` for every fleet session, where `kind`
# is `labels['fleet.kind']` when present (e.g. `cmd` for non-LLM command tabs).
# Sentinels: NOFLEET (no fleet on PATH), UNKNOWN (fleet present but output
# unreadable). Cached in $SESSIONS for the membership helpers.
read_sessions() {
  local raw
  if [ -n "$FLEET_LS_JSON" ] && [ -f "$FLEET_LS_JSON" ]; then
    raw="$(cat "$FLEET_LS_JSON" 2>/dev/null)" || raw=""
  elif command -v "$FLEET_BIN" >/dev/null 2>&1; then
    raw="$("$FLEET_BIN" ls --json --all 2>/dev/null)" || raw=""
  else
    printf 'NOFLEET\n'; return 0
  fi
  if [ -z "$raw" ]; then printf 'UNKNOWN\n'; return 0; fi
  python3 - "$raw" <<'PY'
import json
import sys

try:
    doc = json.loads(sys.argv[1])
except ValueError:
    print("UNKNOWN")
    raise SystemExit
if not isinstance(doc, list):
    print("UNKNOWN")
    raise SystemExit
for t in doc:
    if not isinstance(t, dict):
        continue
    labels = t.get('labels')
    kind = labels.get('fleet.kind', '') if isinstance(labels, dict) else ''
    if not isinstance(kind, str):
        kind = ''
    print(f"{t.get('address', '')}\t{t.get('name', '')}\t{t.get('state', '')}\t{kind}")
PY
}

SESSIONS="$(read_sessions)"

# fleet_ok -> 0 when the session list is real (not NOFLEET/UNKNOWN), 1 otherwise.
# Checks that need fleet report absent/unknown rather than broken when it is not.
fleet_ok() { case "$SESSIONS" in NOFLEET|UNKNOWN) return 1;; esac; return 0; }

# is_live <tok>  -> 0 if tok matches a live session (addr or name), 1 otherwise.
is_live() {
  local tok="$1" addr name state
  while IFS=$'\t' read -r addr name state _; do
    [ "$state" = "live" ] || continue
    [ "$addr" = "$tok" ] && return 0
    [ "$name" = "$tok" ] && return 0
  done <<<"$SESSIONS"
  return 1
}

# exists <tok> -> 0 if tok matches any fleet session (addr or name), 1 otherwise.
exists() {
  local tok="$1" addr name
  while IFS=$'\t' read -r addr name _; do
    [ "$addr" = "$tok" ] && return 0
    [ "$name" = "$tok" ] && return 0
  done <<<"$SESSIONS"
  return 1
}

# extract_addrs <path> -> fleet address tokens (t<digits>, fl<gen>-<lane>-<n>)
# found in the file, one per line. JSON state the guard acts on is parsed,
# not grepped; prose tokens are matched by the fleet address shape only.
extract_addrs() {
  python3 - "$1" <<'PY'
import pathlib
import re
import sys

text = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8", errors="replace")
toks = set()
for m in re.finditer(r"\bt\d+\b", text):
    toks.add(m.group(0))
for m in re.finditer(r"\bfl\d+-[a-z][a-z0-9-]*-\d+\b", text):
    toks.add(m.group(0))
for t in sorted(toks):
    print(t)
PY
}

# --- check 2: bridge note ---------------------------------------------------
check_bridge() {
  if [ ! -e "$BRIDGE_PATH" ]; then
    # Drift detection (t106 cycle-2 report §5, 09:58Z live run): the deployed
    # default lineage fl0-orchestrator-1 had no bridge file while the live
    # orchestrator note sat at bridge/orchestrator.md — every check read
    # absent and the guard exited 0, verifying nothing. State EXISTS here
    # (a live note under a different lineage id), so this is broken, not
    # absent. The literal file name is load-bearing: it is the observed
    # sibling note, not a glob.
    if is_orchestrator_lineage && [ -f "$STATE_DIR/bridge/orchestrator.md" ]; then
      emit_broken "bridge note $BRIDGE_PATH missing but $STATE_DIR/bridge/orchestrator.md exists — the guard is pointed at a stale lineage id and verified nothing; repoint HANDBACK_BRIDGE_LINEAGE (or HANDBACK_BRIDGE_PATH) at the live note, de-tokenizing closed sessions from it first (report §5 step order: repoint without de-tokenize flips the handback to broken/STOP)"
      return 0
    fi
    emit_absent "no orchestrator bridge note at $BRIDGE_PATH — handover state cannot be read"
    return 0
  fi
  if [ ! -f "$BRIDGE_PATH" ] || [ ! -r "$BRIDGE_PATH" ]; then
    emit_broken "bridge note path $BRIDGE_PATH is not a readable regular file"
    return 0
  fi
  local size
  size=$(wc -c < "$BRIDGE_PATH" | tr -d ' ')
  if [ "$size" -gt "$BRIDGE_MAX_BYTES" ]; then
    emit_broken "bridge note $BRIDGE_PATH over $BRIDGE_MAX_BYTES-byte budget ($size bytes)"
  else
    emit_ok "bridge note $BRIDGE_PATH within $BRIDGE_MAX_BYTES-byte budget ($size bytes)"
  fi
  # Required section markers. The floor is declared above (required_markers)
  # and the note is checked against it; a clobbered note (t7k) loses them all.
  local have_markers missing=0 marker
  have_markers=$(python3 - "$BRIDGE_PATH" <<'PY'
import pathlib
import re
import sys

text = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8", errors="replace")
heads = {m.group(1).strip() for m in re.finditer(r"^##\s+(.+?)\s*$", text, re.MULTILINE)}
for h in sorted(heads):
    print(h)
PY
)
  while IFS= read -r marker; do
    [ -n "$marker" ] || continue
    if ! printf '%s\n' "$have_markers" | grep -qxF "$marker"; then
      emit_broken "bridge note missing required section marker: $marker"
      missing=1
    fi
  done < <(required_markers)
  if [ "$missing" -eq 0 ] && [ -n "$have_markers" ]; then
    if is_orchestrator_lineage; then
      emit_ok "bridge note contains all required section markers ($(printf '%s\n' "$have_markers" | grep -c .) headings)"
    else
      emit_ok "bridge note for lineage $BRIDGE_LINEAGE uses non-orchestrator headings ($(printf '%s\n' "$have_markers" | grep -c .) headings)"
    fi
  fi
}

# --- check 1: automations ---------------------------------------------------
# Every automation whose action targets a fleet-managed session: the target
# session EXISTS and is live. Automations are listed via the session's own
# automation tooling; where the platform does not expose that (no
# HC_AUTOMATIONS_JSON), report absent honestly.
check_automations() {
  if [ -z "$AUTOMATIONS_JSON" ]; then
    emit_absent "automations not enumerable (HC_AUTOMATIONS_JSON unset); verify targets by hand"
    return 0
  fi
  if [ ! -e "$AUTOMATIONS_JSON" ]; then
    emit_absent "automations file $AUTOMATIONS_JSON does not exist"
    return 0
  fi
  if ! fleet_ok; then
    case "$SESSIONS" in
      NOFLEET) emit_absent "automations: fleet not installed; cannot verify targets" ;;
      UNKNOWN) emit_unknown "automations: could not read \`fleet ls --json --all\`" ;;
    esac
    return 0
  fi
  local rows
  rows=$(python3 - "$AUTOMATIONS_JSON" <<'PY'
import json
import sys

try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except (OSError, ValueError) as exc:
    print(f"UNREADABLE {exc}"); raise SystemExit
if not isinstance(doc, list):
    print("UNREADABLE not a JSON array"); raise SystemExit
for a in doc:
    if not isinstance(a, dict):
        continue
    name = a.get("name", "")
    target = a.get("target", "") or a.get("target_addr", "") or ""
    if target:
        print(f"{name}\t{target}")
PY
)
  case "$rows" in
    UNREADABLE*)
      emit_broken "automations JSON unreadable: ${rows#UNREADABLE }"
      return 0 ;;
  esac
  if [ -z "$rows" ]; then
    emit_ok "no automations with fleet-managed targets declared"
    return 0
  fi
  local name target
  while IFS=$'\t' read -r name target; do
    [ -n "$target" ] || continue
    if exists "$target" && is_live "$target"; then
      emit_ok "automation $name target $target exists and is live"
    elif exists "$target"; then
      emit_broken "automation $name targets $target which exists but is not live"
    else
      emit_broken "automation $name targets $target which is not a fleet session"
    fi
  done <<<"$rows"
}

# --- check 3: board-vs-bridge -----------------------------------------------
# Every session the bridge names as expected-live is live; any live fleet
# session NOT named in the bridge is a surprise (exit non-zero on surprises —
# the handback must not proceed blind), except transient non-LLM command tabs
# labeled `fleet.kind=cmd`.
check_board_bridge() {
  if [ ! -e "$BRIDGE_PATH" ]; then
    emit_absent "board-vs-bridge: no bridge note at $BRIDGE_PATH to cross-check"
    return 0
  fi
  case "$SESSIONS" in
    NOFLEET) emit_absent "board-vs-bridge: fleet not installed; cannot enumerate live sessions"; return 0 ;;
    UNKNOWN) emit_unknown "board-vs-bridge: could not read \`fleet ls --json --all\`"; return 0 ;;
  esac
  local bridge_addrs named_not_live=0 surprises=0 tok addr name state kind
  bridge_addrs="$(extract_addrs "$BRIDGE_PATH")"
  # (a) every session the bridge names as expected-live is live.
  while IFS= read -r tok; do
    [ -n "$tok" ] || continue
    if ! is_live "$tok"; then
      emit_broken "bridge names $tok as expected-live but it is not in the live board"
      named_not_live=1
    fi
  done <<<"$bridge_addrs"
  # (b) any live session not named in the bridge is a surprise, except
  # transient non-LLM command tabs (labels['fleet.kind'] == 'cmd').
  while IFS=$'\t' read -r addr name state kind; do
    [ "$state" = "live" ] || continue
    [ -n "$addr" ] || continue
    if ! printf '%s\n' "$bridge_addrs" | grep -qxF "$addr" \
       && ! printf '%s\n' "$bridge_addrs" | grep -qxF "$name"; then
      if [ "$kind" = "cmd" ]; then
        emit_ok "board-vs-bridge: ignoring live command tab $addr ($name) [fleet.kind=cmd]"
      else
        emit_broken "surprise: live fleet session $addr ($name) not named in the bridge note"
        surprises=1
      fi
    fi
  done <<<"$SESSIONS"
  if [ "$named_not_live" -eq 0 ] && [ "$surprises" -eq 0 ]; then
    emit_ok "board-vs-bridge: every bridge-named session is live; no surprise live sessions"
  fi
}

# --- check 4: handback procedure addresses ----------------------------------
# Every fleet address referenced by the handback procedure line exists.
check_procedure() {
  if [ ! -e "$PROCEDURE_FILE" ]; then
    emit_absent "handback procedure file $PROCEDURE_FILE does not exist; cannot verify referenced addresses"
    return 0
  fi
  if ! fleet_ok; then
    case "$SESSIONS" in
      NOFLEET) emit_absent "handback procedure: fleet not installed; cannot verify referenced addresses" ;;
      UNKNOWN) emit_unknown "handback procedure: could not read \`fleet ls --json --all\`" ;;
    esac
    return 0
  fi
  local addrs tok
  addrs="$(extract_addrs "$PROCEDURE_FILE")"
  if [ -z "$addrs" ]; then
    emit_ok "handback procedure references no fleet addresses"
    return 0
  fi
  while IFS= read -r tok; do
    [ -n "$tok" ] || continue
    if exists "$tok"; then
      emit_ok "handback procedure reference $tok exists"
    else
      emit_broken "handback procedure references $tok which does not exist in fleet"
    fi
  done <<<"$addrs"
}

check_bridge
check_automations
check_board_bridge
check_procedure
exit "$rc"