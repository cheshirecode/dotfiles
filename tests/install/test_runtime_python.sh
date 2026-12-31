#!/usr/bin/env bash
# Exercise preview and setup from a clean home whose PATH Python has no YAML.
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
yaml_site="$(python3 -c 'from pathlib import Path; import yaml; print(Path(yaml.__file__).resolve().parents[1])')"
fixture="$(mktemp -d)"
trap 'rm -rf "$fixture"' EXIT
export HOME="$fixture/home with spaces" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
unset PYTHONPATH INSTALL_RUNTIME_DEPS_YES BASH_ENV ENV
mkdir -p "$HOME"
python3 -m venv --without-pip "$fixture/caller"
export PATH="$fixture/caller/bin:$PATH"
caller="$(command -v python3)"
if python3 -c 'import yaml' >/dev/null 2>&1; then
  echo 'FAIL: caller fixture unexpectedly imports YAML' >&2
  exit 1
fi

rc=0
"$repo/bin/install-skills.sh" --dry-run karpathy-guidelines > "$fixture/missing" 2>&1 || rc=$?
if [[ "$rc" != 1 ]] || ! grep -Fq 'bin/install-runtime-deps.sh' "$fixture/missing"; then
  echo "FAIL: missing-YAML preview did not exit 1 with the setup command (rc=$rc)"
  cat "$fixture/missing"
  exit 1
fi
for path in .local .agents .claude .cursor .cache; do
  test ! -e "$HOME/$path"
done

rc=0
"$repo/bin/install.sh" --core --skip-deps --dry-run > "$fixture/core-missing" 2>&1 || rc=$?
[[ "$rc" == 1 ]]
grep -Fq 'bin/install-runtime-deps.sh' "$fixture/core-missing"
for path in .local .agents .claude .cursor .cache; do
  test ! -e "$HOME/$path"
done

rc=0
"$repo/bin/install-runtime-deps.sh" < /dev/null > "$fixture/consent" 2>&1 || rc=$?
[[ "$rc" == 4 ]]
grep -Fq INSTALL_RUNTIME_DEPS_YES=1 "$fixture/consent"
for path in .local .agents .claude .cursor .cache; do
  test ! -e "$HOME/$path"
done

managed="$HOME/.local/share/dotfiles/python"
mkdir -p "$managed/bin"
ln -s "$fixture/missing-python" "$managed/bin/python3"
rc=0
"$repo/bin/install-skills.sh" --dry-run karpathy-guidelines > "$fixture/broken" 2>&1 || rc=$?
[[ "$rc" == 1 ]]
grep -Fq "$managed/bin/python3 requires Python 3.10+ with PyYAML" "$fixture/broken"

unlink "$managed/bin/python3"
python3 -m venv --without-pip "$managed"
site="$("$managed/bin/python3" -c 'import sysconfig; print(sysconfig.get_path("purelib"))')"
printf '%s\n' "$yaml_site" > "$site/fixture-yaml.pth"
"$repo/bin/install-skills.sh" --dry-run karpathy-guidelines > "$fixture/managed-preview"
grep -Fq "install karpathy-guidelines: $HOME/.agents/skills/karpathy-guidelines" "$fixture/managed-preview"
test ! -e "$HOME/.agents"
[[ "$(command -v python3)" == "$caller" ]]
! python3 -c 'import yaml' >/dev/null 2>&1
echo 'ok: missing, broken and usable managed Python are distinguished without preview writes'
