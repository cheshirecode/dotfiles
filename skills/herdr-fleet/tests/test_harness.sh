#!/usr/bin/env bash
# herdr-fleet harness tests against a mocked hc and stub harness binaries.
# Proves argv shapes, atomic labels, generation guard, status-silent fallback,
# report contract, ls enrichment, herdr-agent precedence/adapters, and installer
# idempotency without needing a live herdr-core or real agent CLIs.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
FLEET="$ROOT/bin/herdr-fleet"
AGENT="$ROOT/bin/herdr-agent"
INSTALLER="$ROOT/bin/install-herdr.sh"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

PASS=0; FAIL=0
ok()   { PASS=$((PASS + 1)); echo "  PASS  $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL  $1"; }
check() {
  if [ "$2" -eq 0 ]; then ok "$1"; else fail "$1"; fi
}

# Build a clean PATH helper dir with python3/jq/coreutils access but controlled harnesses.
MOCKBIN="$TMP/mockbin"
mkdir -p "$MOCKBIN"
ln -s "$AGENT" "$MOCKBIN/herdr-agent"

# Mock hc: records invocations to $MOCKBIN/calls.log, answers from state files.
cat > "$MOCKBIN/hc" <<'MOCK'
#!/usr/bin/env bash
MOCKDIR="$(dirname "$0")"
echo "hc $*" >> "$MOCKDIR/calls.log"
cmd="${1:-}"
case "$cmd" in
  templates)
    cat "$MOCKDIR/templates.json" 2>/dev/null || \
      echo '{"templates":[{"name":"fleet-coder"},{"name":"fleet-mechanic"},{"name":"fleet-reviewer"},{"name":"fleet-orchestrator"}]}' ;;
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
    echo '{"version":"0.1.23-mock"}' ;;
  read|wait|kill|rm)
    : ;;
  *)
    echo "mock hc: unhandled $*" >&2; exit 64 ;;
esac
MOCK
chmod +x "$MOCKBIN/hc"

# Helper to build a minimal PATH dir containing only specific stub harnesses + system bins.
make_sys_path() {
  local dir="$1"
  mkdir -p "$dir"
  local t
  for t in bash sh env python3 grep tr sed head tail cat mkdir rm ln mv chmod wc readlink dirname basename git sleep; do
    local p
    p="$(command -v "$t" 2>/dev/null || true)"
    [ -n "$p" ] && ln -sf "$p" "$dir/$t"
  done
}

SYS_BIN="$TMP/sysbin"
make_sys_path "$SYS_BIN"

make_stub() {
  local dir="$1" name="$2"
  mkdir -p "$dir"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$dir/$name"
  chmod +x "$dir/$name"
}

EMPTY_CFG="$TMP/empty.cfg"
: > "$EMPTY_CFG"

# ---------- doctor: single harness claude ----------
H_CLAUDE="$TMP/h_claude"
make_stub "$H_CLAUDE" claude
out="$(PATH="$MOCKBIN:$H_CLAUDE:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$FLEET" doctor 2>&1)"
rc=$?
check "doctor passes with only claude" "$rc"
printf '%s' "$out" | grep -q "harnesses: claude"
check "doctor reports claude harness" "$?"

# ---------- doctor: single harness gemini ----------
H_GEMINI="$TMP/h_gemini"
make_stub "$H_GEMINI" gemini
out="$(PATH="$MOCKBIN:$H_GEMINI:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$FLEET" doctor 2>&1)"
rc=$?
check "doctor passes with only gemini" "$rc"
printf '%s' "$out" | grep -q "harnesses: gemini"
check "doctor reports gemini harness" "$?"

# ---------- doctor: zero harnesses fails ----------
H_NONE="$TMP/h_none"
mkdir -p "$H_NONE"
out="$(PATH="$MOCKBIN:$H_NONE:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$FLEET" doctor 2>&1)"
rc=$?
check "doctor fails with zero harnesses" "$([ "$rc" -ne 0 ] && echo 0 || echo 1)"

# ---------- doctor: missing template fails ----------
echo '{"templates":[{"name":"fleet-coder"}]}' > "$MOCKBIN/templates.json"
out="$(PATH="$MOCKBIN:$H_CLAUDE:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$FLEET" doctor 2>&1)"
rc=$?
check "doctor fails when templates are missing" "$([ "$rc" -ne 0 ] && echo 0 || echo 1)"
rm -f "$MOCKBIN/templates.json"

# ---------- spawn: atomic labels, harness/model, short alias ----------
export PATH="$MOCKBIN:$H_CLAUDE:$H_GEMINI:$SYS_BIN"
export HERDR_FLEET_CONFIG="$EMPTY_CFG"
rm -f "$MOCKBIN/calls.log" "$MOCKBIN/sends.log"

out="$("$FLEET" spawn --name fl0-coder-1 --harness claude --model sonnet --cwd /repo --json -- task-one 2>&1)"
rc=$?
check "spawn exits 0" "$rc"
grep -q "run --bg --json --name fl0-coder-1 --label fleet=1 --label fleet.gen=1 --label fleet.lane=fleet-coder --label fleet.harness=claude --label fleet.model=sonnet --cwd /repo fleet-coder task-one" "$MOCKBIN/calls.log"
check "spawn passes atomic fleet labels and harness/model" "$?"
grep -q "Report when done or stuck: herdr-fleet report" "$MOCKBIN/calls.log"
check "report contract embedded in launch task" "$?"
printf '%s' "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["task_sent"]=="auto" and d["harness"]=="claude" and d["model"]=="sonnet"'
check "spawn --json returns auto task_sent and metadata" "$?"

# Short alias --lane reviewer -> fleet-reviewer
rm -f "$MOCKBIN/calls.log"
out="$("$FLEET" spawn --lane reviewer -- review-diff 2>&1)"
rc=$?
check "spawn accepts short alias --lane reviewer" "$rc"
grep -q -- "--label fleet.lane=fleet-reviewer" "$MOCKBIN/calls.log"
check "short alias resolves to fleet-reviewer label" "$?"
grep -q "fleet-reviewer review-diff" "$MOCKBIN/calls.log"
check "short alias invokes fleet-reviewer template" "$?"

# Unknown template refused
"$FLEET" spawn --lane nope -- task 2>/dev/null
rc=$?
check "spawn refuses unknown template" "$([ "$rc" -ne 0 ] && echo 0 || echo 1)"

# ---------- spawn: generation guard ----------
echo '{"address":"t7","labels":{"fleet.gen":"2"},"name":"fl1-coder-1"}' > "$MOCKBIN/get-t7.json"
out="$(HC_TERMINAL_ID=t7 "$FLEET" spawn -- task 2>&1)"
rc=$?
check "spawn refuses at gen cap (exit 3)" "$([ "$rc" -eq 3 ] && echo 0 || echo 1)"
printf '%s' "$out" | grep -q "generation 2 reached cap"
check "refusal names the generation and cap" "$?"

# ---------- spawn: status-silent fallback sends once ----------
rm -f "$MOCKBIN/calls.log" "$MOCKBIN/sends.log"
echo '{"address":"t9","state":"live","first_message":{"sent":false}}' > "$MOCKBIN/get-t9.json"
out="$(HERDR_FLEET_SETTLE=1 "$FLEET" spawn --json -- silent-task 2>&1)"
rc=$?
check "status-silent spawn exits 0" "$rc"
printf '%s' "$out" | python3 -c 'import json,sys; assert json.load(sys.stdin)["task_sent"]=="fallback"'
check "status-silent spawn reports task_sent fallback" "$?"
# Task body spans 3 lines (task, blank, report line); assert one hc send call in calls.log.
call_sends="$(grep -c '^hc send t9 ' "$MOCKBIN/calls.log" || true)"
check "status-silent fallback sends exactly once (got $call_sends)" "$([ "$call_sends" -eq 1 ] && echo 0 || echo 1)"

# ---------- spawn: early exit returns exit 4 ----------
echo '{"address":"t9","state":"exited","first_message":{"sent":false}}' > "$MOCKBIN/get-t9.json"
HERDR_FLEET_SETTLE=1 "$FLEET" spawn -- bad-task >/dev/null 2>&1
rc=$?
check "early exit returns exit 4" "$([ "$rc" -eq 4 ] && echo 0 || echo 1)"
rm -f "$MOCKBIN/get-t9.json"

# ---------- report: parent lookup and no-parent refusal ----------
rm -f "$MOCKBIN/sends.log"
echo '{"address":"t7","parent":"t1","labels":{}}' > "$MOCKBIN/get-t7.json"
HC_TERMINAL_ID=t7 "$FLEET" report "done, 3 files changed" >/dev/null 2>&1
check "report sends to parent exits 0" "$?"
grep -q "send t1 done, 3 files changed" "$MOCKBIN/sends.log"
check "report targets parent terminal" "$?"

echo '{"address":"t7","parent":null,"labels":{}}' > "$MOCKBIN/get-t7.json"
HC_TERMINAL_ID=t7 "$FLEET" report "x" >/dev/null 2>&1
rc=$?
check "report refuses when parentless (exit 3)" "$([ "$rc" -eq 3 ] && echo 0 || echo 1)"

# ---------- ls: fleet filter + enriched columns ----------
cat > "$MOCKBIN/ls.json" <<'JSON'
{
  "terminals": [
    {"address": "t1", "name": "shell", "state": "live"},
    {"address": "t2", "name": "fl0-coder-1", "state": "live"},
    {"address": "t3", "name": "fl1-reviewer-1", "state": "live"}
  ]
}
JSON
echo '{"address":"t2","labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.harness":"claude","fleet.model":"sonnet"}}' > "$MOCKBIN/get-t2.json"
echo '{"address":"t3","labels":{"fleet":"1","fleet.gen":"2","fleet.lane":"fleet-reviewer","fleet.harness":"gemini","fleet.model":"gemini-2.5-pro"}}' > "$MOCKBIN/get-t3.json"
out="$("$FLEET" ls 2>&1)"
check "ls exits 0" "$?"
! printf '%s' "$out" | grep -q "shell"
check "ls filters out non-fleet terminals" "$?"
printf '%s' "$out" | grep -q "fl0-coder-1.*gen 1 .*fleet-coder.*claude.*sonnet"
check "ls shows fl0-coder-1 gen, lane, harness, model" "$?"
printf '%s' "$out" | grep -q "fl1-reviewer-1.*gen 2 .*fleet-reviewer.*gemini.*gemini-2.5-pro"
check "ls shows fl1-reviewer-1 gen, lane, harness, model" "$?"

# ---------- herdr-agent --print-cmd: precedence ----------
CFG="$TMP/fleet.cfg"
cat > "$CFG" <<'EOF'
# Test config
DEFAULT_HARNESS=opencode
DEFAULT_MODEL=cfg-default-model
LANE_REVIEWER_HARNESS=gemini
LANE_REVIEWER_MODEL=cfg-reviewer-model
HARNESS_ORDER=codex claude gemini
EOF

H_MULTI="$TMP/h_multi"
make_stub "$H_MULTI" codex
make_stub "$H_MULTI" claude
make_stub "$H_MULTI" gemini

# 5. auto-detect via HARNESS_ORDER (empty config, no env)
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$AGENT" --print-cmd)"
check "auto-detect picks first executable in default order (claude)" "$([ "$out" = "claude" ] && echo 0 || echo 1)"

# 5b. auto-detect respects config HARNESS_ORDER
CFG_ORDER="$TMP/order.cfg"
echo "HARNESS_ORDER=gemini claude" > "$CFG_ORDER"
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$CFG_ORDER" "$AGENT" --print-cmd)"
check "auto-detect respects HARNESS_ORDER in config (gemini)" "$([ "$out" = "gemini" ] && echo 0 || echo 1)"

# 4. env vars override auto-detect
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" HERDR_HARNESS=codex HERDR_MODEL=env-m "$AGENT" --print-cmd)"
check "env overrides auto-detect and adds codex --no-daemon -m" "$([ "$out" = "codex --no-daemon -m env-m" ] && echo 0 || echo 1)"

# 3b. config default overrides env
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$CFG" HERDR_HARNESS=codex HERDR_MODEL=env-m "$AGENT" --print-cmd)"
check "config default overrides env (opencode -m)" "$([ "$out" = "opencode -m cfg-default-model" ] && echo 0 || echo 1)"

# 3a. config lane overrides config default
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$CFG" HERDR_HARNESS=codex HERDR_MODEL=env-m "$AGENT" --lane fleet-reviewer --print-cmd)"
check "config lane overrides config default (gemini -m)" "$([ "$out" = "gemini -m cfg-reviewer-model" ] && echo 0 || echo 1)"

# 2. terminal labels override config lane
echo '{"address":"t8","labels":{"fleet.harness":"agy","fleet.model":"lbl-m","fleet.lane":"fleet-reviewer"}}' > "$MOCKBIN/get-t8.json"
out="$(PATH="$MOCKBIN:$H_MULTI:$SYS_BIN" HC_TERMINAL_ID=t8 HERDR_FLEET_CONFIG="$CFG" "$AGENT" --print-cmd)"
check "terminal labels override config lane (agy --model)" "$([ "$out" = "agy --model lbl-m" ] && echo 0 || echo 1)"

# 1. CLI flags override terminal labels
out="$(PATH="$MOCKBIN:$H_MULTI:$SYS_BIN" HC_TERMINAL_ID=t8 HERDR_FLEET_CONFIG="$CFG" "$AGENT" --harness claude --model cli-m --print-cmd)"
check "CLI flags override terminal labels (claude --model)" "$([ "$out" = "claude --model cli-m" ] && echo 0 || echo 1)"

# Unknown custom harness passes through --model
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$AGENT" --harness myagent --model custom-m --print-cmd -- --extra)"
check "custom harness passes through --model and extra args" "$([ "$out" = "myagent --model custom-m --extra" ] && echo 0 || echo 1)"

# ---------- bin/install-herdr.sh: dry-run, install, idempotent ----------
TDIR="$TMP/templates"
BDIR="$TMP/bin"
out="$(HERDR_TEMPLATE_DIR="$TDIR" HERDR_BIN_DIR="$BDIR" "$INSTALLER" --dry-run 2>&1)"
check "install-herdr --dry-run exits 0" "$?"
check "install-herdr --dry-run creates no template dir" "$([ ! -e "$TDIR" ] && echo 0 || echo 1)"
check "install-herdr --dry-run creates no bin dir" "$([ ! -e "$BDIR" ] && echo 0 || echo 1)"

out="$(HERDR_TEMPLATE_DIR="$TDIR" HERDR_BIN_DIR="$BDIR" "$INSTALLER" 2>&1)"
check "install-herdr real run exits 0" "$?"
for t in fleet-coder fleet-mechanic fleet-reviewer fleet-orchestrator; do
  check "template $t linked" "$([ -L "$TDIR/$t.md" ] && echo 0 || echo 1)"
done
for b in herdr-agent herdr-fleet oc-opencode paper-mcp worklog-mcp gdrive-mcp; do
  check "binary $b linked" "$([ -L "$BDIR/$b" ] && echo 0 || echo 1)"
done

out2="$(HERDR_TEMPLATE_DIR="$TDIR" HERDR_BIN_DIR="$BDIR" "$INSTALLER" 2>&1)"
check "install-herdr second run exits 0" "$?"
check "install-herdr second run is idempotent (no output)" "$([ -z "$out2" ] && echo 0 || echo 1)"

# ---------- cross-platform regressions ----------
# 1. CRLF config file: no stray \r in resolved command.
CRLF_CFG="$TMP/crlf.cfg"
printf 'DEFAULT_HARNESS=claude\r\nLANE_REVIEWER_MODEL=crlf-model\r\n' > "$CRLF_CFG"
out="$(PATH="$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$CRLF_CFG" "$AGENT" --lane reviewer --print-cmd)"
check "CRLF config resolves cleanly without stray CR" "$([ "$out" = "claude --model crlf-model" ] && echo 0 || echo 1)"

# 2. XDG_CONFIG_HOME honored by install-herdr, herdr-agent, and herdr-fleet.
XDG_DIR="$TMP/xdg"
XDG_BIN="$TMP/xdg-bin"
mkdir -p "$XDG_DIR/herdr-fleet"
printf 'DEFAULT_HARNESS=gemini\nDEFAULT_MODEL=xdg-model\n' > "$XDG_DIR/herdr-fleet/config"
XDG_CONFIG_HOME="$XDG_DIR" HERDR_BIN_DIR="$XDG_BIN" "$INSTALLER" >/dev/null 2>&1
check "install-herdr honors XDG_CONFIG_HOME for templates" "$([ -L "$XDG_DIR/herdr-core/templates/fleet-coder.md" ] && echo 0 || echo 1)"
out="$(unset HERDR_FLEET_CONFIG; PATH="$H_MULTI:$SYS_BIN" XDG_CONFIG_HOME="$XDG_DIR" "$AGENT" --print-cmd)"
check "herdr-agent honors XDG_CONFIG_HOME config" "$([ "$out" = "gemini -m xdg-model" ] && echo 0 || echo 1)"
out="$(unset HERDR_FLEET_CONFIG; PATH="$MOCKBIN:$H_NONE:$SYS_BIN" XDG_CONFIG_HOME="$XDG_DIR" "$FLEET" doctor 2>&1)"
rc=$?
check "herdr-fleet doctor honors XDG_CONFIG_HOME DEFAULT_HARNESS" "$([ "$rc" -ne 0 ] && printf '%s' "$out" | grep -q "gemini" && echo 0 || echo 1)"

# 3. Spaces in PATH and harness path.
SPACE_DIR="$TMP/dir with spaces"
make_stub "$SPACE_DIR" space-agent
out="$(PATH="$SPACE_DIR:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$AGENT" --harness "$SPACE_DIR/space-agent" --model sp-m --print-cmd)"
rc=$?
check "herdr-agent handles spaces in PATH and harness path" "$rc"
printf '%s' "$out" | grep -q "sp-m"
check "herdr-agent preserves model with spaces in harness path" "$?"

# 4. Unapproved .envrc falls back to direct exec with a warning instead of aborting.
ENVRC_DIR="$TMP/unapproved-envrc"
STUB_DIRENV="$TMP/stub-direnv"
mkdir -p "$ENVRC_DIR" "$STUB_DIRENV"
echo "export FOO=bar" > "$ENVRC_DIR/.envrc"
cat > "$STUB_DIRENV/direnv" <<'DIRENV'
#!/usr/bin/env bash
if [ "${1:-}" = "status" ]; then
  echo "Found RC allowed 1"
  exit 0
fi
if [ "${1:-}" = "exec" ]; then
  echo "direnv: error .envrc is blocked" >&2
  exit 1
fi
exit 0
DIRENV
chmod +x "$STUB_DIRENV/direnv"
out="$(cd "$ENVRC_DIR" && PATH="$STUB_DIRENV:$H_MULTI:$SYS_BIN" HERDR_FLEET_CONFIG="$EMPTY_CFG" "$AGENT" --harness claude 2>&1)"
rc=$?
check "unapproved .envrc falls back without aborting (exit 0)" "$rc"
printf '%s' "$out" | grep -q "not allowed by direnv"
check "unapproved .envrc warns on stderr" "$?"

echo "---"
echo "herdr-fleet harness tests: $PASS pass, $FAIL fail"
[ "$FAIL" -eq 0 ]
