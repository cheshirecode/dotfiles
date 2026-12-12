#!/usr/bin/env bash
# Two sessions checkpoint the same task file (incident 2026-12-12, task
# herdr-kit-orchestrator-queue): checkpoint.sh edited the file, then ran
# `git pull --no-rebase --autostash`, so its own edit was stashed, the other
# session's push was pulled, and the pop conflicted — a stash left behind,
# conflict markers around next_action, then a yaml crash in okf.py. A clean
# merge of two sessions' commits also left two `next_action:` keys.
#
# Drives the real checkpoint.sh against a bare origin and two clones, A and B.
#   1. A pushed before B starts:   B pulls first, then edits.
#   2. A pushes while B is mid-run (B's post-commit hook): B's push is
#      rejected, B takes upstream's file and re-applies its own edit.
#   3. A keeps pushing on every B commit: B gives up after 3 tries, loudly.
#   4. B's uncommitted hand edit far from A's change: merged and committed.
#   5. B's uncommitted hand edit on A's lines: refused, no markers written,
#      B's version kept aside.
set -uo pipefail
# A profile in BASH_ENV can re-export the real vault into every child bash.
unset BASH_ENV ENV

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CP="$ROOT/bin/checkpoint.sh"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
export TMPDIR="$TMP/tmp"; mkdir -p "$TMPDIR"
PASS=0; FAIL=0
ok()  { PASS=$((PASS+1)); printf '  PASS  %s\n' "$1"; }
bad() { FAIL=$((FAIL+1)); printf '  FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '%s\n' "$2" | sed 's/^/        /'; }
ck()  { if eval "$2"; then ok "$1"; else bad "$1" "${3:-}"; fi; }

REL=people/tester/active/thing.md
export WORKLOG_LDAP=tester WORKLOG_SKIP_PROVENANCE=1 WORKLOG_NO_HOOK=1 \
  WORKLOG_NO_AUTOLINK=1 WORKLOG_NO_LINT=1

clone() {  # clone <dir>: a session's checkout, hooks pointed at its own dir
  git clone -q "$TMP/origin.git" "$1" 2>/dev/null
  git -C "$1" config user.email tester@example.com
  git -C "$1" config user.name tester
  git -C "$1" config commit.gpgsign false
  mkdir -p "$1/.hooks"; git -C "$1" config core.hooksPath .hooks
  printf '.hooks/\n.cache/\n' > "$1/.git/info/exclude"
}

setup() {
  rm -rf "$TMP/origin.git" "$TMP/seed" "$TMP/A" "$TMP/B" "$TMP/fired"
  git init -q --bare --initial-branch=main "$TMP/origin.git"
  git init -q --initial-branch=main "$TMP/seed"
  mkdir -p "$TMP/seed/people/tester/active"
  cat > "$TMP/seed/$REL" <<'EOF'
---
slug: thing
status: in-progress
kind: program
project: none
last_updated: 2026-12-01
next_action: "seed"
---

## Context

Line one of context.

## Next

- [ ] seed

## Evidence
- 2026-12-01: git: seed evidence
EOF
  git -C "$TMP/seed" add -A
  git -C "$TMP/seed" -c user.email=t@t.t -c user.name=t -c core.hooksPath=/dev/null commit -qm seed
  git -C "$TMP/seed" push -q "$TMP/origin.git" main
  clone "$TMP/A"; clone "$TMP/B"
}

cp_in() {  # cp_in <clone> <args...>: run checkpoint.sh as that session
  local dir="$1"; shift
  (cd "$dir" && WORKLOG_REPO="$dir" bash "$CP" thing "$@")
}

# The hook B's commit fires: A checkpoints and pushes between B's pull and push.
race_hook() {  # race_hook once|always
  cat > "$TMP/B/.hooks/post-commit" <<EOF
#!/usr/bin/env bash
[ "$1" = once ] && [ -e "$TMP/fired" ] && exit 0
n=\$(cat "$TMP/fired" 2>/dev/null || echo 0); n=\$((n+1)); echo \$n > "$TMP/fired"
cd "$TMP/A" && env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE WORKLOG_REPO="$TMP/A" \
  bash "$CP" thing --next="A next \$n" --evidence="git: A evidence \$n" >/dev/null 2>&1
EOF
  chmod +x "$TMP/B/.hooks/post-commit"
}

# Assertions on B's file, upstream's file and B's stash after a checkpoint
# that should have landed B's next_action and both sessions' evidence.
landed() {  # landed <label> <A-evidence-text>
  local f="$TMP/B/$REL" up
  up="$(git -C "$TMP/origin.git" show "main:$REL")"
  ck "$1: no conflict markers in B's file" \
    "! grep -nE '^(<{7}|={7}|>{7})' '$f'" "$(grep -nE '^(<{7}|={7}|>{7})' "$f")"
  ck "$1: exactly one next_action" \
    "[ \"\$(grep -c '^next_action:' '$f')\" = 1 ]" "$(grep -n '^next_action:' "$f")"
  ck "$1: next_action is B's" "grep -qx 'next_action: \"B next\"' '$f'" "$(grep -n '^next_action:' "$f")"
  ck "$1: B's evidence line present" "grep -q 'git: B evidence\$' '$f'"
  ck "$1: A's evidence line present" "grep -qF '$2' '$f'"
  ck "$1: origin holds B's file" "[ \"\$up\" = \"\$(cat '$f')\" ]" \
    "$(diff <(printf '%s\n' "$up") "$f")"
  ck "$1: no stash left in B" "[ -z \"\$(git -C '$TMP/B' stash list)\" ]" \
    "$(git -C "$TMP/B" stash list)"
  ck "$1: B's tree is clean" "[ -z \"\$(git -C '$TMP/B' status --porcelain)\" ]" \
    "$(git -C "$TMP/B" status --porcelain)"
}

echo "case 1: A pushed before B's checkpoint"
setup
cp_in "$TMP/A" --next="A next" --evidence="git: A evidence" >/dev/null 2>&1
OUT=$(cp_in "$TMP/B" --next="B next" --evidence="git: B evidence" 2>&1); RC=$?
ck "case1: exit 0" "[ $RC = 0 ]" "$OUT"
landed case1 "git: A evidence"

echo "case 2: A pushes while B is mid-checkpoint (B's push rejected once)"
setup
race_hook once
OUT=$(cp_in "$TMP/B" --next="B next" --evidence="git: B evidence" 2>&1); RC=$?
ck "case2: exit 0" "[ $RC = 0 ]" "$OUT"
ck "case2: the race actually fired" "[ -e '$TMP/fired' ]"
ck "case2: B re-applied after a rejected push" "printf '%s' \"\$OUT\" | grep -q 're-applying'" "$OUT"
landed case2 "git: A evidence 1"

echo "case 3: A pushes after every B commit (bounded, then loud)"
setup
race_hook always
OUT=$(cp_in "$TMP/B" --next="B next" --evidence="git: B evidence" 2>&1); RC=$?
ck "case3: non-zero exit" "[ $RC != 0 ]" "$OUT"
ck "case3: says the push failed after 3 attempts" \
  "printf '%s' \"\$OUT\" | grep -q 'push failed after 3 attempts'" "$OUT"
ck "case3: exactly 3 B commits were tried" "[ \"\$(cat '$TMP/fired')\" = 3 ]" "fired=$(cat "$TMP/fired")"
ck "case3: no conflict markers in B's file" "! grep -qE '^(<{7}|>{7})' '$TMP/B/$REL'"
ck "case3: no stash left in B" "[ -z \"\$(git -C '$TMP/B' stash list)\" ]"

echo "case 4: B's hand edit away from A's change is carried over"
setup
cp_in "$TMP/A" --next="A next" --evidence="git: A evidence" >/dev/null 2>&1
sed -i.bak 's/^Line one of context\.$/Line one of context, edited by B./' "$TMP/B/$REL" && rm -f "$TMP/B/$REL.bak"
OUT=$(cp_in "$TMP/B" --next="B next" --evidence="git: B evidence" 2>&1); RC=$?
ck "case4: exit 0" "[ $RC = 0 ]" "$OUT"
ck "case4: B's hand edit committed" \
  "git -C '$TMP/origin.git' show main:$REL | grep -q 'edited by B'"
landed case4 "git: A evidence"

echo "case 5: B's hand edit on the lines A changed is refused"
setup
cp_in "$TMP/A" --next="A next" --evidence="git: A evidence" >/dev/null 2>&1
sed -i.bak 's/^next_action: "seed"$/next_action: "B by hand"/' "$TMP/B/$REL" && rm -f "$TMP/B/$REL.bak"
OUT=$(cp_in "$TMP/B" --evidence="git: B evidence" 2>&1); RC=$?
ck "case5: non-zero exit" "[ $RC != 0 ]" "$OUT"
ck "case5: names the overlap" "printf '%s' \"\$OUT\" | grep -q 'overlap'" "$OUT"
ck "case5: no conflict markers in B's file" "! grep -qE '^(<{7}|={7}|>{7})' '$TMP/B/$REL'"
ck "case5: B's file is upstream's" \
  "[ \"\$(git -C '$TMP/origin.git' show main:$REL)\" = \"\$(cat '$TMP/B/$REL')\" ]"
ck "case5: B's hand edit kept aside" "grep -q 'B by hand' '$TMP/B/.cache/checkpoint-thing.mine.md'"
ck "case5: no stash left in B" "[ -z \"\$(git -C '$TMP/B' stash list)\" ]"

printf '\n  %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] && [ "$PASS" -ge 41 ]  # inert-lane floor: every case above ran
