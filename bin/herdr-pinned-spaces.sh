#!/usr/bin/env bash
# Guard: the herdr spaces this repo pins must still exist in the herdr layout
# doc.
#
# Incidents (2026-12-24): the personal-tasks space silently vanished from the
# herdr-app layout doc and a lane orchestrator respawned into the parent's
# space unnoticed (fleet get showed herdr.space pointing at the wrong space);
# and herdr spaces persist only while they hold live tabs — herdr-core has no
# native pin, so what is not guarded gets garbage-collected.
#
# States (a diagnostic must separate absent from ok):
#   ok          every pinned space found in the layout doc -> exit 0, one
#               "ok:" line per pin
#   broken      a pinned space is missing -> exit 1, one "missing:" line per
#               pin, naming exactly which pinned space is gone
#   absent      no layout doc at the configured path -> exit 0 with an
#               "absent:" line; a machine without herdr cannot verify
#               anything, and failing there would get the guard deleted
#   unreadable  the layout doc exists but is not readable JSON -> exit 1; a
#               corrupt layout doc is the same incident class as a vanished
#               space
#
# --fix recreates each missing space with `fleet layout new-space <name>`
# (name only; herdr generates the id) and prints the new id, then re-reads
# the layout doc and reports the post-fix state as its exit code. A
# folder-pinned space is recreated by its fix name; the folder association
# itself must be re-established by opening the folder in the new space, and
# the guard says so instead of pretending the pin is satisfied. Without
# --fix this script never mutates anything.
#
# Tests: tests/herdr/test_herdr_pinned_spaces.sh runs fixture layout docs and
# a stubbed `fleet` on PATH; it never touches the live station.

set -uo pipefail

# Layout doc to verify. HERDR_DOCS_JSON exists so tests can point the guard
# at fixtures; never track an absolute machine path here.
DOCS_JSON="${HERDR_DOCS_JSON:-$HOME/.local/state/herdr-core/default/docs.json}"

# The pinned spaces, one per line, three unit-separator-separated fields:
#   match-kind  how the space is identified in the layout doc
#   value       the match value; "~" expands to $HOME at run time
#   fix-name    the name --fix gives `fleet layout new-space` (the dotfiles
#               space lives with an EMPTY name in the doc, so its fix name is
#               declared here instead of being read from the doc)
pinned() {
  # \x1f, not a tab: tab is IFS whitespace, and bash read strips leading
  # whitespace fields — the folder-pinned space's EMPTY name would collapse
  # and its folder would land in the name field.
  printf 'name\x1fpersonal-tasks\x1fpersonal-tasks\n'
  printf 'name\x1fworklog\x1fworklog\n'
  printf 'folder\x1f~/projects/dotfiles\x1fdotfiles\n'
}

usage() {
  echo "usage: bin/herdr-pinned-spaces.sh [--fix]" >&2
  exit 2
}

case "${1:-}" in
  "") fix=0 ;;
  --fix) fix=1 ;;
  *) usage ;;
esac

if [ ! -e "$DOCS_JSON" ]; then
  echo "absent: no herdr layout doc at $DOCS_JSON — nothing pinned to verify"
  exit 0
fi

# Emit one "name<US>folder" line per space (US = \x1f; empty fields must
# survive the read), or an UNREADABLE line
# when the doc cannot be parsed or has an unexpected shape. JSON state the
# guard acts on is parsed, not grepped.
read_spaces() {
  python3 - "$DOCS_JSON" <<'PY'
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as handle:
        doc = json.load(handle)
except (OSError, ValueError) as exc:
    print(f"UNREADABLE {exc}")
    raise SystemExit(0)
try:
    spaces = doc["herdr-app"]["value"]["spaces"]
    for space in spaces:
        print(f"{space.get('name', '')}\x1f{space.get('folder', '')}")
except (KeyError, TypeError, AttributeError) as exc:
    print(f"UNREADABLE unexpected layout-doc shape: {exc}")
PY
}

# Check every pin against the current doc. Emits one ok:/missing: line per
# pin; returns 0 when all pins are present, 1 otherwise. First argument selects
# whether missing pins are recreated.
check_pins() {
  local fix_run="$1" rc=0 kind value fixname needle sname sfolder found new_id
  local spaces
  spaces="$(read_spaces)" || {
    echo "unreadable: could not run the layout-doc reader for $DOCS_JSON"
    return 1
  }
  case "$spaces" in
    UNREADABLE*)
      echo "invalid: herdr layout doc at $DOCS_JSON is not readable JSON: ${spaces#UNREADABLE }"
      return 1
      ;;
  esac
  while IFS=$'\x1f' read -r kind value fixname; do
    [ -n "$kind" ] || continue
    case "$kind" in
      name) needle="$value" ;;
      folder) needle="${value/#\~/$HOME}" ;;
      *)
        echo "invalid: unknown pin match-kind '$kind' in bin/herdr-pinned-spaces.sh"
        return 1
        ;;
    esac
    found=""
    while IFS=$'\x1f' read -r sname sfolder; do
      case "$kind" in
        name) [ "$sname" = "$needle" ] && found=1 ;;
        folder) [ "$sfolder" = "$needle" ] && found=1 ;;
      esac
    done <<<"$spaces"
    if [ -n "$found" ]; then
      echo "ok: pinned space ($kind=$value) present in the layout doc"
      continue
    fi
    echo "missing: pinned space ($kind=$value) not in $DOCS_JSON"
    rc=1
    if [ "$fix_run" -eq 1 ]; then
      if new_id="$(fleet layout new-space "$fixname")"; then
        echo "fixed: pinned space ($kind=$value) recreated as id $new_id"
        case "$kind" in
          folder)
            echo "note: recreated by name '$fixname'; open $needle in the new space to restore the folder association"
            ;;
        esac
      else
        echo "fix-failed: fleet layout new-space '$fixname' did not succeed"
      fi
    fi
  done < <(pinned)
  return "$rc"
}

if [ "$fix" -eq 0 ]; then
  check_pins 0
  exit "$?"
fi

# --fix: first pass recreates what is missing, second pass reports the state
# the doc actually reads back as — the exit code is the verified state, not
# the intent.
check_pins 1
check_pins 0
exit "$?"
