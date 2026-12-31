#!/usr/bin/env bash
# Stubbed edge-case tests for bin/fleet-push-ci.sh.
#
# Covers:
#   (a) push fails -> reports failed (gh never invoked)
#   (b) non-PR fleet/* branch with no CI run -> reports done with no-ci-run
#   (c) gh run watch fails -> reports failed preserving run_id and exit code
#   (d) DIRENV_* scrubbed + `direnv exec . gh` invoked when .envrc exists
#   (e) unset HC_TERMINAL_ID -> explicit non-silent diagnostic to stderr & log
#   (f) >300-rune UTF-8 failure message -> truncated <=300 runes preserving run_id and exit code
#   (g) leak-guard fails -> reports failed (git push never invoked)
#   (h) fleet report exits non-zero -> explicit non-silent diagnostic to stderr & log
#   (i) gh run watch succeeds -> reports done with run_id and exit=0
#   (j) direnv stderr noise does not break gh run list JSON parsing
#   (k) gh run list fails -> stderr error message is still reported
#   (l) >250KB gh run watch output -> no ARG_MAX error; clean <=300-rune report preserving run_id and exit code
#   (m) gh run watch timeout -> exits 124 and reports failed with run_id and exit=124
#   (n) gh run watch output streamed via tee to stdout and --log while tail lands in report
#   (o) --notify-start emits progress report with run_id before watch completes (default off)

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${FLEET_PUSH_CI_BIN:-$ROOT/bin/fleet-push-ci.sh}"

if [ ! -x "$SCRIPT" ]; then
  echo "test_fleet_push_ci NOT RUN — $SCRIPT missing or not executable" >&2
  exit 2
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/test-fleet-push-ci.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0

pass() {
  echo "  PASS  $1"
  PASS=$((PASS + 1))
}

fail() {
  echo "  FAIL  $1"
  if [ -n "${2:-}" ]; then
    printf '%s\n' "$2" | sed 's/^/        /'
  fi
  FAIL=$((FAIL + 1))
}

# Build a fresh throwaway git repo + stub bin dir per scenario.
make_case() {
  local name="$1"
  local dir="$TMP/$name"
  local repo="$dir/repo"
  local stubs="$dir/stubs"
  local calls="$dir/calls.log"
  local reports="$dir/reports.log"

  mkdir -p "$repo/bin" "$stubs"
  : > "$calls"
  : > "$reports"

  git -C "$repo" init -q -b fleet/test-branch
  git -C "$repo" config user.email "test@example.com"
  git -C "$repo" config user.name "Test User"
  printf 'hello\n' > "$repo/file.txt"
  git -C "$repo" add file.txt
  git -C "$repo" commit -q -m "initial"

  # Stub leak-guard.sh inside repo/bin
  cat > "$repo/bin/leak-guard.sh" <<'EOF'
#!/usr/bin/env bash
printf 'leak-guard %s\n' "$*" >> "$STUB_CALLS"
if [ -n "${STUB_LEAK_GUARD_RC:-}" ]; then
  [ -n "${STUB_LEAK_GUARD_OUT:-}" ] && printf '%s\n' "$STUB_LEAK_GUARD_OUT"
  exit "$STUB_LEAK_GUARD_RC"
fi
exit 0
EOF
  chmod +x "$repo/bin/leak-guard.sh"

  # Stub git: intercept `push`, forward everything else to real git.
  REAL_GIT="$(command -v git)"
  cat > "$stubs/git" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = "push" ]; then
  printf 'git %s\n' "\$*" >> "\$STUB_CALLS"
  if [ -n "\${STUB_PUSH_RC:-}" ]; then
    [ -n "\${STUB_PUSH_OUT:-}" ] && printf '%s\n' "\$STUB_PUSH_OUT" >&2
    exit "\$STUB_PUSH_RC"
  fi
  exit 0
fi
exec "$REAL_GIT" "\$@"
EOF
  chmod +x "$stubs/git"

  # Stub direnv: verify DIRENV_* are scrubbed, record call, forward to gh stub.
  cat > "$stubs/direnv" <<'EOF'
#!/usr/bin/env bash
printf 'direnv %s\n' "$*" >> "$STUB_CALLS"
for var in DIRENV_DIFF DIRENV_DIR DIRENV_WATCHES DIRENV_FILE; do
  if [ -n "${!var+x}" ]; then
    printf 'DIRENV_LEAK=%s\n' "$var" >> "$STUB_CALLS"
  fi
done
if [ "${1:-}" = "exec" ] && [ "${2:-}" = "." ]; then
  shift 2
  [ -n "${STUB_DIRENV_STDERR:-}" ] && printf '%s\n' "$STUB_DIRENV_STDERR" >&2
  exec "$@"
fi
exit 1
EOF
  chmod +x "$stubs/direnv"

  # Stub gh: handle `run list` and `run watch`.
  cat > "$stubs/gh" <<'EOF'
#!/usr/bin/env bash
printf 'gh %s\n' "$*" >> "$STUB_CALLS"
if [ "${1:-}" = "run" ] && [ "${2:-}" = "list" ]; then
  if [ -n "${STUB_GH_LIST_RC:-}" ]; then
    [ -n "${STUB_GH_LIST_OUT:-}" ] && printf '%s\n' "$STUB_GH_LIST_OUT" >&2
    exit "$STUB_GH_LIST_RC"
  fi
  printf '%s\n' "${STUB_GH_LIST_JSON:-[]}"
  exit 0
fi
if [ "${1:-}" = "run" ] && [ "${2:-}" = "watch" ]; then
  if [ -n "${STUB_GH_WATCH_OUT_FILE:-}" ] && [ -f "$STUB_GH_WATCH_OUT_FILE" ]; then
    cat "$STUB_GH_WATCH_OUT_FILE" >&2
  elif [ -n "${STUB_GH_WATCH_OUT:-}" ]; then
    printf '%s\n' "$STUB_GH_WATCH_OUT" >&2
  fi
  if [ -n "${STUB_GH_WATCH_SLEEP:-}" ]; then
    exec sleep "$STUB_GH_WATCH_SLEEP"
  fi
  exit "${STUB_GH_WATCH_RC:-0}"
fi
exit 1
EOF
  chmod +x "$stubs/gh"

  # Stub fleet: record `fleet report <status> <msg>`.
  cat > "$stubs/fleet" <<'EOF'
#!/usr/bin/env bash
printf 'fleet %s\n' "$*" >> "$STUB_CALLS"
if [ "${1:-}" = "report" ]; then
  printf '%s|%s\n' "${2:-}" "${3:-}" >> "$STUB_REPORTS"
  if [ -n "${STUB_FLEET_REPORT_RC:-}" ]; then
    [ -n "${STUB_FLEET_REPORT_OUT:-}" ] && printf '%s\n' "$STUB_FLEET_REPORT_OUT" >&2
    exit "$STUB_FLEET_REPORT_RC"
  fi
  exit 0
fi
exit 0
EOF
  chmod +x "$stubs/fleet"

  printf '%s\n' "$dir"
}

run_case() {
  local dir="$1"
  shift
  local repo="$dir/repo"
  local stubs="$dir/stubs"
  (
    cd "$repo" && \
    env \
      PATH="$stubs:$PATH" \
      STUB_CALLS="$dir/calls.log" \
      STUB_REPORTS="$dir/reports.log" \
      "$@" \
      bash "$SCRIPT"
  )
}

# (a) push fails -> reports failed, gh never invoked
d="$(make_case push_fail)"
out="$(run_case "$d" HC_TERMINAL_ID=t1 STUB_PUSH_RC=128 STUB_PUSH_OUT="remote rejected" 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
calls="$(cat "$d/calls.log")"
if [ "$rc" -eq 128 ] \
  && printf '%s' "$reports" | grep -q '^failed|' \
  && printf '%s' "$reports" | grep -q 'exit=128' \
  && printf '%s' "$reports" | grep -q 'remote rejected' \
  && ! printf '%s' "$calls" | grep -q '^gh '; then
  pass "(a) push fails -> reports failed with exit=128, gh skipped"
else
  fail "(a) push fails" "rc=$rc reports=$reports calls=$calls out=$out"
fi

# (b) non-PR fleet/* branch with no CI run -> reports done with no-ci-run
d="$(make_case no_ci_run)"
out="$(run_case "$d" HC_TERMINAL_ID=t1 STUB_GH_LIST_JSON='[]' 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
if [ "$rc" -eq 0 ] \
  && printf '%s' "$reports" | grep -q '^done|' \
  && printf '%s' "$reports" | grep -q 'no-ci-run' \
  && printf '%s' "$reports" | grep -q 'exit=0'; then
  pass "(b) non-PR branch with no CI run -> reports done with no-ci-run"
else
  fail "(b) non-PR branch with no CI run" "rc=$rc reports=$reports out=$out"
fi

# (c) gh run watch fails -> reports failed with run_id and exit code
d="$(make_case watch_fail)"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  STUB_GH_LIST_JSON='[{"databaseId":987654321,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=3 \
  STUB_GH_WATCH_OUT="job lint failed" 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
if [ "$rc" -eq 3 ] \
  && printf '%s' "$reports" | grep -q '^failed|' \
  && printf '%s' "$reports" | grep -q 'run_id=987654321' \
  && printf '%s' "$reports" | grep -q 'exit=3'; then
  pass "(c) gh run watch fails -> reports failed with run_id and exit=3"
else
  fail "(c) gh run watch fails" "rc=$rc reports=$reports out=$out"
fi

# (d) DIRENV_* scrubbed + direnv wrapper invoked when .envrc is present
d="$(make_case direnv_wrap)"
printf 'export FOO=bar\n' > "$d/repo/.envrc"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  DIRENV_DIFF=stale DIRENV_DIR=/stale DIRENV_WATCHES=stale DIRENV_FILE=/stale/.envrc \
  STUB_GH_LIST_JSON='[{"databaseId":424242,"status":"queued"}]' \
  STUB_GH_WATCH_RC=0 2>&1)"
rc=$?
calls="$(cat "$d/calls.log")"
if [ "$rc" -eq 0 ] \
  && printf '%s' "$calls" | grep -q '^direnv exec \. gh run list ' \
  && printf '%s' "$calls" | grep -q '^direnv exec \. gh run watch 424242 --exit-status$' \
  && ! printf '%s' "$calls" | grep -q 'DIRENV_LEAK='; then
  pass "(d) DIRENV_* scrubbed and direnv exec . gh invoked"
else
  fail "(d) DIRENV_* scrubbed + direnv wrapper" "rc=$rc calls=$calls out=$out"
fi

# (e) unset HC_TERMINAL_ID -> explicit non-silent diagnostic to stderr & log
d="$(make_case unset_hc)"
logf="$d/diag.log"
out="$(
  cd "$d/repo" && \
  env -u HC_TERMINAL_ID \
    PATH="$d/stubs:$PATH" \
    STUB_CALLS="$d/calls.log" \
    STUB_REPORTS="$d/reports.log" \
    FLEET_PUSH_LOG="$logf" \
    STUB_GH_LIST_JSON='[{"databaseId":555,"status":"completed"}]' \
    STUB_GH_WATCH_RC=2 \
    STUB_GH_WATCH_OUT="boom" \
    bash "$SCRIPT" 2>&1
)"
rc=$?
log_content="$(cat "$logf" 2>/dev/null || true)"
if [ "$rc" -eq 2 ] \
  && printf '%s' "$out" | grep -q 'HC_TERMINAL_ID unset' \
  && printf '%s' "$log_content" | grep -q 'HC_TERMINAL_ID unset' \
  && ! printf '%s' "$(cat "$d/calls.log")" | grep -q '^fleet report'; then
  pass "(e) unset HC_TERMINAL_ID -> explicit diagnostic to stderr and log"
else
  fail "(e) unset HC_TERMINAL_ID" "rc=$rc out=$out log=$log_content"
fi

# (f) >300-rune UTF-8 failure message -> truncated <=300 runes preserving run_id and exit code
d="$(make_case long_utf8)"
long_msg="$(python3 -c 'print("é失敗🔥" * 150)')"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  STUB_GH_LIST_JSON='[{"databaseId":123456789012,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=7 \
  STUB_GH_WATCH_OUT="$long_msg" 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
msg="${reports#failed|}"
rune_check="$(FPC_MSG="$msg" python3 - <<'PY'
import os
msg = os.environ["FPC_MSG"]
n = len(msg)
ok = (n <= 300) and ("run_id=123456789012" in msg) and ("exit=7" in msg)
print(f"{'OK' if ok else 'BAD'} len={n}")
PY
)"
if [ "$rc" -eq 7 ] && printf '%s' "$rune_check" | grep -q '^OK '; then
  pass "(f) >300-rune UTF-8 failure truncated <=300 runes preserving run_id & exit=7 ($rune_check)"
else
  fail "(f) >300-rune UTF-8 truncation" "rc=$rc rune_check=$rune_check msg=$msg out=$out"
fi

# (g) leak-guard fails -> reports failed, git push never invoked
d="$(make_case lg_fail)"
out="$(run_case "$d" HC_TERMINAL_ID=t1 STUB_LEAK_GUARD_RC=1 STUB_LEAK_GUARD_OUT="found secret" 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
calls="$(cat "$d/calls.log")"
if [ "$rc" -eq 1 ] \
  && printf '%s' "$reports" | grep -q '^failed|' \
  && printf '%s' "$reports" | grep -q 'exit=1' \
  && ! printf '%s' "$calls" | grep -q '^git push'; then
  pass "(g) leak-guard fails -> reports failed and skips git push"
else
  fail "(g) leak-guard fails" "rc=$rc reports=$reports calls=$calls out=$out"
fi

# (h) fleet report exits non-zero -> explicit non-silent diagnostic to stderr & log
d="$(make_case report_fail)"
logf="$d/report_diag.log"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  FLEET_PUSH_LOG="$logf" \
  STUB_FLEET_REPORT_RC=9 \
  STUB_FLEET_REPORT_OUT="ipc down" \
  STUB_GH_LIST_JSON='[{"databaseId":777,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=4 2>&1)"
rc=$?
log_content="$(cat "$logf" 2>/dev/null || true)"
if [ "$rc" -eq 4 ] \
  && printf '%s' "$out" | grep -q 'fleet report exited 9' \
  && printf '%s' "$log_content" | grep -q 'fleet report exited 9'; then
  pass "(h) fleet report failure -> explicit diagnostic, original rc=4 preserved"
else
  fail "(h) fleet report failure" "rc=$rc out=$out log=$log_content"
fi

# (i) gh run watch succeeds -> reports done with run_id and exit=0
d="$(make_case watch_ok)"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  STUB_GH_LIST_JSON='[{"databaseId":24680,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=0 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
if [ "$rc" -eq 0 ] \
  && printf '%s' "$reports" | grep -q '^done|' \
  && printf '%s' "$reports" | grep -q 'run_id=24680' \
  && printf '%s' "$reports" | grep -q 'exit=0'; then
  pass "(i) gh run watch succeeds -> reports done with run_id and exit=0"
else
  fail "(i) gh run watch succeeds" "rc=$rc reports=$reports out=$out"
fi

# (j) direnv emits loading lines to stderr while gh emits valid JSON to stdout
d="$(make_case direnv_stderr_json)"
printf 'export FOO=bar\n' > "$d/repo/.envrc"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  STUB_DIRENV_STDERR=$'direnv: loading ~/.envrc\ndirenv: export +GH_TOKEN' \
  STUB_GH_LIST_JSON='[{"databaseId":314159,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=0 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
if [ "$rc" -eq 0 ] \
  && printf '%s' "$reports" | grep -q '^done|' \
  && printf '%s' "$reports" | grep -q 'run_id=314159' \
  && printf '%s' "$reports" | grep -q 'exit=0'; then
  pass "(j) direnv stderr noise does not break gh run list JSON parsing"
else
  fail "(j) direnv stderr noise breaks JSON parsing" "rc=$rc reports=$reports out=$out"
fi

# (k) gh run list fails -> stderr error message is still reported
d="$(make_case list_fail_stderr)"
printf 'export FOO=bar\n' > "$d/repo/.envrc"
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  STUB_DIRENV_STDERR='direnv: loading ~/.envrc' \
  STUB_GH_LIST_RC=1 \
  STUB_GH_LIST_OUT='HTTP 401: Bad credentials' 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
if [ "$rc" -eq 1 ] \
  && printf '%s' "$reports" | grep -q '^failed|' \
  && printf '%s' "$reports" | grep -q 'HTTP 401: Bad credentials' \
  && printf '%s' "$reports" | grep -q 'exit=1'; then
  pass "(k) gh run list failure preserves stderr error message"
else
  fail "(k) gh run list failure preserves stderr" "rc=$rc reports=$reports out=$out"
fi

# (l) >250KB gh run watch output -> must not hit ARG_MAX ("Argument list too long")
d="$(make_case huge_watch_output)"
big_out="$d/watch_260kb.log"
python3 - "$big_out" <<'PY'
import sys
line = "job static: step failed " + ("x" * 75) + "\n"
with open(sys.argv[1], "w", encoding="utf-8") as fh:
    # ~260 KB (> 250 KB, well above Linux 128 KiB MAX_ARG_STRLEN)
    for _ in range(2660):
        fh.write(line)
PY
out="$(run_case "$d" HC_TERMINAL_ID=t1 \
  STUB_GH_LIST_JSON='[{"databaseId":52919493511,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=5 \
  STUB_GH_WATCH_OUT_FILE="$big_out" 2>&1)"
rc=$?
reports="$(cat "$d/reports.log")"
msg="${reports#failed|}"
rune_check="$(FPC_MSG="$msg" python3 - <<'PY'
import os
msg = os.environ["FPC_MSG"]
n = len(msg)
ok = (0 < n <= 300) and ("run_id=52919493511" in msg) and ("exit=5" in msg)
print(f"{'OK' if ok else 'BAD'} len={n}")
PY
)"
if [ "$rc" -eq 5 ] \
  && ! printf '%s' "$out" | grep -q 'Argument list too long' \
  && printf '%s' "$reports" | grep -q '^failed|' \
  && printf '%s' "$rune_check" | grep -q '^OK '; then
  pass "(l) >250KB gh run watch output truncated <=300 runes without ARG_MAX ($rune_check)"
else
  fail "(l) >250KB gh run watch output" "rc=$rc reports_line=$(printf '%s' "$reports" | head -c 200) rune_check=$rune_check out_head=$(printf '%s' "$out" | head -c 200)"
fi

# (m) gh run watch timeout -> fails loudly with exit=124 and run_id
d="$(make_case watch_timeout)"
if command -v timeout >/dev/null 2>&1; then
  out="$(run_case "$d" HC_TERMINAL_ID=t1 \
    FLEET_PUSH_WATCH_TIMEOUT=1s \
    STUB_GH_LIST_JSON='[{"databaseId":11223344,"status":"in_progress"}]' \
    STUB_GH_WATCH_OUT="still waiting on job build" \
    STUB_GH_WATCH_SLEEP=10 2>&1)"
  rc=$?
  reports="$(cat "$d/reports.log")"
  if [ "$rc" -eq 124 ] \
    && printf '%s' "$reports" | grep -q '^failed|' \
    && printf '%s' "$reports" | grep -q 'ci-watch-timeout' \
    && printf '%s' "$reports" | grep -q 'run_id=11223344' \
    && printf '%s' "$reports" | grep -q 'exit=124'; then
    pass "(m) gh run watch timeout -> exits 124 and reports failed with run_id and exit=124"
  else
    fail "(m) gh run watch timeout" "rc=$rc reports=$reports out=$out"
  fi
else
  fail "(m) gh run watch timeout" "timeout command not available in test environment"
fi

# (n) live tee streaming to stdout and --log while preserving failure tail in report
d="$(make_case watch_tee_stream)"
live_log="$d/live.log"
stream_out="line-1-starting
line-2-middle-noise
line-3-final-failure-marker"
out="$(
  cd "$d/repo" && \
  env \
    PATH="$d/stubs:$PATH" \
    STUB_CALLS="$d/calls.log" \
    STUB_REPORTS="$d/reports.log" \
    HC_TERMINAL_ID=t1 \
    STUB_GH_LIST_JSON='[{"databaseId":88990011,"status":"in_progress"}]' \
    STUB_GH_WATCH_OUT="$stream_out" \
    STUB_GH_WATCH_RC=6 \
    bash "$SCRIPT" --log "$live_log" 2>&1
)"
rc=$?
log_content="$(cat "$live_log" 2>/dev/null || true)"
reports="$(cat "$d/reports.log")"
if [ "$rc" -eq 6 ] \
  && printf '%s' "$out" | grep -q 'line-1-starting' \
  && printf '%s' "$out" | grep -q 'line-3-final-failure-marker' \
  && printf '%s' "$log_content" | grep -q 'line-1-starting' \
  && printf '%s' "$log_content" | grep -q 'line-3-final-failure-marker' \
  && printf '%s' "$reports" | grep -q '^failed|' \
  && printf '%s' "$reports" | grep -q 'line-3-final-failure-marker' \
  && printf '%s' "$reports" | grep -q 'run_id=88990011' \
  && printf '%s' "$reports" | grep -q 'exit=6'; then
  pass "(n) tee streams watch output to stdout and --log, tail preserved in report"
else
  fail "(n) tee stream and capture" "rc=$rc out=$out log=$log_content reports=$reports"
fi

# (o) --notify-start emits progress report with run_id before watch; default off does not
d_on="$(make_case notify_start_on)"
out_on="$(
  cd "$d_on/repo" && \
  env \
    PATH="$d_on/stubs:$PATH" \
    STUB_CALLS="$d_on/calls.log" \
    STUB_REPORTS="$d_on/reports.log" \
    HC_TERMINAL_ID=t1 \
    STUB_GH_LIST_JSON='[{"databaseId":66778899,"status":"in_progress"}]' \
    STUB_GH_WATCH_RC=0 \
    bash "$SCRIPT" --notify-start 2>&1
)"
rc_on=$?
reports_on="$(cat "$d_on/reports.log")"
first_on="$(printf '%s\n' "$reports_on" | sed -n '1p')"
second_on="$(printf '%s\n' "$reports_on" | sed -n '2p')"

d_off="$(make_case notify_start_off)"
out_off="$(run_case "$d_off" HC_TERMINAL_ID=t1 \
  STUB_GH_LIST_JSON='[{"databaseId":66778899,"status":"in_progress"}]' \
  STUB_GH_WATCH_RC=0 2>&1)"
rc_off=$?
reports_off="$(cat "$d_off/reports.log")"

if [ "$rc_on" -eq 0 ] \
  && [ "$rc_off" -eq 0 ] \
  && printf '%s' "$first_on" | grep -q '^progress|' \
  && printf '%s' "$first_on" | grep -q 'run_id=66778899' \
  && printf '%s' "$second_on" | grep -q '^done|' \
  && ! printf '%s' "$reports_off" | grep -q '^progress|'; then
  pass "(o) --notify-start emits progress report with run_id; default off omits it"
else
  fail "(o) --notify-start" "rc_on=$rc_on reports_on=$reports_on rc_off=$rc_off reports_off=$reports_off out_on=$out_on out_off=$out_off"
fi

echo "test_fleet_push_ci: $PASS pass, $FAIL fail"
[ "$FAIL" -eq 0 ]
