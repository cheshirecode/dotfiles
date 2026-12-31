#!/usr/bin/env bash
# Shared helpers for derived-query scripts (children.sh, pr.sh, stale.sh).
# Ensures .cache/index.jsonl exists and is not older than MAX_AGE_SECONDS.

set -euo pipefail

INDEX=".cache/index.jsonl"
MAX_AGE_SECONDS=${WORKLOG_INDEX_MAX_AGE:-300}

_need_rebuild() {
  [ ! -f "$INDEX" ] && return 0
  local mtime now
  # Try GNU stat first, BSD as fallback. -f succeeds on Linux but shows
  # filesystem info (non-numeric), which then chokes arithmetic under
  # set -u. See bin/_lib.sh::resolve_ldap for the same idiom.
  mtime=$(stat -c %Y "$INDEX" 2>/dev/null || stat -f %m "$INDEX" 2>/dev/null || echo 0)
  [[ "$mtime" =~ ^[0-9]+$ ]] || mtime=0
  if [ "${BASH_VERSINFO[0]:-0}" -ge 4 ]; then
    printf -v now '%(%s)T' -1
  else
    now=$(date +%s)
  fi
  [ $((now - mtime)) -gt "$MAX_AGE_SECONDS" ] && return 0

  # Fast bash check for modified/new task files (sub-second via -nt).
  local had_nullglob=0
  shopt -q nullglob && had_nullglob=1
  shopt -s nullglob
  local f
  for f in people/*/active/*.md people/*/archive/*.md; do
    if [ "$f" -nt "$INDEX" ]; then
      [ "$had_nullglob" = "0" ] && shopt -u nullglob
      return 0
    fi
  done
  [ "$had_nullglob" = "0" ] && shopt -u nullglob

  # Verify index is valid JSONL and every indexed file still exists.
  local indexed_files
  indexed_files=$(jq -r '.file' < "$INDEX" 2>/dev/null) || return 0
  while IFS= read -r f; do
    [ -n "$f" ] && [ ! -e "$f" ] && return 0
  done <<< "$indexed_files"
  return 1
}

ensure_index() {
  if _need_rebuild; then
    "$SCRIPT_DIR/index.sh" >/dev/null
  fi
}
