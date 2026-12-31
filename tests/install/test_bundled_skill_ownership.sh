#!/usr/bin/env bash
# Install a bundled skill without adopting, replacing, or writing user data.
set -euo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
skill="$REPO/skills/council"
yaml_site="$(python3 -c 'import pathlib, yaml; print(pathlib.Path(yaml.__file__).resolve().parents[1])')"

in_home() {
  local dest="$1"
  shift
  env HOME="$dest" CLAUDE_SKILLS_DIR="$dest/.claude/skills" \
    AGENT_SKILLS_DIR="$dest/.agents/skills" CURSOR_SKILLS_DIR="$dest/.cursor/skills" \
    CLAUDE_AGENT_CACHE="$dest/cache" PROJECTS_DIR="$dest/projects" \
    PYTHONPATH="$yaml_site${PYTHONPATH:+:$PYTHONPATH}" "$@"
}

dest="$scratch/identical"
owned="$dest/.claude/skills/council"
mkdir -p "$owned"
cp -R "$skill/." "$owned/"
in_home "$dest" "$REPO/bin/install-skills.sh" council
if [[ ! -d "$owned" || -L "$owned" || -e "$owned/.installed_from" ]]; then
  echo 'FAIL: the installer adopted or replaced the identical user copy' >&2
  exit 1
fi
diff -r "$skill" "$owned"
cmp "$skill/SKILL.md" "$dest/.agents/skills/council/SKILL.md"
cmp "$skill/SKILL.md" "$dest/.cursor/skills/council/SKILL.md"

cursor="$dest/.cursor/skills/council"
[[ -L "$cursor" ]]
printf 'foreign directory bytes\n' > "$owned/SKILL.md"
in_home "$dest" "$REPO/bin/uninstall.sh"
if [[ ! -d "$owned" || -L "$owned" ]] || ! grep -Fxq 'foreign directory bytes' "$owned/SKILL.md"; then
  echo 'FAIL: uninstall changed the foreign skill directory' >&2
  exit 1
fi
if [[ -e "$cursor" || -L "$cursor" ]]; then
  echo 'FAIL: uninstall left the owned Cursor skill installation' >&2
  exit 1
fi

dest="$scratch/foreign"
foreign="$scratch/user-skill"
link="$dest/.claude/skills/council"
mkdir -p "$foreign" "${link%/*}"
printf 'user skill bytes\n' > "$foreign/SKILL.md"
ln -s "$foreign" "$link"
rc=0
in_home "$dest" "$REPO/bin/install-skills.sh" council > "$scratch/foreign-output" 2>&1 || rc=$?
if [[ "$rc" != 3 || "$(readlink "$link")" != "$foreign" ||
      -e "$dest/.agents/skills/council" || -e "$dest/.cursor/skills/council" ]]; then
  cat "$scratch/foreign-output" >&2
  echo 'FAIL: the installer did not refuse the foreign symlink before writing other roots' >&2
  exit 1
fi
grep -Fxq 'user skill bytes' "$foreign/SKILL.md"

dest="$scratch/preview"
in_home "$dest" "$REPO/bin/install-skills.sh" council --dry-run
if [[ -e "$dest" ]]; then
  echo 'FAIL: the installer preview created destination state' >&2
  exit 1
fi
echo 'ok: bundled install and uninstall respected ownership and preview wrote nothing'
