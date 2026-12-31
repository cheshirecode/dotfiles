#!/usr/bin/env bash
# One-shot preamble for /worklog modes. Replaces the prose preamble that used
# to consume 6-7 tool turns per mode (LDAP resolve / projects-dir resolve /
# pull / namespace check / kernel roster, all sequenced).
#
# Modes:
#   --light     Resolve namespace and read the roster. Skip pull and kernel rebuild.
#   --minimal   Same as light, but refresh stale, missing, or mismatched kernels.
#               Use for status / context / project read-only routes.
#   --full      Minimal + rate-limited git pull (5-min stamp at
#               .cache/preamble-pull-stamp). Use when the mode requires sync.
#   (default)   Same as --full.
#
# Output is line-shaped KEY=VAL for the caller (Claude) to parse, followed
# by a `### roster` block. Errors go to stderr; the script exits non-zero
# only on fatal misconfiguration.
#
# Idempotency: the pull is rate-limited by a 5-min stamp file. LDAP is
# cached 24h by bin/_lib.sh::resolve_ldap. Namespace creation is a one-shot
# `mkdir -p` + .gitkeep — costs nothing if already present.

set -euo pipefail

mode="${1:---full}"
case "$mode" in
  -h|--help)
    sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  --minimal|--light|--full) ;;
  *) echo "usage: $0 [--minimal|--light|--full]" >&2; exit 2 ;;
esac

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
if [[ "$mode" != --light ]]; then
  dotfiles_require_python "worklog preamble" || exit 1
fi
REPO_ROOT="$(resolve_worklog_repo)" || exit 1
cd "$REPO_ROOT"

LDAP="$(resolve_ldap)"
PROJECTS_DIR="$(dirname "$REPO_ROOT")"

printf 'LDAP=%s\n' "$LDAP"
printf 'PROJECTS_DIR=%s\n' "$PROJECTS_DIR"
# Instance = (machine, login, vault); bootstrap.sh records it in .git/config.
printf 'INSTANCE=%s\n' "$(git config --local --get worklog.instance 2>/dev/null || echo 'unset (run bootstrap.sh apply)')"
case "$(git config --get user.email 2>/dev/null || true)" in
  *.invalid) printf '!! identity: placeholder %s — set user.email before adding a remote\n' "$(git config --get user.email)" ;;
esac

# Namespace check — create silently if missing (matches preamble step 4).
ns="people/$LDAP"
if [[ ! -d "$ns" ]]; then
  mkdir -p "$ns/active" "$ns/archive"
  : > "$ns/archive/.gitkeep"
  printf 'NAMESPACE=created\n'
else
  printf 'NAMESPACE=exists\n'
fi

active_total="$(find people -path '*/active/*.md' -type f 2>/dev/null | wc -l | tr -d '[:space:]')"
active_namespace="$(find "people/$LDAP/active" -maxdepth 1 -name '*.md' -type f 2>/dev/null | wc -l | tr -d '[:space:]')"
dirty_count="$(git status --porcelain -- people docs bin 2>/dev/null | wc -l | tr -d '[:space:]')"
ahead_count="0"
if git rev-parse --abbrev-ref --symbolic-full-name '@{u}' >/dev/null 2>&1; then
  ahead_count="$(git rev-list --count '@{u}..HEAD' 2>/dev/null || echo 0)"
  ahead_count="$(printf '%s' "$ahead_count" | tr -d '[:space:]')"
fi
printf 'ACTIVE_TOTAL=%s\n' "${active_total:-0}"
printf 'ACTIVE_NAMESPACE=%s\n' "${active_namespace:-0}"
printf 'GIT_DIRTY=%s\n' "${dirty_count:-0}"
printf 'GIT_AHEAD=%s\n' "${ahead_count:-0}"

# Pull rate limit (5 min). Always for --full; never for --minimal.
PULL_STAMP=".cache/preamble-pull-stamp"
if [[ "$mode" == "--full" ]]; then
  pull_age=99999
  [[ -f "$PULL_STAMP" ]] && pull_age=$(( $(date +%s) - $(stat -c %Y "$PULL_STAMP" 2>/dev/null || stat -f %m "$PULL_STAMP") ))
  if (( pull_age > 300 )); then
    git config pull.rebase false >/dev/null
    git config pull.ff true >/dev/null
    # Pre-pull dirty check — autosave silently if needed.
    if ! detect_dirty_worklog >/dev/null 2>&1; then
      bash "$SCRIPT_DIR/autosave.sh" >/dev/null 2>&1 || true
    fi
    # No --autostash: a dirty file upstream also changed makes the pull
    # refuse (PULL=failed) instead of stashing it and popping a conflict.
    if ! git rev-parse -q --verify '@{upstream}' >/dev/null 2>&1; then
      printf 'PULL=skip (no upstream)\n'
    elif pull_before_edit preamble >/dev/null; then
      mkdir -p .cache
      touch "$PULL_STAMP"
      printf 'PULL=fresh\n'
    else
      printf 'PULL=failed (continuing with local)\n'
    fi
  else
    printf 'PULL=skip (age=%ss<300s)\n' "$pull_age"
  fi
elif [[ "$mode" == "--light" ]]; then
  printf 'PULL=skip (light)\n'
else
  printf 'PULL=skip (minimal)\n'
fi

# Re-compute counts after pull so roster-health comparison uses current state.
active_total="$(find people -path '*/active/*.md' -type f 2>/dev/null | wc -l | tr -d '[:space:]')"
active_namespace="$(find "people/$LDAP/active" -maxdepth 1 -name '*.md' -type f 2>/dev/null | wc -l | tr -d '[:space:]')"

# Roster (fresh kernels JSON or a read-only raw Markdown fallback). The health
# line is intentionally separate so fresh agents can tell degraded cache state
# from "no work".
printf '\n### roster\n'
# probe_kernels sets kernel_state (missing|stale|invalid|mismatch|fresh) and the
# kernel_* numbers. No hook writes the cache any more (2026-12-13; it cost
# ~0.55 s on every compaction and session end), so a missing, stale or drifted
# cache is rebuilt in minimal and full mode. An invalid cache stays as it is.
probe_kernels() {
  kernel_state="missing"
  [[ -f .cache/compact-kernels.json ]] || return 0
  kernel_mtime="$(stat -c %Y .cache/compact-kernels.json 2>/dev/null || stat -f %m .cache/compact-kernels.json 2>/dev/null || echo 0)"
  kernel_age=$(( $(date +%s) - kernel_mtime ))
  kernel_probe="$(python3 - .cache/compact-kernels.json "people/$LDAP/active" "$SCRIPT_DIR" <<'PY' 2>/dev/null || echo invalid
import json
import pathlib
import sys
sys.path.insert(0, sys.argv[3])
from _task_context import parse_task_file, cache_freshness

with open(sys.argv[1]) as fh:
    value = json.load(fh)
freshness = cache_freshness(value)
if freshness != "fresh":
    print(freshness)
    sys.exit(0)
cached = {str(record.get("slug", "")) for record in value if isinstance(record, dict)}

# Same slug derivation as compact-kernels.sh, so a task whose frontmatter slug
# differs from its filename does not read as permanent drift.
live = set()
for path in sorted(pathlib.Path(sys.argv[2]).glob("*.md")):
    fields, _ = parse_task_file(path.read_text(errors="replace"))
    slug = fields.get("slug") or ""
    live.add(str(slug or path.stem))

print("%d\t%d\t%d" % (len(value), len(live - cached), len(cached - live)))
PY
)"
  if [[ "$kernel_age" -gt 3600 || "$kernel_probe" == "stale" ]]; then
    kernel_state="stale"
  elif [[ "$kernel_probe" == "invalid" ]]; then
    kernel_state="invalid"
  else
    kernel_count="${kernel_probe%%$'\t'*}"
    kernel_drift="${kernel_probe#*$'\t'}"
    kernel_missing="${kernel_drift%%$'\t'*}"
    kernel_extra="${kernel_drift##*$'\t'}"
    if [[ "$kernel_count" != "${active_namespace:-0}" ]] || (( kernel_missing + kernel_extra > 0 )); then
      kernel_state="mismatch"
    else
      kernel_state="fresh"
    fi
  fi
}
probe_kernels
if [[ "$mode" != "--light" ]]; then
  case "$kernel_state" in
    missing|stale|mismatch)
      kernel_was="$kernel_state"
      if bash "$SCRIPT_DIR/compact-kernels.sh" >/dev/null 2>&1; then
        printf '# roster-health: rebuilt kernels (was %s)\n' "$kernel_was"
        probe_kernels
      fi
      ;;
  esac
fi
roster_mode="raw"
case "$kernel_state" in
  missing)
    printf '!! roster-health: missing active_namespace=%s active_total=%s\n' "${active_namespace:-0}" "${active_total:-0}" ;;
  stale)
    printf '!! roster-health: stale age=%ss active_namespace=%s active_total=%s\n' "$kernel_age" "${active_namespace:-0}" "${active_total:-0}" ;;
  invalid)
    printf '!! roster-health: invalid kernels active_namespace=%s active_total=%s\n' "${active_namespace:-0}" "${active_total:-0}" ;;
  mismatch)
    printf '!! roster-health: mismatch kernels=%s active_namespace=%s active_total=%s missing=%s extra=%s\n' \
      "$kernel_count" "${active_namespace:-0}" "${active_total:-0}" "$kernel_missing" "$kernel_extra" ;;
  fresh)
    roster_mode="kernels"
    printf '# roster-health: fresh kernels=%s active_namespace=%s active_total=%s\n' "$kernel_count" "${active_namespace:-0}" "${active_total:-0}" ;;
esac
if [[ "$roster_mode" == "raw" ]]; then
  bash "$SCRIPT_DIR/kernels-roster.sh" --raw
else
  bash "$SCRIPT_DIR/kernels-roster.sh"
fi
