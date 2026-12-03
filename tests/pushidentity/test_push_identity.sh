#!/usr/bin/env bash
# bin/push-identity.sh: a push to a URL under a configured prefix must carry
# only allowed identities (author AND committer); other destinations are not
# checked; --install wires clones that match and never replaces a foreign hook.
# Scratch repos and bare remotes only; global and system config are sandboxed.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/push-identity.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
unset GIT_AUTHOR_EMAIL GIT_COMMITTER_EMAIL GIT_AUTHOR_NAME GIT_COMMITTER_NAME PUSH_IDENTITY_NO_HOOK
export GIT_CONFIG_GLOBAL="$TMP/gitconfig" GIT_CONFIG_NOSYSTEM=1
WORK=dev@work-example.invalid
ALIAS=42-dev@users.noreply.gitlab.example
OTHER=someone@elsewhere.invalid
git config --global init.defaultBranch main
git config --global user.name dev
git config --global user.email "$WORK"
git config --global --add "pushidentity.$TMP/ns/.allow" "$WORK"
git config --global --add "pushidentity.$TMP/ns/.allow" "$ALIAS"

mkdir -p "$TMP/ns" "$TMP/pub" "$TMP/roots"
git init -q --bare "$TMP/ns/r.git"; git init -q --bare "$TMP/pub/r.git"
git init -q "$TMP/roots/w" && cd "$TMP/roots/w" || exit 1
git remote add origin "$TMP/ns/r.git"; git remote add pub "$TMP/pub/r.git"

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }
# --no-verify: these stand for commits made elsewhere; case 8 covers the
# commit-time refusal itself.
c() { git -c user.email="$1" -c committer.email="${2:-$1}" commit -q --no-verify --allow-empty -m "$3"; }
tip() { git --git-dir="$1" rev-parse -q --verify main 2>/dev/null; }

# 0. --install wires this clone (its origin matches the rule) and is idempotent.
out="$(bash "$REPO/bin/push-identity.sh" --install "$TMP/roots" 2>&1)"
grep -q "installed .*w/.git/hooks/pre-push" <<<"$out" || note "--install did not wire a matching clone: $out"
out="$(bash "$REPO/bin/push-identity.sh" --install "$TMP/roots" 2>&1)"
grep -q installed <<<"$out" && note "--install rewired a clone it had already wired"

# 1. Allowed identity: push lands.
c "$WORK" "" "work"
git push -q origin main 2>/dev/null || note "a push under the allowed work identity was refused"
[ "$(tip "$TMP/ns/r.git")" = "$(git rev-parse main)" ] || note "allowed push did not land"

# 2. Disallowed author: refused, remote unchanged, offender named.
before="$(tip "$TMP/ns/r.git")"
c "$OTHER" "" "other"
out="$(git push origin main 2>&1)" && note "a push carrying $OTHER was accepted"
[ "$(tip "$TMP/ns/r.git")" = "$before" ] || note "a refused push still moved the remote"
grep -q "$OTHER" <<<"$out" || note "the refusal did not name $OTHER: $out"
git reset -q --hard HEAD~1

# 3. Allowed author, disallowed committer: still refused.
c "$WORK" "$OTHER" "committer only"
git push -q origin main 2>/dev/null && note "a disallowed committer was accepted under an allowed author"
git reset -q --hard HEAD~1

# 4. The second allowed address (the forge alias) is accepted.
c "$ALIAS" "" "alias"
git push -q origin main 2>/dev/null || note "a push under the allowed alias was refused"

# 5. A destination no rule covers is not checked.
c "$OTHER" "" "elsewhere"
git push -q pub main 2>/dev/null || note "a push to an unruled remote was checked"

# 6. Bypass once.
PUSH_IDENTITY_NO_HOOK=1 git push -q origin main 2>/dev/null || note "PUSH_IDENTITY_NO_HOOK=1 did not bypass"

# 7. A foreign pre-push is left alone.
git init -q "$TMP/roots/x" && git -C "$TMP/roots/x" remote add origin "$TMP/ns/x.git"
printf '#!/bin/sh\nexit 0\n' > "$TMP/roots/x/.git/hooks/pre-push"
out="$(bash "$REPO/bin/push-identity.sh" --install "$TMP/roots" 2>&1)"
grep -q 'exit 0' "$TMP/roots/x/.git/hooks/pre-push" && ! grep -q push-identity "$TMP/roots/x/.git/hooks/pre-push" ||
  note "--install replaced a foreign pre-push hook"
grep -q "x/.git/hooks/pre-push exists and is not ours" <<<"$out" || note "--install did not report the foreign hook: $out"

# 8. Commit time: a ruled repo commits with an allowed identity or not at all.
cd "$TMP/roots/w" || exit 1
grep -q push-identity .git/hooks/pre-commit 2>/dev/null || note "--install did not wire a pre-commit hook"
before="$(git rev-parse HEAD)"
git -c user.email="$OTHER" commit -q --allow-empty -m "must not exist" 2>/dev/null &&
  note "a commit under $OTHER was created in a ruled repo"
GIT_COMMITTER_EMAIL="$OTHER" git commit -q --allow-empty -m "bad committer" 2>/dev/null &&
  note "a commit with a disallowed committer was created in a ruled repo"
[ "$(git rev-parse HEAD)" = "$before" ] || { note "HEAD moved after refused commits"; git reset -q --hard "$before"; }
git commit -q --allow-empty -m "work commit" 2>/dev/null || note "a commit under the allowed work identity was refused"
out="$(GIT_AUTHOR_EMAIL="$OTHER" bash "$REPO/bin/push-identity.sh" --commit 2>&1)" && note "--commit passed $OTHER in a ruled repo"
grep -q "$OTHER" <<<"$out" || note "--commit refusal did not name $OTHER: $out"

# 9. A repo no rule covers is not checked at commit time.
git init -q "$TMP/free"
( cd "$TMP/free" && GIT_AUTHOR_EMAIL="$OTHER" bash "$REPO/bin/push-identity.sh" --commit >/dev/null 2>&1 ) ||
  note "--commit refused in a repo with no ruled remote"

[ "$fails" -eq 0 ] || exit 1
echo "ok: push-identity refuses disallowed authors and committers under a ruled prefix, allows the listed addresses, skips other remotes, and installs without clobbering"
