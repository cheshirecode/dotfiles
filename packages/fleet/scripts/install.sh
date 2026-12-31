#!/usr/bin/env bash
set -euo pipefail

# Atomic installer for fleet (Linux & macOS).
# Builds ./cmd/fleet to a sibling temp file next to FLEET_INSTALL_BIN,
# chmods 0755, atomically mv's it into place, restarts station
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
    echo "Station is running; restarting..."
    restart_rc=0
    restart_err=""
    restart_err="$("${TARGET_BIN}" station restart 2>&1 >/dev/null)" || restart_rc=$?
    if ((restart_rc == 0)); then
        echo "Station restarted."
    elif [[ "${restart_err}" == *"fleet: station restart: invalid config"* ]]; then
        echo "Restart aborted due to invalid config; preserving running station." >&2
        printf '%s\n' "${restart_err}" >&2
        exit "${restart_rc}"
    else
        echo "Restart failed; stopping and starting station..."
        if [[ -n "${restart_err}" ]]; then
            printf '%s\n' "${restart_err}" >&2
        fi
        "${TARGET_BIN}" station stop
        "${TARGET_BIN}" station start
    fi
fi

echo "Running fleet doctor..."
"${TARGET_BIN}" doctor
