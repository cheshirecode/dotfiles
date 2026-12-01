#!/usr/bin/env bash
# bin/install-ecr-login.sh must install only the pinned helper, skip non-Linux
# and non-amd64 hosts, discard a download whose sha256 is not the pin, never
# fail its caller, and re-link without re-downloading. No network: every URL
# is file://, and a curl wrapper logs each fetch.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
SCRIPT="$REPO/bin/install-ecr-login.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/install-ecr.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

# 1. The pin itself: the release the boxes were verified on, and its digest.
grep -qx 'ECR_LOGIN_VERSION=0.10.1' "$SCRIPT" || note "case 1: version is not pinned to 0.10.1"
grep -qx 'ECR_LOGIN_SHA256=ae5f2c0f1a2283f687e24a529f41d58f29c0a5bcfa0b60d1d3f8dc33b7eac4f2' "$SCRIPT" ||
  note "case 1: sha256 is not pinned to the 0.10.1 linux-amd64 release digest"

# A fake release tree served over file:// and a curl that logs every call.
mkdir -p "$TMP/rel/0.10.1/linux-amd64" "$TMP/bin"
printf '#!/bin/sh\necho fake-ecr-login\n' > "$TMP/rel/0.10.1/linux-amd64/docker-credential-ecr-login"
real_curl="$(command -v curl)" || { echo "FAIL: curl is required by this fixture"; exit 1; }
cat > "$TMP/bin/curl" <<EOF
#!/bin/sh
echo "\$*" >> "$TMP/curl.log"
exec "$real_curl" "\$@"
EOF
chmod +x "$TMP/bin/curl"
FAKE_SHA="$(sha256sum "$TMP/rel/0.10.1/linux-amd64/docker-credential-ecr-login" | cut -d' ' -f1)"

# A copy whose pin is the fake binary's digest, for the paths that must install.
# Copied, not edited in place: the tracked script keeps the real pin.
sed "s/^ECR_LOGIN_SHA256=.*/ECR_LOGIN_SHA256=$FAKE_SHA/" "$SCRIPT" > "$TMP/install-ecr-login.sh"
grep -q "^ECR_LOGIN_SHA256=$FAKE_SHA\$" "$TMP/install-ecr-login.sh" || { echo "FAIL: could not repin the copy"; exit 1; }

run() {  # <case dir> <script> [VAR=value]...
  local d="$1" s="$2"; shift 2
  mkdir -p "$d/home"
  : > "$TMP/curl.log"
  env -i HOME="$d/home" PATH="$TMP/bin:/usr/bin:/bin" \
    ECR_LOGIN_BASE_URL="file://$TMP/rel" ECR_LOGIN_OS=Linux ECR_LOGIN_ARCH=x86_64 \
    ECR_LOGIN_BIN_DIR="$d/home/.local/bin" ECR_LOGIN_CACHE_DIR="$d/cache" \
    "$@" bash "$s" > "$d/out" 2>&1
  echo $? > "$d/rc"
}
link_of() { readlink "$1/home/.local/bin/docker-credential-ecr-login" 2>/dev/null; }

# 2. macOS: skipped, nothing fetched, nothing linked, exit 0.
run "$TMP/c2" "$TMP/install-ecr-login.sh" ECR_LOGIN_OS=Darwin
[ "$(cat "$TMP/c2/rc")" = 0 ] || note "case 2: Darwin exited non-zero"
grep -q 'skipped (Darwin is not Linux)' "$TMP/c2/out" || note "case 2: Darwin skip not reported"
[ -s "$TMP/curl.log" ] && note "case 2: Darwin fetched anyway"
[ -e "$TMP/c2/home/.local/bin/docker-credential-ecr-login" ] && note "case 2: Darwin got a link"

# 3. Linux arm64: skipped the same way.
run "$TMP/c3" "$TMP/install-ecr-login.sh" ECR_LOGIN_ARCH=aarch64
[ "$(cat "$TMP/c3/rc")" = 0 ] || note "case 3: aarch64 exited non-zero"
grep -q 'skipped (aarch64 is not amd64)' "$TMP/c3/out" || note "case 3: aarch64 skip not reported"
[ -s "$TMP/curl.log" ] && note "case 3: aarch64 fetched anyway"

# 4. The tracked script against the fake binary: digest differs from the pin,
#    so the download is discarded, nothing is cached or linked, exit 0.
run "$TMP/c4" "$SCRIPT"
[ "$(cat "$TMP/c4/rc")" = 0 ] || note "case 4: sha mismatch exited non-zero"
grep -q "sha256 mismatch for 0.10.1 (got $FAKE_SHA)" "$TMP/c4/out" || note "case 4: sha mismatch not reported"
[ -e "$TMP/c4/cache/0.10.1/docker-credential-ecr-login" ] && note "case 4: a mismatched binary was cached"
[ -n "$(ls -A "$TMP/c4/cache/0.10.1" 2>/dev/null)" ] && note "case 4: the temp download was left behind"
[ -e "$TMP/c4/home/.local/bin/docker-credential-ecr-login" ] && note "case 4: a mismatched binary was linked"

# 5. Download failure: warned, not linked, exit 0.
run "$TMP/c5" "$TMP/install-ecr-login.sh" ECR_LOGIN_BASE_URL="file://$TMP/missing"
[ "$(cat "$TMP/c5/rc")" = 0 ] || note "case 5: download failure exited non-zero"
grep -q 'warning: ecr-login: download failed' "$TMP/c5/out" || note "case 5: download failure not reported"
[ -e "$TMP/c5/home/.local/bin/docker-credential-ecr-login" ] && note "case 5: linked after a failed download"

# 6. Matching digest: cached and linked; a rerun fetches nothing and is silent.
#    Then the overlay wipe: link gone, cache kept -> relinked without a fetch.
run "$TMP/c6" "$TMP/install-ecr-login.sh"
[ "$(cat "$TMP/c6/rc")" = 0 ] || note "case 6: install exited non-zero"
[ "$(link_of "$TMP/c6")" = "$TMP/c6/cache/0.10.1/docker-credential-ecr-login" ] || note "case 6: not linked to the cached binary"
[ -x "$TMP/c6/cache/0.10.1/docker-credential-ecr-login" ] || note "case 6: cached binary is not executable"
grep -q '0.10.1/linux-amd64/docker-credential-ecr-login' "$TMP/curl.log" || note "case 6: did not fetch the pinned version's URL"
run "$TMP/c6" "$TMP/install-ecr-login.sh"
[ -s "$TMP/curl.log" ] && note "case 6: rerun fetched again"
[ -s "$TMP/c6/out" ] && note "case 6: rerun was not silent: $(head -1 "$TMP/c6/out")"
rm -f "$TMP/c6/home/.local/bin/docker-credential-ecr-login"
run "$TMP/c6" "$TMP/install-ecr-login.sh"
[ -s "$TMP/curl.log" ] && note "case 6: relink after a wiped ~/.local fetched again"
[ "$(link_of "$TMP/c6")" = "$TMP/c6/cache/0.10.1/docker-credential-ecr-login" ] || note "case 6: not relinked after a wiped ~/.local"

# 7. An existing symlink elsewhere (the hand-made one) is repointed; a regular
#    file is someone's own install and is left alone.
mkdir -p "$TMP/c7/home/.local/bin"
ln -s /nonexistent/elsewhere "$TMP/c7/home/.local/bin/docker-credential-ecr-login"
run "$TMP/c7" "$TMP/install-ecr-login.sh"
[ "$(link_of "$TMP/c7")" = "$TMP/c7/cache/0.10.1/docker-credential-ecr-login" ] || note "case 7: foreign symlink not repointed"
mkdir -p "$TMP/c7b/home/.local/bin"
echo mine > "$TMP/c7b/home/.local/bin/docker-credential-ecr-login"
run "$TMP/c7b" "$TMP/install-ecr-login.sh"
[ "$(cat "$TMP/c7b/home/.local/bin/docker-credential-ecr-login")" = mine ] || note "case 7: a regular file was replaced"
grep -q 'is not a symlink; left alone' "$TMP/c7b/out" || note "case 7: leaving a regular file was not reported"

# 8. install.sh: on Coder a failing helper install warns and the installer still
#    completes; off Coder the step does not run at all.
run_install() {  # <case dir> <coder workspace id or empty>
  mkdir -p "$1/home"
  : > "$TMP/curl.log"
  (cd "$REPO" && env -i HOME="$1/home" CODER_SYMLINK_DIR="$1/home" HOOK_BIN_DIR="$1/hookbin" \
    LOCAL_START_DIR="$1/no-local-start.d" PUSH_IDENTITY_ROOTS="$1/no-roots" DOTFILES_NO_APT=1 \
    DOTFILES_NO_IMPECCABLE=1 PATH="$TMP/bin:/usr/bin:/bin" DOTFILES_PRIMARY="$TMP/no-primary" \
    CODER_WORKSPACE_ID="$2" ECR_LOGIN_BASE_URL="file://$TMP/rel" ECR_LOGIN_OS=Linux ECR_LOGIN_ARCH=x86_64 \
    bash install.sh > "$1/out" 2>&1)
  echo $? > "$1/rc"
}
run_install "$TMP/c8" ws-test
[ "$(cat "$TMP/c8/rc")" = 0 ] || note "case 8: install.sh exited non-zero after a failed helper install"
grep -q 'Dotfiles installation complete.' "$TMP/c8/out" || note "case 8: install.sh did not complete"
grep -q 'warning: ecr-login: sha256 mismatch' "$TMP/c8/out" || note "case 8: install.sh did not run the helper install on Coder"
run_install "$TMP/c8b" ""
grep -q 'ecr-login' "$TMP/c8b/out" && note "case 8: helper install ran off Coder"
[ -s "$TMP/curl.log" ] && note "case 8: off Coder fetched anyway"

[ "$fails" -eq 0 ] || exit 1
echo "ok: ecr-login pin, skips, mismatch, failure, idempotence and install.sh wiring"
