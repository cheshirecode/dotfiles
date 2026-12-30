#!/usr/bin/env bash
# bin/herdr-pinned-spaces.sh against fixture layout docs only: both pinned
# spaces green; each missing space red AND named; an empty doc red; an absent
# doc a pass with a separate "absent" line; --fix recreates through
# `fleet layout new-space`; a plain run never mutates. The live herdr station
# is never touched — HOME is pinned to a scratch dir and `fleet` is a stub on
# PATH, so a fixture that somehow dropped its HERDR_DOCS_JSON would fail
# loudly on a nonexistent doc instead of grading the real layout.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/herdrpins.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

GUARD="$REPO/bin/herdr-pinned-spaces.sh"
export HOME="$TMP/home"                      # pin HOME: the guard expands the
mkdir -p "$HOME/projects/dotfiles"           # ~/projects/dotfiles pin at runtime
FIXTURE="$TMP/docs.json"

# A stub `fleet` earlier on PATH records every invocation and mimics the one
# behaviour the guard's --fix depends on: new-space takes a NAME only, lets
# herdr generate the id, and lands in the layout doc with an empty folder —
# which is why a folder-pinned space cannot be fully restored by --fix alone.
mkdir -p "$TMP/stubbin"
cat > "$TMP/stubbin/fleet" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${FLEET_STUB_LOG:?}"
python3 - "$HERDR_DOCS_JSON" "$3" <<'PY'
import json
import sys

path, name = sys.argv[1], sys.argv[2]
with open(path, encoding="utf-8") as handle:
    doc = json.load(handle)
doc["herdr-app"]["value"]["spaces"].append(
    {"folder": "", "id": "sp_stub_new_id", "name": name, "tabs": []})
with open(path, "w", encoding="utf-8") as handle:
    json.dump(doc, handle)
PY
echo sp_stub_new_id
STUB
chmod +x "$TMP/stubbin/fleet"

PERSONAL='{"folder":"","id":"sp_personal","name":"personal-tasks","tabs":[]}'
WORKLOG='{"folder":"","id":"sp_worklog","name":"worklog","tabs":[]}'
DOTFILES='{"folder":"'"$HOME"'/projects/dotfiles","id":"sp_dotfiles","name":"","tabs":[]}'
mkdoc() { printf '{"herdr-app":{"value":{"spaces":[%s]}}}' "$1" > "$FIXTURE"; }
rm_stub_log() { rm -f "$TMP/stub.log"; }

run_guard() {  # run_guard <args...>; prints output, returns the guard's rc
  HERDR_DOCS_JSON="$FIXTURE" PATH="$TMP/stubbin:$PATH" FLEET_STUB_LOG="$TMP/stub.log" \
    bash "$GUARD" "$@"
}

# 1. All pinned spaces present: green, one ok line per pin, nothing missing.
mkdoc "$DOTFILES,$PERSONAL,$WORKLOG"
if out=$(run_guard); then
  printf '%s\n' "$out" | grep -q 'ok: pinned space (name=personal-tasks)' \
    || note "green fixture: no ok line for personal-tasks pin"
  printf '%s\n' "$out" | grep -q 'ok: pinned space (name=worklog)' \
    || note "green fixture: no ok line for worklog pin"
  printf '%s\n' "$out" | grep -q 'ok: pinned space (folder=~/projects/dotfiles)' \
    || note "green fixture: no ok line for the folder pin"
  printf '%s\n' "$out" | grep -q 'missing:' \
    && note "green fixture: reported a missing pin"
else
  note "green fixture: guard exited non-zero: $out"
fi

# 2. personal-tasks gone: red, and the missing line names THAT pin only.
mkdoc "$DOTFILES,$WORKLOG"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "missing name pin: guard exited 0"
[ "$(printf '%s\n' "$out" | grep -c '^missing:')" = 1 ] \
  || note "missing name pin: expected exactly one missing line"
printf '%s\n' "$out" | grep -q '^missing: pinned space (name=personal-tasks)' \
  || note "missing name pin: missing line does not name the name pin"
printf '%s\n' "$out" | grep -q 'missing: pinned space (folder=' \
  && note "missing name pin: blamed the folder pin too"
printf '%s\n' "$out" | grep -q 'ok: pinned space (folder=' \
  || note "missing name pin: the present folder pin lost its ok line"

# 2b. worklog gone: red, and the missing line names THAT pin only.
mkdoc "$DOTFILES,$PERSONAL"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "missing worklog pin: guard exited 0"
[ "$(printf '%s\n' "$out" | grep -c '^missing:')" = 1 ] \
  || note "missing worklog pin: expected exactly one missing line"
printf '%s\n' "$out" | grep -q '^missing: pinned space (name=worklog)' \
  || note "missing worklog pin: missing line does not name worklog"
printf '%s\n' "$out" | grep -q 'ok: pinned space (name=personal-tasks)' \
  || note "missing worklog pin: the present personal-tasks pin lost its ok line"

# 3. The dotfiles folder space gone: red, and the missing line names THAT pin.
mkdoc "$PERSONAL,$WORKLOG"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "missing folder pin: guard exited 0"
printf '%s\n' "$out" | grep -q '^missing: pinned space (folder=~/projects/dotfiles)' \
  || note "missing folder pin: missing line does not name the folder pin"
printf '%s\n' "$out" | grep -q 'missing: pinned space (name=' \
  && note "missing folder pin: blamed the name pin too"

# 4. Empty layout doc: red, invalid — not silently green, not "absent".
: > "$FIXTURE"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "empty doc: guard exited 0"
printf '%s\n' "$out" | grep -q '^invalid:' || note "empty doc: no invalid line"

# 5. A doc-shaped-but-wrong doc (spaces dropped): red, invalid.
printf '{"herdr-app":{"value":{}}}' > "$FIXTURE"
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "shapeless doc: guard exited 0"
printf '%s\n' "$out" | grep -q '^invalid:' || note "shapeless doc: no invalid line"

# 6. Absent doc: pass WITH a separate absent line — ok and absent must not
# share a state.
rm -f "$FIXTURE"
out=$(run_guard); rc=$?
[ "$rc" = 0 ] || note "absent doc: guard exited non-zero"
printf '%s\n' "$out" | grep -q '^absent:' || note "absent doc: no absent line"
printf '%s\n' "$out" | grep -q '^ok:' && note "absent doc: claimed ok too"

# 7. A plain run never mutates: the stub must not be invoked.
mkdoc "$PERSONAL,$WORKLOG"   # dotfiles pin missing
rm_stub_log
out=$(run_guard); rc=$?
[ "$rc" -ne 0 ] || note "plain run on a missing pin: guard exited 0"
[ -e "$TMP/stub.log" ] && note "plain run: fleet was invoked without --fix"

# 8. --fix recreates a name-pinned space: stub invoked with the pin's fix
# name, new id printed, and the post-fix re-verify reads green.
mkdoc "$DOTFILES,$WORKLOG"   # personal-tasks name pin missing
rm_stub_log
out=$(run_guard --fix); rc=$?
[ -e "$TMP/stub.log" ] || note "fix run: fleet was not invoked"
printf '%s\n' "$(cat "$TMP/stub.log" 2>/dev/null)" | grep -qx 'layout new-space personal-tasks' \
  || note "fix run: stub got '$(cat "$TMP/stub.log" 2>/dev/null)' instead of new-space personal-tasks"
[ "$rc" = 0 ] || note "fix run: post-fix re-verify did not read green: $out"
printf '%s\n' "$out" | grep -q 'recreated as id sp_stub_new_id' \
  || note "fix run: new id not printed"
printf '%s\n' "$out" | grep -q '^ok: pinned space (name=personal-tasks)' \
  || note "fix run: post-fix verify produced no ok line for the name pin"

# 8b. --fix recreates missing worklog pin and verifies green.
mkdoc "$DOTFILES,$PERSONAL"   # worklog name pin missing
rm_stub_log
out=$(run_guard --fix); rc=$?
[ -e "$TMP/stub.log" ] || note "worklog fix run: fleet was not invoked"
printf '%s\n' "$(cat "$TMP/stub.log" 2>/dev/null)" | grep -qx 'layout new-space worklog' \
  || note "worklog fix run: stub got '$(cat "$TMP/stub.log" 2>/dev/null)' instead of new-space worklog"
[ "$rc" = 0 ] || note "worklog fix run: post-fix re-verify did not read green: $out"
printf '%s\n' "$out" | grep -q '^ok: pinned space (name=worklog)' \
  || note "worklog fix run: post-fix verify produced no ok line for worklog"

# 9. --fix on a folder-pinned space: recreated by NAME, still missing by
# folder, and the guard says so instead of pretending.
mkdoc "$PERSONAL,$WORKLOG"   # dotfiles folder pin missing
rm_stub_log
out=$(run_guard --fix); rc=$?
printf '%s\n' "$(cat "$TMP/stub.log" 2>/dev/null)" | grep -qx 'layout new-space dotfiles' \
  || note "folder fix run: stub did not get new-space dotfiles"
printf '%s\n' "$out" | grep -q 'open .*projects/dotfiles in the new space' \
  || note "folder fix run: no note about restoring the folder association"
printf '%s\n' "$out" | grep -q '^missing: pinned space (folder=' \
  || note "folder fix run: post-fix state did not still report the folder pin missing"
[ "$rc" -ne 0 ] || note "folder fix run: exited 0 while the folder pin is still unsatisfied"

# 10. Unknown argument: usage error, exit 2.
out=$(run_guard --frobnicate 2>&1); rc=$?
[ "$rc" = 2 ] || note "unknown arg: expected exit 2, got $rc"

if [ "$fails" -ne 0 ]; then exit 1; fi
echo "ok: herdr pinned-spaces guard: green, per-pin red naming, absent/invalid separation, --fix behaviour"
