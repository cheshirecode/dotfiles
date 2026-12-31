#!/usr/bin/env bash
# Every worklog writer other than checkpoint.sh that edited a task file and
# then ran `git pull --no-rebase --autostash` (incident 2026-12-12: stash left
# behind, conflict markers in the working file, a duplicate next_action from a
# clean merge). Each case drives the real script against a bare origin and two
# clones; clone A stands in for the other session.
#
#   batch    checkpoint-batch.sh after A pushed the same task: pulls first.
#   archive  archive.sh after A pushed the same task: pulls first.
#   autosave autosave.sh with B's hand edit on the line A pushed: commits, the
#            merge conflicts and is aborted — no markers, no stash, kept local.
#   push-conflict  push_with_retry when both commits changed one line: merge
#            aborted, tree clean of markers, B's commit kept.
#   push-dupkey    push_with_retry when a clean merge leaves two `pr:` keys:
#            merge undone, nothing pushed.
#   static   no script under bin/ runs a git pull with --autostash.
set -uo pipefail
unset BASH_ENV ENV

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
BIN="$ROOT/bin"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
export TMPDIR="$TMP/tmp"; mkdir -p "$TMPDIR"
PASS=0; FAIL=0
ck() { if eval "$2"; then PASS=$((PASS+1)); printf '  PASS  %s\n' "$1"
       else FAIL=$((FAIL+1)); printf '  FAIL  %s\n' "$1"; [ -n "${3:-}" ] && printf '%s\n' "$3" | sed 's/^/        /'; fi; }

REL=people/tester/active/thing.md
export WORKLOG_LDAP=tester WORKLOG_SKIP_PROVENANCE=1 WORKLOG_NO_HOOK=1 \
  WORKLOG_NO_AUTOLINK=1 WORKLOG_NO_LINT=1 WORKLOG_NO_RETRO=1 WORKLOG_NO_TRANSCRIPT=1 \
  WORKLOG_TTY=/dev/null

clone() {
  git clone -q "$TMP/origin.git" "$1" 2>/dev/null
  git -C "$1" config user.email tester@example.com
  git -C "$1" config user.name tester
  git -C "$1" config commit.gpgsign false
  git -C "$1" config core.hooksPath /dev/null
  printf '.cache/\n' > "$1/.git/info/exclude"
}

setup() {
  rm -rf "$TMP/origin.git" "$TMP/seed" "$TMP/A" "$TMP/B" "$TMP/C"
  git init -q --bare --initial-branch=main "$TMP/origin.git"
  git init -q --initial-branch=main "$TMP/seed"
  mkdir -p "$TMP/seed/people/tester/active" "$TMP/seed/people/tester/archive"
  touch "$TMP/seed/people/tester/archive/.gitkeep"
  cat > "$TMP/seed/$REL" <<'EOF'
---
slug: thing
status: in-progress
kind: program
project: none
repos: []
last_updated: 2026-12-01
next_action: "seed"
---

## Context

Line one of context.

## Next

- [ ] seed
EOF
  git -C "$TMP/seed" add -A
  git -C "$TMP/seed" -c user.email=t@t.t -c user.name=t -c core.hooksPath=/dev/null commit -qm seed
  git -C "$TMP/seed" push -q "$TMP/origin.git" main
  clone "$TMP/A"; clone "$TMP/B"
}

# A, the other session, commits a sed edit of the task file and pushes it.
a_push() {  # a_push <sed-expr>
  sed -i.bak "$1" "$TMP/A/$REL" && rm -f "$TMP/A/$REL.bak"
  git -C "$TMP/A" commit -qam "A edit" && git -C "$TMP/A" push -q 2>/dev/null
}
b_commit() {  # b_commit <sed-expr>
  sed -i.bak "$1" "$TMP/B/$REL" && rm -f "$TMP/B/$REL.bak"
  git -C "$TMP/B" commit -qam "B edit"
}
in_b() { (cd "$TMP/B" && WORKLOG_REPO="$TMP/B" "$@"); }
no_markers() { ! grep -rqE '^(<{7}|>{7})( |$)' "$TMP/B/people"; }
no_stash()   { [ -z "$(git -C "$TMP/B" stash list)" ]; }
no_merge()   { ! git -C "$TMP/B" rev-parse -q --verify MERGE_HEAD >/dev/null; }

echo "batch:"
setup
a_push 's/^next_action: "seed"$/next_action: "A next"/; s/^Line one of context\.$/Line one, A was here./'
OUT=$(printf '[{"slug":"thing","next":"B next"}]' | in_b bash "$BIN/checkpoint-batch.sh" 2>&1); RC=$?
ck "batch: exit 0" "[ $RC = 0 ]" "$OUT"
ck "batch: no conflict markers" no_markers "$(grep -rnE '^(<{7}|>{7})' "$TMP/B/people")"
ck "batch: no stash left" no_stash
ck "batch: one next_action, B's" "[ \"\$(grep -c '^next_action:' '$TMP/B/$REL')\" = 1 ] && grep -qx 'next_action: \"B next\"' '$TMP/B/$REL'" "$(grep -n next_action "$TMP/B/$REL")"
ck "batch: A's body edit kept" "grep -q 'A was here' '$TMP/B/$REL'"
ck "batch: origin has B's file" "[ \"\$(git -C '$TMP/origin.git' show main:$REL)\" = \"\$(cat '$TMP/B/$REL')\" ]"

echo "archive:"
setup
a_push 's/^next_action: "seed"$/next_action: "A next"/'
OUT=$(in_b bash "$BIN/archive.sh" thing --reason=shipped --summary="done" 2>&1); RC=$?
ck "archive: exit 0" "[ $RC = 0 ]" "$OUT"
ck "archive: no conflict markers" no_markers "$(grep -rnE '^(<{7}|>{7})' "$TMP/B/people")"
ck "archive: no stash left" no_stash
ck "archive: origin has the archived file" \
  "git -C '$TMP/origin.git' cat-file -e main:people/tester/archive/thing.md"
ck "archive: archived file has one next_action" \
  "[ \"\$(git -C '$TMP/origin.git' show main:people/tester/archive/thing.md | grep -c '^next_action:')\" = 1 ]"

echo "autosave:"
setup
a_push 's/^next_action: "seed"$/next_action: "A next"/'
sed -i.bak 's/^next_action: "seed"$/next_action: "B by hand"/' "$TMP/B/$REL" && rm -f "$TMP/B/$REL.bak"
OUT=$(in_b bash "$BIN/autosave.sh" 2>&1); RC=$?
ck "autosave: exit 0 (never blocks a hook)" "[ $RC = 0 ]" "$OUT"
ck "autosave: no conflict markers" no_markers "$(grep -rnE '^(<{7}|>{7})' "$TMP/B/people")"
ck "autosave: no stash left" no_stash "$(git -C "$TMP/B" stash list)"
ck "autosave: no merge in progress" no_merge
ck "autosave: B's edit is committed locally" "git -C '$TMP/B' show HEAD:$REL | grep -q 'B by hand'"
ck "autosave: says the commit is local only" "printf '%s' \"\$OUT\" | grep -q 'local only'" "$OUT"

echo "push-conflict:"
setup
a_push 's/^next_action: "seed"$/next_action: "A next"/'
b_commit 's/^next_action: "seed"$/next_action: "B next"/'
BHEAD=$(git -C "$TMP/B" rev-parse HEAD)
OUT=$(in_b bash -c ". '$BIN/_lib.sh'; push_with_retry" 2>&1); RC=$?
ck "push-conflict: returns non-zero" "[ $RC != 0 ]" "$OUT"
ck "push-conflict: no conflict markers" no_markers "$(grep -rnE '^(<{7}|>{7})' "$TMP/B/people")"
ck "push-conflict: no merge in progress" no_merge
ck "push-conflict: no stash left" no_stash
ck "push-conflict: B's commit kept as HEAD" "[ \"\$(git -C '$TMP/B' rev-parse HEAD)\" = '$BHEAD' ]"

echo "push-dupkey:"
setup
a_push 's/^slug: thing$/slug: thing\npr: [1]/'
b_commit 's/^next_action: "seed"$/next_action: "seed"\npr: [2]/'
BHEAD=$(git -C "$TMP/B" rev-parse HEAD)
OUT=$(in_b bash -c ". '$BIN/_lib.sh'; push_with_retry" 2>&1); RC=$?
ck "push-dupkey: returns non-zero" "[ $RC != 0 ]" "$OUT"
ck "push-dupkey: names the duplicate key" "printf '%s' \"\$OUT\" | grep -q \"duplicate frontmatter key 'pr'\"" "$OUT"
ck "push-dupkey: merge undone, B's commit is HEAD" "[ \"\$(git -C '$TMP/B' rev-parse HEAD)\" = '$BHEAD' ]"
ck "push-dupkey: B's file has one pr key" "[ \"\$(grep -c '^pr:' '$TMP/B/$REL')\" = 1 ]"
ck "push-dupkey: origin never got two pr keys" \
  "[ \"\$(git -C '$TMP/origin.git' show main:$REL | grep -c '^pr:')\" = 1 ]"

echo "pull-dupkey:"
setup
a_push 's/^slug: thing$/slug: thing\npr: [1]/'
b_commit 's/^next_action: "seed"$/next_action: "seed"\npr: [2]/'
AHEAD=$(git -C "$TMP/A" rev-parse HEAD)
# Checkpoint a different task so its per-file integrity check cannot catch the merge.
OTHER=people/tester/active/other.md
sed 's/^slug: thing$/slug: other/' "$TMP/seed/$REL" > "$TMP/B/$OTHER"
git -C "$TMP/B" add "$OTHER"
git -C "$TMP/B" commit -qm 'other: seed'
BHEAD=$(git -C "$TMP/B" rev-parse HEAD)
printf '\nUncommitted hand edit.\n' >> "$TMP/B/$OTHER"
cp "$TMP/B/$OTHER" "$TMP/saved"
printf 'Keep this untracked file.\n' > "$TMP/B/unrelated.txt"
OUT=$(in_b bash "$BIN/checkpoint.sh" other --next='B next' 2>&1); RC=$?
ck "pull-dupkey: checkpoint refuses with a duplicate-key diagnostic" \
  "[ $RC != 0 ] && printf '%s' \"\$OUT\" | grep -q \"duplicate frontmatter key 'pr'\"" "$OUT"
ck "pull-dupkey: both branch tips retained" \
  "[ \"\$(git -C '$TMP/B' rev-parse HEAD)\" = '$BHEAD' ] && [ \"\$(git -C '$TMP/origin.git' rev-parse main)\" = '$AHEAD' ]"
ck "pull-dupkey: task bytes and unrelated file retained, no pending merge or stash" \
  "cmp '$TMP/saved' '$TMP/B/$OTHER' && grep -qx 'Keep this untracked file.' '$TMP/B/unrelated.txt' && no_merge && no_stash"
OUT=$(printf '[{"slug":"other","next":"batch next"}]' | in_b bash "$BIN/checkpoint-batch.sh" 2>&1); RC=$?
ck "pull-dupkey: batch also refuses without moving local HEAD" \
  "[ $RC != 0 ] && [ \"\$(git -C '$TMP/B' rev-parse HEAD)\" = '$BHEAD' ]" "$OUT"
a_push '/^pr: /d'
OUT=$(in_b bash "$BIN/checkpoint.sh" other --next='B next' 2>&1); RC=$?
ck "pull-dupkey: retry after upstream correction preserves the hand edit and pushes" \
  "[ $RC = 0 ] && git -C '$TMP/origin.git' show main:$OTHER | grep -q 'Uncommitted hand edit'" "$OUT"

echo "no new local merge:"
setup
a_push 's/^slug: thing$/slug: thing\npr: [1]/'
b_commit 's/^next_action: "seed"$/next_action: "seed"\npr: [2]/'
# Deliberately publish an existing merge from outside the Worklog helpers.
git clone -q "$TMP/B" "$TMP/C"
git -C "$TMP/C" remote set-url origin "$TMP/origin.git"
git -C "$TMP/B" pull --no-rebase --no-edit -q
git -C "$TMP/B" push -q
MERGE=$(git -C "$TMP/B" rev-parse HEAD)
OUT=$(in_b bash -c ". '$BIN/_lib.sh'; pull_before_edit fixture" 2>&1); RC=$?
ck "no new local merge: already-up-to-date merge is left alone" \
  "[ $RC = 0 ] && [ \"\$(git -C '$TMP/B' rev-parse HEAD)\" = '$MERGE' ]" "$OUT"
OUT=$(cd "$TMP/C" && bash -c ". '$BIN/_lib.sh'; pull_before_edit fixture" 2>&1); RC=$?
ck "no new local merge: fast-forward to an existing merge is left alone" \
  "[ $RC = 0 ] && [ \"\$(git -C '$TMP/C' rev-parse HEAD)\" = '$MERGE' ]" "$OUT"

echo "static:"
# Every file under bin/, extensionless scripts included: an extension glob
# once hid nine shebang scripts from a check like this one.
HITS=$(grep -rnIE 'git[^#"]*pull[^#]*--autostash' "$BIN" | grep -vE '^[^:]+:[0-9]+:[[:space:]]*#' || true)
ck "static: no git pull --autostash under bin/" "[ -z \"\$HITS\" ]" "$HITS"
SCANNED=$(grep -rlI . "$BIN" | wc -l)
ck "static: the scan saw bin/ (>20 files)" "[ $SCANNED -gt 20 ]" "scanned=$SCANNED"

printf '\n  %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] && [ "$PASS" -ge 36 ]  # inert-lane floor: every case above ran
