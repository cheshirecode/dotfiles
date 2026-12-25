#!/usr/bin/env bash
# bin/publish-public.sh when the two mains share no history after a common
# base (docs/decisions/two-upstreams-boundary.md): every private-side commit
# carries the work identity, nothing is merged either way, and a commit counts
# as on the other side by tree sync point, patch-id or the cherry-pick -x line.
#   1. equal trees, a private-side copy whose patch differs from its public
#      original  -> nothing to publish, nothing incoming
#   2. --src HEAD with fetching on -> runs; HEAD is not a remote
#   3. a work commit is published re-authored; afterwards it is neither
#      offered again nor listed as incoming
#   4. a public commit copied with -x and a changed patch -> --incoming lists
#      it before the copy and not after; publishing never offers the copy
#   5. a pick that applies empty is already public by content -> skipped
#   6. a clean commit built on a private one -> the DRY RUN fails, names it,
#      and pushes nothing
#   7. patch-id matches one to one: add, drop, re-add against one add ->
#      the drop and the re-add are both published (runs before 6)
# Runs in a scratch repo with two local bare remotes and the real gate wired.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"

# Preflight, not a skip: the pre-push gate fails closed without gitleaks, so
# the seed push is rejected and the run degrades into misleading cascade
# FAILs. Fail once and name the real cause.
if ! command -v gitleaks >/dev/null 2>&1; then
  echo "environment incomplete: gitleaks missing — run bin/install-runtime-deps.sh" >&2
  exit 1
fi
TMP="$(mktemp -d "${TMPDIR:-/tmp}/publish-nsh.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
unset GIT_AUTHOR_EMAIL GIT_COMMITTER_EMAIL GIT_AUTHOR_NAME GIT_COMMITTER_NAME
export GIT_CONFIG_GLOBAL="$TMP/gitconfig" GIT_CONFIG_NOSYSTEM=1
git config --global user.email 1631630+cheshirecode@users.noreply.github.com
git config --global user.name cheshireCode
git config --global init.defaultBranch main

git init -q --bare "$TMP/origin.git"; git init -q --bare "$TMP/github.git"
git init -q "$TMP/w" && cd "$TMP/w" || exit 1
mkdir -p bin/git-hooks
cp "$REPO/bin/leak-guard.sh" "$REPO/bin/publish-public.sh" "$REPO/bin/push-identity.sh" bin/
cp "$REPO/bin/git-hooks/pre-push" bin/git-hooks/
cp "$REPO/.gitconfig.cheshireCode" .
git add -A && git -c core.hooksPath=/dev/null commit -q -m seed
git remote add origin "$TMP/origin.git"; git remote add github "$TMP/github.git"
git config remote.origin.dotfiles-private true
git config core.hooksPath bin/git-hooks
git push -q origin main && git push -q github main 2>/dev/null
git clone -q "$TMP/github.git" "$TMP/side"
# Every private-side commit from here on carries the work identity.
# Placeholder address; the real one lives only in machine config.
git config user.email dev@corp-example.invalid && git config user.name "Dev Work"

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }
commit() { printf '%b' "$2" > "$1"; git add "$1"; git -c core.hooksPath=/dev/null commit -q -m "$3"; git push -q origin main; }
side() { ( cd "$TMP/side" && git pull -q --ff-only origin main && printf '%b' "$2" > "$1" && git add "$1" &&
  git -c core.hooksPath=/dev/null commit -q -m "$3" && git push -q origin main ); }
pub() { git --git-dir="$TMP/github.git" rev-parse main; }
publish() { OUT=$(bin/publish-public.sh "$@" 2>&1); RC=$?; }
sha_of() { git log -1 --format=%H --grep="^$1\$" github/main; }
LEAK=ideogram   # pragma: allowlist owner

# 1. The public side gains g1; the private side gains a1, and a copy of g1
#    made in two steps, so neither step has g1's patch-id. a1 is published by
#    hand as a re-authored pick. The trees are now equal; nothing is offered.
side g.md 'gamma\nline2\n' "add g1"
git fetch -q github
commit a.md 'alpha\n' "add a1"
commit g.md 'gamma\n' "copy g1, part 1"
commit g.md 'gamma\nline2\n' "copy g1, part 2"
( cd "$TMP/side" && git pull -q --ff-only origin main && printf 'alpha\n' > a.md && git add a.md &&
  git -c core.hooksPath=/dev/null commit -q -m "add a1" && git push -q origin main )
git fetch -q github
[ "$(git rev-parse "main^{tree}")" = "$(git rev-parse "github/main^{tree}")" ] || note "fixture: trees differ after setup 1"
tip="$(pub)"
publish --no-fetch
[ "$RC" = 0 ] || note "equal trees: dry run exited $RC: $OUT"
grep -q 'copy g1' <<<"$OUT" && note "equal trees: a copy behind the sync point was offered: $OUT"
grep -q 'nothing' <<<"$OUT" || note "equal trees: did not report nothing to do: $OUT"
publish --no-fetch --incoming
[ "$RC" = 0 ] || note "equal trees: --incoming exited $RC: $OUT"
grep -q 'add g1\|add a1' <<<"$OUT" && note "equal trees: --incoming listed a commit behind the sync point: $OUT"
publish --no-fetch --apply
[ "$(pub)" = "$tip" ] || note "equal trees: --apply pushed: $OUT"

# 2. --src HEAD with fetching on: HEAD is a ref, not a remote to fetch.
publish --src HEAD
[ "$RC" = 0 ] || note "--src HEAD exited $RC: $OUT"

# 3. A work commit is published re-authored, then is settled both ways.
commit b.md 'beta\n' "add b1"
publish --apply
[ "$RC" = 0 ] || note "publishing b1 exited $RC: $OUT"
grep -q 'pick .*add b1' <<<"$OUT" || note "b1 was not planned as a pick: $OUT"
git fetch -q github
git cat-file -e github/main:b.md 2>/dev/null || note "b1 was not published"
grep -q corp-example <<<"$(git log --format='%ae %ce' github/main)" && note "the work identity reached the public history"
publish --no-fetch
grep -q 'add b1' <<<"$OUT" && note "b1 was offered again after publishing: $OUT"
publish --no-fetch --incoming
grep -q 'add b1' <<<"$OUT" && note "the published copy of b1 was listed as incoming: $OUT"

# 4. A public commit is listed incoming until a -x copy lands, even when the
#    copy's patch differs from the original.
side h.md 'eta\n' "add h1"
git fetch -q github
publish --no-fetch --incoming
grep -q 'add h1' <<<"$OUT" || note "--incoming did not list a public-only commit: $OUT"
git -c core.hooksPath=/dev/null cherry-pick -x "$(sha_of 'add h1')" >/dev/null
printf 'eta, resolved\n' > h.md; git add h.md
git -c core.hooksPath=/dev/null commit -q --amend --no-edit --reset-author; git push -q origin main
[ "$(git log -1 --format=%ae)" = dev@corp-example.invalid ] || note "fixture: the copy is not under the work identity"
publish --no-fetch --incoming
grep -q 'add h1' <<<"$OUT" && note "--incoming listed a public commit already copied with -x: $OUT"
publish --no-fetch
grep -q 'add h1' <<<"$OUT" && note "the -x copy of a public commit was offered for publishing: $OUT"

# 5. Public changes s.md from x to w,x,y; private changes it from x to x,y.
#    Different patches, but the pick applies empty: skipped, not a conflict.
side s.md 'x\n' "add s"
git fetch -q github
git -c core.hooksPath=/dev/null cherry-pick -x "$(sha_of 'add s')" >/dev/null
git -c core.hooksPath=/dev/null commit -q --amend --no-edit --reset-author; git push -q origin main
side s.md 'w\nx\ny\n' "wrap s"
git fetch -q github
commit s.md 'x\ny\n' "extend s"
tip="$(pub)"
publish --no-fetch --apply
[ "$RC" = 0 ] || note "an empty pick exited $RC: $OUT"
grep -q 'CONFLICT' <<<"$OUT" && note "an empty pick was reported as a conflict: $OUT"
grep -q 'extend s' <<<"$OUT" || note "the empty pick was not named: $OUT"
[ "$(pub)" = "$tip" ] || note "an empty pick pushed a commit"

# 7. Patch-id matches one to one. Public adds q once; the private side adds,
#    drops and re-adds it. One add matches; the drop and the re-add are both
#    published, so q is still on the public tree afterwards.
side q.md 'q\n' "add q"
git fetch -q github
commit q.md 'q\n' "add q"
git rm -q q.md && git -c core.hooksPath=/dev/null commit -q -m "drop q" && git push -q origin main
commit q.md 'q\n' "re-add q"
publish --no-fetch --apply
[ "$RC" = 0 ] || note "one-to-one: publish exited $RC: $OUT"
grep -q 'pick .*re-add q' <<<"$OUT" || note "one-to-one: the re-add was matched to the single public add: $OUT"
git fetch -q github
git cat-file -e github/main:q.md 2>/dev/null || note "one-to-one: q was dropped from the public tree"
tip="$(pub)"

# 6. A clean commit that edits a private file cannot apply. The dry run tries
#    the picks too, so it fails and names it; nothing is pushed either way.
commit p.md "org $LEAK-ai\n" "add private notes"
commit p.md "org $LEAK-ai\nmore\n" "touch notes"
publish --no-fetch
[ "$RC" = 1 ] || note "a dry run with a conflicting pick exited $RC, want 1: $OUT"
grep -q 'CONFLICT .*touch notes' <<<"$OUT" || note "the dry run did not name the conflicting commit: $OUT"
[ "$(pub)" = "$tip" ] || note "a conflicted dry run pushed"
publish --no-fetch --apply
[ "$RC" = 1 ] || note "a conflicting --apply exited $RC, want 1"
[ "$(pub)" = "$tip" ] || note "a conflicted --apply pushed"
[ "$(git worktree list | wc -l)" -eq 1 ] || note "the scratch worktree was left behind: $(git worktree list | tail -n +2)"

[ "$fails" -eq 0 ] || exit 1
echo "ok: publish-public needs no shared history: sync point, patch-id and -x settle both directions; the dry run tries every pick"
