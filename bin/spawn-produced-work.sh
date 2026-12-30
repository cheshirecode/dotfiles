#!/usr/bin/env bash
# Guard: a spawn is not evidence of the spawn (AGENTS.md, "A spawn is not
# evidence of the spawn"). Verify that a spawned/automation-triggered child
# session actually PRODUCED model output, not merely that delivery fired.
#
# Incident (t106 cycle-2 report §8, 2026-12-30): both handback-automation
# fires recorded "fired" while each spawned orchestrator child died on its
# FIRST model call (openrouter 401 invalid_api_key on the default orchestrator
# model). Delivery evidence existed (the task was sent); model output never
# appeared; the outcome stayed silent for hours. The guard asserts the child's
# produced work — telemetry tokens/turns/steps — and explicitly does NOT
# accept delivery evidence (first_message sent, turn accepted) as proof.
#
# States (a diagnostic must separate absent from ok, same contract as
# bin/handback-preflight.sh):
#   ok      telemetry shows produced model output (tokens > 0, or turns > 0,
#           or steps > 0 — agy exposes steps, opencode turns) -> one "ok:"
#           line
#   broken  the session record exists but telemetry shows zero produced
#           output (the died-on-first-call signature), or telemetry reports
#           state=broken -> one "broken:" line; the guard exits 1
#   absent  no fleet on PATH, or the session record does not exist (nothing
#           to verify; "confirm a peer still exists before acting" — absent
#           is a state, not a failure) -> one "absent:" line; exit 0
#   unknown the state exists but could not be read (unreadable JSON, telemetry
#           error envelope for an existing session) -> one "unknown:" line;
#           exit 0
#
# WHEN to run: AFTER the spawn settle window (fleet's own settleAndDeliver
# waits for the first turn; an automation flow should sleep its settle period
# first). A session spawned seconds ago has produced no output yet and would
# read broken — sequencing is the caller's job, evidence is this guard's.
#
# Fast (<2s): one `fleet get NAME` + one `fleet telemetry NAME --json`
# (`get` prints JSON natively and takes no --json flag), no LLM, POSIX bash +
# python3.
#
# Inputs (env, overridable for tests):
#   FLEET_BIN             fleet CLI (default: fleet)
#   FLEET_GET_JSON        override `fleet get NAME` output (tests)
#   FLEET_TELEMETRY_JSON  override `fleet telemetry NAME --json` output (tests)
#
# Tests: tests/spawn/test_spawn_produced_work.sh pins both JSON fixtures; the
# live station is never touched (FLEET_BIN is pinned to a missing path).

set -uo pipefail

FLEET_BIN="${FLEET_BIN:-fleet}"
FLEET_GET_JSON="${FLEET_GET_JSON:-}"
FLEET_TELEMETRY_JSON="${FLEET_TELEMETRY_JSON:-}"

rc=0
emit_broken()  { printf 'broken: %s\n'  "$1"; rc=1; }
emit_absent()  { printf 'absent: %s\n'  "$1"; }
emit_unknown() { printf 'unknown: %s\n' "$1"; }
emit_ok()      { printf 'ok: %s\n'      "$1"; }

NAME="${1:-}"
if [ -z "$NAME" ]; then
  printf 'usage: spawn-produced-work.sh NAME  (run after the spawn settle window)\n' >&2
  exit 2
fi

# read_fixture_or <override-path> <cli-args...>
# Prints the override file's content when set, else runs the CLI. Sentinels:
# NOFLEET (binary missing), UNREADABLE (empty/unreadable output — a CLI error
# envelope is still captured as-is because it is readable JSON).
read_fixture_or() {
  local override="$1"; shift
  local raw=""
  if [ -n "$override" ] && [ -f "$override" ]; then
    raw="$(cat "$override" 2>/dev/null)" || raw=""
  elif command -v "$FLEET_BIN" >/dev/null 2>&1; then
    # Merge stderr: `fleet get`/`fleet telemetry` print their JSON error
    # envelopes (not_found etc.) on stderr with a non-zero exit; discarding
    # stderr would read a genuinely absent session as UNREADABLE instead of
    # absent (diagnostic must separate absent from unknown). No `|| raw=""`
    # reset: the assignment already holds the captured output, and wiping it
    # on a non-zero exit would erase exactly the envelope we need.
    raw="$("$FLEET_BIN" "$@" 2>&1)"
  else
    printf 'NOFLEET\n'; return 0
  fi
  if [ -z "$raw" ]; then printf 'UNREADABLE\n'; return 0; fi
  printf '%s\n' "$raw"
}

GET_RAW="$(read_fixture_or "$FLEET_GET_JSON" get "$NAME")"
TEL_RAW="$(read_fixture_or "$FLEET_TELEMETRY_JSON" telemetry "$NAME" --json)"

ANALYSIS="$(python3 - "$GET_RAW" "$TEL_RAW" <<'PY'
import json
import sys

get_raw, tel_raw = sys.argv[1], sys.argv[2]

def parse(raw):
    try:
        doc = json.loads(raw)
        return doc if isinstance(doc, dict) else None
    except ValueError:
        pass
    # The fleet CLI prints its JSON error envelopes with a prose prefix
    # ("fleet: get: hc get: {…}") on stderr; extract the first JSON object.
    idx = raw.find("{")
    if idx == -1:
        return None
    try:
        doc, _end = json.JSONDecoder().raw_decode(raw[idx:])
    except ValueError:
        return None
    return doc if isinstance(doc, dict) else None

# --- session record ----------------------------------------------------------
if get_raw == "NOFLEET":
    print("ABSENT no fleet on PATH; cannot verify the spawn produced work")
    raise SystemExit
get_doc = parse(get_raw)
if get_doc is None:
    print("UNKNOWN could not read the fleet get output; verify model output by hand")
    raise SystemExit
if isinstance(get_doc.get("error"), dict):
    kind = get_doc["error"].get("kind", "")
    print("ABSENT session record not found (kind=%s) — nothing to verify; confirm the spawn still exists before acting" % kind)
    raise SystemExit
sess_state = get_doc.get("state", "")
first_sent = bool((get_doc.get("first_message") or {}).get("sent"))

# --- telemetry evidence --------------------------------------------------------
if tel_raw == "NOFLEET":
    print("ABSENT no fleet on PATH for telemetry; cannot verify the spawn produced work")
    raise SystemExit
tel_doc = parse(tel_raw)
if tel_doc is None:
    print("UNKNOWN telemetry exists but could not be read; verify model output by hand")
    raise SystemExit
if isinstance(tel_doc.get("error"), dict):
    print("UNKNOWN telemetry returned an error envelope for an existing session (kind=%s); verify model output by hand" % tel_doc["error"].get("kind", ""))
    raise SystemExit

t_state = str(tel_doc.get("state", ""))
tokens = int(tel_doc.get("tokens") or 0)
turns = int(tel_doc.get("turns") or 0)
steps = int(tel_doc.get("steps") or 0)
produced = (bool(tel_doc.get("has_tokens")) and tokens > 0) or \
           (bool(tel_doc.get("has_turns")) and turns > 0) or \
           (bool(tel_doc.get("has_steps")) and steps > 0)

detail = "telemetry state=%s tokens=%d turns=%d steps=%d" % (t_state, tokens, turns, steps)
delivery = "delivery evidence present (first_message sent=%s)" % str(first_sent).lower()

if t_state == "broken":
    print("BROKEN telemetry probe reports broken; %s; %s" % (detail, delivery))
elif produced:
    print("OK session state=%s produced model output; %s" % (sess_state, detail))
elif t_state == "unknown" or not t_state:
    print("BROKEN spawn accepted but produced no model output; %s; %s — the died-on-first-model-call signature (t106 cycle-2 report §8); respawn with an explicit working model instead of trusting the fire outcome" % (delivery, detail))
else:
    print("BROKEN spawn produced no model output; %s; %s" % (delivery, detail))
PY
)"

case "$ANALYSIS" in
  OK*)
    emit_ok "${ANALYSIS#OK }" ;;
  BROKEN*)
    emit_broken "${ANALYSIS#BROKEN }" ;;
  ABSENT*)
    emit_absent "${ANALYSIS#ABSENT }" ;;
  UNKNOWN*)
    emit_unknown "${ANALYSIS#UNKNOWN }" ;;
  "")
    emit_unknown "telemetry/get analysis produced no output" ;;
  *)
    emit_unknown "unrecognized analysis output: $ANALYSIS" ;;
esac

exit "$rc"
