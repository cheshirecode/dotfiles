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

# --help / -h must work outside a vault without WORKLOG_REPO.
for flag in --help -h; do
  (
    cd "$TEMP"
    unset WORKLOG_REPO
    "$WORKLOG_BIN/post-rewrite-prompt.sh" "$flag" >/dev/null
  ) || { echo "FAIL: post-rewrite-prompt.sh $flag required vault" >&2; exit 1; }
done

# Space-separated --reason <text> must work both alone and with explicit tag.
out="$(WORKLOG_REPO="$PWD" "$WORKLOG_BIN/post-rewrite-prompt.sh" --reason "space reason")"
grep -q "(space reason)" <<< "$out"

out="$(WORKLOG_REPO="$PWD" "$WORKLOG_BIN/post-rewrite-prompt.sh" pre-compact-fixture --reason "tag before reason")"
grep -q "(tag before reason)" <<< "$out"
grep -q "tag:    pre-compact-fixture" <<< "$out"

out="$(WORKLOG_REPO="$PWD" "$WORKLOG_BIN/post-rewrite-prompt.sh" --reason "reason before tag" pre-compact-fixture)"
grep -q "(reason before tag)" <<< "$out"
grep -q "tag:    pre-compact-fixture" <<< "$out"

if WORKLOG_REPO="$PWD" "$WORKLOG_BIN/post-rewrite-prompt.sh" --reason >/dev/null 2>&1; then
  echo "FAIL: --reason without value should exit non-zero" >&2
  exit 1
fi

echo 'recovery prompt restored the original tree via both safety refs'
