#!/usr/bin/env bash
# compact-kernels.sh must print nothing on stdout.
#
# Claude Code uses a PreCompact hook's stdout as instructions for the
# compaction summary. The two "compact-kernels: wrote ..." log lines went
# into every compaction prompt. Log lines belong on stderr.
set -euo pipefail

WORKLOG_BIN="$(cd "$(dirname "$0")/../../bin" && pwd)"
SCRATCH="$(mktemp -d -t compact-kernels-quiet-XXXXXX)"
trap 'rm -rf "$SCRATCH"' EXIT
export TMPDIR="$SCRATCH/tmp" WORKLOG_REPO="$SCRATCH/repo" WORKLOG_LDAP="testuser"
mkdir -p "$TMPDIR" "$WORKLOG_REPO/people/testuser/active"
git init -q "$WORKLOG_REPO"

out="$("$WORKLOG_BIN/compact-kernels.sh" 2>/dev/null)"
if [[ -n "$out" ]]; then
  echo "FAIL: compact-kernels.sh printed on stdout (PreCompact sends stdout to the compaction summary): $out"
  exit 1
fi
[[ -s "$WORKLOG_REPO/.cache/compact-kernels.md" ]] || { echo "FAIL: no kernel file written"; exit 1; }
echo "ok: compact-kernels.sh stdout is empty"
