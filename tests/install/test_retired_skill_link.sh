#!/usr/bin/env bash
# A retired skill link belongs to this installer only when it points to its old checkout path.
set -eu

repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
fixture="$(mktemp -d "${TMPDIR:-/tmp}/retired-skill.XXXXXX")"
fixture="$(cd "$fixture" && pwd -P)"
trap 'rm -rf "$fixture"' EXIT
checkout="$fixture/dotfiles"
export HOME="$fixture/home"
export AGENT_SKILLS_DIR="$HOME/.agents/skills" CURSOR_SKILLS_DIR="$HOME/.cursor/skills"
export CLAUDE_AGENT_CACHE="$fixture/cache"
managed="$HOME/.claude/skills/agentic-dev"
copied="$AGENT_SKILLS_DIR/agentic-dev"
override="$CURSOR_SKILLS_DIR/agentic-dev"

mkdir -p "$checkout/bin" "$checkout/manifest" "$checkout/skills" \
  "$(dirname "$managed")" "$copied" "$(dirname "$override")" "$fixture/local-skill"
cp "$repo/bin/install-skills.sh" "$checkout/bin/install-skills.sh"
mkdir -p "$checkout/packages/worklog/bin"
cp "$repo/packages/worklog/bin/python-runtime.sh" "$checkout/packages/worklog/bin/"
cp -R "$repo/skills/karpathy-guidelines" "$checkout/skills/"
cat > "$checkout/manifest/skills.yaml" <<'MANIFEST'
skills:
  - name: karpathy-guidelines
    source:
      type: subpath
      path: skills/karpathy-guidelines
    install_to: ~/.claude/skills/karpathy-guidelines
MANIFEST
ln -s "$checkout/skills/agentic-dev" "$managed"
ln -s "$fixture/local-skill" "$override"
printf '%s\n' 'local edits' > "$copied/SKILL.md"
printf '%s\n' 'subpath:skills/agentic-dev' > "$copied/.installed_from"

plan="$("$checkout/bin/install-skills.sh" --dry-run)"
case "$plan" in
  *"remove retired skill link: $managed"*) ;;
  *) printf 'FAIL: full dry run did not name the retired link\n' >&2; exit 1 ;;
esac
test -L "$managed"
"$checkout/bin/install-skills.sh"
"$checkout/bin/install-skills.sh"
if test -L "$managed" || test -e "$managed"; then
  printf 'FAIL: installer left the retired managed link\n' >&2
  exit 1
fi
test "$(cat "$copied/SKILL.md")" = 'local edits'
test "$(readlink "$override")" = "$fixture/local-skill"
for host in .claude .agents .cursor; do
  cmp "$checkout/skills/karpathy-guidelines/SKILL.md" "$HOME/$host/skills/karpathy-guidelines/SKILL.md"
done
echo 'ok: retired owned link removed; copy, override and retained skill preserved'
