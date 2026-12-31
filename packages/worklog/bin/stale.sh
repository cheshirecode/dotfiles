#!/usr/bin/env bash
# stale.sh — list active tasks whose last_updated is older than N days.
#
# Usage:
#   bin/stale.sh [--days=14] [--ldap=cheshirecode] [--status=<status>]
#
# Output: last_updated <TAB> age_days <TAB> slug <TAB> status <TAB> ldap <TAB> file
# Sorted oldest-first.

set -euo pipefail

DAYS=14
LDAP=""
STATUS=""
for arg in "$@"; do
  case "$arg" in
    --days=*) DAYS="${arg#--days=}" ;;
    --ldap=*) LDAP="${arg#--ldap=}" ;;
    --status=*) STATUS="${arg#--status=}" ;;
    -h|--help)
      sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "stale.sh: unknown arg: $arg" >&2; exit 2 ;;
  esac
done

[[ "$DAYS" =~ ^[0-9]+$ ]] || { echo "stale.sh: bad --days: $DAYS" >&2; exit 2; }

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
REPO_ROOT="$(resolve_worklog_repo)" || exit 1
cd "$REPO_ROOT"
# shellcheck source=_query.sh
. "$SCRIPT_DIR/_query.sh"

ensure_index

TODAY=$(date +%Y-%m-%d)

python3 - "$INDEX" "$TODAY" "$DAYS" "$LDAP" "$STATUS" <<'PY'
import datetime, json, sys

index_path, today_s, days_s, ldap, status = sys.argv[1:6]
today = datetime.date.fromisoformat(today_s)
min_days = int(days_s)
rows = []
with open(index_path, encoding="utf-8") as fh:
  for line in fh:
    line = line.strip()
    if not line:
      continue
    r = json.loads(line)
    if r.get("state") != "active":
      continue
    if ldap and r.get("ldap") != ldap:
      continue
    if status and r.get("status") != status:
      continue
    lu = r.get("last_updated") or ""
    try:
      updated = datetime.date.fromisoformat(lu)
    except ValueError:
      continue
    age = (today - updated).days
    if age >= min_days:
      rows.append((lu, str(age), r.get("slug", ""), r.get("status", ""), r.get("ldap", ""), r.get("file", "")))
rows.sort()
for row in rows:
  print("\t".join(row))
PY
