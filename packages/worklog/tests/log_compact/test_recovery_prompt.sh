#!/usr/bin/env bash
set -euo pipefail
WORKLOG_BIN="$(cd "$(dirname "$0")/../../bin" && pwd)"
TEMP="$(mktemp -d)"
trap 'rm -rf "$TEMP"' EXIT
export GIT_AUTHOR_NAME=Tester GIT_AUTHOR_EMAIL=tester@example.invalid
export GIT_COMMITTER_NAME=Tester GIT_COMMITTER_EMAIL=tester@example.invalid

git init -q --bare --initial-branch=main "$TEMP/origin"
git clone -q "$TEMP/origin" "$TEMP/source"
cd "$TEMP/source"
printf 'before\n' > state
git add state
git commit -qm before
safety="$(git rev-parse HEAD)"
git tag -a pre-compact-fixture -m 'fixture safety tag'
printf 'after\n' > state
git commit -qam after
git push -q origin HEAD:main refs/tags/pre-compact-fixture

git clone -q "$TEMP/origin" "$TEMP/recovering"
cd "$TEMP/recovering"
export WORKLOG_REPO="$PWD"
recover() {
  local output command
  output="$("$WORKLOG_BIN/post-rewrite-prompt.sh")"
  command="$(sed -n 's/^- Recovery if anything looks corrupted: `\(.*\)`\.$/\1/p' <<< "$output")"
  [[ -n "$command" ]]
  bash -c "$command"
  [[ "$(git rev-parse HEAD)" == "$safety" ]]
  grep -qx before state
}

recover
git reset -q --hard origin/main
git push -q origin "$safety:refs/heads/pre-compact-fixture-snapshot"
recover
echo 'recovery prompt restored the original tree via both safety refs'
