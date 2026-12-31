#!/usr/bin/env bash
# Focused regression tests for packages/fleet/scripts/install.sh station restart
# preflight handling (ADR-0031 §3).
#
# Covers:
#   (a) restart fails config preflight -> preserves running station (no stop/start),
#       surfaces validation error on stderr, exits nonzero
#   (b) restart fails for another reason -> falls back to stop + start, surfaces error
#   (c) restart succeeds -> no stop/start, finishes with doctor

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${FLEET_INSTALL_SH:-$ROOT/packages/fleet/scripts/install.sh}"

if [ ! -f "$SCRIPT" ]; then
    echo "test_install_preflight NOT RUN — $SCRIPT missing" >&2
    exit 2
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/test-install-preflight.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0

pass() {
    echo "  PASS  $1"
    PASS=$((PASS + 1))
}

fail() {
    echo "  FAIL  $1"
    if [ -n "${2:-}" ]; then
        printf '%s\n' "$2" | sed 's/^/        /'
    fi
    FAIL=$((FAIL + 1))
}

make_stub_env() {
    local name="$1"
    local dir="$TMP/$name"
    local stubs="$dir/stubs"
    local calls="$dir/calls.log"
    mkdir -p "$stubs" "$dir/bin"
    : > "$calls"

    cat > "$stubs/go" <<'EOF'
#!/usr/bin/env bash
out=""
while [ $# -gt 0 ]; do
    if [ "$1" = "-o" ]; then
        out="$2"
        shift 2
        continue
    fi
    shift
done
if [ -z "$out" ]; then
    echo "stub go: missing -o" >&2
    exit 2
fi
cat > "$out" <<'FLEET_STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STUB_CALLS"
case "$*" in
    "station status")
        exit 0
        ;;
    "station restart")
        if [ -n "${STUB_RESTART_ERR:-}" ]; then
            printf '%s\n' "$STUB_RESTART_ERR" >&2
        fi
        exit "${STUB_RESTART_RC:-0}"
        ;;
    "station stop"|"station start"|"doctor")
        exit 0
        ;;
esac
exit 0
FLEET_STUB
chmod +x "$out"
EOF
    chmod +x "$stubs/go"
}

run_case() {
    local name="$1"
    local restart_rc="$2"
    local restart_err="$3"
    local dir="$TMP/$name"
    make_stub_env "$name"
    local out_file="$dir/out.log"
    local err_file="$dir/err.log"
    local rc=0
    env \
        PATH="$dir/stubs:$PATH" \
        FLEET_INSTALL_BIN="$dir/bin/fleet" \
        STUB_CALLS="$dir/calls.log" \
        STUB_RESTART_RC="$restart_rc" \
        STUB_RESTART_ERR="$restart_err" \
        bash "$SCRIPT" >"$out_file" 2>"$err_file" || rc=$?
    CASE_RC="$rc"
    CASE_CALLS="$dir/calls.log"
    CASE_OUT="$out_file"
    CASE_ERR="$err_file"
}

echo "test_install_preflight:"

# (a) Config preflight failure preserves running station and reports validation error.
run_case "invalid_config" 1 "fleet: station restart: invalid config /tmp/bad.toml: parse error"
if [ "$CASE_RC" -ne 0 ] \
    && ! grep -q "^station stop$" "$CASE_CALLS" \
    && ! grep -q "^station start$" "$CASE_CALLS" \
    && grep -q "invalid config /tmp/bad.toml: parse error" "$CASE_ERR" \
    && grep -q "preserving running station" "$CASE_ERR"; then
    pass "invalid config preflight preserves running station and reports error"
else
    fail "invalid config preflight preserves running station and reports error" \
        "rc=$CASE_RC calls=$(tr '\n' ',' < "$CASE_CALLS") stderr=$(cat "$CASE_ERR")"
fi

# (b) Non-config restart failure still falls back to stop + start and surfaces error.
run_case "other_failure" 1 "fleet: station restart: transient socket failure"
if [ "$CASE_RC" -eq 0 ] \
    && grep -q "^station stop$" "$CASE_CALLS" \
    && grep -q "^station start$" "$CASE_CALLS" \
    && grep -q "transient socket failure" "$CASE_ERR" \
    && grep -q "^doctor$" "$CASE_CALLS"; then
    pass "other restart failure falls back to stop + start"
else
    fail "other restart failure falls back to stop + start" \
        "rc=$CASE_RC calls=$(tr '\n' ',' < "$CASE_CALLS") stderr=$(cat "$CASE_ERR")"
fi

# (c) Successful restart does not run stop or start and finishes with doctor.
run_case "restart_ok" 0 ""
if [ "$CASE_RC" -eq 0 ] \
    && ! grep -q "^station stop$" "$CASE_CALLS" \
    && ! grep -q "^station start$" "$CASE_CALLS" \
    && grep -q "^doctor$" "$CASE_CALLS"; then
    pass "successful restart skips stop/start and runs doctor"
else
    fail "successful restart skips stop/start and runs doctor" \
        "rc=$CASE_RC calls=$(tr '\n' ',' < "$CASE_CALLS") stderr=$(cat "$CASE_ERR")"
fi

echo "Summary: ${PASS} passed, ${FAIL} failed"
[ "$FAIL" -eq 0 ]
