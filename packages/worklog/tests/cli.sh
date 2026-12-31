#!/usr/bin/env bash
# Exercise the installed binary with a disposable home and vault.
set -euo pipefail
unset BASH_ENV ENV WORKLOG_BIN WORKLOG_REPO WORKLOG_LDAP WORKLOG_NS

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)"
TEMP="$(mktemp -d)"
trap 'rm -rf "$TEMP"' EXIT
export HOME="$TEMP/home" XDG_CONFIG_HOME="$TEMP/config" XDG_CACHE_HOME="$TEMP/cache"
export XDG_DATA_HOME="$TEMP/data" XDG_STATE_HOME="$TEMP/state"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=Tester GIT_AUTHOR_EMAIL=tester@example.invalid
export GIT_COMMITTER_NAME=Tester GIT_COMMITTER_EMAIL=tester@example.invalid
unset WORKLOG_INSTALL_BIN
mkdir -p "$HOME" "$TEMP/package only/packages" "$TEMP/package only/bin"
# Use the normal installer in a checkout containing only the package and the
# installer entry point. A layout regression cannot reach the skill.
cp -R "$ROOT/packages/worklog" "$TEMP/package only/packages/"
cp "$ROOT/bin/install-worklog.sh" "$TEMP/package only/bin/"
if [[ ! -x "$TEMP/package only/packages/worklog/scripts/install.sh" ]]; then
  echo "missing compiled Worklog installer" >&2
  exit 1
fi
"$TEMP/package only/bin/install-worklog.sh" --cli-only
export PATH="$HOME/.local/bin:$PATH"
[[ "$(command -v worklog)" == "$HOME/.local/bin/worklog" ]]
go version -m "$(command -v worklog)" | grep -F 'github.com/cheshirecode/worklog/cmd/worklog'
worklog --help > "$TEMP/help"
grep -q '^Usage: worklog' "$TEMP/help"
worklog context --help >/dev/null

vault="$TEMP/vault"
worklog bootstrap apply --repo "$vault" --ns tester --email tester@example.invalid --name Tester > "$TEMP/bootstrap"
export WORKLOG_REPO="$vault"
cd "$vault"
test ! -e "$HOME/.claude/skills/worklog"
worklog preamble --light > "$TEMP/preamble"
grep -qx 'LDAP=tester' "$TEMP/preamble"
grep -Fq 'roster-health: missing' "$TEMP/preamble"
test ! -e .cache/compact-kernels.json
worklog status --since=today > "$TEMP/status"
grep -q '_nothing to report_' "$TEMP/status"
worklog lint > "$TEMP/lint"
grep -q '0 errors' "$TEMP/lint"

git init -q --bare "$TEMP/origin.git"
git remote add origin "$TEMP/origin.git"
git push -qu origin HEAD

head_before="$(git rev-parse HEAD)"
worklog project new sample-project --goal "Fixture goal" --objective "Fixture objective" \
  --tasks-json='[{"slug":"sample-child"}]' --dry-run > "$TEMP/dry-run"
grep -q 'sample-child' "$TEMP/dry-run"
[[ "$(git rev-parse HEAD)" == "$head_before" && -z "$(git status --porcelain)" ]]
worklog project new sample-project --goal "Fixture goal" --objective "Fixture objective" \
  --tasks-json='[{"slug":"sample-child"}]'
[[ "$(git log -1 --format=%s)" == 'sample-project: create project' ]]
task=people/tester/active/sample-child.md
worklog checkpoint sample-child --status=ready
grep -qx 'status: ready' "$task"
git log -1 --format=%b | grep -qx 'Worklog-Status: ready'
worklog status | grep -Eq '^- sample-child([[:space:]]|$)'
worklog status --format=grouped | grep -qx '### ready'
worklog checkpoint sample-child --status=draft
printf '%s\n' '[{"slug":"sample-child","status":"ready"}]' | worklog checkpoint-batch
grep -qx 'status: ready' "$task"
git log -1 --format=%b | grep -qx 'Worklog-Status: ready'
[[ "$(git rev-parse HEAD)" == "$(git rev-parse '@{upstream}')" ]]
ready_head="$(git rev-parse HEAD)"
for refused in archived unknown; do
  if worklog checkpoint sample-child --status="$refused" > "$TEMP/refusal" 2>&1; then
    echo "checkpoint accepted $refused" >&2
    exit 1
  fi
  if printf '[{"slug":"sample-child","status":"%s"}]\n' "$refused" |
      worklog checkpoint-batch > "$TEMP/refusal" 2>&1; then
    echo "checkpoint-batch accepted $refused" >&2
    exit 1
  fi
done
[[ "$(git rev-parse HEAD)" == "$ready_head" && -z "$(git status --porcelain)" ]]

worklog context sample-child --for=compact --format=json | python3 -c \
  'import json, sys; data=json.load(sys.stdin); assert data["schema_version"] == "worklog-context/v1"'
worklog project next sample-project --json > "$TEMP/next"
python3 -c 'import json,sys; data=json.load(sys.stdin); assert data["task"] == "sample-child"' < "$TEMP/next"

# Existing shells and hook paths can keep using the legacy skill/bin link.
mkdir -p "$HOME/.claude/skills"
ln -s "$ROOT/skills/worklog" "$HOME/.claude/skills/worklog"
legacy="$HOME/.claude/skills/worklog/bin"
[[ -f "$legacy/../SKILL.md" && -f "$legacy/../references/protocol.md" ]]
"$legacy/project.sh" next sample-project --json > "$TEMP/legacy"
cmp "$TEMP/next" "$TEMP/legacy"
WORKLOG_BIN="$legacy" worklog project next sample-project --json > "$TEMP/override"
cmp "$TEMP/next" "$TEMP/override"

# A custom helper directory receives arguments, stdin and exit status as-is.
mkdir "$TEMP/custom bin"
cat > "$TEMP/custom bin/status.sh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$1"
cat
exit 37
STUB
chmod +x "$TEMP/custom bin/status.sh"
rc=0
printf 'fixture stdin\n' | WORKLOG_BIN="$TEMP/custom bin" worklog status 'fixture argument' > "$TEMP/forwarded" || rc=$?
[[ "$rc" == 37 ]]
printf 'fixture argument\nfixture stdin\n' | cmp - "$TEMP/forwarded"
echo 'worklog CLI install, package-only workflows, and legacy paths passed'
