#!/usr/bin/env bash
# Guard: spawn space placement (t106 cycle-2 incident 6, owner request,
# 2026-12-30). Verify where fleet sessions actually LANDED in Herdr, not just
# which harness/model they got.
#
# Incident: (a) t10s (the personal-tasks coordinator) was spawned into the
# dotfiles space (sp2fe33…) instead of the personal-tasks space; (b) the
# orchestrator copied t10s's herdr.space label without checking the space
# registry and propagated the wrong space to the next spawn; (c) the fleet CLI
# has no space-name resolution (`fleet new --space` takes a raw id only and
# inherits the parent's herdr.space by default; `fleet ls` hides space names);
# (d) spawn verification checked fleet.harness/fleet.model but not `where` —
# the wrong-space spawn passed a harness/model-only verification.
#
# What it does, from the space registry (herdr docs.json) + fleet ls:
#   1. resolves every live fleet terminal's herdr.space id to its registry
#      entry and prints the space NAME — the visibility `fleet ls` lacks;
#   2. flags a herdr.space id that is NOT in the registry (stale or blindly
#      copied id — the t10s/t10s-copy signature);
#   3. asserts SPACE_PLACEMENT_EXPECT rules, the post-spawn verification half
#      that was missing: comma-separated "terminal=space" pairs where terminal
#      is a fleet address or session name and space is a registry name, space
#      id, or folder basename.
#
# States (a diagnostic must separate absent from ok, same contract as
# bin/handback-preflight.sh):
#   ok      every live terminal's space resolves in the registry and every
#           expectation matches -> "ok:" lines
#   broken  a space id is not in the registry, or an expectation mismatches,
#           or an expected terminal is missing/not live -> "broken:" lines;
#           the guard exits 1
#   absent  no fleet, no space registry file -> "absent:" lines; exit 0
#   unknown fleet ls / registry unreadable, or a terminal carries no
#           herdr.space label to verify -> "unknown:" lines; exit 0
#
# Fast (<2s): one `fleet ls --json --all`, one docs.json read, no LLM.
#
# Inputs (env, overridable for tests):
#   FLEET_BIN               fleet CLI (default: fleet)
#   FLEET_LS_JSON           override `fleet ls --json --all` output (tests)
#   DOCS_JSON               herdr space registry (default:
#                           $HOME/.local/state/herdr-core/default/docs.json)
#   SPACE_PLACEMENT_EXPECT  optional "terminal=space" pairs, comma-separated
#
# Tests: tests/spaces/test_check_space_placement.sh pins both fixtures; the
# live station and the real registry are never touched.

set -uo pipefail

FLEET_BIN="${FLEET_BIN:-fleet}"
FLEET_LS_JSON="${FLEET_LS_JSON:-}"
DOCS_JSON="${DOCS_JSON:-$HOME/.local/state/herdr-core/default/docs.json}"
EXPECT="${SPACE_PLACEMENT_EXPECT:-}"

rc=0
emit_broken()  { printf 'broken: %s\n'  "$1"; rc=1; }
emit_absent()  { printf 'absent: %s\n'  "$1"; }
emit_unknown() { printf 'unknown: %s\n' "$1"; }
emit_ok()      { printf 'ok: %s\n'      "$1"; }

# read_spaces — TSV `id<TAB>name<TAB>folder` per registry space, or sentinels.
read_spaces() {
  local raw=""
  if [ ! -e "$DOCS_JSON" ]; then
    printf 'NODOCS\n'; return 0
  fi
  raw="$(cat "$DOCS_JSON" 2>/dev/null)"
  if [ -z "$raw" ]; then printf 'UNREADABLE\n'; return 0; fi
  python3 - "$raw" <<'PY'
import json
import sys

try:
    doc = json.loads(sys.argv[1])
    spaces = doc["herdr-app"]["value"]["spaces"]
except (ValueError, KeyError, TypeError):
    print("UNREADABLE")
    raise SystemExit
if not isinstance(spaces, list):
    print("UNREADABLE")
    raise SystemExit
for sp in spaces:
    if not isinstance(sp, dict):
        continue
    print("%s\t%s\t%s" % (sp.get("id", ""), sp.get("name", ""), sp.get("folder", "")))
PY
}

# read_terms — TSV `addr<TAB>name<TAB>state<TAB>space` per fleet session.
read_terms() {
  local raw=""
  if [ -n "$FLEET_LS_JSON" ] && [ -f "$FLEET_LS_JSON" ]; then
    raw="$(cat "$FLEET_LS_JSON" 2>/dev/null)" || raw=""
  elif command -v "$FLEET_BIN" >/dev/null 2>&1; then
    # No `|| raw=""` reset: a failing call may still have produced readable
    # output (error envelopes), and wiping it on non-zero exit erases exactly
    # what the parser needs to tell absent from unknown.
    raw="$("$FLEET_BIN" ls --json --all 2>&1)"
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
    labels = {}
    for key in ("labels", "fleet_labels"):
        v = t.get(key)
        if isinstance(v, dict):
            labels.update(v)
    space = labels.get("herdr.space", "") or ""
    print("%s\t%s\t%s\t%s" % (t.get("address", ""), t.get("name", ""), t.get("state", ""), space))
PY
}

SPACES="$(read_spaces)"
TERMS="$(read_terms)"

if [ "$SPACES" = "NODOCS" ]; then
  emit_absent "space registry not found at $DOCS_JSON; space placement cannot be read"
  exit 0
fi
if [ "$SPACES" = "UNREADABLE" ]; then
  emit_unknown "space registry at $DOCS_JSON is unreadable or has an unexpected shape"
  exit 0
fi
case "$TERMS" in
  NOFLEET) emit_absent "fleet not installed; cannot enumerate fleet terminals"; exit 0 ;;
  UNKNOWN) emit_unknown "could not read \`fleet ls --json --all\`"; exit 0 ;;
esac

ANALYSIS="$(SPACES="$SPACES" TERMS="$TERMS" EXPECT="$EXPECT" python3 <<'PY'
import os

spaces = [line.split("\t") for line in os.environ["SPACES"].splitlines() if line.strip()]
terms = [line.split("\t") for line in os.environ["TERMS"].splitlines() if line.strip()]
expect_raw = os.environ.get("EXPECT", "")

out = []

def emit(kind, msg):
    out.append((kind, msg))

by_id = {}
by_name = {}
by_folder = {}
for sid, name, folder in spaces:
    if sid:
        by_id[sid] = (sid, name, folder)
    if name:
        by_name.setdefault(name, []).append((sid, name, folder))
    if folder:
        by_folder.setdefault(folder.rstrip("/").rsplit("/", 1)[-1], []).append((sid, name, folder))

def resolve_space(ref):
    """Return (space, problem) — space is a (id, name, folder) triple."""
    if ref in by_id:
        return by_id[ref], None
    if ref in by_name:
        matches = by_name[ref]
        if len(matches) == 1:
            return matches[0], None
        return None, "ambiguous (%d registry spaces named %r); use the space id" % (len(matches), ref)
    if ref in by_folder:
        matches = by_folder[ref]
        if len(matches) == 1:
            return matches[0], None
        return None, "ambiguous (%d registry spaces with that folder); use the space id" % (len(matches), ref)
    return None, "no registry space with that id, name, or folder"

def display(space):
    sid, name, folder = space
    label = name if name else "(unnamed)"
    base = folder.rstrip("/").rsplit("/", 1)[-1] if folder else ""
    return "'%s'%s (id=%s)" % (label, " folder=%s" % base if base else "", sid)

term_by_tok = {}
for addr, name, state, space in terms:
    if addr:
        term_by_tok[addr] = (addr, name, state, space)
    if name:
        term_by_tok.setdefault(name, (addr, name, state, space))

# --- 1+2: sweep every live terminal's placement ------------------------------
for addr, name, state, space in terms:
    if state != "live":
        continue
    who = "%s (%s)" % (name, addr) if addr else name
    if not space:
        emit("UNKNOWN", "terminal %s has no herdr.space label; placement not verifiable" % who)
        continue
    hit = by_id.get(space)
    if hit is None:
        emit("BROKEN", "terminal %s is in space %s which is not in the registry — stale or blindly copied space id (the t10s copy signature)" % (who, space))
    else:
        emit("OK", "terminal %s landed in space %s" % (who, display(hit)))

# --- 3: expected-placement rules ---------------------------------------------
for pair in [p for p in expect_raw.split(",") if p.strip()]:
    pair = pair.strip()
    if "=" not in pair:
        emit("BROKEN", "malformed SPACE_PLACEMENT_EXPECT pair %r (want terminal=space)" % pair)
        continue
    tok, want = (s.strip() for s in pair.split("=", 1))
    row = term_by_tok.get(tok)
    if row is None:
        emit("BROKEN", "expected terminal %s not found in fleet ls — the spawn never landed" % tok)
        continue
    addr, name, state, space = row
    if state != "live":
        emit("BROKEN", "expected terminal %s exists but is not live (state=%s)" % (tok, state))
        continue
    if not space:
        emit("BROKEN", "expected terminal %s has no herdr.space label; placement was never recorded" % tok)
        continue
    hit, problem = resolve_space(want)
    if hit is None:
        emit("BROKEN", "expected space %r for terminal %s is unresolvable: %s" % (want, tok, problem))
        continue
    actual = by_id.get(space)
    if actual is None:
        # Already broken from the sweep; the rule cannot match a missing id.
        emit("BROKEN", "terminal %s is in space %s which is not in the registry, expected %r" % (tok, space, want))
    elif actual[0] == hit[0]:
        emit("OK", "terminal %s is in expected space %s" % (tok, display(hit)))
    else:
        emit("BROKEN", "terminal %s is in space %s but expected %s — wrong-space spawn (incident 6a)" % (tok, display(actual), display(hit)))

for kind, msg in out:
    print("%s %s" % (kind, msg))
PY
)"

while IFS= read -r line; do
  [ -n "$line" ] || continue
  case "$line" in
    OK*)      emit_ok "${line#OK }" ;;
    BROKEN*)  emit_broken "${line#BROKEN }" ;;
    ABSENT*)  emit_absent "${line#ABSENT }" ;;
    UNKNOWN*) emit_unknown "${line#UNKNOWN }" ;;
    *)        emit_unknown "unrecognized analysis output: $line" ;;
  esac
done <<<"$ANALYSIS"
if [ -z "$ANALYSIS" ]; then
  emit_unknown "space-placement analysis produced no output"
fi

exit "$rc"
