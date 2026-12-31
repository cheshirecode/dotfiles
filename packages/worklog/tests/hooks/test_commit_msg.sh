#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HOOK="$ROOT/bin/git-hooks/commit-msg"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

cd "$TMP"
git init -q
git config user.email tester@example.com
git config user.name Tester
mkdir -p people/tester/active

for slug in first-task second-task; do
  cat > "people/tester/active/$slug.md" <<EOF
---
slug: $slug
kind: impl
status: in-progress
project: sample
last_updated: 2026-06-12
next_action: Keep going
repos: [sample]
---

## Context
$slug context.

## Next
Keep going.
EOF
done

msg="$TMP/msg.txt"
cat > "$msg" <<'EOF'
batch: hand-written trailers

Worklog-Slug: first-task
Worklog-Slug: second-task
Worklog-Status: done
EOF

if "$HOOK" "$msg" >"$TMP/out.txt" 2>&1; then
  echo "FAIL: invalid Worklog-Status should reject even when trailer counts differ"
  exit 1
fi
grep -q "invalid Worklog-Status: done" "$TMP/out.txt"

cat > "$msg" <<'EOF'
batch: hand-written trailers

Worklog-Slug: first-task
Worklog-Slug: second-task
Worklog-Status: in-progress
EOF

"$HOOK" "$msg"

# Symlinked hook in a data vault (no bin/slug.sh in repo) must resolve
# $SKILL_BIN/slug.sh and suggest typo matches.
ln -sf "$HOOK" "$TMP/.git/hooks/commit-msg"
cat > "$msg" <<'EOF'
typo: slug check

Worklog-Slug: frst-task
Worklog-Status: in-progress
EOF
if "$TMP/.git/hooks/commit-msg" "$msg" >"$TMP/out.txt" 2>&1; then
  echo "FAIL: typo slug should reject"
  exit 1
fi
grep -q "Did you mean 'first-task'?" "$TMP/out.txt" || {
  echo "FAIL: expected symlinked commit-msg to resolve SKILL_BIN/slug.sh"
  cat "$TMP/out.txt"
  exit 1
}

# Status mismatch remediation text must reference `worklog checkpoint`.
cat > "$msg" <<'EOF'
mismatch: status check

Worklog-Slug: first-task
Worklog-Status: blocked
EOF
if "$TMP/.git/hooks/commit-msg" "$msg" >"$TMP/out.txt" 2>&1; then
  echo "FAIL: mismatched status should reject"
  exit 1
fi
grep -q "worklog checkpoint first-task --status=blocked" "$TMP/out.txt" || {
  echo "FAIL: expected remediation to advise 'worklog checkpoint'"
  cat "$TMP/out.txt"
  exit 1
}
! grep -q "bin/checkpoint.sh" "$TMP/out.txt" || {
  echo "FAIL: stale bin/checkpoint.sh still in remediation text"
  cat "$TMP/out.txt"
  exit 1
}

echo "ok: commit-msg status trailer validation"
