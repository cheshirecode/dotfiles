#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
export HOME="$TMP/home" XDG_CACHE_HOME="$TMP/cache" XDG_CONFIG_HOME="$TMP/config"
export XDG_STATE_HOME="$TMP/state" XDG_DATA_HOME="$TMP/data" GIT_CONFIG_NOSYSTEM=1
export WORKLOG_REPO="$TMP/vault" WORKLOG_IDENTITY_DOMAIN=example.invalid
export PATH="$HOME/.local/bin:$PATH"
mkdir -p "$HOME"
# Keep fixture identity writes in this home even if the caller overrides Git's global path.
unset GIT_CONFIG_GLOBAL
git config --global user.name Fixture
git config --global user.email fixture@example.invalid
bash "$ROOT/scripts/install.sh"
worklog bootstrap apply --repo "$WORKLOG_REPO" --ns fixture --email fixture@example.invalid --name Fixture
cd "$WORKLOG_REPO"
git init -q --bare --initial-branch=main "$TMP/remote.git"
git remote add origin "$TMP/remote.git"
git push -qu origin HEAD:main

task() {
  cat <<TASK
---
slug: $1
kind: impl
status: blocked
project: none
last_updated: 2026-12-30
next_action: Waiting on fixture confirmation
---
## Context
$2

## Next
- [ ] Check the result
TASK
}
seed() {
  git add -- people
  local trailers="Worklog-Slug: $1"
  if [[ -n ${2:-} ]]; then
    trailers+=$'\n'"Worklog-PR: $2"
  fi
  git commit -qm "$1: seed" -m "$trailers"
  git push -q
}
clean() {
  test -z "$(git status --porcelain)"
  printf "git status --porcelain is empty\n"
}
expect() {
  local want=$1 actual=0
  shift
  "$@" > "$TMP/output" 2>&1 || actual=$?
  cat "$TMP/output"
  printf 'exit=%s expected=%s\n' "$actual" "$want"
  test "$actual" = "$want"
}
check_rename() {
  local old=$1 new=$2 before=$3
  test ! -e "people/fixture/active/$old.md"
  grep -Fx "slug: $new" "people/fixture/active/$new.md"
  grep -Fx 'status: blocked' "people/fixture/active/$new.md"
  grep -Fx 'next_action: Waiting on fixture confirmation' "people/fixture/active/$new.md"
  test "$(git rev-parse HEAD^)" = "$before"
  git log -1 --format='%B' --name-status
  git log -1 --format='%B' > "$TMP/message"
  grep -Fx "Worklog-Slug: $new" "$TMP/message"
  grep -Fx "Worklog-Previous-Slug: $old" "$TMP/message"
  grep -Fx 'Worklog-Status: blocked' "$TMP/message"
  clean
  worklog status --slug="$old" --format=json > "$TMP/status.json"
  python3 - "$TMP/status.json" "$old" "$new" <<'PY'
import json, sys
from pathlib import Path
raw, old, new = sys.argv[1:]
rows = json.loads(Path(raw).read_text())
assert any(row["slug"] == new and row["prev_slug"] == old and row["status"] == "blocked"
           for row in rows), rows
print(rows)
PY
}

case ${1:-all} in
all|empty)
  task solo-task 'A task with no inbound references.' > people/fixture/active/solo-task.md
  seed solo-task
  before=$(git rev-parse HEAD)
  expect 0 worklog refactor renamed-solo --rename=solo-task
  grep -F "No other files reference 'solo-task'." "$TMP/output"
  clean
  test "$(git rev-parse HEAD)" = "$before"
  expect 0 worklog refactor renamed-solo --rename=solo-task --apply
  check_rename solo-task renamed-solo "$before"
  test "$(git rev-parse '@{upstream}')" = "$(git rev-parse HEAD)"
  ;;
esac

case ${1:-all} in
all|references)
  task source-task 'Source context.' > people/fixture/active/source-task.md
  seed source-task 11
  mkdir -p people/second/active people/second/archive
  touch people/second/active/renamed-source.md
  expect 2 worklog refactor renamed-source --rename=source-task
  grep -F 'already has a file at people/second/active/renamed-source.md' "$TMP/output"
  rm people/second/active/renamed-source.md
  task peer-task 'See source-task, [[source-task]], [task](source-task.md), source-task-long and https://example.invalid/?task=source-task.' |
    sed '/^last_updated:/i\
parent_slug: source-task\
related:\
  - slug: source-task\
    note: Fixture dependency\
description: source-task
' > people/fixture/active/peer-task.md
  cat > people/second/archive/archived-peer.md <<'TASK'
---
slug: archived-peer
kind: impl
status: archived
next_action: —
last_updated: 2026-12-30
summary: Archived fixture
related: [{slug: "source-task", note: Fixture dependency}]
---
## Context
Archived 2026-12-30: Fixture.
Archived peer references [[source-task]].
TASK
  seed peer-task
  expect 2 env WORKLOG_NS=second worklog refactor rename-archived --rename=archived-peer
  grep -F 'is archived; only active tasks can be renamed' "$TMP/output"
  before=$(git rev-parse HEAD)
  expect 0 worklog refactor renamed-source --rename=source-task
  grep -F "2 file(s) reference 'source-task':" "$TMP/output"
  clean
  test "$(git rev-parse HEAD)" = "$before"

  touch keep-untracked.txt
  previous_hooks=$(git config --local --get core.hooksPath || true)
  mkdir -p "$TMP/reject-hooks"
  git_hook="$TMP/reject-hooks/commit-msg"
  git config core.hooksPath "$TMP/reject-hooks"
  cat > "$git_hook" <<'HOOK'
#!/usr/bin/env bash
echo "fixture commit refused" >&2
exit 1
HOOK
  chmod +x "$git_hook"
  expect 1 worklog refactor renamed-source --rename=source-task --apply
  grep -Fx "fixture commit refused" "$TMP/output"
  test "$(git status --porcelain)" = "?? keep-untracked.txt"
  git status --short
  test "$(git rev-parse HEAD)" = "$before"
  test -f people/fixture/active/source-task.md
  test ! -e people/fixture/active/renamed-source.md
  test -f keep-untracked.txt
  rm keep-untracked.txt
  if [[ -n "$previous_hooks" ]]; then
    git config core.hooksPath "$previous_hooks"
  else
    git config --unset core.hooksPath
  fi

  mkdir -p "$TMP/remote.git/hooks"
  cat > "$TMP/remote.git/hooks/pre-receive" <<'HOOK'
#!/usr/bin/env bash
echo "fixture push refused" >&2
exit 1
HOOK
  chmod +x "$TMP/remote.git/hooks/pre-receive"
  expect 1 worklog refactor renamed-source --rename=source-task --apply
  grep -F "git push origin HEAD:refs/heads/main" "$TMP/output"
  check_rename source-task renamed-source "$before"
  grep -Fx 'Worklog-PR: 11' "$TMP/message"
  test "$(git --git-dir="$TMP/remote.git" rev-parse main)" = "$before"
  peer=people/fixture/active/peer-task.md
  grep -Fx 'parent_slug: renamed-source' "$peer"
  grep -Fx '  - slug: renamed-source' "$peer"
  grep -Fx 'description: source-task' "$peer"
  grep -Fx 'related: [{slug: "renamed-source", note: Fixture dependency}]' people/second/archive/archived-peer.md
  grep -Fx 'Archived peer references [[renamed-source]].' people/second/archive/archived-peer.md
  grep -Fx 'See renamed-source, [[renamed-source]], [task](renamed-source.md), source-task-long and https://example.invalid/?task=source-task.' "$peer"

  local_commit=$(git rev-parse HEAD)
  expect 2 worklog refactor renamed-source --rename=source-task --apply
  test "$(git rev-parse HEAD)" = "$local_commit"
  clean
  rm "$TMP/remote.git/hooks/pre-receive"
  git push origin HEAD:refs/heads/main
  test "$(git --git-dir="$TMP/remote.git" rev-parse main)" = "$local_commit"
  expect 2 worklog refactor renamed-source --rename=source-task --apply
  grep -F "no active file for old slug 'source-task'" "$TMP/output"
  test "$(git rev-parse HEAD)" = "$local_commit"
  clean
  git status --short --branch
  ;;
esac
