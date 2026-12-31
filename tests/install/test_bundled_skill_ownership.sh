#!/usr/bin/env bash
# Install a bundled skill without adopting, replacing, or writing user data.
set -euo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
skill="$REPO/skills/council"

install() {
  local dest="$1"
  shift
  env HOME="$dest" CLAUDE_SKILLS_DIR="$dest/.claude/skills" \
    AGENT_SKILLS_DIR="$dest/.agents/skills" CURSOR_SKILLS_DIR="$dest/.cursor/skills" \
    CLAUDE_AGENT_CACHE="$dest/cache" "$REPO/bin/install-skills.sh" council "$@"
}

dest="$scratch/identical"
owned="$dest/.claude/skills/council"
mkdir -p "$owned"
cp -R "$skill/." "$owned/"
install "$dest"
if [[ ! -d "$owned" || -L "$owned" || -e "$owned/.installed_from" ]]; then
  echo 'FAIL: the installer adopted or replaced the identical user copy' >&2
  exit 1
fi
diff -r "$skill" "$owned"
cmp "$skill/SKILL.md" "$dest/.agents/skills/council/SKILL.md"
cmp "$skill/SKILL.md" "$dest/.cursor/skills/council/SKILL.md"

dest="$scratch/foreign"
foreign="$scratch/user-skill"
link="$dest/.claude/skills/council"
mkdir -p "$foreign" "${link%/*}"
printf 'user skill bytes\n' > "$foreign/SKILL.md"
ln -s "$foreign" "$link"
rc=0
install "$dest" > "$scratch/foreign-output" 2>&1 || rc=$?
if [[ "$rc" != 3 || "$(readlink "$link")" != "$foreign" ||
      -e "$dest/.agents/skills/council" || -e "$dest/.cursor/skills/council" ]]; then
  cat "$scratch/foreign-output" >&2
  echo 'FAIL: the installer did not refuse the foreign symlink before writing other roots' >&2
  exit 1
fi
grep -Fxq 'user skill bytes' "$foreign/SKILL.md"

dest="$scratch/preview"
install "$dest" --dry-run
if [[ -e "$dest" ]]; then
  echo 'FAIL: the installer preview created destination state' >&2
  exit 1
fi
echo 'ok: bundled install preserved user copies, refused a foreign target, and preview wrote nothing'
