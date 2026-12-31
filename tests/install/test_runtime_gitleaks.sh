#!/usr/bin/env bash
# Exercise consent, checksum mismatch and release placement without network.
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
fixture="$(mktemp -d)"
trap 'rm -rf "$fixture"' EXIT
PYTHONPATH="$(python3 -c 'import pathlib, yaml; print(pathlib.Path(yaml.__file__).resolve().parents[1])')"
export PYTHONPATH
export HOME="$fixture/home" RELEASE_TRACE="$fixture/trace" FIXTURE_PAYLOAD="$fixture/payload"
unset INSTALL_RUNTIME_DEPS_YES BASH_ENV ENV
mkdir -p "$HOME" "$fixture/stubs" "$FIXTURE_PAYLOAD"
printf '#!/bin/sh\nprintf "fixture gitleaks version\\n"\n' > "$FIXTURE_PAYLOAD/gitleaks"
chmod +x "$FIXTURE_PAYLOAD/gitleaks"
tar -czf "$FIXTURE_PAYLOAD/release" -C "$FIXTURE_PAYLOAD" gitleaks
for tool in gh git rg jq direnv; do
  printf '#!/bin/sh\nif [ "$1" = --version ]; then echo "fixture 9.99"; else exit 91; fi\n' > "$fixture/stubs/$tool"
done
cat > "$fixture/stubs/uname" <<'STUB'
#!/bin/sh
case "$1" in
  -s) echo Linux ;;
  -m) echo aarch64 ;;
esac
STUB
cat > "$fixture/stubs/curl" <<'STUB'
#!/bin/sh
printf '%s\n' "$2" >> "$RELEASE_TRACE"
test "$3" = -o || exit 91
cp "$FIXTURE_PAYLOAD/release" "$4"
STUB
cat > "$fixture/stubs/sha256sum" <<'STUB'
#!/bin/sh
printf '%s  %s\n' "${FIXTURE_CHECKSUM:-wrong}" "$1"
STUB
cat > "$fixture/stubs/sudo" <<'STUB'
#!/bin/sh
exec "$@"
STUB
cat > "$fixture/stubs/apt-get" <<'STUB'
#!/bin/sh
case "$*" in
  'update -qq') ;;
  'install -y curl')
    printf '%s\n' 'installed curl' >> "$RELEASE_TRACE"
    cp "$FIXTURE_PAYLOAD/curl" "${0%/*}/curl"
    ;;
  *) exit 91 ;;
esac
STUB
chmod +x "$fixture/stubs/"*
cp "$fixture/stubs/curl" "$FIXTURE_PAYLOAD/curl"
# Keep the process PATH free of any preexisting gitleaks. Use a private
# symlink farm for the real tools the fixture needs.
for tool in bash env cat cp chmod cut dirname grep gzip head install mkdir mktemp rm sort tar uname unlink python3; do
  [[ -e "$fixture/stubs/$tool" ]] || ln -s "$(command -v "$tool")" "$fixture/stubs/$tool"
done
export PATH="$fixture/stubs"
rc=0
"$repo/bin/install-runtime-deps.sh" < /dev/null > "$fixture/consent" 2>&1 || rc=$?
[[ "$rc" == 4 ]]
[[ ! -e "$RELEASE_TRACE" && ! -e "$HOME/.local" ]]
export INSTALL_RUNTIME_DEPS_YES=1
dest="$HOME/.local/bin/gitleaks"
for existing in no yes; do
  if [[ "$existing" == yes ]]; then
    mkdir -p "$(dirname "$dest")"
    printf 'keep these bytes\n' > "$dest"
  fi
  rc=0
  "$repo/bin/install-runtime-deps.sh" > "$fixture/mismatch" 2>&1 || rc=$?
  if [[ "$rc" != 4 ]]; then
    echo "FAIL: checksum mismatch returned $rc instead of 4"
    cat "$fixture/mismatch"
    exit 1
  fi
  grep -Fq 'checksum mismatch' "$fixture/mismatch"
  if [[ "$existing" == no ]]; then
    [[ ! -e "$dest" ]]
  else
    [[ "$(cat "$dest")" == 'keep these bytes' && ! -x "$dest" ]]
  fi
done

export FIXTURE_CHECKSUM=e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080
"$repo/bin/install-runtime-deps.sh" > "$fixture/success"
grep -Fq 'export PATH="$HOME/.local/bin:$PATH"' "$fixture/success"
[[ "$(PATH="$HOME/.local/bin:$PATH" gitleaks --version)" == 'fixture gitleaks version' ]]
trace_before="$(cat "$RELEASE_TRACE")"
"$repo/bin/install-runtime-deps.sh" > "$fixture/retry"
[[ "$(cat "$RELEASE_TRACE")" == "$trace_before" ]]
grep -Fxq 'https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_arm64.tar.gz' "$RELEASE_TRACE"
export HOME="$fixture/lean-home"
mkdir -p "$HOME"
unlink "$fixture/stubs/curl"
"$repo/bin/install-runtime-deps.sh" > "$fixture/lean"
grep -Fxq 'installed curl' "$RELEASE_TRACE"
[[ "$(PATH="$HOME/.local/bin:$PATH" gitleaks --version)" == 'fixture gitleaks version' ]]
echo 'ok: consent and checksum gates preserve destinations; a verified fallback resolves and reruns offline'
