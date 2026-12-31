#!/usr/bin/env bash
# Exercise per-skill refusal and pinned Git cache updates using local Git only.
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
fixture="$(mktemp -d)"
trap 'rm -rf "$fixture"' EXIT
yaml_site="$(python3 -c 'import pathlib, yaml; print(pathlib.Path(yaml.__file__).resolve().parents[1])')"
export HOME="$fixture/home" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL="$fixture/gitconfig"
export GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=file
export CLAUDE_SKILLS_DIR="$HOME/custom claude" AGENT_SKILLS_DIR="$HOME/.agents/skills"
export CURSOR_SKILLS_DIR="$HOME/.cursor/skills" CLAUDE_AGENT_CACHE="$HOME/cache"
export PYTHONPATH="$fixture/python:$yaml_site"
unset BASH_ENV ENV
checkout="$fixture/checkout"
mirror="$fixture/mirror"
mkdir -p "$fixture/python" "$checkout/bin" "$checkout/manifest" "$checkout/packages/worklog/bin" "$mirror/skills/pin"
cp "$repo/bin/install-skills.sh" "$checkout/bin/"
if [[ -f "$repo/packages/worklog/bin/python-runtime.sh" ]]; then
  cp "$repo/packages/worklog/bin/python-runtime.sh" "$checkout/packages/worklog/bin/"
fi
cp -R "$repo/skills/karpathy-guidelines" "$checkout/"
cp -R "$repo/skills/adr-research" "$checkout/"
git init -q "$mirror"
commit() { git -C "$mirror" -c user.name=fixture -c user.email=fixture@example.invalid -c core.hooksPath=/dev/null commit -qam "$1"; }
skill="$mirror/skills/pin/SKILL.md"
printf '%s\n' --- 'name: pin' --- '# Old pinned skill' > "$skill"
git -C "$mirror" add skills
commit initial
old="$(git -C "$mirror" rev-parse HEAD)"
printf '%s\n' --- 'name: wrong-name' --- '# Invalid pin' > "$skill"
commit invalid
invalid="$(git -C "$mirror" rev-parse HEAD)"
printf '%s\n' --- 'name: pin' --- '# New pinned skill' > "$skill"
commit next
next="$(git -C "$mirror" rev-parse HEAD)"
url=https://github.com/example/skills.git
git config --global "url.file://$mirror.insteadOf" "$url"
manifest() {
  cat > "$checkout/manifest/skills.yaml" <<YAML
skills:
  - name: adr-research
    source: {type: subpath, path: adr-research}
    install_to: ~/.claude/skills/adr-research
  - name: karpathy-guidelines
    source: {type: subpath, path: karpathy-guidelines}
    install_to: ~/explicit/karpathy-guidelines
  - name: pin
    source: {type: git, repo: example/skills, path: skills/pin, ref: "$1"}
    install_to: ~/.claude/skills/pin
YAML
}
cat > "$fixture/python/sitecustomize.py" <<'PY'
import errno
import os
from pathlib import Path

symlink = os.symlink
claude_pin = Path(os.environ["CLAUDE_SKILLS_DIR"]) / "pin"

def symlink_except_pin(source, dest, *args, **kwargs):
    if Path(dest) == claude_pin:
        raise OSError(errno.EOPNOTSUPP, "fixture forces pin copy in Claude")
    return symlink(source, dest, *args, **kwargs)

os.symlink = symlink_except_pin
PY
installer="$checkout/bin/install-skills.sh"
manifest "$old"
mkdir -p "$CLAUDE_SKILLS_DIR/adr-research" "$CURSOR_SKILLS_DIR" "$HOME/unrelated"
printf 'user copy\n' > "$CLAUDE_SKILLS_DIR/adr-research/SKILL.md"
ln -s "$HOME/unrelated" "$CURSOR_SKILLS_DIR/adr-research"
rc=0
"$installer" > "$fixture/full" 2>&1 || rc=$?
if [[ "$rc" != 3 ]] || ! grep -Fxq 'install-skills: refused: adr-research' "$fixture/full"; then
  echo 'FAIL: early refusal was not summarized on the full run'
  cat "$fixture/full"
  exit 1
fi
[[ "$(cat "$CLAUDE_SKILLS_DIR/adr-research/SKILL.md")" == 'user copy' ]]
[[ "$(readlink "$CURSOR_SKILLS_DIR/adr-research")" == "$HOME/unrelated" ]]
[[ ! -e "$AGENT_SKILLS_DIR/adr-research" && ! -L "$AGENT_SKILLS_DIR/adr-research" ]]
[[ ! -e "$HOME/.claude/skills/adr-research" ]]
for dir in "$HOME/explicit" "$AGENT_SKILLS_DIR" "$CURSOR_SKILLS_DIR"; do
  cmp "$checkout/karpathy-guidelines/SKILL.md" "$dir/karpathy-guidelines/SKILL.md"
done
copy="$CLAUDE_SKILLS_DIR/pin"
cache="$CLAUDE_AGENT_CACHE/pin"
cache_pin="$AGENT_SKILLS_DIR/pin"
[[ ! -L "$copy" ]]
grep -Fxq "# Old pinned skill" "$copy/SKILL.md"
grep -Fxq "# Old pinned skill" "$cache_pin/SKILL.md"

# A prohibited transport makes fetching fail. An exact warm pin skips it.
GIT_ALLOW_PROTOCOL=none "$installer" pin > "$fixture/warm"
grep -Fq 'reuse pin:' "$fixture/warm"
# An identical unmarked copy at the current pin satisfies the requested
# install. A newer pin may not adopt or mutate it.
unlink "$cache_pin"
cp -R "$cache/skills/pin" "$cache_pin"
GIT_ALLOW_PROTOCOL=none "$installer" pin > "$fixture/identical"
grep -Fq 'keep identical user copy of pin:' "$fixture/identical"
[[ ! -L "$cache_pin" && ! -e "$cache_pin/.installed_from" ]]
manifest "$next"
rc=0
"$installer" pin > "$fixture/unowned-update" 2>&1 || rc=$?
[[ "$rc" == 3 && "$(git -C "$cache" rev-parse HEAD)" == "$old" ]]
mv "$cache_pin" "$fixture/intact-user-pin"
manifest "$old"
"$installer" pin > "$fixture/reinstall"
manifest "$next"
rc=0
GIT_ALLOW_PROTOCOL=none "$installer" pin > "$fixture/fetch-failed" 2>&1 || rc=$?
[[ "$rc" == 1 ]]
grep -Fxq 'install-skills: Git setup failed: pin' "$fixture/fetch-failed"
[[ "$(git -C "$cache" rev-parse HEAD)" == "$old" ]]
manifest "$invalid"
rc=0
"$installer" pin > "$fixture/invalid" 2>&1 || rc=$?
[[ "$rc" == 3 ]]
[[ "$(git -C "$cache" rev-parse HEAD)" == "$old" ]]
grep -Fxq "# Old pinned skill" "$cache_pin/SKILL.md"

manifest "$next"
cp "$copy/SKILL.md" "$fixture/untouched"
printf 'local edit\n' >> "$copy/SKILL.md"
rc=0
"$installer" pin > "$fixture/edited" 2>&1 || rc=$?
[[ "$rc" == 3 ]]
grep -Fxq 'local edit' "$copy/SKILL.md"
[[ "$(git -C "$cache" rev-parse HEAD)" == "$old" ]]
cp "$fixture/untouched" "$copy/SKILL.md"
"$installer" pin
[[ "$(git -C "$cache" rev-parse HEAD)" == "$next" ]]
grep -Fxq "# New pinned skill" "$copy/SKILL.md"
grep -Fxq "# New pinned skill" "$cache_pin/SKILL.md"
# Hold the cache lock as another installer would. The second invocation
# must wait before refreshing an owned install in another root.
python3 - "$CLAUDE_AGENT_CACHE" "$installer" "$cache_pin" <<'PYTEST'
import fcntl
import os
import pathlib
import subprocess
import sys

cache, installer, target = sys.argv[1:]
target = pathlib.Path(target)
target.unlink()
fd = os.open(cache, os.O_RDONLY)
fcntl.flock(fd, fcntl.LOCK_EX)
child = subprocess.Popen([installer, "pin"], stdout=subprocess.DEVNULL)
try:
    try:
        child.wait(timeout=2)
    except subprocess.TimeoutExpired:
        assert not target.is_symlink(), "installer wrote a skill target before acquiring the lock"
    else:
        raise AssertionError("a competing install bypassed the cache lock")
finally:
    os.close(fd)
assert child.wait(timeout=10) == 0
assert target.is_symlink() and "# New pinned skill" in (target / "SKILL.md").read_text()
PYTEST
echo 'ok: refused targets preserved, other skills installed, and validated pin updates recover'
