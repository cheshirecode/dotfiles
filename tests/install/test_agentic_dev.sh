#!/usr/bin/env bash
set -eu
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
cd "$(dirname "$0")/../.."
site=$(python3 -c 'import pathlib, yaml; print(pathlib.Path(yaml.__file__).resolve().parents[1])')
export HOME="$root" PYTHONPATH="$site${PYTHONPATH:+:$PYTHONPATH}"
export CLAUDE_SKILLS_DIR="$root/.claude/skills" AGENT_SKILLS_DIR="$root/.agents/skills"
export CURSOR_SKILLS_DIR="$root/.cursor/skills" CLAUDE_AGENT_CACHE="$root/cache"
for pass in 1 2; do
  bin/install-skills.sh agentic-dev
  for dir in "$CLAUDE_SKILLS_DIR" "$AGENT_SKILLS_DIR" "$CURSOR_SKILLS_DIR"; do
    cmp skills/agentic-dev/SKILL.md "$dir/agentic-dev/SKILL.md"
  done
done

# Exercise the full local link path without a prior manifest install.
mkdir -p "$root/home" "$root/repo/skills"
cp install.sh "$root/repo/"
cp -R skills/agentic-dev "$root/repo/skills/"
env -u CODER_WORKSPACE_ID HOME="$root/home" CODER_SYMLINK_DIR="$root/home" bash "$root/repo/install.sh"
for host in .agents .claude .cursor; do
  cmp skills/agentic-dev/SKILL.md "$root/home/$host/skills/agentic-dev/SKILL.md"
done
