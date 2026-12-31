#!/usr/bin/env bash
# Public help paths should not require a worklog checkout or imported .envrc.

set -euo pipefail

# Pinned to the tree under test, not `${WORKLOG_BIN:-...}`. A developer
# profile exports WORKLOG_BIN at the *installed* skill, which is a different
# checkout; honouring it makes this fixture grade the installed helpers
# instead of the ones sitting next to it, so a fix in the working tree can
# read green against unfixed code. tests/run.sh unsets the variable, and
# deriving it here keeps the fixture honest when run by hand too.
PACKAGE_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
WORKLOG_BIN="$PACKAGE_DIR/bin"
MAIN_GO="$PACKAGE_DIR/cmd/worklog/main.go"
SCRATCH="$(mktemp -d -t worklog-help-no-env-XXXXXX)"
trap 'rm -rf "$SCRATCH"' EXIT

scripts=()
while IFS= read -r cmd; do
  [[ -n "$cmd" ]] && scripts+=("$cmd")
done < <(python3 - "$MAIN_GO" <<'PY'
import pathlib, re, sys

src = pathlib.Path(sys.argv[1]).read_text()
m = re.search(r"switch\s+name\s*\{\s*case\s+(.*?):\s*default:", src, re.DOTALL)
if not m:
    sys.stderr.write("help-no-env: could not parse command switch in main.go\n")
    sys.exit(1)
for cmd in re.findall(r'"([^"]+)"', m.group(1)):
    print(cmd)
PY
)

if [[ "${#scripts[@]}" -lt 30 ]]; then
  echo "help-no-env: expected >=30 dispatched commands in $MAIN_GO, got ${#scripts[@]}" >&2
  exit 1
fi

passed=0
failed=()
for script in "${scripts[@]}"; do
  if (
    cd "$SCRATCH"
    unset WORKLOG_REPO WORKLOG_LDAP WORKLOG_NS
    "$WORKLOG_BIN/$script.sh" --help </dev/null >/dev/null
  ); then
    if [[ -n "$(ls -A "$SCRATCH")" ]]; then
      echo "help-no-env: $script --help created files in scratch dir" >&2
      rm -rf "${SCRATCH:?}"/* "${SCRATCH:?}"/.[!.]* 2>/dev/null || true
      failed+=("$script")
    else
      passed=$((passed + 1))
    fi
  else
    echo "help-no-env: $script --help failed without repo/env" >&2
    failed+=("$script")
  fi
done

if [[ "${#failed[@]}" -gt 0 ]]; then
  echo "help-no-env: $passed/${#scripts[@]} passed; ${#failed[@]} failed: ${failed[*]}" >&2
  exit 1
fi

echo "help-no-env: ok ($passed/${#scripts[@]} commands)"
