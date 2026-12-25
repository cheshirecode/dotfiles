#!/usr/bin/env bash
# Guard fixtures for the zsh word-split convention (docs/zsh-word-split.md):
#
# 1. .zshrc's zsplit helper splits a two-element string into exactly two argv
#    elements, each intact — the exact shape that 404'd a real gws call when
#    `set -- $pair` passed "id name" through zsh's no-split default as ONE
#    argument.
# 2. Drift guard: .zshrc never enables SH_WORD_SPLIT/shwordsplit. The zsh
#    default is intentional; a global flip silently changes every script
#    relying on no-split. Only effective (non-comment) lines are scanned —
#    the helper's comment documents the ban by name and must not trip it.
# HOME is pinned to a scratch dir so ~/.zsh_aliases and the zsh history of
# the running station are never read or written.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/zshsplit.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

if ! command -v zsh >/dev/null; then
  echo "SKIP: zsh not installed"
  exit 0
fi

export HOME="$TMP/home"
mkdir -p "$HOME"

# zsh_run <zsh code>: source the tracked .zshrc, then run the code. Output on
# stdout; exit 97 marks a failed source so a broken .zshrc cannot read as a
# green split.
zsh_run() {
  zsh -df -c "
    source '$REPO/.zshrc' >/dev/null 2>&1 || exit 97
    $1
  "
}

# 1. Two-element split, both elements intact (the 404 shape).
out=$(zsh_run 'zsplit "sp_abc123 my-file.md"; print -r -- "count=${#reply}"; print -r -- "e0=${reply[1]}"; print -r -- "e1=${reply[2]}"')
# Exact-line matches, not substrings: a count=20 would otherwise read green.
if echo "$out" | grep -qx 'count=2'; then
  : # exactly two argv elements
else
  note "zsplit did not produce exactly two argv elements (got: $out)"
fi
if echo "$out" | grep -qx 'e0=sp_abc123' && echo "$out" | grep -qx 'e1=my-file.md'; then
  : # both elements arrived intact
else
  note "zsplit elements not intact (got: $out)"
fi

# 2. Runs of spaces collapse; no empty argv elements leak in.
out=$(zsh_run 'zsplit "a  b"; print -r -- "count=${#reply}"')
if echo "$out" | grep -qx 'count=2'; then
  : # collapsed run of spaces still two elements
else
  note "zsplit did not collapse repeated spaces to two elements (got: $out)"
fi

# 3. Empty input yields an empty argv, not a one-empty-string argv.
out=$(zsh_run 'zsplit ""; print -r -- "count=${#reply}"')
if echo "$out" | grep -qx 'count=0'; then
  : # empty string -> zero elements
else
  note "zsplit of an empty string did not yield an empty argv (got: $out)"
fi

# 4. The helper is defined at all: without this a deleted helper makes the
#    three checks above fail on a nonzero source/eval path instead of naming
#    the drift.
if zsh_run 'whence -w zsplit' | grep -q ': function$'; then
  : # zsplit is defined as a function
else
  note ".zshrc does not define the zsplit helper function"
fi

# 5. Drift guard: no effective (non-comment) line enables the dangerous
#    global, under either spelling.
if grep -Ei 'shwordsplit|sh_word_split' "$REPO/.zshrc" | grep -Ev '^[[:space:]]*#' | grep -qE 'setopt|emulate'; then
  note ".zshrc enables SH_WORD_SPLIT/shwordsplit on an effective line"
else
  : # the dangerous global stays off
fi

if [ "$fails" -eq 0 ]; then
  echo "OK: zsh word-split fixtures"
else
  echo "FAILED: $fails zsh word-split fixture(s)"
  exit 1
fi
