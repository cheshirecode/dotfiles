#!/usr/bin/env bash
# install-hooks.sh must not wire compact-kernels.sh as a Claude Code hook, and
# must remove an old entry that does.
#
# Since 2026-12-13 preamble.sh builds the kernel cache when it is stale. The
# hook cost ~0.55 s on every compaction and session end, and only preamble
# reads the cache (tests/cache/test_preamble_builds_kernels.sh).
set -euo pipefail

SKILL_BIN="$(cd "$(dirname "$0")/../../bin" && pwd)"
tmp_base="${TMPDIR:-/tmp}"
TMP="$(mktemp -d "${tmp_base%/}/install-no-kernels.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
VAULT="$TMP/data vault"
HOOK_BIN="$TMP/dotfiles checkout/bin"
mkdir -p "$HOOK_BIN"
cp -R "$SKILL_BIN/." "$HOOK_BIN/"
git init -q "$VAULT"
printf '%s\n' 'export WORKLOG_LDAP=tester' > "$VAULT/.envrc"
export CLAUDE_SETTINGS="$TMP/settings.json"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
for helper in autosave.sh autosave-flush.sh; do
  cat > "$HOOK_BIN/$helper" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "${0##*/}" "$WORKLOG_REPO" "$WORKLOG_LDAP" "$@"
STUB
done

python3 - "$CLAUDE_SETTINGS" "$VAULT" "$HOOK_BIN" <<'PY'
import json, sys

settings, vault, hook_bin = sys.argv[1:]
legacy = [
    {"type": "command", "command": f'WORKLOG_REPO="{vault}" {hook_bin}/{script}'}
    for script in ("compact-kernels.sh", "autosave.sh --trigger=pre-compact")
]
with open(settings, "w") as f:
    json.dump({"hooks": {"PreCompact": [{"matcher": "", "hooks": legacy}]}}, f)
PY

install() {
  WORKLOG_LDAP=tester bash "$HOOK_BIN/install-hooks.sh" --data-root="$VAULT" --write
}
install >/dev/null
python3 - "$CLAUDE_SETTINGS" "$VAULT" <<'PY'
import json, subprocess, sys

settings, vault = sys.argv[1:]
with open(settings) as f:
    hooks = json.load(f)["hooks"]
expected = {
    "PreCompact": [("autosave.sh", "--trigger=pre-compact")],
    "SessionEnd": [("autosave.sh", "--trigger=session-end"), ("autosave-flush.sh",)],
}
for event, calls in expected.items():
    commands = [hook["command"] for entry in hooks[event] for hook in entry["hooks"]]
    assert len(commands) == len(calls), (event, commands)
    for command, (script, *args) in zip(commands, calls):
        run = subprocess.run(["/bin/bash", "-c", command], capture_output=True, text=True)
        assert run.returncode == 0, (event, command, run.stderr)
        want = [script, vault, "tester", *args]
        assert run.stdout.splitlines() == want, (event, run.stdout, want)
PY

reinstall="$(install)"
printf '%s\n' "$reinstall" | grep -Fq 'no change needed (install: hooks already present)'
echo "ok: autosave and flush run from a checkout with spaces, replace legacy hooks, and reinstall is a no-op"
