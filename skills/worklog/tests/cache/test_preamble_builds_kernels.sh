#!/usr/bin/env bash
# preamble.sh builds the kernel cache when it is missing or stale.
#
# Since 2026-12-13 no PreCompact/SessionEnd hook writes .cache/compact-kernels.*
# (it cost ~0.55 s on every compaction and session end, and only preamble reads
# it). So preamble must build the cache itself instead of falling back to raw.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORKLOG_BIN="$ROOT/bin"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
export WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester TMPDIR="$TMP/tmp"
mkdir -p "$TMPDIR" "$TMP/people/tester/active" "$TMP/people/tester/archive"
git -C "$TMP" init -q
cat > "$TMP/people/tester/active/built-task.md" <<'EOF'
---
slug: built-task
kind: investigation
status: in-progress
project: sample
last_updated: 2026-12-13
next_action: Read the built kernel
repos: [sample]
---

## Next
- [ ] Read the built kernel
EOF

check() {
  local what="$1" out
  out="$("$WORKLOG_BIN/preamble.sh" --minimal 2>/dev/null)"
  if ! grep -q "# roster-health: rebuilt kernels (was $what)" <<< "$out" \
    || ! grep -q '# roster-health: fresh kernels=1 active_namespace=1' <<< "$out"; then
    echo "FAIL: preamble did not build the $what kernel cache:"
    grep 'roster-health' <<< "$out" || true
    exit 1
  fi
  grep -q $'built-task\tin-progress\tRead the built kernel' <<< "$out" \
    || { echo "FAIL: roster lacks the task after the $what rebuild"; exit 1; }
}

check missing
touch -t 202001010000 "$TMP/.cache/compact-kernels.json" "$TMP/.cache/compact-kernels.md"
check stale
echo "ok: preamble builds a missing or stale kernel cache"
