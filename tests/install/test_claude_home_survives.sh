#!/usr/bin/env bash
# install.sh must not replace a real $DEST/.claude or $DEST/.config/<child>
# with a symlink. A dangling link under $DEST/.cursor must not abort it,
# and an existing .bak symlink must not receive the original file.
# HOME is pinned to $DEST as well as CODER_SYMLINK_DIR: install.sh reads
# $HOME/.shell_common.vault and runs tic into $HOME/.terminfo.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/install-claude-home.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
DEST="$TMP/home"

mkdir -p "$DEST/.claude/projects"
printf '%s\n' '{"real":"user-settings"}' > "$DEST/.claude/settings.json"
printf '%s\n' 'session transcript' > "$DEST/.claude/projects/session.jsonl"
mkdir -p "$DEST/.cursor"
ln -s "$TMP/gone/rules" "$DEST/.cursor/rules"
ln -s "$TMP/gone/mcp.json" "$DEST/.cursor/mcp.json"

# The .config children loop is a SECOND call site for the same guard, and it
# was unwired: it called backup() and ln -sfn directly, so a real
# ~/.config/opencode was moved aside and the repo directory linked over it.
mkdir -p "$DEST/.config/opencode/plugins"
printf '%s\n' '{"local":"tui"}' > "$DEST/.config/opencode/tui.jsonc"
printf '%s\n' 'local plugin' > "$DEST/.config/opencode/plugins/mine.js"

# An existing backup points to a directory and must never receive the file.
TRAP_DIR="$TMP/some-directory"
mkdir -p "$TRAP_DIR"
printf 'my own zshrc\n' > "$DEST/.zshrc"
ln -s "$TRAP_DIR" "$DEST/.zshrc.bak"

out="$(cd "$REPO" && env HOME="$DEST" CODER_SYMLINK_DIR="$DEST" \
  bash install.sh 2>&1)"
status=$?

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

if [ -L "$DEST/.claude" ]; then
  note "DEST/.claude was replaced by a symlink to $(readlink "$DEST/.claude")"
fi
if [ ! -f "$DEST/.claude/settings.json" ]; then
  note "DEST/.claude/settings.json is gone"
elif ! grep -q 'user-settings' "$DEST/.claude/settings.json"; then
  note "DEST/.claude/settings.json no longer holds the user's content"
fi
if [ ! -f "$DEST/.claude/projects/session.jsonl" ]; then
  note "DEST/.claude/projects/session.jsonl is gone"
fi
if [ -e "$DEST/.claude.bak" ] || [ -L "$DEST/.claude.bak" ]; then
  note "installer moved the real DEST/.claude aside to .claude.bak"
fi
if [ -L "$DEST/.config/opencode" ]; then
  note "DEST/.config/opencode was replaced by a symlink to $(readlink "$DEST/.config/opencode")"
fi
if [ ! -f "$DEST/.config/opencode/tui.jsonc" ]; then
  note "DEST/.config/opencode/tui.jsonc is gone"
fi
if [ ! -f "$DEST/.config/opencode/plugins/mine.js" ]; then
  note "DEST/.config/opencode/plugins/mine.js is gone"
fi
if [ -e "$DEST/.config/opencode.bak" ] || [ -L "$DEST/.config/opencode.bak" ]; then
  note "installer moved the real DEST/.config/opencode aside to opencode.bak"
fi
if [ -n "$(ls -A "$TRAP_DIR")" ]; then
  note "backup moved the target into the directory .zshrc.bak points at"
fi
if ! grep -rqs 'my own zshrc' "$DEST"/.zshrc.bak?*; then
  note "the original .zshrc content was not kept in a fresh .zshrc.bak* file"
fi
if [ "$(readlink "$DEST/.zshrc")" != "$REPO/.zshrc" ]; then
  note ".zshrc is not linked to the repo copy (got: $(readlink "$DEST/.zshrc"))"
fi
if ! printf '%s\n' "$out" | grep -q 'Dotfiles installation complete.'; then
  note "installer never reached its last line (exit $status); a dangling ~/.cursor link aborted it"
fi

if [ "$fails" -ne 0 ]; then
  echo "--- installer output ---"
  printf '%s\n' "$out" | tail -20
  exit 1
fi
echo "ok: install preserved real client data and backed up beside the existing link"
