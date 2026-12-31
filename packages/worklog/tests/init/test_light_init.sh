#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd -P)"
SKILL="$ROOT/../../skills/worklog"
WORKLOG_BIN="$ROOT/bin"
SKILL_ROOT="$SKILL/SKILL.md"
INIT_MODE="$SKILL/modes/init.md"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# A bare [[ ]] does not stop bash 3.2 under set -e, so a failed check passed
# on macOS and exited without a message on Linux. Each check names itself.
same() {
  [[ "$2" == "$3" ]] || { printf 'FAIL: %s changed\n  before: %s\n  after:  %s\n' "$1" "$2" "$3"; exit 1; }
}

grep -Fq 'select the `--light` preamble by default' "$SKILL_ROOT"
grep -Fq 'An explicit `--full` selects the full preamble' "$SKILL_ROOT"
grep -Fq 'Default and `--light` use `worklog preamble --light`' "$INIT_MODE"
grep -Fq 'Do not hydrate `TaskCreate` or `update_plan` before the user selects a task.' "$INIT_MODE"
if grep -Fq 'for any active task with ≥3 unchecked items' "$INIT_MODE"; then
  echo "FAIL: init still hydrates every multi-step active task"
  exit 1
fi

mkdir -p "$TMP/people/tester/active" "$TMP/people/tester/archive" "$TMP/.cache"
git -C "$TMP" init -q
git -C "$TMP" config user.email tester@example.com
git -C "$TMP" config user.name Tester

cat > "$TMP/people/tester/active/light-init.md" <<'EOF'
---
slug: light-init
kind: investigation
status: in-progress
project: sample
last_updated: 2026-07-25
next_action: Verify light init
repos: [sample]
---

## Context
Dirty-clone light-init fixture.

## Next
Verify light init.
EOF

# Seed a fresh kernel cache that matches the one active task. preamble.sh
# rebuilds a missing, stale or mismatched cache by design (6bd6c44), so a
# placeholder '[]' here makes that rebuild the correct behaviour and this
# fixture's "cache untouched" check wrong.
(cd "$TMP" && WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester bash "$WORKLOG_BIN/compact-kernels.sh" >/dev/null 2>&1)
[[ -s "$TMP/.cache/compact-kernels.json" ]] || { echo "FAIL: fixture could not seed the kernel cache"; exit 1; }
printf 'keep\n' > "$TMP/.cache/preamble-pull-stamp"
git -C "$TMP" add people .cache
git -C "$TMP" commit -qm "fixture"
printf '\ndirty\n' >> "$TMP/people/tester/active/light-init.md"

before_status="$(git -C "$TMP" status --porcelain)"
before_kernel_mtime="$(stat -c %Y "$TMP/.cache/compact-kernels.json" 2>/dev/null || stat -f %m "$TMP/.cache/compact-kernels.json")"
before_pull_mtime="$(stat -c %Y "$TMP/.cache/preamble-pull-stamp" 2>/dev/null || stat -f %m "$TMP/.cache/preamble-pull-stamp")"

WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
  "$WORKLOG_BIN/preamble.sh" --minimal >/dev/null

after_status="$(git -C "$TMP" status --porcelain)"
after_kernel_mtime="$(stat -c %Y "$TMP/.cache/compact-kernels.json" 2>/dev/null || stat -f %m "$TMP/.cache/compact-kernels.json")"
after_pull_mtime="$(stat -c %Y "$TMP/.cache/preamble-pull-stamp" 2>/dev/null || stat -f %m "$TMP/.cache/preamble-pull-stamp")"

same "git status" "$before_status" "$after_status"
same "kernel cache mtime" "$before_kernel_mtime" "$after_kernel_mtime"
same "pull stamp mtime" "$before_pull_mtime" "$after_pull_mtime"

echo "ok: --minimal leaves a fresh cache and dirty work intact"

# Restore fixture for --light test
git -C "$TMP" checkout -- .
printf '\ndirty\n' >> "$TMP/people/tester/active/light-init.md"
before_status="$(git -C "$TMP" status --porcelain)"
before_kernel_mtime="$(stat -c %Y "$TMP/.cache/compact-kernels.json" 2>/dev/null || stat -f %m "$TMP/.cache/compact-kernels.json")"
before_pull_mtime="$(stat -c %Y "$TMP/.cache/preamble-pull-stamp" 2>/dev/null || stat -f %m "$TMP/.cache/preamble-pull-stamp")"

WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester \
  "$WORKLOG_BIN/preamble.sh" --light >/dev/null

after_status="$(git -C "$TMP" status --porcelain)"
after_kernel_mtime="$(stat -c %Y "$TMP/.cache/compact-kernels.json" 2>/dev/null || stat -f %m "$TMP/.cache/compact-kernels.json")"
after_pull_mtime="$(stat -c %Y "$TMP/.cache/preamble-pull-stamp" 2>/dev/null || stat -f %m "$TMP/.cache/preamble-pull-stamp")"

same "git status" "$before_status" "$after_status"
same "kernel cache mtime" "$before_kernel_mtime" "$after_kernel_mtime"
same "pull stamp mtime" "$before_pull_mtime" "$after_pull_mtime"

# Exercise the cold cache so a rebuild cannot hide behind a matching mtime.
mv "$TMP/.cache/compact-kernels.json" "$TMP/seed-kernels.json"
result="$(WORKLOG_REPO="$TMP" WORKLOG_LDAP=tester "$WORKLOG_BIN/preamble.sh" --light)"
if [[ -e "$TMP/.cache/compact-kernels.json" ]]; then
  echo "FAIL: --light rebuilt a missing kernel cache"
  exit 1
fi
grep -Fq 'roster-health: missing' <<< "$result"
grep -Fq 'light-init' <<< "$result"
echo "ok: --light uses the raw roster without rebuilding kernels"

# Adversarial: unknown flags must be rejected.
if "$WORKLOG_BIN/preamble.sh" --bogus >/dev/null 2>&1; then
  echo "FAIL: --bogus should have been rejected"
  exit 1
fi
echo "ok: --bogus rejected (exit != 0)"
