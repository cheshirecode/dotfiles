#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORKLOG_BIN="$ROOT/bin"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/people/tester/active" "$TMP/people/tester/archive"
git -C "$TMP" init -q
git -C "$TMP" config user.email tester@example.com
git -C "$TMP" config user.name Tester

cat > "$TMP/people/tester/active/cache-task.md" <<'EOF'
---
slug: cache-task
kind: investigation
status: draft
project: sample
last_updated: 2026-07-25
next_action: Read the original task state
repos: [sample]
---

## Context
Derived-view invalidation fixture.

## Next
- [ ] Read the original task state
EOF

WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
  "$WORKLOG_BIN/search.sh" --list --status=draft \
  | grep -Eq '^active  +draft  +cache-task$'
[[ -s "$TMP/.cache/index.jsonl" ]]

python3 - "$TMP/people/tester/active/cache-task.md" "$TMP/.cache/index.jsonl" <<'PY'
from pathlib import Path
import os
import sys

path = Path(sys.argv[1])
index = Path(sys.argv[2])

# Deterministic staleness: backdate the built index by 10s so the edit below
# is always strictly newer than it, and still inside the 300s MAX_AGE window
# — the rebuild must fire on the task-vs-index mtime comparison, not on the
# age shortcut. The previous mechanism raced a `sleep 1` against the edit;
# it flaked once under full-suite load (2026-09-21).
index_mtime = index.stat().st_mtime - 10
os.utime(index, (index_mtime, index_mtime))

text = path.read_text()
text = text.replace("status: draft", "status: in-progress")
text = text.replace(
    "Read the original task state",
    "Use the updated raw task state",
)
path.write_text(text)
PY

WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
  "$WORKLOG_BIN/search.sh" --list --status=in-progress \
  | grep -Eq '^active  +in-progress  +cache-task$'
if WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
  "$WORKLOG_BIN/search.sh" --list --status=draft 2>/dev/null | grep -q 'cache-task'; then
  echo "FAIL: stale index returned the old task status"
  exit 1
fi

WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
  "$WORKLOG_BIN/compact-kernels.sh" >/dev/null
touch -t 202001010000 \
  "$TMP/.cache/compact-kernels.md" \
  "$TMP/.cache/compact-kernels.json"

preamble="$(
  WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
    "$WORKLOG_BIN/preamble.sh" --minimal
)"
# A stale cache is rebuilt from the current task state (no hook writes it).
grep -q 'roster-health: rebuilt kernels (was stale)' <<< "$preamble"
grep -q '# roster-health: fresh kernels=1' <<< "$preamble"
if ! grep -q $'cache-task\tin-progress\tUse the updated raw task state' <<< "$preamble"; then
  echo "FAIL: stale kernels were not rebuilt from the current task state"
  exit 1
fi

context="$(
  WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
    "$WORKLOG_BIN/context.sh" cache-task
)"
grep -q 'Use the updated raw task state' <<< "$context"

printf '{not-json\n' > "$TMP/.cache/compact-kernels.json"
before_invalid_status="$(git -C "$TMP" status --porcelain)"
before_invalid_mtime="$(stat -c %Y "$TMP/.cache/compact-kernels.json" 2>/dev/null || stat -f %m "$TMP/.cache/compact-kernels.json")"
invalid_preamble="$(
  WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
    "$WORKLOG_BIN/preamble.sh" --minimal
)"
grep -q 'roster-health: invalid' <<< "$invalid_preamble"
grep -q $'cache-task\tin-progress\tUse the updated raw task state' <<< "$invalid_preamble"
after_invalid_status="$(git -C "$TMP" status --porcelain)"
after_invalid_mtime="$(stat -c %Y "$TMP/.cache/compact-kernels.json" 2>/dev/null || stat -f %m "$TMP/.cache/compact-kernels.json")"
[[ "$after_invalid_status" == "$before_invalid_status" ]]
[[ "$after_invalid_mtime" == "$before_invalid_mtime" ]]

cat > "$TMP/people/tester/active/raw-only-task.md" <<'EOF'
---
slug: raw-only-task
kind: investigation
status: draft
project: sample
last_updated: 2026-07-26
next_action: Read the raw-only task
repos: [sample]
---

## Context
Fresh mismatch fixture.

## Next
- [ ] Read the raw-only task
EOF

printf '[{}]\n' > "$TMP/.cache/compact-kernels.json"
mismatch_preamble="$(
  WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
    "$WORKLOG_BIN/preamble.sh" --minimal
)"
grep -q 'roster-health: rebuilt kernels (was mismatch)' <<< "$mismatch_preamble"
grep -q '# roster-health: fresh kernels=2 active_namespace=2 active_total=2' <<< "$mismatch_preamble"
grep -q $'cache-task\tin-progress\tUse the updated raw task state' <<< "$mismatch_preamble"
grep -q $'raw-only-task\tdraft\tRead the raw-only task' <<< "$mismatch_preamble"

rm "$TMP/.cache/compact-kernels.json"
missing_preamble="$(
  WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
    "$WORKLOG_BIN/preamble.sh" --minimal
)"
grep -q 'roster-health: rebuilt kernels (was missing)' <<< "$missing_preamble"
grep -q $'cache-task\tin-progress\tUse the updated raw task state' <<< "$missing_preamble"

echo "ok: stale index rebuilds, stale kernels rebuild, invalid kernels fall through to raw context"
