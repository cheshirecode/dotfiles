#!/usr/bin/env bash
# Compare a task's authoritative Worklog-PR linkage with live GitHub state.
# Read-only: emits JSON and never edits the worklog.

set -euo pipefail

for arg in "$@"; do
  case "$arg" in
    -h|--help)
      echo "usage: reconcile-pr.sh <slug>"
      sed -n '2,3p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
dotfiles_require_python "worklog reconcile-pr" || exit 1
REPO_ROOT="$(resolve_worklog_repo)" || exit 1

exec python3 "$SCRIPT_DIR/_reconcile_pr.py" "$REPO_ROOT" "$@"
