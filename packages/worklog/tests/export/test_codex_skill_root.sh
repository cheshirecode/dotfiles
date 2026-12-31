#!/usr/bin/env bash
set -euo pipefail
unset BASH_ENV
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"
stamp="fixture-${TMP##*.}"
artifact="$TMP/worklog-setup-$stamp.txt"
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/vault/people" "$TMP/bin"
git -C "$TMP/vault" init -q
# Use a unique output name so this fixture can run beside real exports.
cat > "$TMP/bin/date" <<'STUB'
#!/bin/sh
case "$1" in
  +%Y%m%d-%H%M%S) printf '%s\n' "$EXPORT_FIXTURE_STAMP" ;;
  *) command -p date "$@" ;;
esac
STUB
chmod +x "$TMP/bin/date"

shared="$TMP/home/.agents/skills/worklog"
legacy="$TMP/home/.codex/skills/worklog"
for root in "$shared" "$legacy"; do
  mkdir -p "$root/modes" "$root/references"
done
for path in SKILL.md modes/export.md references/protocol.md; do
  printf 'shared %s\n' "$path" > "$shared/$path"
  printf 'legacy %s\n' "$path" > "$legacy/$path"
done

run() {
  env -i HOME="$TMP/home" PATH="$TMP/bin:$PATH" TMPDIR="$TMP" \
    WORKLOG_REPO="$TMP/vault" WORKLOG_LDAP=fixture-user WORKLOG_ORG=example-org \
    WORKLOG_EXPORT_DIR="$TMP" EXPORT_FIXTURE_STAMP="$stamp" \
    bash "$ROOT/bin/export-setup.sh" >/dev/null
}

check_bundle() {
  local source="$1" path actual
  for path in SKILL.md modes/export.md references/protocol.md; do
    actual=$(awk -v path="PATH: ~/.agents/skills/worklog/$path" '
      $0 == path { in_file = 1; next }
      /^=====WORKLOG-EXPORT-END=====$/ { in_file = 0 }
      in_file && !/^=====WORKLOG-EXPORT-CONTENT=====$/
    ' "$artifact")
    if [[ "$actual" != "$source $path" ]]; then
      printf 'FAIL: expected %s content at shared export path %s\n' "$source" "$path" >&2
      return 1
    fi
  done
  printf 'ok: exported %s Codex skill bundle\n' "$source"
}

run
check_bundle shared
procedure=$(sed -n '/^Procedure:$/,/^Values masked /p' "$artifact")
for command in \
  'worklog install-hooks --data-root="/path/to/_worklog" --write' \
  'worklog install-hooks --data-root="/path/to/_worklog" --write --git-hooks-only'
do
  if ! grep -Fxq "     \`$command\`." <<<"$procedure"; then
    printf 'FAIL: generated bootstrap is missing %s\n' "$command" >&2
    exit 1
  fi
done
printf 'ok: generated bootstrap uses the compiled hook commands\n'
mv "$shared" "$TMP/unused-shared"
run
check_bundle legacy
