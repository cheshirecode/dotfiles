#!/usr/bin/env bash
set -euo pipefail

# Atomic installer for fleet (Linux & macOS).
# Builds ./cmd/fleet to a sibling temp file next to FLEET_INSTALL_BIN,
# chmods 0755, atomically mv's it into place, reloads/restarts station
# if it is running, and finishes with `fleet doctor`.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FLEET_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
TARGET_BIN="${FLEET_INSTALL_BIN:-${HOME}/.local/bin/fleet}"
TARGET_DIR="$(dirname "${TARGET_BIN}")"

mkdir -p "${TARGET_DIR}"

TMP_BIN="$(mktemp "${TARGET_DIR}/.fleet.install.XXXXXX")"
cleanup() {
    rm -f "${TMP_BIN}"
}
trap cleanup EXIT

GIT_SHA=""
if command -v git >/dev/null 2>&1; then
    GIT_SHA="$(git -C "${FLEET_DIR}" rev-parse --short HEAD 2>/dev/null || true)"
fi

BUILD_ARGS=()
if [[ -n "${GIT_SHA}" ]]; then
    BUILD_ARGS+=(-ldflags "-X main.gitSHA=${GIT_SHA}")
fi

echo "Building fleet from ${FLEET_DIR}..."
(
    cd "${FLEET_DIR}"
    if ((${#BUILD_ARGS[@]} > 0)); then
        go build "${BUILD_ARGS[@]}" -o "${TMP_BIN}" ./cmd/fleet
    else
        go build -o "${TMP_BIN}" ./cmd/fleet
    fi
)

chmod 0755 "${TMP_BIN}"
mv -f "${TMP_BIN}" "${TARGET_BIN}"
echo "Installed ${TARGET_BIN}${GIT_SHA:+ (sha ${GIT_SHA})}"

station_running=0
if "${TARGET_BIN}" station status >/dev/null 2>&1; then
    station_running=1
fi

if ((station_running == 1)); then
    echo "Station is running; reloading..."
    if "${TARGET_BIN}" station reload >/dev/null 2>&1; then
        echo "Station reloaded."
    else
        echo "Reload not supported; restarting station..."
        "${TARGET_BIN}" station stop
        "${TARGET_BIN}" station start
    fi
fi

echo "Running fleet doctor..."
"${TARGET_BIN}" doctor
