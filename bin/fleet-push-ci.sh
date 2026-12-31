#!/usr/bin/env bash
# Push the current branch (or target ref) after leak-guard, watch its GitHub
# Actions run via direnv-wrapped gh when .envrc is present, and always emit a
# rune-safe fleet report (<=300 runes) preserving run_id and exit code.
#
# Usage:
#   bin/fleet-push-ci.sh [options]
#
# Options:
#   --branch <branch>    Branch/ref to push (default: current branch)
#   --remote <remote>    Git remote to push to (default: origin)
#   --base <ref>         Base ref for default leak-guard range (default: origin/main)
#   --range <range>      Explicit rev-list range for leak-guard (default: <base>..<branch>)
#   --log <path>         Optional log file for diagnostics and live watch output
#   --notify-start       Emit a progress fleet report with run_id before watching
#   -h, --help           Show this help text
#
# Environment:
#   FLEET_PUSH_WATCH_TIMEOUT  Timeout for `gh run watch` when `timeout` exists (default: 20m)

set -uo pipefail

REMOTE="${FLEET_PUSH_REMOTE:-origin}"
BASE="${FLEET_PUSH_BASE:-origin/main}"
BRANCH="${FLEET_PUSH_BRANCH:-}"
RANGE="${FLEET_PUSH_RANGE:-}"
LOG_FILE="${FLEET_PUSH_LOG:-}"
WATCH_TIMEOUT="${FLEET_PUSH_WATCH_TIMEOUT:-20m}"
NOTIFY_START=0

usage() {
  sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --branch)
      [ "$#" -ge 2 ] || { echo "fleet-push-ci: --branch requires a value" >&2; exit 2; }
      BRANCH="$2"; shift 2 ;;
    --remote)
      [ "$#" -ge 2 ] || { echo "fleet-push-ci: --remote requires a value" >&2; exit 2; }
      REMOTE="$2"; shift 2 ;;
    --base)
      [ "$#" -ge 2 ] || { echo "fleet-push-ci: --base requires a value" >&2; exit 2; }
      BASE="$2"; shift 2 ;;
    --range)
      [ "$#" -ge 2 ] || { echo "fleet-push-ci: --range requires a value" >&2; exit 2; }
      RANGE="$2"; shift 2 ;;
    --log)
      [ "$#" -ge 2 ] || { echo "fleet-push-ci: --log requires a value" >&2; exit 2; }
      LOG_FILE="$2"; shift 2 ;;
    --notify-start)
      NOTIFY_START=1; shift ;;
    -h|--help)
      usage
      exit 0 ;;
    *)
      echo "fleet-push-ci: unknown argument: $1" >&2
      exit 2 ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
if ! cd "$REPO_ROOT"; then
  echo "fleet-push-ci: failed to cd to repo root: $REPO_ROOT" >&2
  exit 2
fi

LEAK_GUARD="${FLEET_LEAK_GUARD:-$REPO_ROOT/bin/leak-guard.sh}"
if [ ! -x "$LEAK_GUARD" ] && [ -x "$SCRIPT_DIR/leak-guard.sh" ]; then
  LEAK_GUARD="$SCRIPT_DIR/leak-guard.sh"
fi

emit_diag() {
  local line="$1"
  printf '%s\n' "$line" >&2
  if [ -n "$LOG_FILE" ]; then
    printf '%s\n' "$line" >> "$LOG_FILE" 2>/dev/null || true
  fi
}

# Format and truncate a message to <=300 Unicode code points (runes), always
# preserving run_id (when provided) and exit=<code>.
format_report_msg() {
  local body="$1"
  local run_id="$2"
  local exit_code="$3"
  printf '%s' "$body" | FPC_RUN_ID="$run_id" FPC_EXIT="$exit_code" python3 -c '
import os
import re
import sys

MAX_RUNES = 300
body = sys.stdin.buffer.read().decode("utf-8", errors="replace")
run_id = os.environ.get("FPC_RUN_ID", "")
exit_code = os.environ.get("FPC_EXIT", "0")

# Collapse internal whitespace/newlines so reports stay single-line and readable.
body = re.sub(r"\s+", " ", body).strip()

if run_id:
    tag = f"run_id={run_id} exit={exit_code}"
else:
    tag = f"exit={exit_code}"

# Avoid duplicating tag fields if caller already included them verbatim.
has_run_id = (not run_id) or (f"run_id={run_id}" in body)
has_exit = f"exit={exit_code}" in body

if has_run_id and has_exit:
    full = body
elif body:
    missing = []
    if not has_run_id:
        missing.append(f"run_id={run_id}")
    if not has_exit:
        missing.append(f"exit={exit_code}")
    full = f"{body} " + " ".join(missing)
else:
    full = tag

if len(full) <= MAX_RUNES:
    print(full, end="")
else:
    suffix = f" {tag}"
    if len(suffix) >= MAX_RUNES:
        print(tag[:MAX_RUNES], end="")
    else:
        budget = MAX_RUNES - len(suffix) - 1  # reserve 1 rune for ellipsis
        if budget < 0:
            budget = 0
        print(body[:budget] + "…" + suffix, end="")
'
}

emit_report() {
  local status="$1"
  local body="$2"
  local run_id="${3:-}"
  local exit_code="${4:-0}"
  local final_msg
  final_msg="$(format_report_msg "$body" "$run_id" "$exit_code")"

  if [ -z "${HC_TERMINAL_ID:-}" ]; then
    emit_diag "fleet-push-ci: WARN HC_TERMINAL_ID unset — cannot deliver fleet report (status=$status): $final_msg"
    return 0
  fi

  if ! command -v fleet >/dev/null 2>&1; then
    emit_diag "fleet-push-ci: WARN fleet command not found — cannot deliver fleet report (status=$status): $final_msg"
    return 0
  fi

  local report_out=""
  if report_out="$(fleet report "$status" "$final_msg" 2>&1)"; then
    return 0
  else
    local report_rc=$?
    emit_diag "fleet-push-ci: WARN fleet report exited $report_rc (status=$status): $final_msg${report_out:+ | $report_out}"
    return 0
  fi
}

# Run gh through `direnv exec .` whenever .envrc is present, scrubbing inherited
# DIRENV_* state so direnv does not restore a caller login-shell token.
run_gh() {
  if [ -f "$REPO_ROOT/.envrc" ]; then
    if ! command -v direnv >/dev/null 2>&1; then
      echo "fleet-push-ci: direnv is required when .envrc is present" >&2
      return 127
    fi
    env -u DIRENV_DIFF -u DIRENV_DIR -u DIRENV_WATCHES -u DIRENV_FILE \
      direnv exec . gh "$@"
  else
    gh "$@"
  fi
}

# Resolve target branch/ref.
if [ -z "$BRANCH" ]; then
  if BRANCH="$(git branch --show-current 2>/dev/null)" && [ -n "$BRANCH" ]; then
    :
  else
    BRANCH="HEAD"
  fi
fi

if [ -z "$RANGE" ]; then
  RANGE="${BASE}..${BRANCH}"
fi

# Step 1: leak-guard check before pushing.
if [ ! -x "$LEAK_GUARD" ]; then
  msg="leak-guard missing or not executable: $LEAK_GUARD"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" 127
  exit 127
fi

lg_out=""
if lg_out="$("$LEAK_GUARD" --range "$RANGE" 2>&1)"; then
  :
else
  lg_rc=$?
  msg="leak-guard failed for range=$RANGE: ${lg_out:-no output}"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" "$lg_rc"
  exit "$lg_rc"
fi

# Step 2: push branch/ref.
push_out=""
if push_out="$(git push "$REMOTE" "$BRANCH" 2>&1)"; then
  :
else
  push_rc=$?
  msg="git push $REMOTE $BRANCH failed: ${push_out:-no output}"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" "$push_rc"
  exit "$push_rc"
fi

# Resolve HEAD SHA for the pushed ref.
head_sha=""
if head_sha="$(git rev-parse "$BRANCH" 2>/dev/null)" && [ -n "$head_sha" ]; then
  short_sha="${head_sha:0:12}"
else
  sha_rc=$?
  msg="git rev-parse $BRANCH failed"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" "$sha_rc"
  exit "$sha_rc"
fi

# Step 3: look up CI run for HEAD SHA via direnv-wrapped gh (when .envrc exists).
# Capture stderr separately so direnv log lines (e.g. "direnv: loading ...")
# never corrupt JSON written to stdout, while preserving stderr for errors.
runs_out=""
runs_err=""
runs_err_file="$(mktemp "${TMPDIR:-/tmp}/fleet-push-ci-gh-err.XXXXXX" 2>/dev/null || true)"
if [ -z "$runs_err_file" ]; then
  msg="failed to create temp file for gh run list stderr"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" 1
  exit 1
fi
trap 'rm -f "${runs_err_file:-}"' EXIT
if runs_out="$(run_gh run list --commit "$head_sha" --json databaseId,status,conclusion,workflowName --limit 10 2>"$runs_err_file")"; then
  rm -f "$runs_err_file"
  trap - EXIT
else
  list_rc=$?
  runs_err="$(cat "$runs_err_file" 2>/dev/null || true)"
  rm -f "$runs_err_file"
  trap - EXIT
  if [ -n "$runs_err" ] && [ -n "$runs_out" ]; then
    err_detail="$runs_err | $runs_out"
  else
    err_detail="${runs_err:-$runs_out}"
  fi
  msg="gh run list failed for branch=$BRANCH sha=$short_sha: ${err_detail:-no output}"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" "$list_rc"
  exit "$list_rc"
fi

run_id=""
parse_rc=0
if run_id="$(FPC_RUNS_JSON="$runs_out" python3 - <<'PY'
import json
import os
import sys

raw = os.environ.get("FPC_RUNS_JSON", "").strip()
if not raw:
    sys.exit(0)
try:
    data = json.loads(raw)
except json.JSONDecodeError as exc:
    print(f"invalid JSON from gh run list: {exc}", file=sys.stderr)
    sys.exit(1)
if not isinstance(data, list) or not data:
    sys.exit(0)
first = data[0]
rid = first.get("databaseId") if isinstance(first, dict) else None
if rid is not None:
    print(rid, end="")
PY
)"; then
  :
else
  parse_rc=$?
  msg="failed to parse gh run list JSON for branch=$BRANCH sha=$short_sha"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "" "$parse_rc"
  exit "$parse_rc"
fi

# Handle non-PR fleet/* branches (or any commit with no CI run) cleanly.
if [ -z "$run_id" ]; then
  msg="no-ci-run branch=$BRANCH sha=$short_sha"
  emit_report "done" "$msg" "" 0
  exit 0
fi

if [ "$NOTIFY_START" -eq 1 ]; then
  emit_report "progress" "ci-watching branch=$BRANCH sha=$short_sha" "$run_id" 0
fi

# Step 4: watch the CI run with timeout + live tee streaming, and report exact
# exit status and run_id.
watch_cmd=()
if [ -f "$REPO_ROOT/.envrc" ]; then
  if ! command -v direnv >/dev/null 2>&1; then
    msg="direnv is required when .envrc is present"
    emit_diag "fleet-push-ci: ERROR $msg"
    emit_report failed "$msg" "$run_id" 127
    exit 127
  fi
  watch_cmd=(env -u DIRENV_DIFF -u DIRENV_DIR -u DIRENV_WATCHES -u DIRENV_FILE \
    direnv exec . gh run watch "$run_id" --exit-status)
else
  watch_cmd=(gh run watch "$run_id" --exit-status)
fi

if [ -n "$WATCH_TIMEOUT" ] && command -v timeout >/dev/null 2>&1; then
  watch_cmd=(timeout "$WATCH_TIMEOUT" "${watch_cmd[@]}")
fi

watch_log="$(mktemp "${TMPDIR:-/tmp}/fleet-push-ci-watch.XXXXXX" 2>/dev/null || true)"
if [ -z "$watch_log" ]; then
  msg="failed to create temp file for gh run watch output"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "$run_id" 1
  exit 1
fi
trap 'rm -f "${watch_log:-}"' EXIT

if [ -n "$LOG_FILE" ]; then
  mkdir -p "$(dirname "$LOG_FILE")" 2>/dev/null || true
  "${watch_cmd[@]}" 2>&1 | tee -a "$LOG_FILE" "$watch_log"
  watch_rc="${PIPESTATUS[0]}"
else
  "${watch_cmd[@]}" 2>&1 | tee "$watch_log"
  watch_rc="${PIPESTATUS[0]}"
fi

watch_tail="$(tail -c 4096 "$watch_log" 2>/dev/null || true)"
rm -f "$watch_log"
trap - EXIT

if [ "$watch_rc" -eq 0 ]; then
  msg="ci-passed branch=$BRANCH sha=$short_sha"
  emit_report "done" "$msg" "$run_id" 0
  exit 0
elif [ "$watch_rc" -eq 124 ]; then
  msg="ci-watch-timeout after $WATCH_TIMEOUT branch=$BRANCH sha=$short_sha${watch_tail:+: $watch_tail}"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "$run_id" "$watch_rc"
  exit "$watch_rc"
else
  msg="ci-failed branch=$BRANCH sha=$short_sha: ${watch_tail:-no output}"
  emit_diag "fleet-push-ci: ERROR $msg"
  emit_report failed "$msg" "$run_id" "$watch_rc"
  exit "$watch_rc"
fi
