#!/usr/bin/env bash
set -eu

repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
fixture="$(mktemp -d "${TMPDIR:-/tmp}/gws-dry-run.XXXXXX")"
trap 'rm -rf "$fixture"' EXIT
mkdir -p "$fixture/bin" "$fixture/home"
printf '#!/bin/sh\nprintf "Linux\\n"\n' > "$fixture/bin/uname"
for command in apt-get sudo; do
  printf '#!/bin/sh\n: > "$HOME/attempted-install"\nexit 77\n' > "$fixture/bin/$command"
done
chmod +x "$fixture/bin/"*

if ! result="$(HOME="$fixture/home" PATH="$fixture/bin" INSTALL_GWS_YES='' \
  "$BASH" "$repo/bin/install-gws.sh" --dry-run </dev/null 2>&1)"; then
  printf 'FAIL: clean non-interactive preview failed\n%s\n' "$result" >&2
  exit 1
fi
printf '%s\n' "$result" | grep -Fq '[dry-run] would run: apt install nodejs npm'
printf '%s\n' "$result" | grep -Fq '[dry-run] would run: npm install -g @googleworkspace/cli'
status=0
HOME="$fixture/home" PATH="$fixture/bin" INSTALL_GWS_YES='' \
  "$BASH" "$repo/bin/install-gws.sh" </dev/null > "$fixture/actual.log" 2>&1 || status=$?
test "$status" -eq 4
test ! -e "$fixture/home/attempted-install"
echo 'ok: missing dependencies are previewed without bypassing consent for installation'
