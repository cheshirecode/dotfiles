#!/usr/bin/env bash
# install.sh must wire push-identity AFTER the machine-local start hooks. On a
# fresh overlay the rules (in ~/.gitconfig.local) only appear once a start hook
# relinks that file; wired before it, the installer saw no rules and a new
# clone went unguarded. Measured 2026-12-01 in a real start log.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
BASE="$(mktemp -d "${TMPDIR:-/tmp}/install-pushid.XXXXXX")"
trap 'rm -rf "$BASE"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

mkdir -p "$BASE/h" "$BASE/ns" "$BASE/roots" "$BASE/start.d"
# Use the fixture's generated global include and a disposable XDG config path.
unset GIT_CONFIG_GLOBAL
export HOME="$BASE/h" XDG_CONFIG_HOME="$BASE/xdg" GIT_CONFIG_NOSYSTEM=1
git init -q "$BASE/roots/c" && git -C "$BASE/roots/c" remote add origin "$BASE/ns/c.git"

# The stand-in for the start hook that relinks ~/.gitconfig.local: it is what
# makes the rule visible, exactly as on a real box.
cat > "$BASE/start.d/10-rules.sh" <<EOF
git config --file "\$HOME/.gitconfig.local" --add "pushidentity.$BASE/ns/.allow" dev@work-example.invalid
EOF

out="$(cd "$REPO" && env CODER_SYMLINK_DIR="$HOME" HOOK_BIN_DIR="$BASE/hookbin" \
  LOCAL_START_DIR="$BASE/start.d" PUSH_IDENTITY_ROOTS="$BASE/roots" \
  DOTFILES_PRIMARY="$BASE/no-primary" DOTFILES_NO_APT=1 DOTFILES_NO_ECR_LOGIN=1 \
  DOTFILES_NO_IMPECCABLE=1 bash install.sh 2>&1)"

grep -q 'pushidentity' "$BASE/h/.gitconfig.local" 2>/dev/null ||
  note "the start hook did not run, so this fixture tested nothing"
grep -q push-identity "$BASE/roots/c/.git/hooks/pre-push" 2>/dev/null ||
  note "a clone a start-hook rule covers was not wired: $(grep 'push-identity' <<<"$out" | head -2)"

[ "$fails" -eq 0 ] || exit 1
echo "ok: install.sh wires push-identity after the start hooks that make its rules visible"
