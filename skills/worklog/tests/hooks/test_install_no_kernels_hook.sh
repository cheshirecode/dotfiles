#!/usr/bin/env bash
# install-hooks.sh must not wire compact-kernels.sh as a Claude Code hook, and
# must remove an old entry that does.
#
# Since 2026-12-13 preamble.sh builds the kernel cache when it is stale. The
# hook cost ~0.55 s on every compaction and session end, and only preamble
# reads the cache (tests/cache/test_preamble_builds_kernels.sh).
set -euo pipefail

SKILL_BIN="$(cd "$(dirname "$0")/../../bin" && pwd)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/install-no-kernels.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
git init -q "$TMP/vault"
export CLAUDE_SETTINGS="$TMP/settings.json"
cat > "$CLAUDE_SETTINGS" <<EOF
{"hooks": {"PreCompact": [{"matcher": "", "hooks": [{"type": "command",
  "command": "WORKLOG_REPO=\"$TMP/vault\" $SKILL_BIN/compact-kernels.sh"}]}]}}
EOF

WORKLOG_LDAP=tester bash "$SKILL_BIN/install-hooks.sh" --data-root="$TMP/vault" --write >/dev/null 2>&1 \
  || { echo "FAIL: install-hooks.sh exited non-zero"; exit 1; }
if grep -q 'compact-kernels.sh' "$CLAUDE_SETTINGS"; then
  echo "FAIL: install-hooks.sh left or wired compact-kernels.sh as a Claude Code hook"
  exit 1
fi
grep -q 'autosave.sh --trigger=pre-compact' "$CLAUDE_SETTINGS" \
  || { echo "FAIL: install-hooks.sh no longer wires autosave"; exit 1; }
echo "ok: install-hooks wires autosave and no compact-kernels hook"
