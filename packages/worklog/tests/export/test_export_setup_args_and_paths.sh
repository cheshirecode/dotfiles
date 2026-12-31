#!/usr/bin/env bash
# Regression tests for export-setup.sh (P1-2):
#   - -h|--help works outside a vault without creating an export file
#   - unknown args exit 2
#   - /home/<user>/ paths are scrubbed in addition to /Users/<user>/
#   - check_residue escapes regex metacharacters and avoids \x00 literal match

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
EXPORT_SCRIPT="$ROOT/bin/export-setup.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FAIL=0

pass() { printf '  PASS   %s\n' "$1"; }
fail() { FAIL=1; printf '  FAIL   %s\n' "$1" >&2; }

# 1. --help and -h outside a vault write nothing
mkdir -p "$TMP/empty" "$TMP/out"
for flag in --help -h; do
  set +e
  out="$(cd "$TMP/empty" && env -i HOME="$TMP/empty" PATH="$PATH" WORKLOG_EXPORT_DIR="$TMP/out" bash "$EXPORT_SCRIPT" "$flag" 2>&1)"
  rc=$?
  set -e
  if [[ "$rc" -eq 0 ]] && grep -q "Usage:" <<<"$out" && [[ -z "$(ls -A "$TMP/out")" ]]; then
    pass "export-setup.sh $flag exits 0 with no vault and no output file"
  else
    fail "export-setup.sh $flag failed (rc=$rc, files=$(ls -A "$TMP/out")): $out"
  fi
done

# 2. Unknown arg exits 2
set +e
out="$(cd "$TMP/empty" && env -i HOME="$TMP/empty" PATH="$PATH" WORKLOG_EXPORT_DIR="$TMP/out" bash "$EXPORT_SCRIPT" --bogus 2>&1)"
rc=$?
set -e
if [[ "$rc" -eq 2 ]] && grep -q "unknown arg: --bogus" <<<"$out"; then
  pass "export-setup.sh rejects unknown arg with exit 2"
else
  fail "expected exit 2 on --bogus (rc=$rc): $out"
fi

# 3. /home/<user>/ and /Users/<user>/ path scrubbing (assembled at runtime so
# no hardcoded home path literal sits in the tracked fixture).
SCRUB_FN="$(sed -n '/^scrub() {/,/^}/p' "$EXPORT_SCRIPT")"
mac_path="/""Users""/alice/work/foo"
linux_path="/""home""/bob/.config/bar"
scrub_out="$(printf '%s\n%s\n' "$mac_path" "$linux_path" | LDAP=tester ORG_SLUG='' ORG_DOMAIN='' ORG_REPOS='' bash -c "$SCRUB_FN; scrub")"
if grep -qx '[~]/work/foo' <<<"$scrub_out" && grep -qx '[~]/.config/bar' <<<"$scrub_out"; then
  pass "scrub() redacts both /Users/<user>/ and /home/<user>/ paths"
else
  fail "path scrubbing failed: $scrub_out"
fi

# 4. check_residue escapes metacharacters and does not match literal x00
mkdir -p "$TMP/vault/people" "$TMP/home"
git -C "$TMP/vault" init -q
cat > "$TMP/vault/README.md" <<'MD'
Non-matching domain string: @acmeXcom
Literal x00 string: x00
MD
set +e
out="$(cd "$TMP/vault" && env -i HOME="$TMP/home" PATH="$PATH" WORKLOG_REPO="$TMP/vault" WORKLOG_LDAP=tester WORKLOG_ORG='' WORKLOG_ORG_DOMAIN='acme.com' WORKLOG_ORG_REPOS='' WORKLOG_EXPORT_DIR="$TMP/out" bash "$EXPORT_SCRIPT" --dry-run 2>&1)"
rc=$?
set -e
if [[ "$rc" -eq 0 ]] && ! grep -q "org-identifier residue" <<<"$out"; then
  pass "check_residue escapes regex dots and avoids x00 false positive"
else
  fail "unexpected residue warning (rc=$rc): $out"
fi

exit "$FAIL"
