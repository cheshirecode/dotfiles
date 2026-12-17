#!/usr/bin/env bash
# restore-home-links.sh runs on every SessionStart, so no call in it may block
# without bound. glab checks for a new release over the network when its config
# is fresh, and a `glab config get` blocked for 9 minutes (2026-10-07). A stub
# glab that never returns must be cut off, and the run must still exit 0.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
SCRIPT="$REPO/bin/restore-home-links.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/restore-glab.XXXXXX")"
trap 'pkill -f "$TMP/bin/glab" 2>/dev/null; rm -rf "$TMP"' EXIT

# The outer guard needs the same fallback as the script: a stock Mac has no
# GNU `timeout`, and a bare call exits 127 before the script runs.
bounded() {
  if command -v timeout >/dev/null 2>&1; then timeout "$@"
  elif command -v gtimeout >/dev/null 2>&1; then gtimeout "$@"
  else perl -e 'alarm shift; exec @ARGV or exit 127' "$@"  # 142 on expiry, not 124
  fi
}

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

mkdir -p "$TMP/bin" "$TMP/home"
# glab is a Go program, and Go ignores SIGALRM. The stub ignores it too, so a
# bound that only sends SIGALRM (perl's alarm before exec) cannot pass here.
# A child writes glab.late after 3s. A bound that kills only the glab PID, not
# its process group as GNU timeout does, leaves that child alive to write it.
cat > "$TMP/bin/glab" <<STUB
#!/bin/sh
echo "\$*" >> "$TMP/glab.calls"
trap "" ALRM
( sleep 3; echo "\$*" >> "$TMP/glab.late" ) &
exec sleep 300
STUB
chmod +x "$TMP/bin/glab"

# The outer timeout only turns a regression into a red instead of a hung suite;
# the assertions are on what ran, not on how long it took.
bounded 60 env -i PATH="$TMP/bin:$PATH" HOME="$TMP/home" RESTORE_GLAB_TIMEOUT=1 \
  WORKLOG_HOOKS_REPO='' ENV_SECRETS=/nonexistent AWS_CANON=/nonexistent AWS_SSO_CACHE='' \
  VAULT_STAMP="$TMP/stamp" bash "$SCRIPT" > "$TMP/out" 2>&1
rc=$?
[ "$rc" = 124 ] && note "the run was still blocked on glab after 60s"
[ "$rc" = 0 ] || [ "$rc" = 124 ] || note "the run exited $rc, want 0"
grep -q '^config get git_protocol' "$TMP/glab.calls" 2>/dev/null || note "glab was never called, so nothing was tested"
[ "$(grep -c . "$TMP/glab.calls" 2>/dev/null)" -le 2 ] || note "glab was called more than get + one set"
grep -q 'glab -> https' "$TMP/out" && note "claimed glab was switched to https when the set timed out"
# Look after the child's 3s have passed, so a survivor has written its marker.
sleep 4
[ -e "$TMP/glab.late" ] && note "part of glab kept running after the limit: $(tr '\n' ';' < "$TMP/glab.late")"

[ "$fails" -eq 0 ] || { cat "$TMP/out"; exit 1; }
echo "ok: a glab that never returns is cut off and the session-start hook still exits 0"
