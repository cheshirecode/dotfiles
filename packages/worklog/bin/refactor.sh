#!/usr/bin/env bash
# Rename an active task and update references in one Worklog commit.
#
# Usage:
#   worklog refactor <new-slug> --rename=<old-slug> [--apply]
#
# Dry-run by default. Apply requires a clean tracked tree at origin/main.

set -euo pipefail

NEW_SLUG=""
OLD_SLUG=""
APPLY=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --rename=*) OLD_SLUG="${1#--rename=}" ;;
    --rename)   OLD_SLUG="${2:-}"; [[ $# -lt 2 ]] || shift ;;
    --apply)    APPLY=1 ;;
    -h|--help)  sed -n '/^# Usage:/,/^$/p' "$0" | sed 's/^# \?//'; exit 0 ;;
    --*)        echo "refactor: unknown flag: $1" >&2; exit 2 ;;
    *)          NEW_SLUG="$1" ;;
  esac
  shift
done

if [[ -z "$NEW_SLUG" || -z "$OLD_SLUG" ]]; then
  echo "refactor: usage: bin/refactor.sh <new-slug> --rename=<old-slug> [--apply]" >&2
  exit 2
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
REPO_ROOT="$(resolve_worklog_repo)" || exit 1
cd "$REPO_ROOT"
dotfiles_require_python "worklog refactor" || exit 1

if [[ "$APPLY" -eq 1 ]]; then
  verify_provenance || exit 1
fi
exec python3 "$SCRIPT_DIR/_refactor.py" "$(resolve_ldap)" "$OLD_SLUG" "$NEW_SLUG" "$APPLY"
