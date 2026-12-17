#!/usr/bin/env bash
# Publish the clean commits of the private canonical branch to the public
# remote, and list what the public remote holds that the source lacks. See
# docs/decisions/two-upstreams-boundary.md.
#
#   publish-public.sh             dry run: classify, try every pick, print the plan
#   publish-public.sh --apply     the same, then push the result
#   publish-public.sh --incoming  list the public commits the source lacks
#
# Options: --src <ref> (default origin/main), --remote <name> (default github),
#          --no-fetch.
#
# The two mains share no history after a common base, so a commit counts as
# already on the other side by content, never by hash:
#   1. sync point: the newest source commit (first-parent) whose tree equals
#      a public commit's tree; nothing up to that pair is compared
#   2. patch-id after the sync point, one to one, both ways
#   3. a source commit's "(cherry picked from commit <public sha>)" line
#   4. a commit that applies empty on the other side's tip
# Of the source commits left, oldest first:
#   - While the public tip is an ancestor of the source, fast-forward through
#     the leading run of clean commits. Same hashes, no divergence.
#   - Otherwise cherry-pick each clean commit onto the public tip. One whose
#     content is clean but whose identity is not public is re-authored to the
#     identity in the tracked .gitconfig.cheshireCode. Every pick is
#     committed by that identity.
#   - A private commit, or a merge, is never published.
# Every pick is built in a scratch worktree on every run, the dry run
# included: a conflicting pick (a clean commit that builds on a private one)
# fails the run and nothing is pushed. The push goes through the normal
# pre-push gate, which scans it again.
#
# Exit: 0 published, planned or nothing to do; 1 refused or conflicted;
# 2 usage or setup error.

set -uo pipefail

APPLY=0 INCOMING=0 SRC=origin/main REMOTE=github FETCH=1
while [ $# -gt 0 ]; do
  case "$1" in
    --apply) APPLY=1 ;;
    --incoming) INCOMING=1 ;;
    --src) SRC="${2:?--src needs a ref}"; shift ;;
    --remote) REMOTE="${2:?--remote needs a name}"; shift ;;
    --no-fetch) FETCH=0 ;;
    -h|--help) sed -n '2,34p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "publish-public: unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done

ROOT="$(git rev-parse --show-toplevel 2>/dev/null)" || { echo "publish-public: not in a git checkout" >&2; exit 2; }
cd "$ROOT" || exit 2
GUARD="$ROOT/bin/leak-guard.sh"
[ -x "$GUARD" ] || { echo "publish-public: $GUARD missing" >&2; exit 2; }
if [ "$(git config --bool --get "remote.$REMOTE.dotfiles-private" 2>/dev/null)" = true ]; then
  echo "publish-public: $REMOTE is marked private; refusing to treat it as the public remote" >&2
  exit 2
fi

# The remote the source tracks, if it is a remote-tracking ref: fetch that,
# not the text before the first slash (--src HEAD names no remote).
SRC_REMOTE=""
case "$(git rev-parse --symbolic-full-name "$SRC" 2>/dev/null)" in
  refs/remotes/*) SRC_REMOTE="$(git rev-parse --symbolic-full-name "$SRC")"; SRC_REMOTE="${SRC_REMOTE#refs/remotes/}"; SRC_REMOTE="${SRC_REMOTE%%/*}" ;;
esac
if [ "$FETCH" = 1 ]; then
  { [ -z "$SRC_REMOTE" ] || git fetch -q "$SRC_REMOTE"; } && git fetch -q "$REMOTE" || { echo "publish-public: fetch failed" >&2; exit 2; }
fi
HOME_SIDE="${SRC_REMOTE:-the source}"
PUB="$REMOTE/main"
git rev-parse -q --verify "$PUB^{commit}" >/dev/null || { echo "publish-public: $PUB does not resolve" >&2; exit 2; }
git rev-parse -q --verify "$SRC^{commit}" >/dev/null || { echo "publish-public: $SRC does not resolve" >&2; exit 2; }

clean() {  # clean <sha> [--range-content]: content, message and identities pass both scanners
  "$GUARD" "${2:---range}" "$1^..$1" >/dev/null 2>&1 || return 1
  if command -v gitleaks >/dev/null 2>&1; then
    gitleaks git --no-banner --log-level error --log-opts="$1^..$1" "$ROOT" >/dev/null 2>&1 || return 1
  fi
  return 0
}

# The identity a public commit carries. Read from the tracked file, not the
# effective config: this checkout commits with the work identity.
PUB_NAME="$(git config -f "$ROOT/.gitconfig.cheshireCode" user.name 2>/dev/null)"
PUB_EMAIL="$(git config -f "$ROOT/.gitconfig.cheshireCode" user.email 2>/dev/null)"
[ -n "$PUB_NAME" ] && [ -n "$PUB_EMAIL" ] || { echo "publish-public: no public identity in $ROOT/.gitconfig.cheshireCode" >&2; exit 2; }

export GIT_COMMITTER_NAME="$PUB_NAME" GIT_COMMITTER_EMAIL="$PUB_EMAIL"

# 1. Sync point: the newest source commit (first-parent) whose tree a public
# commit (first-parent) also has, paired with the newest such public commit.
SYNC="$(awk 'NR == FNR { if (!($1 in p)) p[$1] = $2; next } ($1 in p) { print $2, p[$1]; exit }' \
  <(git log --first-parent --format='%T %H' "$PUB") <(git log --first-parent --format='%T %H' "$SRC"))"
S="${SYNC%% *}" P="${SYNC##* }"
src_range() { if [ -n "$S" ]; then echo "$S..$SRC"; else echo "$SRC"; fi; }
pub_range() { if [ -n "$P" ]; then echo "$P..$PUB"; else echo "$PUB"; fi; }

# 2. Patch-id, one to one: a match consumes the line it matched, so a change
# made twice on one side needs two copies on the other.
pid() { git patch-id --stable | cut -d' ' -f1; }
pids_of() { git rev-list --no-merges "$1" | git diff-tree --stdin --root -p | pid; }
pids=""
consume() {  # consume <patch-id>: 0 and drop one matching line when present
  [ -n "$1" ] && grep -qxF -- "$1" <<<"$pids" || return 1
  pids="$(awk -v id="$1" '!done && $0 == id { done = 1; next } 1' <<<"$pids")"
}
# 3. The public commits a source commit names in a cherry-pick -x line.
xnamed() { git log --format=%B "$@" | sed -n 's/^(cherry picked from commit \([0-9a-f]\{40\}\))$/\1/p'; }
subj() { git log -1 --format='%h %s' "$1"; }

WT=""
cleanup() { git worktree remove --force "$WT" >/dev/null 2>&1; rm -rf "$WT"; }
trap cleanup EXIT
# 4. Apply commits on top of <base> in a scratch worktree. Prints one line per
# commit: "ok <sha>", "empty <sha>" (already there by content) or
# "conflict <sha>", stopping at the first conflict. reauthor names the
# commits to re-author (" sha sha "). Run in a command substitution, so the
# worktree path is made here, outside it, for cleanup and the push to see.
WT="$(mktemp -d "${TMPDIR:-/tmp}/publish-public.XXXXXX")" || exit 2
rmdir "$WT"
build() {  # build <base> <reauthor> <sha>...
  local base="$1" re="$2" c; shift 2
  git worktree add -q --detach "$WT" "$base" >/dev/null 2>&1 || { echo "publish-public: worktree failed" >&2; return 2; }
  for c in "$@"; do
    if ! git -C "$WT" -c core.hooksPath=/dev/null cherry-pick --allow-empty "$c" >/dev/null 2>&1; then
      if [ -z "$(git -C "$WT" ls-files -u)" ] && git -C "$WT" diff --cached --quiet HEAD; then
        git -C "$WT" cherry-pick --skip >/dev/null 2>&1; echo "empty $c"; continue
      fi
      git -C "$WT" cherry-pick --abort >/dev/null 2>&1; echo "conflict $c"; return 0
    fi
    case "$re" in *" $c "*)
      git -C "$WT" -c core.hooksPath=/dev/null commit -q --amend --allow-empty --no-edit \
        --author="$PUB_NAME <$PUB_EMAIL>" || { echo "publish-public: re-authoring $c failed" >&2; return 2; } ;;
    esac
    echo "ok $c"
  done
}

if [ "$INCOMING" = 1 ]; then
  pids="$(pids_of "$(src_range)")"
  named=" $(xnamed "$(src_range)" | tr '\n' ' ') "
  todo=()
  while IFS= read -r c; do
    case "$named" in *" $c "*) continue ;; esac
    consume "$(git diff-tree --root -p "$c" | pid)" && continue
    todo+=("$c")
  done < <(git rev-list --reverse --no-merges "$(pub_range)")
  port=()
  if [ "${#todo[@]}" -gt 0 ]; then
    res="$(build "$SRC" " " "${todo[@]}")" || exit 2
    late=0
    for c in "${todo[@]}"; do
      case "$late:$res" in
        0:*"empty $c"*) continue ;;
        0:*"conflict $c"*) echo "  port     $(subj "$c") (conflicts on $SRC: resolve, then cherry-pick --continue)"; port+=("$c"); late=1; continue ;;
      esac
      echo "  port     $(subj "$c")"; port+=("$c")
    done
  fi
  if [ "${#port[@]}" = 0 ]; then
    echo "publish-public: $HOME_SIDE has every non-merge commit of $PUB; nothing incoming"
    exit 0
  fi
  echo "publish-public: ${#port[@]} commit(s) to copy from $PUB, oldest first, each as:"
  echo "  git cherry-pick -x <sha> && git commit --amend --no-edit --reset-author"
  exit 0
fi

pids="$(pids_of "$(pub_range)")"
todo=()
while IFS= read -r c; do
  x="$(xnamed -1 "$c")"
  [ -n "$x" ] && git merge-base --is-ancestor "$x" "$PUB" 2>/dev/null && continue
  consume "$(git diff-tree --root -p "$c" | pid)" && continue
  todo+=("$c")
done < <(git rev-list --reverse --no-merges "$(src_range)")
if [ "${#todo[@]}" = 0 ]; then
  echo "publish-public: $PUB already has every commit of $SRC; nothing to do"
  exit 0
fi

linear=0; git merge-base --is-ancestor "$PUB" "$SRC" && linear=1
ff="" picks=() reauthor=" " private=0
for c in "${todo[@]}"; do
  if clean "$c"; then
    # A fast-forward carries every commit between $PUB and its target, so
    # only while each one so far was listed and cleared in order.
    [ "$linear" = 1 ] && [ "$(git rev-parse "$c^" 2>/dev/null)" != "$(git rev-parse "${ff:-$PUB}")" ] && linear=0
    if [ "$linear" = 1 ]; then ff="$c"; echo "  ff       $(subj "$c")"
    else picks+=("$c"); echo "  pick     $(subj "$c")"; fi
  elif clean "$c" --range-content; then
    picks+=("$c"); reauthor="$reauthor$c "; linear=0
    echo "  pick     $(subj "$c") (re-authored as $PUB_NAME)"
  else
    echo "  PRIVATE  $(subj "$c") (stays on $HOME_SIDE)"; private=$((private + 1)); linear=0
  fi
done

if [ "${#picks[@]}" -gt 0 ]; then
  res="$(build "${ff:-$PUB}" "$reauthor" "${picks[@]}")" || exit 2
  c="$(sed -n 's/^conflict //p' <<<"$res")"
  if [ -n "$c" ]; then
    echo "publish-public: CONFLICT cherry-picking $(subj "$c")" >&2
    echo "  it likely builds on a private commit. Nothing was pushed." >&2
    exit 1
  fi
  for c in $(sed -n 's/^empty //p' <<<"$res"); do
    echo "  empty    $(subj "$c") (applies empty: already on $PUB by content)"
  done
  tip="$(git -C "$WT" rev-parse HEAD)"
else
  tip="$ff"
fi
n="$(grep -c '^ok ' <<<"${res:-}")"
if [ -z "$ff" ] && [ "$n" = 0 ]; then
  echo "publish-public: nothing to publish ($private private)"
  exit 0
fi
echo "publish-public: plan: ${ff:+fast-forward $PUB to $(git rev-parse --short "$ff"), }$n cherry-pick(s), $private private kept back"
[ "$APPLY" = 1 ] || { echo "publish-public: dry run; every pick applied; pass --apply to publish"; exit 0; }

if git push -q "$REMOTE" "$tip:refs/heads/main"; then
  echo "publish-public: pushed $(git rev-parse --short "$tip") to $REMOTE/main"
else
  echo "publish-public: push to $REMOTE refused; nothing published" >&2
  exit 1
fi
