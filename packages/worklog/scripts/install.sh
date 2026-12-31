#!/usr/bin/env bash
set -euo pipefail

PACKAGE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
TARGET="${WORKLOG_INSTALL_BIN:-$HOME/.local/bin/worklog}"
DIR="$(dirname "$TARGET")"

if ! command -v go >/dev/null 2>&1; then
  echo "worklog: Go 1.24 or later is required to build the CLI" >&2
  exit 1
fi

mkdir -p "$DIR"
DIR="$(cd "$DIR" && pwd -P)"
TARGET="$DIR/$(basename "$TARGET")"
TEMP="$(mktemp "$DIR/.worklog.install.XXXXXX")"
trap 'rm -f "$TEMP"' EXIT

(
  cd "$PACKAGE"
  go build -ldflags "-X 'main.defaultBin=$PACKAGE/bin'" -o "$TEMP" ./cmd/worklog
)
chmod 0755 "$TEMP"
mv -f "$TEMP" "$TARGET"
printf 'Installed %s\n' "$TARGET"
