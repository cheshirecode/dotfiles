#!/usr/bin/env bash
# Update a task's frontmatter (last_updated, optional status/next_action) and push.
# Emits Worklog-* trailers per AGENTS.md "Commit message convention".
#
# Usage:
#   bin/checkpoint.sh <slug>
#   bin/checkpoint.sh <slug> --status=in-review
#   bin/checkpoint.sh <slug> --status=blocked --next="Waiting on ENG-1514"
#   bin/checkpoint.sh <slug> --pr=11262
#   bin/checkpoint.sh <new-slug> --rename=<old-slug>
#   bin/checkpoint.sh <slug> --include=README.md --include=bin/foo.sh
#   bin/checkpoint.sh <slug> --next="..." --evidence="command: make test — 12 passed"
#
# Concurrency (2026-12-12): this used to edit the file and then run
# `git pull --no-rebase --autostash`, so its own uncommitted edit was stashed,
# another session's push to the same file was pulled, and the pop conflicted —
# leaving a stash behind, then conflict markers in the working file, then a
# crash in okf.py on them. Now it pulls first with the task file at HEAD and no
# autostash, applies its edit to the pulled text, and on a rejected push takes
# upstream's file again and re-applies the same edit (bounded, then loud).

set -euo pipefail

SLUG=""
STATUS=""
NEXT=""
PR=""
RENAME_FROM=""
INCLUDES=()
EVIDENCE=()
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --status=*)  STATUS="${1#--status=}" ;;
    --next=*)    NEXT="${1#--next=}" ;;
    --pr=*)      PR="${1#--pr=}" ;;
    --rename=*)  RENAME_FROM="${1#--rename=}" ;;
    --include=*) INCLUDES+=("${1#--include=}") ;;
    --evidence=*) EVIDENCE+=("${1#--evidence=}") ;;
    --status)    STATUS="${2:?--status requires a value}"; shift ;;
    --next)      NEXT="${2:?--next requires a value}"; shift ;;
    --pr)        PR="${2:?--pr requires a value}"; shift ;;
    --rename)    RENAME_FROM="${2:?--rename requires a value}"; shift ;;
    --include)   INCLUDES+=("${2:?--include requires a value}"); shift ;;
    --evidence)  EVIDENCE+=("${2:?--evidence requires a value}"); shift ;;
    -h|--help)
      cat <<EOF
usage: checkpoint.sh <slug> [--status=X] [--next="..."] [--pr=N]
                            [--evidence="kind: text" ...]
                            [--rename=OLD_SLUG] [--include=PATH ...]
  --status    flip frontmatter status (emits Worklog-Status trailer)
  --next      rewrite next_action
  --pr        attach a PR number to this commit (emits Worklog-PR trailer)
  --evidence  add "- <today>: <text>" at the top of ## Evidence (repeatable).
              Prefer it to a hand edit: checkpoint can re-apply its own edit
              onto a concurrent session's push; a hand edit to the same lines
              makes it stop and ask instead.
  --rename    this commit renames OLD_SLUG to <slug> (emits Worklog-Previous-Slug trailer)
  --include   stage an additional file alongside the task file (repeatable).
              Use when work for this slug touches sibling files (README,
              AGENTS.md, bin/foo.sh, etc.).
EOF
      exit 0
      ;;
    *) SLUG="$1" ;;
  esac
  shift
done

if [[ -z "$SLUG" ]]; then
  echo "checkpoint: slug required" >&2
  exit 2
fi

# --status=archived is the wrong tool: it flips frontmatter but doesn't move
# the file, clear next_action, run the orphan-check, or emit the retro prompt.
# Hard-fail with the canonical archive command (user picks the reason).
if [[ "$STATUS" == "archived" ]]; then
  cat >&2 <<EOF
checkpoint: --status=archived is the wrong tool. Use:
  "$SCRIPT_DIR/archive.sh" $SLUG --reason=<shipped|superseded|abandoned|merged|obsolete|declined>
  "$SCRIPT_DIR/archive.sh" moves active/ → archive/, clears next_action, runs the
orphan-check, prepends the Archived line to ## Context, and emits the
retro prompt. checkpoint.sh would only flip frontmatter and leave a
zombie file in active/.
EOF
  exit 1
fi
case "$STATUS" in
  ""|draft|ready|in-progress|in-review|blocked|shipping) ;;
  *)
    echo "checkpoint: status '$STATUS' not in FSM: draft | ready | in-progress | in-review | blocked | shipping | archived" >&2
    echo "checkpoint: use archive.sh for archived; map legacy 'done' to shipping or archive intentionally." >&2
    exit 2
    ;;
esac

# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
dotfiles_require_python "worklog checkpoint" || exit 1
REPO_ROOT="$(resolve_worklog_repo)" || exit 1
cd "$REPO_ROOT"
LDAP="$(resolve_ldap)"
verify_provenance || exit 1
detect_session_collision "$SLUG" 2>&1 || true

FILE="people/$LDAP/active/$SLUG.md"
if [[ ! -f "$FILE" ]]; then
  echo "checkpoint: $FILE not found" >&2
  exit 1
fi

# Snapshot HEAD state so we can detect transitions / creates.
OLD_STATUS=""
IS_NEW_FILE=0
if ! git cat-file -e "HEAD:$FILE" 2>/dev/null; then
  IS_NEW_FILE=1
else
  OLD_STATUS="$(git show "HEAD:$FILE" 2>/dev/null | awk -F': *' '/^status:/ {print $2; exit}' || true)"
fi

# `blocked` carries an invariant: next_action must name what is being waited on.
# The linter enforces it as an ERROR, but only on a later run — so a checkpoint
# could put a task into a state whose contract the same toolchain then reports
# as broken. Observed 2026-08-31: a generated child stub flipped to blocked kept
# its "Awaiting claim — child of ..." default and became the corpus's only
# error. Refuse at the transition, where the person still knows the answer.
if [[ "$STATUS" == "blocked" ]]; then
  CANDIDATE="$NEXT"
  if [[ -z "$CANDIDATE" && -f "$FILE" ]]; then
    CANDIDATE="$(awk '/^next_action:/ {sub(/^next_action: */, ""); print; exit}' "$FILE" | tr -d '"')"
  fi
  if [[ "$CANDIDATE" != "Waiting on"* ]]; then
    {
      echo "checkpoint: --status=blocked needs a next_action starting with 'Waiting on'"
      echo "  current: ${CANDIDATE:-<none>}"
      echo "  fix:     $0 $SLUG --status=blocked --next=\"Waiting on <who or what>\""
      echo "  (FSM contract, AGENTS.md § Status lifecycle — the linter reports this as an ERROR)"
    } >&2
    exit 2
  fi
fi

TODAY="$(date +%Y-%m-%d)"
PUSH_ATTEMPTS="${WORKLOG_CHECKPOINT_PUSH_ATTEMPTS:-3}"

# Merge damage gate: conflict markers or a duplicate frontmatter key. Named by
# line, never committed. See _integrity.py for the incidents behind each.
integrity_gate() {
  local out l
  if ! out="$(python3 "$SCRIPT_DIR/_integrity.py" "$1" 2>&1)"; then
    # A snapshot is reported as the task file. Prefix strip, not ${out//p/"r"}:
    # bash 3.2 (macOS /bin/bash) keeps the quotes of a quoted replacement.
    while IFS= read -r l; do
      case "$l" in "$1:"*) l="$FILE:${l#"$1:"}" ;; esac
      printf '%s\n' "$l"
    done <<<"$out" >&2
    echo "checkpoint: refusing to commit $FILE — merge damage at the line(s) above; repair by hand, then re-run" >&2
    exit 1
  fi
}

# Snapshot the working copy before anything moves. A hand edit already in the
# file (W) is carried as its diff against HEAD (B) and 3-way merged onto
# whatever upstream holds; it is never stashed.
SAVED="$(mktemp)"
BASE="$(mktemp)"
FM_PRS_FILE="$(mktemp)"
trap 'rm -f "$SAVED" "$BASE" "$FM_PRS_FILE"' EXIT
cp "$FILE" "$SAVED"
integrity_gate "$SAVED"
HAND_EDITED=0
if [[ $IS_NEW_FILE -eq 0 ]]; then
  git show "HEAD:$FILE" > "$BASE"
  cmp -s "$SAVED" "$BASE" || HAND_EDITED=1
fi

# Bring the task file to upstream's version, then lay the hand edit back on.
# The task file sits at HEAD during the pull, so the pull never needs to stash
# it; anything else dirty that upstream also changed makes the pull refuse,
# loudly, rather than be stashed and popped.
sync_upstream() {
  if git rev-parse -q --verify MERGE_HEAD >/dev/null; then
    echo "checkpoint: a merge is already in progress; finish or abort it before checkpointing." >&2
    exit 1
  fi
  [[ $IS_NEW_FILE -eq 0 ]] && git checkout -q HEAD -- "$FILE"
  local before; before="$(git rev-parse HEAD)"
  if ! _pull_checked checkpoint "$before"; then
    if [[ "$(git rev-parse HEAD)" == "$before" ]] &&
        ! git rev-parse -q --verify MERGE_HEAD >/dev/null; then
      cp "$SAVED" "$FILE"
    else
      mkdir -p .cache
      local keep=".cache/checkpoint-$SLUG.mine.md"
      cp "$SAVED" "$keep"
      echo "checkpoint: original task saved at $keep" >&2
    fi
    exit 1
  fi
  [[ $IS_NEW_FILE -eq 1 || $HAND_EDITED -eq 0 ]] && return 0
  local up merged
  up="$(mktemp)"; merged="$(mktemp)"
  git show "HEAD:$FILE" > "$up"
  cp "$SAVED" "$merged"
  if ! git merge-file -q "$merged" "$BASE" "$up"; then
    # Upstream's text stays in the working file (HEAD moved; restoring the old
    # copy would silently revert the other session). Markers stay in the scratch
    # merge, never in the task file.
    mkdir -p .cache
    keep=".cache/checkpoint-$SLUG.mine.md"
    cp "$SAVED" "$keep"
    {
      echo "checkpoint: your uncommitted edits to $FILE overlap a change another session pushed; nothing committed."
      echo "  $FILE now holds upstream's version; your version is saved at $keep"
      echo "  overlapping lines (in the trial merge):"
      grep -n -E '^(<{7}|>{7})( |$)' "$merged" | sed 's/^/    line /'
      echo "  re-apply your edit by hand, or pass it as --next / --evidence so checkpoint can re-apply it"
    } >&2
    rm -f "$up" "$merged"
    exit 1
  fi
  cp "$merged" "$FILE"
  rm -f "$up" "$merged"
}

sync_upstream

apply_edit() {
python3 - "$FILE" "$TODAY" "$STATUS" "$NEXT" "$PR" "$FM_PRS_FILE" ${EVIDENCE[@]+"${EVIDENCE[@]}"} <<'PY'
import sys, re, pathlib
path, today, status, next_action, pr, fm_prs_path = sys.argv[1:7]
evidence = sys.argv[7:]
p = pathlib.Path(path)
text = p.read_text()
def yaml_double_quote(s):
    # Wrap a prose string for safe inline YAML — escape backslash and double-quote.
    # Used for free-text fields (next_action) that can contain `:` or other
    # YAML-special characters and would otherwise re-trigger the B2 / B5 parse
    # error class. Constrained fields (status, last_updated) don't need this.
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"') + '"'
def sub(field, value, quote=False):
    global text
    if quote:
        value = yaml_double_quote(value)
    # Match field line PLUS any indented continuation (multi-line YAML scalars).
    # Without this, replacing a multi-line `next_action:` only rewrites line 1
    # and leaves continuation orphans → YAML parse error. See lessons.md
    # 2026-05 §1 (matching fix in bin/archive.sh).
    pattern = re.compile(rf'^{field}:.*(?:\n[ \t]+.*)*$', re.MULTILINE)
    if pattern.search(text):
        text = pattern.sub(lambda _m: f'{field}: {value}', text, count=1)
    else:
        text = re.sub(r'^(---\n.*?)(\n---)', lambda m: f'{m.group(1)}\n{field}: {value}{m.group(2)}', text, count=1, flags=re.DOTALL)
sub('last_updated', today)
if status:
    sub('status', status)
if next_action:
    sub('next_action', next_action, quote=True)
if pr:
    m = re.search(r'^pr:\s*(.+)$', text, re.MULTILINE)
    if not m:
        sub('pr', f'[{pr}]')
    else:
        existing = re.findall(r'\d+', m.group(1))
        if pr not in existing:
            existing.append(pr)
            sub('pr', '[' + ', '.join(existing) + ']')
# Evidence: "- <today>: <text>" newest-first under ## Evidence. Idempotent, so
# re-applying onto upstream's text after a rejected push adds each line once.
for ev in reversed(evidence):
    line = f'- {today}: {ev}'
    if line in text.split('\n'):
        continue
    m = re.search(r'^## Evidence[ \t]*\n(?:[ \t]*\n)?', text, re.MULTILINE)
    if m:
        text = text[:m.end()] + line + '\n' + text[m.end():]
    else:
        text = text.rstrip('\n') + '\n\n## Evidence\n' + line + '\n'
p.write_text(text)
m_pr = re.search(r'^pr:\s*(.+)$', text, re.MULTILINE)
if m_pr:
    v = m_pr.group(1).strip()
    if v.startswith('['):
        nums = re.findall(r'\d+', v)
    else:
        nums = [v] if v else []
    fm_prs = ",".join(n for n in nums if n)
else:
    fm_prs = ""
pathlib.Path(fm_prs_path).write_text(fm_prs)
PY

python3 "$SCRIPT_DIR/okf.py" sync-task "$FILE" --repo "$REPO_ROOT" --date "$TODAY" >/dev/null

# Heartbeat tick: if the task has a `claim:` block held by the current
# session, refresh `claim.heartbeat_at` so the work commit advances the
# liveness signal (per worklog-project-mode.md § Mutex protocol). No-op
# otherwise. Errors are swallowed — heartbeat is best-effort.
if [[ -x "$SCRIPT_DIR/_claim.py" ]]; then
  if [[ -z "${SID_FOR_TICK:-}" ]]; then
    SID_FOR_TICK="$(resolve_session_id 2>/dev/null || true)"
  fi
  if [[ -n "$SID_FOR_TICK" ]]; then
    python3 "$SCRIPT_DIR/_claim.py" tick "$FILE" --session="$SID_FOR_TICK" 2>/dev/null || true
  fi
fi

# Auto-link bare body slugs to [[wikilinks]] for Obsidian graph/backlinks.
# Body-only; frontmatter is byte-for-byte preserved (bare slugs there are
# load-bearing per AGENTS.md "Slug as join key"). Idempotent. Bypass with
# WORKLOG_NO_AUTOLINK=1.
if [[ -z "${WORKLOG_NO_AUTOLINK:-}" ]] && [[ -x "$SCRIPT_DIR/auto-slug-link.py" ]]; then
  "$SCRIPT_DIR/auto-slug-link.py" --apply --file="$FILE" >/dev/null 2>&1 || true
fi
integrity_gate "$FILE"
}

integrity_gate "$FILE"
apply_edit

# Soft lint gate — single-file scope. Stderr-only, never blocks the checkpoint.
# Bypass with WORKLOG_NO_LINT=1 (e.g. in hooks / non-interactive contexts).
#
# Soft means "does not block". It does not mean "silent when it fails to run".
# This used to swallow the status with `|| true`, discard lint.sh's stderr,
# and exit 0 on unparseable JSON — so a lint that crashed, hit a missing
# dependency, or printed nothing looked exactly like a lint that found no
# issues. A lint that printed nothing is not a clean lint, and the checkpoint
# went on to record the task as verified either way.
#
# `total_files` is the scanned-count the real report always carries; its
# absence is the difference between "ran and found nothing" and "never ran".
if [[ -z "${WORKLOG_NO_LINT:-}" ]] && [[ -x "$SCRIPT_DIR/lint.sh" ]]; then
  lint_err="$(mktemp)"
  lint_json="$("$SCRIPT_DIR/lint.sh" --file="$FILE" --format=json 2>"$lint_err" || true)"
  if command -v jq >/dev/null 2>&1; then
    if [[ -z "${lint_json//[[:space:]]/}" ]] || ! printf '%s' "$lint_json" | jq -e 'has("total_files")' >/dev/null 2>&1; then
      if [[ -z "${lint_json//[[:space:]]/}" ]]; then
        detail="lint.sh produced no output"
      else
        detail="invalid JSON or missing total_files"
      fi
      stderr_tail=""
      [[ -s "$lint_err" ]] && stderr_tail="$(tail -n 1 "$lint_err" 2>/dev/null || true)"
      [[ -n "$stderr_tail" ]] && detail="$detail ($stderr_tail)"
      printf 'checkpoint: lint SKIPPED — %s\n' "$detail" >&2
    else
      printf '%s' "$lint_json" | jq -r '
        (.issues // [])[] |
        ((.errors // [])[] | "checkpoint: lint ERROR  \(.)"),
        ((.warnings // [])[] | "checkpoint: lint warn   \(.)")
      ' >&2 || true
    fi
  else
    printf '%s' "$lint_json" | LINT_ERR="$lint_err" python3 -c '
import json, os, sys

raw = sys.stdin.read()
try:
  data = json.loads(raw)
  scanned = data["total_files"]
except Exception as exc:
  detail = str(exc) if raw.strip() else "lint.sh produced no output"
  try:
    with open(os.environ["LINT_ERR"], encoding="utf-8", errors="replace") as fh:
      stderr_tail = fh.read().strip().splitlines()[-1:]
  except OSError:
    stderr_tail = []
  if stderr_tail:
    detail = "%s (%s)" % (detail, stderr_tail[0])
  # Still non-blocking: report the gap and let the checkpoint proceed.
  print("checkpoint: lint SKIPPED — %s" % detail, file=sys.stderr)
  sys.exit(0)
for item in data.get("issues", []):
  for e in item.get("errors", []):
    print(f"checkpoint: lint ERROR  {e}", file=sys.stderr)
  for w in item.get("warnings", []):
    print(f"checkpoint: lint warn   {w}", file=sys.stderr)
' || true
  fi
  rm -f "$lint_err"
fi

# Every path this run stages, collected so the commit can name them. A bare
# commit writes whatever is in the index, and this vault checkout is shared
# with other sessions — see CLAUDE.md, "Never a bare `git commit` in a
# checkout another session may use".
stage_paths() {
# Validate the full include list before changing the shared index.
local inc ignore_status
for inc in ${INCLUDES[@]+"${INCLUDES[@]}"}; do
  if [[ ! -e "$inc" ]]; then
    echo "checkpoint: --include path not found: $inc" >&2
    exit 1
  fi
  if [[ -d "$inc" ]]; then
    echo "checkpoint: --include path is a directory: $inc" >&2
    echo "  pass each file as its own --include=<file>" >&2
    exit 1
  fi
  if git check-ignore -q -- "$inc"; then
    echo "checkpoint: --include path is ignored: $inc" >&2
    exit 1
  else
    ignore_status=$?
    [[ "$ignore_status" -eq 1 ]] || exit "$ignore_status"
  fi
done

COMMIT_PATHS=("$FILE")
git add -- "$FILE"
for inc in ${INCLUDES[@]+"${INCLUDES[@]}"}; do
  git add -- "$inc"
  COMMIT_PATHS+=("$inc")
done

if [[ -n "$RENAME_FROM" ]]; then
  OLD_FILE="people/$LDAP/active/$RENAME_FROM.md"
  [[ -f "$OLD_FILE" ]] || OLD_FILE="people/$LDAP/archive/$RENAME_FROM.md"
  if [[ -f "$OLD_FILE" ]]; then
    git rm -q "$OLD_FILE" 2>/dev/null || true
    # The deletion is part of this commit, so the pathspec must carry the old
    # path too or the rename lands as an add with the delete left behind.
    COMMIT_PATHS+=("$OLD_FILE")
  fi
fi
}
stage_paths

if git diff --cached --quiet && [[ -n "$STATUS" ]]; then
  # An explicit --status is an ASSERTION, and the Worklog-Status: trailer is the
  # record of it. When frontmatter already reads that status there is nothing to
  # rewrite, so this used to fall through to "no changes" and write no trailer —
  # which made a stale trailer unfixable through the one path meant to fix it.
  # The lint warning even advised aligning frontmatter DOWN to the stale trailer,
  # the only move that path allowed. Reported live 2026-08-31 on a task whose
  # 'in-review' was correct and whose 'draft' trailer was months old.
  #
  # Only fires when --status was passed explicitly, so ordinary checkpoints
  # never produce empty commits.
  # Only re-assert when the trailer actually diverges: an empty commit per no-op
  # --status call would be noise. Mirrors _lint.py's _latest_status_trailers —
  # newest-first, Worklog-Slug: trailer or a `<slug>:` subject prefix.
  # Mirrors _lint.py's _latest_status_trailers: newest-first, matched by a
  # Worklog-Slug: trailer or a `<slug>:` subject prefix. Done in python because
  # trailer values can contain newlines, which a line-oriented awk splits.
  CUR_TRAILER=$(git log --all --format="%s%x1f%(trailers:key=Worklog-Slug,valueonly=true)%x1f%(trailers:key=Worklog-Status,valueonly=true)%x1e" \
    | python3 -c '
import sys
slug = sys.argv[1]
for rec in sys.stdin.read().split("\x1e"):
    rec = rec.strip("\n ")
    if not rec:
        continue
    parts = rec.split("\x1f", 2)
    if len(parts) < 3:
        continue
    subject, sl, st = (x.strip() for x in parts)
    if not st:
        continue
    if sl == slug or subject.startswith(slug + ":"):
        print(st.split("\n")[0].strip())
        break
' "$SLUG")
  if [[ "$CUR_TRAILER" == "$STATUS" ]]; then
    echo "checkpoint: no changes for $SLUG (status '$STATUS' already asserted)"
    exit 0
  fi
  echo "checkpoint: frontmatter already reads '$STATUS', trailer says '${CUR_TRAILER:-<none>}' — re-asserting"
  # commit-pathspec-exempt: --allow-empty trailer re-assert; a pathspec changes what an empty commit means. Tracked by vault task wlp-pathspec-commits-resistant
  git commit -q --allow-empty -m "$SLUG: re-assert status $STATUS" \
    -m "Worklog-Status: $STATUS
Worklog-Slug: $SLUG"
  git push -q origin HEAD && echo "checkpoint: pushed $SLUG (trailer re-asserted)"
  exit 0
fi

if git diff --cached --quiet; then
  echo "checkpoint: no changes for $SLUG"
  # ...but "no changes for the task file" is not "no changes". A task's
  # artifacts/ files are content the body links to, and they are NOT auto-staged
  # — deliberately, since widening the scope is how a checkpoint sweeps up a
  # concurrent session's in-flight edits (observed 2026-08-31). So name what is
  # dirty and point at --include, rather than letting "no changes" read as
  # "your work is committed" over an uncommitted findings file.
  DIRTY=$(git status --porcelain -- "people/$LDAP/" 2>/dev/null | head -5)
  if [[ -n "$DIRTY" ]]; then
    echo "checkpoint: NOTE — uncommitted files under people/$LDAP/ were not staged:" >&2
    printf '%s\n' "$DIRTY" | sed 's/^/  /' >&2
    # The clone can be shared: a dirty path here may be another session's
    # in-flight edit, so following --include blindly hand-drives the same sweep
    # this notice exists to avoid automating. Say so at the point of decision.
    echo "  some may belong to another session — check before staging" >&2
    echo "  stage the ones that are yours: $0 $SLUG --include <path>" >&2
  fi
  exit 0
fi

# Staged-scope guard: refuse if any staged path is not the task file, not in
# --include, and not the rename source. Keeps commit subjects ("<slug>:
# checkpoint" / "status → X") honest by keeping their content scoped to the
# named slug. Bypass with WORKLOG_CHECKPOINT_FORCE=1 for intentional
# multi-purpose commits (rare — prefer separate commits or --include).
if [[ "${WORKLOG_CHECKPOINT_FORCE:-0}" != "1" ]]; then
  ALLOWED=("$FILE")
  ALLOWED+=( ${INCLUDES[@]+"${INCLUDES[@]}"} )
  if [[ -n "$RENAME_FROM" ]]; then
    ALLOWED+=("people/$LDAP/active/$RENAME_FROM.md" "people/$LDAP/archive/$RENAME_FROM.md")
  fi
  UNEXPECTED=()
  while IFS= read -r path; do
    [[ -z "$path" ]] && continue
    found=0
    for allowed in "${ALLOWED[@]}"; do
      [[ "$path" == "$allowed" ]] && { found=1; break; }
    done
    (( found )) || UNEXPECTED+=("$path")
  done < <(git diff --cached --name-only)
  if (( ${#UNEXPECTED[@]} > 0 )); then
    {
      echo "checkpoint: unexpected staged paths outside $SLUG's scope:"
      printf '  %s\n' "${UNEXPECTED[@]}"
      echo ""
      echo "These would be bundled into a '$SLUG: …' commit, making the audit trail misleading."
      echo "Pick one:"
      echo "  - Re-run with --include= for each path that belongs with this slug:"
      for u in "${UNEXPECTED[@]}"; do
        echo "      bin/checkpoint.sh $SLUG --include=$u ..."
      done
      echo "  - git restore --staged <path>   # if those changes belong to a different commit"
      echo "  - WORKLOG_CHECKPOINT_FORCE=1 bin/checkpoint.sh $SLUG ...   # one-shot bypass"
    } >&2
    exit 1
  fi
fi

# noop-detect: when the only staged change is the last_updated bump on $FILE
# (no rename, not a new file, no --include sibling files), skip the commit.
# AGENTS.md says last_updated is not ordering-authoritative, so a bump-only
# checkpoint adds noise to git log without information.
if [[ $IS_NEW_FILE -eq 0 && -z "$RENAME_FROM" && ${#INCLUDES[@]} -eq 0 ]]; then
  STAGED_FILES="$(git diff --cached --name-only)"
  if [[ "$STAGED_FILES" == "$FILE" ]]; then
    # Strip diff file headers (+++/---) first, then keep added/removed lines,
    # then drop last_updated bumps. Earlier `^[+-][^+-]` mis-filtered any
    # markdown bullet addition (e.g. `+- [ ] ...`) as a non-semantic header.
    SEMANTIC_DIFF="$(git diff --cached -U0 -- "$FILE" | grep -vE '^(\+\+\+|---) ' | grep -E '^[+-]' | grep -vE '^[+-]last_updated:' || true)"
    if [[ -z "$SEMANTIC_DIFF" ]]; then
      echo "checkpoint: no semantic changes for $SLUG (only last_updated bump — skipping)"
      git reset -q HEAD -- "$FILE"
      git checkout -q -- "$FILE"
      exit 0
    fi
  fi
fi

# next_action commonly contains UTF-8 (→, em-dash). macOS's system awk has broken
# multibyte support regardless of locale and aborts on those bytes
# ("towc: multibyte conversion failure"), silently dropping the commit. Run awk in
# byte mode (LC_ALL=C: MB_CUR_MAX=1, no wide-char conversion) so the bytes pass
# through untouched; the only char-aware step (subject truncation) uses python3.
NEW_STATUS="$(LC_ALL=C awk -F': *' '/^status:/ {print $2; exit}' "$FILE" || true)"
NEW_NEXT="$(LC_ALL=C awk -F': *' '/^next_action:/ {sub(/^next_action: */,""); print; exit}' "$FILE" || true)"
# PR list from frontmatter, emitted by apply_edit into $FM_PRS_FILE (ADR-0018).
FM_PRS="$(cat "$FM_PRS_FILE" 2>/dev/null || true)"

SUBJECT="$SLUG: checkpoint"
if [[ -n "$RENAME_FROM" ]]; then
  SUBJECT="$SLUG: rename (was $RENAME_FROM)"
elif [[ $IS_NEW_FILE -eq 1 ]]; then
  SUBJECT="$SLUG: create"
elif [[ -n "$STATUS" && "$STATUS" != "$OLD_STATUS" ]]; then
  SUBJECT="$SLUG: status → $STATUS"
elif [[ -n "$NEW_NEXT" && "$NEW_NEXT" != "—" ]]; then
  # Derive a meaningful subject suffix from the next-action prose so future
  # `git log --oneline` is browseable. Truncate at the last word boundary
  # before 60 chars of suffix (per worklog-log-compaction-squash § Improvement 1).
  # Fallback to `: checkpoint` only when next-action is missing/empty.
  SUFFIX="$(printf '%s' "$NEW_NEXT" | LC_ALL=C tr '\n' ' ' | LC_ALL=C sed -E 's/[[:space:]]+/ /g; s/^[[:space:]]+//; s/[[:space:]]+$//')"
  # Char-count (not byte-count) gate in pure bash under UTF-8 locales.
  if (( ${#SUFFIX} > 60 )); then
    # Truncate at last word boundary ≤60 chars; trim trailing whitespace/punct.
    SUFFIX="${SUFFIX:0:60}"
    if [[ "$SUFFIX" == *" "* ]]; then
      SUFFIX="${SUFFIX% *}"
    fi
    while [[ -n "$SUFFIX" ]]; do
      case "$SUFFIX" in
        *" "|*$'\t'|*$'\r'|*$'\n'|*-|*–|*—|*:|*\;|*,|*.|*\!|*\?|*/|*\||*·)
          SUFFIX="${SUFFIX%?}" ;;
        *) break ;;
      esac
    done
    SUFFIX="${SUFFIX}…"
  fi
  [[ -n "$SUFFIX" ]] && SUBJECT="$SLUG: $SUFFIX"
fi

# Body: the current next_action. Gives `git log --format=%b` consumers a
# one-liner about what's next for this slug without reading the task file.
BODY=""
if [[ -n "$NEW_NEXT" && "$NEW_NEXT" != "—" ]]; then
  BODY="next: $NEW_NEXT"
fi

TRAILERS=""
append_trailer() { TRAILERS="${TRAILERS}${TRAILERS:+
}$1: $2"; }
append_trailer "Worklog-Slug" "$SLUG"

PROJECT="$(awk -F': *' '/^project:/ {print $2; exit}' "$FILE" || true)"
if [[ $IS_NEW_FILE -eq 1 ]]; then
  KIND="$(awk -F': *' '/^kind:/ {print $2; exit}' "$FILE" || true)"
  LINEAR="$(awk -F': *' '/^linear:/ {print $2; exit}' "$FILE" || true)"
  append_trailer "Worklog-Status" "${NEW_STATUS:-draft}"
  append_trailer "Worklog-Kind" "${KIND:-}"
  append_trailer "Worklog-Linear" "${LINEAR:-}"
  [[ -n "$PROJECT" ]] && append_trailer "Worklog-Project" "$PROJECT"
elif [[ -n "$STATUS" ]]; then
  # User explicitly asserted status via --status=. Emit the trailer
  # unconditionally so the audit log records the assertion — even if
  # frontmatter status was already at the asserted value. This is what
  # clears a trailer-vs-frontmatter divergence warning from bin/lint.sh
  # without needing to bounce status through draft to force a trailer.
  # If the file has no semantic diff at all, the noop-detect guard
  # above already short-circuits — so this only fires when a real
  # commit is happening.
  append_trailer "Worklog-Status" "$STATUS"
  [[ -n "$PROJECT" ]] && append_trailer "Worklog-Project" "$PROJECT"
fi

# PR trailer: explicit --pr wins; else auto-emit from frontmatter `pr:` field.
PR_EMIT="${PR:-$FM_PRS}"
[[ -n "$PR_EMIT" ]] && append_trailer "Worklog-PR" "$PR_EMIT"
[[ -n "$RENAME_FROM" ]] && append_trailer "Worklog-Previous-Slug" "$RENAME_FROM"

COMMIT_ARGS=(-q -m "$SUBJECT")
[[ -n "$BODY" ]] && COMMIT_ARGS+=(-m "$BODY")
[[ -n "$TRAILERS" ]] && COMMIT_ARGS+=(-m "$TRAILERS")
git commit --only "${COMMIT_ARGS[@]}" -- "${COMMIT_PATHS[@]}"

# A rejected push means another session pushed after our pull. Merging the two
# commits can conflict on the very lines both edited, and a clean textual merge
# can still leave two `next_action:` keys. So drop our unpushed commit, take
# upstream's file, re-apply the same edit, and commit again — bounded.
attempt=1
push_err="$(mktemp)"
until git push -q 2>"$push_err"; do
  if (( attempt >= PUSH_ATTEMPTS )); then
    {
      echo "checkpoint: push failed after $attempt attempts; commit $(git rev-parse --short HEAD) for $SLUG is local only:"
      sed 's/^/  /' "$push_err"
    } >&2
    rm -f "$push_err"
    exit 1
  fi
  echo "checkpoint: push attempt $attempt rejected; re-applying $SLUG's checkpoint onto upstream's $FILE" >&2
  git reset -q --soft HEAD~1          # our own commit, just made and not pushed
  git reset -q -- "${COMMIT_PATHS[@]}"
  [[ -n "$RENAME_FROM" && -n "${OLD_FILE:-}" ]] && git checkout -q HEAD -- "$OLD_FILE" 2>/dev/null
  sync_upstream
  apply_edit
  stage_paths
  git commit --only "${COMMIT_ARGS[@]}" -- "${COMMIT_PATHS[@]}"
  attempt=$((attempt + 1))
done
rm -f "$push_err"
if [[ -x "$SCRIPT_DIR/autosave-flush.sh" ]]; then
  "$SCRIPT_DIR/autosave-flush.sh" >/dev/null 2>&1 || true
fi
record_session_touch "$SLUG" "checkpoint"
echo "checkpoint: pushed $SLUG"

# Transcript dump on meaningful status flips only. Silent skip otherwise.
# Doesn't touch task body — only appends to people/$LDAP/transcripts/<slug>.md.
if [[ "$STATUS" == "in-review" || "$STATUS" == "shipping" ]]; then
  SLUG="$SLUG" LDAP="$LDAP" TRIGGER="status:$STATUS" \
    python3 "$SCRIPT_DIR/_dump_transcript.py" 2>/dev/null || true
fi
