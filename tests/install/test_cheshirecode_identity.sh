#!/usr/bin/env bash
# The cheshireCode identity must apply from any checkout and never to a repo
# owned by someone else.
#
# Asserts four things separately: the identity file is linked into $DEST,
# .gitconfig names no checkout path, the include resolves for every owner URL
# form (git's glob is case-sensitive and treats the scp colon and https slash
# differently), and it leaks onto none of the foreign forms.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/install-identity.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
DEST="$TMP/home"
mkdir -p "$DEST"
# Exercise the installer's normal Git config lookup within the fixture home.
unset GIT_CONFIG_GLOBAL
export HOME="$DEST" XDG_CONFIG_HOME="$TMP/xdg" GIT_CONFIG_NOSYSTEM=1

out="$(cd "$REPO" && env CODER_SYMLINK_DIR="$DEST" HOOK_BIN_DIR="$TMP/hookbin" \
  LOCAL_START_DIR="$TMP/no-start-hooks" PUSH_IDENTITY_ROOTS="$TMP/no-roots" \
  DOTFILES_NO_APT=1 DOTFILES_NO_ECR_LOGIN=1 DOTFILES_NO_IMPECCABLE=1 bash install.sh 2>&1)"

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

# 1. The installer must put the identity file where .gitconfig looks for it.
# Removing its skip-list entry is the kind of change that silently stops
# happening, and no identity assertion below can tell that apart from a bad
# include pattern.
if [ ! -e "$DEST/.gitconfig.cheshireCode" ]; then
  note ".gitconfig.cheshireCode does not resolve in \$DEST after install"
fi

# 2. .gitconfig must not name a checkout path. Each machine has a different
# one, so a literal path here is loaded on one machine and dangling on the rest.
if grep -nE '^\s*path\s*=\s*~?/?\.?[^ ]*dotfiles/' "$REPO/.gitconfig" \
   | grep -v '^\s*#' | grep -q .; then
  note ".gitconfig names a dotfiles checkout path; it must use a \$HOME-relative name"
fi

# 3. The identity must resolve for a repo owned by cheshirecode, in BOTH remote
# URL forms, and from the OWNED-identity file — not the fallback. git's glob is
# case-sensitive and treats the scp-style colon and the https slash
# differently, so one pattern cannot cover both.
identity_for() { # identity_for <url>
  local url="$1" repo="$TMP/probe"
  rm -rf "$repo"; mkdir -p "$repo"
  git -C "$repo" init -q .
  git -C "$repo" remote add origin "$url"
  git -C "$repo" config --show-origin --get user.email 2>/dev/null
}

want="1631630+cheshirecode@users.noreply.github.com"

# check <url> <origin-basename> <label>: the value must equal the pinned
# identity AND come from the expected file. Under the personal-fallback
# posture the fallback and the pinned identity carry the same value, so the
# origin is the only observable that tells an includeIf match apart from a
# fallthrough.
check() {
  local got origin value
  got="$(identity_for "$1")"
  origin="${got%%$'\t'*}"
  value="${got#*$'\t'}"
  case "$origin" in
    */"$2") ;;
    *) note "$3: identity came from '${origin:-none}', expected $2" ;;
  esac
  [ "$value" = "$want" ] || note "$3: identity was '${value:-none}', expected $want"
}

for url in \
  'git@gh-cheshirecode:cheshirecode/dotfiles.git' \
  'git@github.com:cheshirecode/dotfiles.git' \
  'https://github.com/cheshirecode/dotfiles.git'
do
  check "$url" .gitconfig.cheshireCode "cheshirecode-owned $url"
done

# 4. Foreign owners resolve to the PERSONAL fallback: the posture is
# personal-by-default, and any other identity is declared by that tree's
# .envrc. The leak assertion is therefore origin-based — a foreign URL must
# never originate from .gitconfig.cheshireCode, because an includeIf glob
# leak (an SSH host alias carrying a third party's owner, say) would show up
# there even though the value is indistinguishable from the fallback. The
# foreign owners below are placeholders on purpose: no real account name
# other than cheshirecode belongs in this repo.
for url in \
  'git@gh-cheshirecode:other-owner/dotfiles.git' \
  'git@github.com:other-owner/dotfiles.git' \
  'https://github.com/another-org/project.git'
do
  check "$url" .gitconfig.local "foreign-owner $url"
done

if ! printf '%s\n' "$out" | grep -q 'Dotfiles installation complete.'; then
  note "installer did not reach its last line"
fi

if [ "$fails" -ne 0 ]; then
  echo "--- installer output ---"
  printf '%s\n' "$out" | tail -15
  exit 1
fi
echo "ok: cheshireCode identity linked, resolves for both URL forms, leaks nowhere"
