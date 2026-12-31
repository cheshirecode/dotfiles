#!/usr/bin/env bash
# Red-path fixture for tools/doc-structure-guard.py.
# Copies a minimal repo tree into a disposable /tmp dir and proves every check
# exits 0 when valid and exits 1 with a specific diagnostic for each mutation:
#   1. broken relative markdown link
#   2. missing packages/fleet/internal/* directory in packages/fleet/README.md
#   3. stale ADR range in packages/fleet/README.md
#   4. missing packages/* entry in README.md ## Ecosystem
#   5. unlinked doc under docs/ emits advisory warning and still exits 0
#   6. external URLs, anchors, mailto:, file://, and fenced code are ignored

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
GUARD="$REPO/tools/doc-structure-guard.py"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/doc-structure-fixture.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }

build_green_tree() {
  local dir="$1"
  rm -rf "$dir"
  mkdir -p "$dir/docs" \
           "$dir/packages/fleet/internal/agent" \
           "$dir/packages/fleet/internal/cli" \
           "$dir/packages/fleet/docs/adr" \
           "$dir/packages/sample-pkg"

  cat > "$dir/README.md" <<'EOF'
# Sample

See [guide](docs/guide.md) and [external](https://example.com) and
[mail](mailto:test@example.com) and [anchor](#ecosystem) and
[local](file:///tmp/ignored).

```markdown
[not-a-link](docs/does-not-exist-in-fence.md)
```

Inline `[ignored](docs/ignored-inline.md)`.

## Ecosystem

- `packages/fleet` — [packages/fleet/README.md](packages/fleet/README.md)
- `packages/sample-pkg` — sample package

## License

MIT
EOF

  cat > "$dir/CLAUDE.md" <<'EOF'
# Rules
EOF

  cat > "$dir/docs/guide.md" <<'EOF'
# Guide
EOF

  cat > "$dir/packages/fleet/README.md" <<'EOF'
# fleet

## Layout

```text
packages/fleet/
├── docs/adr/          # Architecture Decision Records (0001-0002)
├── internal/
│   ├── agent/         # Agent adapter
│   └── cli/           # CLI entrypoint
└── go.mod
```
EOF

  cat > "$dir/packages/fleet/docs/adr/0001-first.md" <<'EOF'
# 0001: First
Status: Accepted
EOF

  cat > "$dir/packages/fleet/docs/adr/0002-second.md" <<'EOF'
# 0002: Second
Status: Accepted
EOF
}

run_guard() {
  python3 "$GUARD" --root "$1" 2>&1
}

# 0. Green baseline.
TREE="$TMP/green"
build_green_tree "$TREE"
if out=$(run_guard "$TREE"); then
  printf '%s\n' "$out" | grep -q '^doc-structure-guard: ok' \
    || note "green tree: missing ok summary: $out"
  printf '%s\n' "$out" | grep -q '^warning: unlinked doc:' \
    && note "green tree: unexpected unlinked warning: $out"
else
  note "green tree: expected exit 0, got: $out"
fi

# 1. Broken relative markdown link -> exit 1 naming file and target.
TREE="$TMP/broken-link"
build_green_tree "$TREE"
printf '\nSee [missing](docs/missing.md).\n' >> "$TREE/CLAUDE.md"
out=$(run_guard "$TREE"); rc=$?
[ "$rc" -eq 1 ] || note "broken link: expected exit 1, got $rc: $out"
printf '%s\n' "$out" | grep -q "CLAUDE.md:.*broken link 'docs/missing.md'" \
  || note "broken link: missing specific diagnostic: $out"

# 2. Missing internal/* package in packages/fleet/README.md -> exit 1.
TREE="$TMP/missing-internal"
build_green_tree "$TREE"
mkdir -p "$TREE/packages/fleet/internal/router"
out=$(run_guard "$TREE"); rc=$?
[ "$rc" -eq 1 ] || note "missing internal pkg: expected exit 1, got $rc: $out"
printf '%s\n' "$out" | grep -q "packages/fleet/README.md: internal/router/ missing from layout tree" \
  || note "missing internal pkg: missing specific diagnostic: $out"

# 3. Stale ADR range in packages/fleet/README.md -> exit 1.
TREE="$TMP/stale-adr"
build_green_tree "$TREE"
cat > "$TREE/packages/fleet/docs/adr/0003-third.md" <<'EOF'
# 0003: Third
Status: Proposed
EOF
out=$(run_guard "$TREE"); rc=$?
[ "$rc" -eq 1 ] || note "stale ADR range: expected exit 1, got $rc: $out"
printf '%s\n' "$out" | grep -q "ADR range says 0001-0002, highest file is 0003" \
  || note "stale ADR range: missing specific diagnostic: $out"

# 4. Missing packages/* entry in README.md ## Ecosystem -> exit 1.
TREE="$TMP/missing-eco"
build_green_tree "$TREE"
mkdir -p "$TREE/packages/unlisted-pkg"
out=$(run_guard "$TREE"); rc=$?
[ "$rc" -eq 1 ] || note "missing Ecosystem pkg: expected exit 1, got $rc: $out"
printf '%s\n' "$out" | grep -q "README.md: ## Ecosystem missing entry for packages/unlisted-pkg" \
  || note "missing Ecosystem pkg: missing specific diagnostic: $out"

# 5. Unlinked doc under docs/ -> warning only, still exits 0.
TREE="$TMP/unlinked-doc"
build_green_tree "$TREE"
cat > "$TREE/docs/orphan.md" <<'EOF'
# Orphan
EOF
out=$(run_guard "$TREE"); rc=$?
[ "$rc" -eq 0 ] || note "unlinked doc: expected exit 0 (advisory), got $rc: $out"
printf '%s\n' "$out" | grep -q "^warning: unlinked doc: docs/orphan.md$" \
  || note "unlinked doc: missing warning line: $out"

if [ "$fails" -ne 0 ]; then
  exit 1
fi
echo "ok: doc-structure-guard fixture (green, broken link, missing internal pkg, stale ADR range, missing Ecosystem pkg, unlinked advisory)"
