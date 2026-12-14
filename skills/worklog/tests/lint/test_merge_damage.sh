#!/usr/bin/env bash
# Merge damage in a task file must be named by line and never committed.
# Incident 2026-12-12 (task herdr-kit-orchestrator-queue):
#   - conflict markers around next_action reached the working file, and the
#     next checkpoint crashed in okf.py on a yaml ScannerError naming no line;
#   - a clean merge left two `next_action:` keys, and yaml kept the last one
#     without a word.
# Per damage shape, three consumers: lint.sh (error), okf.py sync-task
# (refuses), checkpoint.sh (refuses, names the line, commits nothing).
# Control: a Markdown setext underline (`=======`) is not a conflict marker.
set -uo pipefail
unset BASH_ENV ENV

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
export TMPDIR="$TMP/tmp"; mkdir -p "$TMPDIR"
PASS=0; FAIL=0
ck() { if eval "$2"; then PASS=$((PASS+1)); printf '  PASS  %s\n' "$1"
       else FAIL=$((FAIL+1)); printf '  FAIL  %s\n' "$1"; [ -n "${3:-}" ] && printf '%s\n' "$3" | sed 's/^/        /'; fi; }

export WORKLOG_REPO="$TMP/wl" WORKLOG_LDAP=tester WORKLOG_SKIP_PROVENANCE=1 \
  WORKLOG_NO_HOOK=1 WORKLOG_NO_AUTOLINK=1
REL=people/tester/active/thing.md

head_block() {
  printf -- '---\nslug: thing\nowner: tester\nstatus: in-progress\nkind: impl\nproject: none\nrepos: []\nlast_updated: 2026-12-01\n'
}
markers() {  # next_action wrapped in an autostash pop's conflict; marker lines 9, 11, 13
  head_block
  printf '<<<<<<< Updated upstream\nnext_action: "theirs"\n=======\nnext_action: "mine"\n>>>>>>> Stashed changes\n---\n\n## Context\n\nc\n'
}
dupkey() {  # a clean merge of two sessions' edits; duplicate at line 10
  head_block
  printf 'next_action: "theirs"\nnext_action: "mine"\n---\n\n## Context\n\nc\n'
}
setext() {  # control: an H1 underline in the body, no conflict
  head_block
  printf 'next_action: "x"\n---\n\nTitle\n=======\n\n## Context\n\nc\n'
}

fresh() {  # fresh <generator>: vault whose HEAD holds the generated task file
  rm -rf "$TMP/wl" "$TMP/origin.git"
  git init -q --bare --initial-branch=main "$TMP/origin.git"
  git init -q --initial-branch=main "$TMP/wl"
  git -C "$TMP/wl" config user.email tester@example.com
  git -C "$TMP/wl" config user.name tester
  git -C "$TMP/wl" config core.hooksPath /dev/null
  git -C "$TMP/wl" remote add origin "$TMP/origin.git"
  mkdir -p "$TMP/wl/people/tester/active"
  "$1" > "$TMP/wl/$REL"
  git -C "$TMP/wl" add -A && git -C "$TMP/wl" commit -qm seed
  git -C "$TMP/wl" push -q -u origin main 2>/dev/null
}

for shape in markers dupkey; do
  case $shape in
    markers) LINE=9;  WHAT='conflict marker' ;;
    dupkey)  LINE=10; WHAT="duplicate frontmatter key 'next_action'" ;;
  esac
  echo "$shape:"
  fresh "$shape"

  OUT=$(bash "$ROOT/bin/lint.sh" --file="$REL" 2>&1); RC=$?
  ck "$shape: lint exits non-zero" "[ $RC != 0 ]" "$OUT"
  PAT="line $LINE: $WHAT"
  ck "$shape: lint names line $LINE" 'printf "%s" "$OUT" | grep -qF -- "$PAT"' "$OUT"

  OUT=$(cd "$TMP/wl" && python3 "$ROOT/bin/okf.py" sync-task "$REL" --repo "$TMP/wl" --date 2026-12-12 2>&1); RC=$?
  ck "$shape: okf sync-task refuses (exit 1, not a crash)" "[ $RC = 1 ]" "$OUT"
  PAT="$REL:$LINE: $WHAT"
  ck "$shape: okf names line $LINE" 'printf "%s" "$OUT" | grep -qF -- "$PAT"' "$OUT"
  ck "$shape: okf did not raise a yaml traceback" "! printf '%s' \"\$OUT\" | grep -q Traceback" "$OUT"

  BEFORE=$(git -C "$TMP/wl" rev-parse HEAD)
  OUT=$(cd "$TMP/wl" && bash "$ROOT/bin/checkpoint.sh" thing --next="new" 2>&1); RC=$?
  ck "$shape: checkpoint refuses" "[ $RC != 0 ]" "$OUT"
  ck "$shape: checkpoint names the file and line $LINE" 'printf "%s" "$OUT" | grep -qF -- "$PAT"' "$OUT"
  ck "$shape: checkpoint committed nothing" "[ \"\$(git -C '$TMP/wl' rev-parse HEAD)\" = '$BEFORE' ]"
  ck "$shape: origin unchanged" "[ \"\$(git -C '$TMP/origin.git' rev-parse main)\" = '$BEFORE' ]"
done

echo "worktree: markers only in the working file (the incident's exact shape)"
fresh setext
markers > "$TMP/wl/$REL"
BEFORE=$(git -C "$TMP/wl" rev-parse HEAD)
OUT=$(cd "$TMP/wl" && bash "$ROOT/bin/checkpoint.sh" thing --next="new" 2>&1); RC=$?
# shellcheck disable=SC2034  # read inside the ck check string, which ck evals
PAT="$REL:9: conflict marker"
ck "worktree: checkpoint refuses" "[ $RC != 0 ]" "$OUT"
ck "worktree: checkpoint names the file and line 9" 'printf "%s" "$OUT" | grep -qF -- "$PAT"' "$OUT"
ck "worktree: checkpoint committed nothing" "[ \"\$(git -C '$TMP/wl' rev-parse HEAD)\" = '$BEFORE' ]"
ck "worktree: the damaged file is left for repair, not discarded" "grep -q '^<<<<<<< Updated upstream' '$TMP/wl/$REL'"

echo "control: setext underline"
fresh setext
OUT=$(bash "$ROOT/bin/lint.sh" --file="$REL" 2>&1)
ck "control: lint reports no conflict marker" "! printf '%s' \"\$OUT\" | grep -q 'conflict marker'" "$OUT"
OUT=$(python3 "$ROOT/bin/_integrity.py" "$TMP/wl/$REL" 2>&1); RC=$?
ck "control: _integrity.py passes it" "[ $RC = 0 ]" "$OUT"

printf '\n  %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] && [ "$PASS" -ge 24 ]  # inert-lane floor: both shapes, the worktree case and the control ran
