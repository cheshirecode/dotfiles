#!/usr/bin/env bash
# tests/run.sh must not let a profile in BASH_ENV reach its fixtures.
#
# BASH_ENV is sourced by every non-interactive bash, AFTER run.sh's `env -u
# WORKLOG_REPO` scrub, so a profile that exports WORKLOG_REPO re-points each
# fixture at the real vault. Observed 2026-12-12: a suite run from an agent tool
# shell committed and pushed fixture tasks (p2-proj, transcripts/dumptest.md)
# into the real vault.
#
# Drives the real run.sh against a scratch tree holding one probe fixture,
# under a hostile BASH_ENV that exports a decoy WORKLOG_REPO. Red: drop
# `unset BASH_ENV ENV` from run.sh and the probe sees the decoy.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/skill/tests/probe"
cp "$ROOT/tests/run.sh" "$TMP/skill/tests/run.sh"
cat > "$TMP/skill/tests/probe/test_probe.sh" <<'EOF'
#!/usr/bin/env bash
if [ -n "${WORKLOG_REPO:-}" ]; then echo "probe saw WORKLOG_REPO=$WORKLOG_REPO"; exit 1; fi
echo "probe clean"
EOF
printf 'export WORKLOG_REPO=%s\n' "$TMP/decoy-vault" > "$TMP/profile.sh"

OUT=$(BASH_ENV="$TMP/profile.sh" bash "$TMP/skill/tests/run.sh" 2>&1); RC=$?
if [ "$RC" = 0 ] && printf '%s' "$OUT" | grep -q 'worklog tests: 1 passed, 0 failed'; then
  echo "  PASS  a BASH_ENV profile does not reach fixtures"
  exit 0
fi
echo "  FAIL  a BASH_ENV profile reached a fixture (rc=$RC):"
printf '%s\n' "$OUT" | sed 's/^/        /'
exit 1
