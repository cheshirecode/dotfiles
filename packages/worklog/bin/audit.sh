#!/usr/bin/env bash
# audit.sh — composite health report across the worklog corpus.
#
# Composes existing helpers into one summary so periodic review doesn't
# require running 4 commands and squinting at output. Each section is
# narrow and read-only; this script never mutates anything.
#
# Sections:
#   1. Stale (active, last_updated >= 14d ago)        — bin/stale.sh
#   2. Blocked too long (>=7d in blocked status)      — local jq
#   3. In-review too long (>=14d in in-review)        — local jq
#   4. Cross-task lint drift (declared-relation rot)  — "$SCRIPT_DIR/lint.sh" --cross-task
#   5. Boundary profile drift (foreign-domain terms)  — boundary-lint.sh
#   6. Command surface drift (README/AGENTS/skill)    — codex-surface-check.sh
#
# Usage:
#   bin/audit.sh                      # full report
#   bin/audit.sh --ldap=cheshirecode        # scope to one person
#   bin/audit.sh --section=<name>     # one of: stale, blocked, in-review, drift, boundary, surface
#
# Exit code is always 0 — this is a report, not a gate. Use lint.sh for CI.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

LDAP=""
SECTION=""
for arg in "$@"; do
  case "$arg" in
    --ldap=*)    LDAP="${arg#--ldap=}" ;;
    --section=*) SECTION="${arg#--section=}" ;;
    -h|--help)   sed -n '/^# Usage:/,/^$/p' "$0" | sed 's/^# \?//'; exit 0 ;;
    *) echo "audit: unknown arg: $arg" >&2; exit 2 ;;
  esac
done

# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
REPO_ROOT="$(resolve_worklog_repo)" || exit 1
cd "$REPO_ROOT"
. "$SCRIPT_DIR/_query.sh"

ensure_index
TODAY=$(date +%Y-%m-%d)

run_section() {
  [[ -z "$SECTION" || "$SECTION" == "$1" ]]
}

# How many active tasks the index actually holds. Every "(none)" below is a
# statement about this number: none out of 200 is a healthy corpus, none out
# of 0 is an index that was never built or was built somewhere else, and the
# two printed the same word. Never empty -- "unknown" when it cannot be
# computed, so a broken count is visible rather than blank.
active_total() {
  local n
  n="$(jq -r 'select(.state == "active") | .slug' "$INDEX" 2>/dev/null | wc -l | tr -d ' ' || true)"
  [[ "$n" =~ ^[0-9]+$ ]] && printf '%s' "$n" || printf 'unknown'
}

age_filter() {
  local min_days="$1"
  local status="$2"
  python3 - "$INDEX" "$TODAY" "$min_days" "$status" "$LDAP" <<'PY'
import datetime, json, sys

index_path, today_s, min_days_s, status, ldap = sys.argv[1:6]
today = datetime.date.fromisoformat(today_s)
min_days = int(min_days_s)
rows = []
with open(index_path, encoding="utf-8") as fh:
  for line in fh:
    line = line.strip()
    if not line:
      continue
    r = json.loads(line)
    if r.get("state") != "active" or r.get("status") != status:
      continue
    if ldap and r.get("ldap") != ldap:
      continue
    lu = r.get("last_updated") or ""
    try:
      updated = datetime.date.fromisoformat(lu)
    except ValueError:
      continue
    age = (today - updated).days
    if age >= min_days:
      rows.append((age, r.get("slug", ""), r.get("ldap", ""), r.get("file", "")))
rows.sort(key=lambda t: (-t[0], t[1]))
for age, slug, owner, fpath in rows:
  print(f"{age}\t{slug}\t{owner}\t{fpath}")
PY
}

if run_section stale; then
  echo "=== Stale active tasks (last_updated ≥14d) ==="
  if [[ -n "$LDAP" ]]; then
    "$SCRIPT_DIR/stale.sh" --days=14 --ldap="$LDAP" || true
  else
    "$SCRIPT_DIR/stale.sh" --days=14 || true
  fi
  echo ""
fi

if run_section blocked; then
  echo "=== Blocked ≥7d (FSM: should be unblocking or escalating) ==="
  out="$(age_filter 7 blocked)"
  if [[ -z "$out" ]]; then
    echo "  (none of $(active_total) active tasks)"
  else
    printf '  age_days\tslug\tldap\tfile\n'
    echo "$out" | sed 's/^/  /'
  fi
  echo ""
fi

if run_section in-review; then
  echo "=== In-review ≥14d (likely stale review — PR landed/abandoned?) ==="
  out="$(age_filter 14 in-review)"
  if [[ -z "$out" ]]; then
    echo "  (none of $(active_total) active tasks)"
  else
    printf '  age_days\tslug\tldap\tfile\n'
    echo "$out" | sed 's/^/  /'
  fi
  echo ""
fi

if run_section drift; then
  echo "=== Cross-task drift (lint --cross-task warnings) ==="
  lint_json="$("$SCRIPT_DIR/lint.sh" --cross-task --format=json 2>/dev/null || true)"
  printf '%s' "$lint_json" | python3 -c '
import json, sys
try:
  data = json.load(sys.stdin)
except Exception:
  sys.exit(1)
# "Clean" has to carry the size of what was read. A report over zero task
# files has no issues either, and printed the same "(clean)" as a healthy
# corpus -- so running audit.sh against the wrong repo returned a clean bill
# of health for a corpus it never opened.
scanned = data.get("total_files")
if scanned is None:
  sys.exit(1)
if scanned == 0:
  print("  (no task files scanned — is WORKLOG_REPO pointing at the right clone?)")
  sys.exit(0)
issues = data.get("issues", [])
if not issues:
  print(f"  (clean — {scanned} file(s) scanned)")
  sys.exit(0)
total_errors = data.get("total_errors", 0)
total_warnings = data.get("total_warnings", 0)
print(f"  {total_errors} error(s), {total_warnings} warning(s)")
for item in issues:
  path = item.get("file", "(unknown)")
  for err in item.get("errors", []):
    print(f"  ERROR   {path}: {err}")
  for warn in item.get("warnings", []):
    print(f"  warn    {path}: {warn}")
' || echo "  (lint unavailable)"
  echo ""
fi

if run_section boundary; then
  echo "=== Boundary profile drift (foreign-domain terms) ==="
  if [[ -f "$REPO_ROOT/.worklog-boundary.json" ]]; then
    "$SCRIPT_DIR/boundary-lint.sh" 2>&1 | sed 's/^/  /' || true
  else
    echo "  (no .worklog-boundary.json profile)"
  fi
  echo ""
fi

if run_section surface; then
  echo "=== Command surface drift (README / AGENTS / skill) ==="
  skill_path="${CODEX_SKILL_PATH:-}"
  if [[ -z "$skill_path" ]]; then
    for cand in \
      "$SCRIPT_DIR/../SKILL.md" \
      "$HOME/.agents/skills/worklog/SKILL.md" \
      "$HOME/.claude/skills/worklog/SKILL.md"; do
      if [[ -f "$cand" ]]; then
        skill_path="$cand"
        break
      fi
    done
  fi
  CODEX_SKILL_PATH="${skill_path:-$SCRIPT_DIR/../SKILL.md}" \
    "$SCRIPT_DIR/codex-surface-check.sh" 2>&1 | sed 's/^/  /' || true
  echo ""
fi
