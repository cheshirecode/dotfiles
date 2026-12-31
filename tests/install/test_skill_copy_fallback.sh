#!/usr/bin/env bash
set -eu

repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
fixture="$(mktemp -d "${TMPDIR:-/tmp}/skill-copy.XXXXXX")"
trap 'rm -rf "$fixture"' EXIT
fixture="$(cd "$fixture" && pwd -P)"
site="$(python3 -c 'import pathlib, yaml; print(pathlib.Path(yaml.__file__).resolve().parents[1])')"
export HOME="$fixture/home" PYTHONPATH="$fixture/python:$site"
mkdir -p "$HOME" "$fixture/python"
cat > "$fixture/python/sitecustomize.py" <<'PY'
import errno
import os
from pathlib import Path

symlink = os.symlink
home = Path(os.environ["HOME"])


def limited_symlink(source, destination, *args, **kwargs):
    if home in Path(destination).parents:
        raise OSError(errno.EOPNOTSUPP, "fixture does not support skill symlinks")
    return symlink(source, destination, *args, **kwargs)


os.symlink = limited_symlink
PY
"$repo/bin/install-skills.sh" job-application
for host in .claude .agents .cursor; do
  installed="$HOME/$host/skills/job-application"
  test ! -L "$installed"
  test ! -L "$installed/bin/jd-pull.py"
  cmp "$repo/skills/job-application/bin/jd-pull.py" "$installed/bin/jd-pull.py"
done
if ! repeated="$("$repo/bin/install-skills.sh" job-application 2>&1)"; then
  printf 'FAIL: unchanged materialized copy refused on rerun\n%s\n' "$repeated" >&2
  exit 1
fi
edited="$HOME/.claude/skills/job-application/SKILL.md"
printf '\nlocal edit\n' >> "$edited"
status=0
"$repo/bin/install-skills.sh" job-application > "$fixture/refusal.log" 2>&1 || status=$?
test "$status" -eq 3
grep -Fxq 'local edit' "$edited"
echo 'ok: materialized symlink copy refreshes and edited copy is preserved'
