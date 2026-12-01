#!/usr/bin/env bash
# Refuse a push whose new commits carry an identity the destination does not
# allow. Rules are git config, machine-local, keyed by push-URL prefix:
#
#   [pushidentity "https://gitlab.com/<namespace>/"]
#       allow = you@work.example
#       allow = 123-you@users.noreply.gitlab.com
#
# A push to a URL no rule's prefix matches is not checked: there the tree's
# .envrc decides the identity. Every author AND committer address of every
# commit the remote lacks must be allowed.
#
#   push-identity.sh <remote> <url>     pre-push hook mode (ref lines on stdin)
#   push-identity.sh --install [root]   add a pre-push hook calling this script
#                                       to each clone under root (default
#                                       $PUSH_IDENTITY_ROOTS, else /workspace)
#                                       whose remotes match a rule. Never
#                                       replaces a hook it did not write.
#
# Bypass once: PUSH_IDENTITY_NO_HOOK=1. Exit 0 ok, 1 refused, 2 usage.

set -uo pipefail

SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/$(basename "${BASH_SOURCE[0]}")"
MARK="# push-identity hook (dotfiles bin/push-identity.sh)"
ZERO=0000000000000000000000000000000000000000

# rules: "<prefix>\t<email>" lines from every config level
rules() {
  git config --get-regexp '^pushidentity\..*\.allow$' 2>/dev/null |
    while read -r key val; do
      p="${key#pushidentity.}"; p="${p%.allow}"
      [ -n "$p" ] && [ -n "$val" ] && printf '%s\t%s\n' "$p" "$val"
    done
}

if [ "${1:-}" = "--install" ]; then
  roots="${2:-${PUSH_IDENTITY_ROOTS:-/workspace}}"
  prefixes="$(rules | cut -f1 | sort -u)"
  [ -n "$prefixes" ] || { echo "push-identity: no pushidentity rules configured; nothing to install"; exit 0; }
  for d in "$roots"/*/; do
    d="${d%/}"
    [ -d "$d/.git" ] || continue   # a worktree (.git file) shares its main clone's hooks
    urls="$(git -C "$d" remote -v 2>/dev/null | awk '{print $2}' | sort -u)"
    hit=0
    while IFS= read -r p; do
      while IFS= read -r u; do case "$u" in "$p"*) hit=1 ;; esac; done <<<"$urls"
    done <<<"$prefixes"
    [ "$hit" = 1 ] || continue
    hook="$d/.git/hooks/pre-push"
    if [ -e "$hook" ]; then
      grep -qF "push-identity" "$hook" 2>/dev/null && continue
      echo "push-identity: $hook exists and is not ours; call $SELF from it by hand" >&2
      continue
    fi
    mkdir -p "$d/.git/hooks"
    printf '#!/usr/bin/env bash\n%s\nexec "%s" "$@"\n' "$MARK" "$SELF" > "$hook"
    chmod 0755 "$hook"
    echo "push-identity: installed $hook"
  done
  exit 0
fi

[ "${PUSH_IDENTITY_NO_HOOK:-0}" = "1" ] && { cat >/dev/null; exit 0; }
[ "$#" -ge 2 ] || { echo "usage: push-identity.sh <remote> <url> | --install [root]" >&2; exit 2; }
REMOTE="$1" URL="$2"

allowed="$(rules | while IFS="$(printf '\t')" read -r p e; do
  case "$URL" in "$p"*) printf '%s\n' "$e" ;; esac
done)"
if [ -z "$allowed" ]; then cat >/dev/null; exit 0; fi

bad=""
while read -r _lref lsha _rref rsha; do
  [ -n "${lsha:-}" ] || continue      # blank line from an empty here-string
  [ "$lsha" = "$ZERO" ] && continue
  if [ "$rsha" = "$ZERO" ] || ! git cat-file -e "$rsha^{commit}" 2>/dev/null; then
    revs=("$lsha" --not "--remotes=$REMOTE")
  else
    revs=("$rsha..$lsha")
  fi
  while IFS=' ' read -r sha ae ce; do
    for a in "$ae" "$ce"; do
      grep -qixF -- "$a" <<<"$allowed" || bad="$bad  $sha $a"$'\n'
    done
  done < <(git log --format='%h %ae %ce' "${revs[@]}")
done

if [ -n "$bad" ]; then
  echo "push-identity: $URL accepts only these commit identities:" >&2
  printf '  %s\n' $allowed >&2
  echo "  and these commits carry others (author or committer):" >&2
  printf '%s' "$bad" | sort -u >&2
  echo "  Fix the identity (git config --local user.email, or the tree's .envrc)" >&2
  echo "  and re-commit. Bypass once: PUSH_IDENTITY_NO_HOOK=1" >&2
  exit 1
fi
exit 0
