#!/usr/bin/env bash
# lessonscan must (1) skip git-ignored paths and (2) keep every allowlist entry of a rule.
#   - a repo kept dogfood worktrees in a git-ignored `.worktrees/`; the scanner
#     read them and reported every finding once per worktree copy.
#   - scan.toml entries were stored in a dict keyed by rule, so a second entry for
#     the same rule silently replaced the first.
# A non-allowlisted finding must still be reported, so the test cannot pass by
# reporting nothing.

set -uo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd -P)"
SCAN="${SCAN:-$ROOT/skills/lessons-to-guards/scripts/lessonscan.py}"
T="$(mktemp -d "${TMPDIR:-/tmp}/lessonscan.XXXXXX")"; trap 'rm -rf "$T"' EXIT
R="$T/repo"; mkdir -p "$R/.worktrees/copy"
git -C "$R" init -q

swallow() { printf 'def f():\n    try:\n        x()\n    except Exception:\n        pass\n' > "$1"; }
swallow "$R/allowed_one.py"
swallow "$R/allowed_two.py"
swallow "$R/reported.py"
swallow "$R/.worktrees/copy/reported.py"
echo '/.worktrees/' > "$R/.gitignore"
cat > "$R/scan.toml" <<'TOML'
[[allowlist]]
rule = "swallow"
pattern = "allowed_one"

[[allowlist]]
rule = "swallow"
pattern = "allowed_two"
TOML

# --config needs tomllib (python >= 3.11). A tool shell on macOS can find the
# system python3 (3.9) first, and then the scanner refuses with exit 2 -- which
# read here as "a swallow was not reported". Use the first python3* on PATH that
# has tomllib, and name the missing precondition when there is none.
PY=""
for c in python3 $(compgen -c python3 | grep -xE 'python3\.[0-9]+' | sort -t. -k2 -rn | uniq); do
  "$c" -I -c 'import tomllib' 2>/dev/null && { PY="$c"; break; }
done
[ -n "$PY" ] || { echo "FAIL: no python3 with tomllib (>= 3.11) on PATH; cannot run --config"; exit 1; }
out="$("$PY" -I "$SCAN" "$R" --config "$R/scan.toml" 2>&1)"
fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }
printf '%s\n' "$out" | grep -qE '^[A-Z]+ swallow reported\.py:4: ' || note "a non-allowlisted swallow was not reported"
printf '%s\n' "$out" | grep -q '\.worktrees/' && note "a git-ignored path (.worktrees/) was scanned"
printf '%s\n' "$out" | grep -q 'allowed_one\.py' && note "the first allowlist entry of a rule was dropped"
printf '%s\n' "$out" | grep -q 'allowed_two\.py' && note "the second allowlist entry of a rule was dropped"

if [ "$fails" -ne 0 ]; then printf '%s\n' "--- scanner output ---" "$out"; exit 1; fi
echo "ok: git-ignored paths are skipped, every allowlist entry of a rule applies, other findings stay"
