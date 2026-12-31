#!/usr/bin/env bash
# Regression test for pre-commit blocking lint gate fail-closed behavior (P0-1).
#
# Copies the real bin/git-hooks/pre-commit hook into a scratch directory with
# stubbed sibling lint.sh and pre-commit-scan.sh so the real hook executes.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HOOK="$ROOT/bin/git-hooks/pre-commit"
LIB="$ROOT/bin/_lib.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FAIL=0

pass() { printf '  PASS   %s\n' "$1"; }
fail() { FAIL=1; printf '  FAIL   %s\n' "$1" >&2; }

[[ -f "$HOOK" ]] || { echo "no hook at $HOOK" >&2; exit 1; }
[[ -f "$LIB" ]] || { echo "no lib at $LIB" >&2; exit 1; }

run_case() {
  local name="$1" lint_body="$2"
  local base="$TMP/$name"
  rm -rf "$base"
  mkdir -p "$base/bin/git-hooks" "$base/repo/people/tester/active" "$base/nohooks"
  cp "$HOOK" "$base/bin/git-hooks/pre-commit"
  cp "$LIB" "$ROOT/bin/python-runtime.sh" "$base/bin/"
  chmod +x "$base/bin/git-hooks/pre-commit"
  printf '%s\n' "$lint_body" > "$base/bin/lint.sh"
  chmod +x "$base/bin/lint.sh"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$base/bin/pre-commit-scan.sh"
  chmod +x "$base/bin/pre-commit-scan.sh"

  (
    cd "$base/repo"
    git init -q .
    git config user.email t@example.com
    git config user.name T
    git config core.hooksPath "$base/nohooks"
    cat > people/tester/active/sample-task.md <<'MD'
---
slug: sample-task
kind: impl
status: in-progress
last_updated: 2026-12-30
next_action: Keep going
---
MD
    git add people/tester/active/sample-task.md
    "$base/bin/git-hooks/pre-commit"
  ) 2>&1
}

echo "=== 0. control: hook reaches lint.sh ==="
if ! out="$(run_case probe '#!/usr/bin/env bash
touch "$(dirname "$0")/../PROBE-REACHED"
echo "{\"total_files\": 1, \"total_errors\": 0, \"total_warnings\": 0, \"issues\": []}"')"; then
  fail "hook returned an error in the control: $out"
  exit "$FAIL"
fi
if [[ -e "$TMP/probe/PROBE-REACHED" ]]; then
  pass "hook invokes sibling lint.sh"
else
  fail "hook never called lint.sh: $out"
fi

echo "=== 1. RED: crashing lint (exit 1, no JSON) blocks ==="
set +e
out="$(run_case crash '#!/usr/bin/env bash
echo "ModuleNotFoundError: No module named yaml" >&2
exit 1')"
rc=$?
set -e
if [[ "$rc" -ne 0 ]] && grep -q "FAILED" <<<"$out" && grep -q "ModuleNotFoundError" <<<"$out"; then
  pass "crashing lint blocks and surfaces stderr"
else
  fail "expected block with stderr on crash (rc=$rc): $out"
fi

echo "=== 2. RED: fatal lint exit 2 blocks even if JSON looks clean ==="
set +e
out="$(run_case exit2 '#!/usr/bin/env bash
echo "schema unreadable" >&2
echo "{\"total_files\": 1, \"total_errors\": 0, \"total_warnings\": 0, \"issues\": []}"
exit 2')"
rc=$?
set -e
if [[ "$rc" -ne 0 ]] && grep -q "FAILED" <<<"$out" && grep -q "schema unreadable" <<<"$out"; then
  pass "exit 2 fatal lint blocks and surfaces stderr"
else
  fail "expected block on exit 2 (rc=$rc): $out"
fi

echo "=== 3. RED: empty stdout (exit 0) blocks ==="
set +e
out="$(run_case silent '#!/usr/bin/env bash
exit 0')"
rc=$?
set -e
if [[ "$rc" -ne 0 ]] && grep -q "FAILED" <<<"$out"; then
  pass "silent lint blocks"
else
  fail "expected block on empty output (rc=$rc): $out"
fi

echo "=== 4. RED: invalid JSON blocks ==="
set +e
out="$(run_case badjson '#!/usr/bin/env bash
echo "not-json{"
exit 0')"
rc=$?
set -e
if [[ "$rc" -ne 0 ]] && grep -q "FAILED" <<<"$out"; then
  pass "invalid JSON blocks"
else
  fail "expected block on invalid JSON (rc=$rc): $out"
fi

echo "=== 5. RED: JSON missing total_files blocks ==="
set +e
out="$(run_case nofiles '#!/usr/bin/env bash
echo "{\"total_errors\": 0}"
exit 0')"
rc=$?
set -e
if [[ "$rc" -ne 0 ]] && grep -q "missing total_files" <<<"$out"; then
  pass "JSON missing total_files blocks"
else
  fail "expected block on missing total_files (rc=$rc): $out"
fi

echo "=== 6. RED: real lint error blocks ==="
set +e
out="$(run_case errors '#!/usr/bin/env bash
echo "{\"total_files\": 1, \"total_errors\": 1, \"total_warnings\": 0, \"issues\": []}"
exit 1')"
rc=$?
set -e
if [[ "$rc" -ne 0 ]] && grep -q "lint error in" <<<"$out"; then
  pass "real lint error blocks"
else
  fail "expected block on lint error (rc=$rc): $out"
fi

echo "=== 7. GREEN: clean valid JSON passes ==="
set +e
out="$(run_case clean '#!/usr/bin/env bash
echo "{\"total_files\": 1, \"total_errors\": 0, \"total_warnings\": 0, \"issues\": []}"
exit 0')"
rc=$?
set -e
if [[ "$rc" -eq 0 ]]; then
  pass "clean lint passes"
else
  fail "expected pass on clean lint (rc=$rc): $out"
fi

exit "$FAIL"
