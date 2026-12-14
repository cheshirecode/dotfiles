#!/usr/bin/env bash
# bin/publish-public.sh: publish only clean commits from the private branch.
#   1. not diverged, all clean -> fast-forward: the SAME hashes, no copies
#   2. a private commit lands  -> it stays back; a later clean one is
#                                 cherry-picked; the private content never
#                                 reaches the public tree
#   3. rerun                   -> nothing to do (patch-id sees the copy)
#   4. clean commit built on a private one -> conflict, nothing pushed
#   5. dry run                 -> never pushes
#   6. public merged back into main -> fast-forward to main's tip
#   7. work-identity commit, clean content -> cherry-picked and re-authored
#                                 to the tracked public identity
#   8. public merged back by the work identity, then a clean commit -> the
#                                 published original is not offered again;
#                                 the new commit is picked, not fast-forwarded
#   9. public PR merged back by the work identity over an unpublished clean
#                                 commit -> that commit is picked, not dropped
# Runs in a scratch repo with two local bare remotes and the real gate wired.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/publish-public.XXXXXX")"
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

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }
commit() { printf '%s\n' "$2" > "$1"; git add "$1"; git -c core.hooksPath=/dev/null commit -q -m "$3"; git push -q origin main; }
pub() { git --git-dir="$TMP/github.git" rev-parse main; }
publish() { OUT=$(bin/publish-public.sh "$@" 2>&1); RC=$?; }
LEAK=ideogram   # pragma: allowlist owner

# 1. Not diverged: fast-forward, same hashes.
commit a.md "alpha" "add alpha"
commit b.md "beta" "add beta"
publish --apply
[ "$RC" = 0 ] || note "clean fast-forward exited $RC: $OUT"
[ "$(pub)" = "$(git rev-parse main)" ] || note "public main is not the private tip: the clean run was copied, not fast-forwarded"

# 5. Dry run: plans, never pushes.
commit c.md "gamma" "add gamma"
before="$(pub)"
publish
grep -q 'ff .*add gamma' <<<"$OUT" || note "dry run did not plan the fast-forward"
[ "$(pub)" = "$before" ] || note "dry run pushed"

# 6. Public got ahead (a PR merged on GitHub) and main merged it back: still a
#    fast-forward, to main's own tip. The merge is the tip and git cherry lists
#    no merges, so the last clean commit it offers (gamma, from before the
#    merge) is not a descendant of the public tip.
git clone -q "$TMP/github.git" "$TMP/side"
( cd "$TMP/side" && printf 'pr\n' > e.md && git add e.md &&
  git -c core.hooksPath=/dev/null commit -q -m "add pr work" && git push -q origin main )
git fetch -q github
git -c core.hooksPath=/dev/null merge -q --no-edit github/main && git push -q origin main
publish --apply
[ "$RC" = 0 ] || note "publish after merging public back exited $RC: $OUT"
[ "$(pub)" = "$(git rev-parse main)" ] || note "public main is not the private tip after a merge-back: $OUT"

# 9. A PR lands on public main while main holds an unpublished clean commit,
#    and the work identity merges it back. The merge cannot be published, and
#    the clean commit before it is cherry-picked, not dropped.
commit i.md "iota" "add iota"
( cd "$TMP/side" && git pull -q --no-rebase origin main && printf 'pr2\n' > e2.md && git add e2.md &&
  git -c core.hooksPath=/dev/null commit -q -m "add pr2 work" && git push -q origin main )
git fetch -q github
git config user.email dev@corp-example.invalid && git config user.name "Dev Work"
git -c core.hooksPath=/dev/null merge -q --no-ff --no-edit github/main && git push -q origin main
git config --unset user.email; git config --unset user.name
publish --apply
[ "$RC" = 0 ] || note "publish after a work-identity merge of a public PR exited $RC: $OUT"
git fetch -q github
git cat-file -e github/main:i.md 2>/dev/null || note "the clean commit before a work-identity merge was dropped: $OUT"
grep -q corp-example <<<"$(git log --format='%ae %ce' github/main)" && note "the work-identity merge reached the public history"

# 8. The round trip in docs/decisions/two-upstreams-boundary.md. A work-identity
#    commit is published as a re-authored copy; public main is then merged
#    back into main by the work identity; main gains a clean commit. The
#    original is not offered again (its copy is on public main, which is now
#    an ancestor of main, so git cherry alone would offer it), and the new
#    commit is cherry-picked: fast-forwarding to it would carry the merge and
#    the original, both work identities, to the public history.
git config user.email dev@corp-example.invalid && git config user.name "Dev Work"
commit z.md "zeta" "add zeta"
publish --apply
[ "$RC" = 0 ] || note "publishing zeta before the merge-back exited $RC: $OUT"
git fetch -q github
git -c core.hooksPath=/dev/null merge -q --no-ff --no-edit github/main && git push -q origin main
git config --unset user.email; git config --unset user.name
commit f.md "eta" "add eta"
publish --apply
[ "$RC" = 0 ] || note "publish after a work-identity merge-back exited $RC: $OUT"
grep -q 'add zeta' <<<"$OUT" && note "the published original was offered again after the merge-back: $OUT"
grep -q 'pick .*add eta' <<<"$OUT" || note "the commit after the merge-back was not planned as a pick: $OUT"
git fetch -q github
git cat-file -e github/main:f.md 2>/dev/null || note "the commit after the merge-back was not published"
grep -q corp-example <<<"$(git log --format='%ae %ce' github/main)" && note "the merge-back carried the work identity to the public history"

# 2. A private commit stays back; the clean one after it is cherry-picked.
commit p.md "org $LEAK-ai" "add private notes"
commit d.md "delta" "add delta"
publish --apply
[ "$RC" = 0 ] || note "publish around a private commit exited $RC: $OUT"
grep -q 'PRIVATE .*add private notes' <<<"$OUT" || note "the private commit was not classified PRIVATE"
git fetch -q github
git cat-file -e github/main:d.md 2>/dev/null || note "the clean commit after the private one was not published"
git cat-file -e github/main:p.md 2>/dev/null && note "the private commit's content reached the public tree"
grep -q 'add private notes' <<<"$(git log --format=%s github/main)" && note "the private commit reached the public history"
git cat-file -e github/main:c.md 2>/dev/null || note "the clean commit before the private one was not published"

# 3. Rerun: patch-id recognises the cherry-picked copy.
tip="$(pub)"
publish --apply
grep -q 'nothing' <<<"$OUT" || note "rerun did not report nothing to do: $OUT"
[ "$(pub)" = "$tip" ] || note "rerun pushed again"

# 7. The canonical side commits with a work identity. A clean commit made that
#    way is cherry-picked and re-authored to the tracked public identity, and
#    the pick is committed by it too, though the local config is the work one.
#    Placeholder address; the real one lives only in machine config.
PUBID=1631630+cheshirecode@users.noreply.github.com
git config user.email dev@corp-example.invalid && git config user.name "Dev Work"
commit w.md "omega" "add omega"
publish --apply
[ "$RC" = 0 ] || note "publishing a work-identity commit exited $RC: $OUT"
grep -q 'pick .*add omega' <<<"$OUT" || note "the work-identity commit was not planned as a pick: $OUT"
git fetch -q github
git cat-file -e github/main:w.md 2>/dev/null || note "the work-identity commit's content was not published"
ids="$(git log -1 --format='%an <%ae> | %cn <%ce>' github/main)"
[ "$ids" = "cheshireCode <$PUBID> | cheshireCode <$PUBID>" ] || note "published commit carries '$ids', not the public identity"
grep -q corp-example <<<"$(git log --format='%ae %ce' github/main)" && note "the work identity reached the public history"
git config --unset user.email; git config --unset user.name
tip="$(pub)"

# 4. A clean commit that edits the private file cannot apply: nothing pushed.
commit p.md "org $LEAK-ai and more" "extend private notes"
printf 'x\n' >> p.md; git add p.md; git -c core.hooksPath=/dev/null commit -q -m "touch notes"; git push -q origin main
publish --apply
[ "$RC" = 1 ] || note "a conflicting cherry-pick exited $RC, want 1"
grep -q 'CONFLICT .*touch notes' <<<"$OUT" || note "the conflicting commit was not named: $OUT"
[ "$(pub)" = "$tip" ] || note "a conflicted run still pushed"
[ "$(git worktree list | wc -l)" -eq 1 ] || note "the scratch worktree was left behind: $(git worktree list | tail -n +2)"

[ "$fails" -eq 0 ] || exit 1
echo "ok: publish-public fast-forwards when it can, keeps private commits back, cherry-picks after them, and pushes nothing on conflict"
