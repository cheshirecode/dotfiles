#!/usr/bin/env bash
# checkpoint.sh used to `git add` each --include before checking it. Two
# observed failures in a shared vault:
#   - a directory include staged every file under it, then the exact-path
#     scope guard rejected those files and exited with them still staged;
#   - an ignored file made `git add` fail under `set -e` after the task file
#     was already staged.
# Both stopped delivery and left index residue that a peer's next commit can
# sweep up. Assert that each bad include is refused before anything is
# staged, and that individual tracked-or-new file paths still work.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
PASS=0; FAIL=0
ck() { if [ "$2" = "$3" ]; then PASS=$((PASS+1)); printf '  PASS  %s\n' "$1"
       else FAIL=$((FAIL+1)); printf '  FAIL  %s (got %s, want %s)\n' "$1" "$2" "$3"; fi; }

G() { git -c user.email=t@t.t -c user.name=t "$@"; }
G init -q --bare "$TMP/origin.git"
G init -q --initial-branch=main "$TMP/wl"
cd "$TMP/wl" || exit 1
G remote add origin "$TMP/origin.git"
git config user.email t@t.t
git config user.name t
mkdir -p people/tester/active people/tester/artifacts/thing
cat > people/tester/active/thing.md <<'EOF'
---
slug: thing
owner: tester
status: in-progress
kind: impl
project: none
repos: []
last_updated: 2026-11-04
next_action: "x"
---

## Context

c

## Next

- [ ] x
EOF
printf '*.log\n' > .gitignore
G add -A && G commit -qm base
G push -q -u origin main
# Normalize the task file once so later runs reach the include path cleanly.
WORKLOG_REPO="$TMP/wl" WORKLOG_LDAP=tester bash "$ROOT/bin/checkpoint.sh" thing >/dev/null 2>&1

ART=people/tester/artifacts/thing
printf '{"a":1}\n' > "$ART/receipt.json"
printf '# notes\n' > "$ART/notes.md"
printf 'raw\n' > "$ART/raw.log"
printf '\nmore\n' >> people/tester/active/thing.md

run() {  # -> OUT, RC; each case starts from an empty index
  G reset -q
  OUT=$(WORKLOG_REPO="$TMP/wl" WORKLOG_LDAP=tester \
        bash "$ROOT/bin/checkpoint.sh" thing "$@" 2>&1); RC=$?
}
staged() { G diff --cached --name-only | wc -l | tr -d ' '; }

run --include="$ART"
ck "directory include is refused" "$([ "$RC" -ne 0 ] && echo yes || echo no)" yes
ck "directory include leaves the index empty" "$(staged)" 0
printf '%s' "$OUT" | grep -q 'is a directory' \
  && ck "directory refusal names the cause" pass pass \
  || ck "directory refusal names the cause" fail pass

run --include="$ART/receipt.json" --include="$ART/raw.log"
ck "ignored include is refused" "$([ "$RC" -ne 0 ] && echo yes || echo no)" yes
ck "ignored include leaves the index empty" "$(staged)" 0
printf '%s' "$OUT" | grep -q 'is ignored' \
  && ck "ignored refusal names the cause" pass pass \
  || ck "ignored refusal names the cause" fail pass

# Control: explicit file paths still commit, and the raw log stays local.
run --include="$ART/receipt.json" --include="$ART/notes.md"
ck "explicit file includes succeed" "$RC" 0
ck "receipt is committed" "$(G ls-files -- "$ART/receipt.json" | wc -l | tr -d ' ')" 1
ck "raw log stays untracked" "$(G ls-files -- "$ART/raw.log" | wc -l | tr -d ' ')" 0
ck "index is clean after success" "$(staged)" 0

printf '\n  %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
