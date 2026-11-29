#!/usr/bin/env bash
# oc-herdr harness tests against a mocked hc — proves argv shapes, the
# generation guard, label propagation, and fleet filtering without a core.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
OC="$ROOT/bin/oc-herdr"
# Sandbox paths stay inside mktemp's own pick: /tmp/opencode is a local
# convention, not a guarantee (CI has no such dir, and the whole fixture
# went red there because mktemp could not create the template).
BIN="$(mktemp -d)"
# opencode stub: doctor's ground check must not depend on the host.
printf '#!/usr/bin/env bash\nexit 0\n' > "$BIN/opencode"
chmod +x "$BIN/opencode"
# Same for the launcher doctor checks for.
printf '#!/usr/bin/env bash\nexit 0\n' > "$BIN/oc-opencode"
chmod +x "$BIN/oc-opencode"
PASS=0; FAIL=0

ok()   { PASS=$((PASS + 1)); echo "  PASS  $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL  $1"; }
check() { # check <desc> <condition-exit>
  if [ "$2" -eq 0 ]; then ok "$1"; else fail "$1"; fi
}

# Mock hc: records every invocation to $BIN/calls.log, answers from $BIN/state.
cat > "$BIN/hc" <<'MOCK'
#!/usr/bin/env bash
MOCKDIR="$(dirname "$0")"
echo "hc $*" >> "$MOCKDIR/calls.log"
cmd="${1:-}"
case "$cmd" in
  templates)
    echo '{"templates":[{"name":"oc-coder"},{"name":"oc-mechanic"},{"name":"oc-reviewer"},{"name":"oc-orchestrator"}]}' ;;
  ls)
    cat "$MOCKDIR/ls.json" 2>/dev/null || echo '{"terminals":[]}' ;;
  get)
    id="${2:-}"
    cat "$MOCKDIR/get-$id.json" 2>/dev/null || echo '{"address":"t9","state":"live","first_message":{"sent":true}}' ;;
  run)
    printf '%s\n' "$*" > "$MOCKDIR/last-run.argv"
    echo '{"address":"t9","name":"x","state":"live"}' ;;
  label)
    : ;;
  send)
    printf '%s\n' "$*" >> "$MOCKDIR/sends.log" ;;
  server)
    echo '{"version":"0.0.0-mock"}' ;;
  read|wait|kill|rm)
    : ;;
  *)
    echo "mock hc: unhandled $*" >&2; exit 64 ;;
esac
MOCK
chmod +x "$BIN/hc"

export PATH="$BIN:$PATH"

# ---------- doctor: all present ----------
out="$("$OC" doctor 2>&1)"
check "doctor passes with all lanes present" $?

# ---------- spawn: argv shape, labels, name ----------
rm -f "$BIN/calls.log"
out="$("$OC" spawn --name oc0-oc-coder-1 --cwd /repo -- task-one 2>&1)"
rc=$?
check "spawn exits 0" $rc
grep -q "run --bg --json --name oc0-oc-coder-1 --cwd /repo oc-coder task-one" "$BIN/calls.log" 2>/dev/null
check "run argv carries name, cwd, template, task" $?
tr '\n' ' ' < "$BIN/calls.log" | grep -q "label t9 oc.fleet=1 oc.gen=1 oc.lane=oc-coder"
check "child labeled fleet=1 gen=1 lane" $?
grep -q "Report when done or stuck" "$BIN/calls.log"
check "report contract embedded in launch task" $?

# ---------- spawn: unknown template refused ----------
"$OC" spawn --lane oc-nope -- task 2>/dev/null
check "spawn refuses unknown template" "$([ $? -ne 0 ] && echo 0 || echo 1)"

# ---------- generation guard ----------
echo '{"address":"t7","labels":{"oc.gen":2},"name":"oc1-oc-coder-1"}' > "$BIN/get-t7.json"
out="$(HC_TERMINAL_ID=t7 "$OC" spawn -- task 2>&1)"
rc=$?
check "spawn refuses at gen cap (exit 3)" "$([ $rc -eq 3 ] && echo 0 || echo 1)"
printf '%s' "$out" | grep -q "generation 2 reached cap"
check "refusal names the generation and cap" $?

# ---------- report: parent lookup, no-parent refusal ----------
rm -f "$BIN/sends.log"
echo '{"address":"t7","parent":"t1","labels":{}}' > "$BIN/get-t7.json"
HC_TERMINAL_ID=t7 "$OC" report "done, 3 files changed" >/dev/null 2>&1
grep -q "send t1 done, 3 files changed" "$BIN/sends.log" 2>/dev/null
check "report sends to the parent terminal, not itself" $?
HC_TERMINAL_ID=t7 "$OC" report "x" >/dev/null 2>&1
rc=$?
echo '{"address":"t7","parent":null,"labels":{}}' > "$BIN/get-t7.json"
HC_TERMINAL_ID=t7 "$OC" report "x" >/dev/null 2>&1
check "report refuses when parentless (exit 3)" "$([ $? -eq 3 ] && echo 0 || echo 1)"

# ---------- ls: fleet filter by label ----------
cat > "$BIN/ls.json" <<'JSON'
{"terminals":[
 {"name":"oc1-oc-coder-1","address":"t7","state":"live","labels":{"oc.fleet":"1","oc.gen":"1","oc.lane":"oc-coder","oc.worktree":"/wt/a"}},
 {"name":"unrelated","address":"t8","state":"live","labels":{}}
]}
JSON
out="$("$OC" ls)"
printf '%s' "$out" | grep -q "oc1-oc-coder-1"
check "ls shows labeled fleet children" $?
printf '%s' "$out" | grep -q "unrelated"
check "ls hides terminals without the fleet label" "$([ $? -ne 0 ] && echo 0 || echo 1)"
out="$("$OC" ls --json)"
printf '%s' "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert len(d)==1 and d[0]["name"]=="oc1-oc-coder-1"'
check "ls --json emits fleet children only" $?

# ---------- settle path: fallback delivery for status-silent programs ----------
rm -f "$BIN/calls.log"
echo '{"address":"t9","state":"live","first_message":{"sent":false}}' > "$BIN/get-t9.json"
OC_HERDR_SETTLE=1 "$OC" spawn --name oc0-oc-coder-2 -- task-two >/dev/null 2>&1
grep -q "hc send t9" "$BIN/calls.log" 2>/dev/null
check "no-status program: harness delivers the task once itself" $?

echo '{"address":"t9","state":"finished","exit_code":1}' > "$BIN/get-t9.json"
OC_HERDR_SETTLE=1 "$OC" spawn --name oc0-oc-coder-3 -- task-three >/dev/null 2>&1
check "child exiting before readiness is an error (exit 4)" "$([ $? -eq 4 ] && echo 0 || echo 1)"
rm -f "$BIN/get-t9.json"   # restore the mock's live+sent default for later tests

# ---------- worktree naming ----------
mkdir -p "$BIN/repo" && git -C "$BIN/repo" init -q 2>/dev/null
(cd "$BIN/repo" && git commit -q --allow-empty -m seed 2>/dev/null)
out="$(cd "$BIN/repo" && OC_HERDR_TREES="$BIN/trees" "$OC" spawn --worktree --name oc0-oc-coder-9 -- task-one 2>&1)"
rc=$?
check "spawn --worktree exits 0" $rc
[ -d "$BIN/trees/repo/oc0-oc-coder-9" ]
check "worktree created under OC_HERDR_TREES/<repo>/<name>" $?
grep -q -- "--cwd $BIN/trees/repo/oc0-oc-coder-9" "$BIN/calls.log" 2>/dev/null || grep -q "trees/repo/oc0-oc-coder-9" "$BIN/calls.log"
check "child cwd pointed at the worktree" $?

echo
echo "oc-herdr harness: $PASS pass, $FAIL fail"
rm -rf "$BIN"
[ "$FAIL" -eq 0 ]
