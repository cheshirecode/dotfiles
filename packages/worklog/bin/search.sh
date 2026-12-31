#!/usr/bin/env bash
# search.sh — rg-first search across worklog task files with slug-grouped
# output and frontmatter filters.
#
# Companion to bin/slug.sh (slug fuzzy) and bin/related-search.sh (keyword grep
# only). This tool combines body-level ripgrep with frontmatter-level filtering
# via .cache/index.jsonl.
#
# Usage:
#   bin/search.sh <pattern>                    # rg pattern across all task bodies
#   bin/search.sh <pattern> --active           # active/ only (default: active+archive)
#   bin/search.sh <pattern> --archive          # archive/ only
#   bin/search.sh <pattern> --kind=KIND        # filter by frontmatter kind
#   bin/search.sh <pattern> --status=STATUS    # filter by frontmatter status
#   bin/search.sh <pattern> --project=PROJ     # filter by frontmatter project
#   bin/search.sh <pattern> --linear=ID        # filter tasks referencing Linear ID
#   bin/search.sh <pattern> --pr=N             # filter tasks with PR N in pr: or body
#   bin/search.sh <pattern> --repo=REPO        # filter by frontmatter repos: entry
#   bin/search.sh <pattern> --ldap=LDAP        # filter by owner
#   bin/search.sh <pattern> --semantic         # cosine over the embedding index;
                                             #   finds paraphrases rg cannot
#   bin/search.sh <pattern> --semantic --top=N # how many semantic hits (default 10)
#   bin/search.sh --list [filters...]          # no pattern; list slugs matching filters
#   bin/search.sh --json [args...]             # one JSON record per hit (slug + line)
#   bin/search.sh --refresh                    # rebuild .cache/index.jsonl first
#
# Flags compose. Empty pattern requires --list.
#
# rg is invoked with --no-heading --color=never --line-number; the wrapper
# regroups output by slug and prepends a one-line frontmatter banner.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

INDEX=".cache/index.jsonl"
SCOPE="both"   # both | active | archive
JSON=0
LIST_ONLY=0
REFRESH=0
SEMANTIC=0
TOP_K=10
PATTERN=""
declare -a JQ_FILTERS=()
declare -a JQ_ARGS=()
declare -a RG_EXTRA=()

usage() {
  sed -n '2,29p' "$0" | sed 's/^# \{0,1\}//'
}

case "${1:-}" in
  -h|--help)
    usage
    exit 0
    ;;
esac

# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
REPO_ROOT="$(resolve_worklog_repo)" || exit 1
cd "$REPO_ROOT"

# shellcheck source=_query.sh
. "$SCRIPT_DIR/_query.sh"

while [ "$#" -gt 0 ]; do
  case "$1" in
    -h|--help) usage; exit 0 ;;
    --refresh) REFRESH=1 ;;
    --semantic) SEMANTIC=1 ;;
    --top=*) TOP_K="${1#--top=}" ;;
    --active) SCOPE="active" ;;
    --archive) SCOPE="archive" ;;
    --json) JSON=1 ;;
    --list) LIST_ONLY=1 ;;
    --kind=*)
      JQ_ARGS+=(--arg kind_v "${1#--kind=}")
      JQ_FILTERS+=('select(.kind == $kind_v)')
      ;;
    --status=*)
      JQ_ARGS+=(--arg status_v "${1#--status=}")
      JQ_FILTERS+=('select(.status == $status_v)')
      ;;
    --project=*)
      JQ_ARGS+=(--arg project_v "${1#--project=}")
      JQ_FILTERS+=('select(.project == $project_v)')
      ;;
    --ldap=*)
      JQ_ARGS+=(--arg ldap_v "${1#--ldap=}")
      JQ_FILTERS+=('select(.ldap == $ldap_v)')
      ;;
    --linear=*)
      JQ_ARGS+=(--arg linear_v "${1#--linear=}")
      JQ_FILTERS+=('select(.linear == $linear_v or ((.body_refs.linear // []) | index($linear_v)))')
      ;;
    --pr=*)
      JQ_ARGS+=(--arg pr_v "${1#--pr=}")
      JQ_FILTERS+=('select(((.pr // []) | map(tostring) | index($pr_v)) or ((.body_refs.prs // []) | map(tostring) | index($pr_v)))')
      ;;
    --repo=*)
      JQ_ARGS+=(--arg repo_v "${1#--repo=}")
      JQ_FILTERS+=('select((.repos // []) | index($repo_v))')
      ;;
    --) shift; while [ "$#" -gt 0 ]; do RG_EXTRA+=("$1"); shift; done; break ;;
    -*) RG_EXTRA+=("$1") ;;
    *)
      if [ -z "$PATTERN" ]; then PATTERN="$1"; else RG_EXTRA+=("$1"); fi
      ;;
  esac
  shift
done

if [ "$REFRESH" = "1" ]; then
  "$SCRIPT_DIR/index.sh" >/dev/null
else
  ensure_index
fi

# Scope filter on top of user filters.
case "$SCOPE" in
  active)  JQ_FILTERS+=("select(.state == \"active\")") ;;
  archive) JQ_FILTERS+=("select(.state == \"archive\")") ;;
esac

# Build the jq pipeline.
JQ_PIPE="."
if [ "${#JQ_FILTERS[@]}" -gt 0 ]; then
  for f in "${JQ_FILTERS[@]}"; do
    JQ_PIPE="$JQ_PIPE | $f"
  done
fi

# --list short-circuits before materializing CANDIDATE_FILES (single jq pass).
if [ "$LIST_ONLY" = "1" ]; then
  if [ -n "$PATTERN" ]; then
    echo "search.sh: --list does not take a pattern (use rg over the listed files instead)" >&2
    exit 2
  fi
  if [ "$JSON" = "1" ]; then
    LIST_OUT=$(jq -c "${JQ_ARGS[@]}" "$JQ_PIPE | {slug, ldap, state, kind, status, project, linear, pr, last_updated}" < "$INDEX")
  else
    LIST_OUT=$(jq -r "${JQ_ARGS[@]}" "$JQ_PIPE | \"\(.state)  \(.status)  \(.slug)\"" < "$INDEX" | sort)
  fi
  if [ -z "$LIST_OUT" ]; then
    echo "(no tasks match filters)" >&2
    exit 1
  fi
  printf '%s\n' "$LIST_OUT"
  exit 0
fi

# Materialize candidate files.
CANDIDATE_FILES=$(jq -r "${JQ_ARGS[@]}" "$JQ_PIPE | .file" < "$INDEX")

if [ -z "$CANDIDATE_FILES" ]; then
  echo "(no tasks match filters)" >&2
  exit 1
fi

# --semantic: cosine over .cache/index.embeddings.jsonl filtered to candidate files.
if [ "$SEMANTIC" = "1" ]; then
  [ -z "$PATTERN" ] && { echo "search.sh: --semantic requires a query pattern" >&2; exit 2; }
  [ -f ".cache/index.embeddings.jsonl" ] || { echo "search.sh: .cache/index.embeddings.jsonl missing — run bin/embed.sh first" >&2; exit 1; }
  CANDIDATES_TMP=$(mktemp)
  trap 'rm -f "$CANDIDATES_TMP"' EXIT
  printf '%s\n' "$CANDIDATE_FILES" > "$CANDIDATES_TMP"
  CHECK_FRESHNESS=1 JSON="$JSON" TOP_K="$TOP_K" CANDIDATES_FILE="$CANDIDATES_TMP" QUERY="$PATTERN" \
    python3 "$SCRIPT_DIR/_semantic_search.py"
  exit $?
fi

if [ -z "$PATTERN" ]; then
  echo "search.sh: pattern required (or use --list)" >&2
  usage >&2
  exit 2
fi

# Stage candidate files via xargs (rg lacks a --files-from flag; pipe paths in).
declare -a SEARCH_CMD=()
if command -v rg >/dev/null; then
  if [[ ${#RG_EXTRA[@]} -gt 0 ]]; then
    SEARCH_CMD=(rg "${RG_EXTRA[@]}" --no-heading --color=never --line-number --with-filename)
  else
    SEARCH_CMD=(rg --no-heading --color=never --line-number --with-filename)
  fi
else
  if [[ ${#RG_EXTRA[@]} -gt 0 ]]; then
    echo "search.sh: extra rg arguments require ripgrep; install rg or remove arguments after --" >&2
    exit 2
  fi
  # ripgrep's default regex syntax includes common ERE operators such as `|`.
  SEARCH_CMD=(grep -EnH)
fi
RG_ERR=$(mktemp) || true
RG_RC=0
RG_OUT=$(printf '%s\n' "$CANDIDATE_FILES" | \
  xargs "${SEARCH_CMD[@]}" -e "$PATTERN" 2>"$RG_ERR") || RG_RC=$?
if [[ -s "$RG_ERR" ]]; then
  cat "$RG_ERR" >&2
  if (( RG_RC != 0 )) && [[ -z "$RG_OUT" ]]; then
    rm -f "$RG_ERR"
    exit 2
  fi
fi
rm -f "$RG_ERR"
if (( RG_RC == 2 || RG_RC == 124 || RG_RC == 126 || RG_RC == 127 )); then
  exit 2
fi

if [ -z "$RG_OUT" ]; then
  echo "(no hits for /$PATTERN/)" >&2
  exit 1
fi

if [ "$JSON" = "1" ]; then
  # One JSON record per line: {slug, file, line_no, text}
  printf '%s\n' "$RG_OUT" | jq -Rc '
    split(":") as $p |
    select(($p | length) >= 3) |
    ($p[0] | sub(".*/"; "") | sub("\\.md$"; "")) as $slug |
    {slug: $slug, file: $p[0], line_no: ($p[1] | tonumber), text: ($p[2:] | join(":"))}
  '
  exit 0
fi

# Default: slug-grouped human output.
printf '%s\n' "$RG_OUT" | awk -F: '
  BEGIN { current = "" }
  {
    file = $1
    line = $2
    rest = substr($0, length($1) + length($2) + 3)
    if (file != current) {
      current = file
      slug = file
      sub(/.*\//, "", slug); sub(/\.md$/, "", slug)
      printf "\n=== %s ===\n", slug
    }
    printf "  %s:%s\n", line, rest
  }
'
