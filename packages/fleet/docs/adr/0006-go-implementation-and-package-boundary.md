# 0006: Go implementation and standalone-ready package boundary

Status: Accepted.

## Context

`fleet` began as three bash scripts (`bin/herdr-fleet`, `bin/herdr-agent`, `bin/install-herdr.sh`, `e912e96`) with Python one-liners embedded for JSON parsing. That worked for initial prototyping, but:

- It inherited Bash 3.2 vs 5.x differences, quoting hazards, and subprocess overhead (N+1 Python invocations in `ls`).
- Phase 2–4 features (`tree` lineage graphs, `mail`, `task` board, `await`, `supervise`, `relay`, `serve` dashboard) require structured state, concurrency, HTTP serving, and reliable cross-platform packaging.
- Keeping `fleet` cleanly extractable from `dotfiles` requires a strict package boundary with no upward imports into `dotfiles` internals.

Three language options were weighed against the local WSL2 environment (Rust `1.100.1`, Go `1.27.5`, Python `3.12.3` + `uv`):
- **Rust**: aligns with the predecessor `apps/fleet` prototype and `herdr-core`, single static binary, but slower compile loop and heavier HTTP/daemon ergonomics.
- **Go**: single static binary, sub-second incremental compile/test loop, effortless cross-compilation (`GOOS=linux/darwin`), stdlib `net/http` + `encoding/json` + `os/exec`, zero external dependencies needed for Phase 1.
- **Python**: fastest prototyping, but requires a Python runtime on every remote `--on` machine and weaker daemon/binary distribution.

## Decision

1. Implement `fleet` in **Go** (module `github.com/cheshirecode/fleet`, `go 1.24`, zero external dependencies in Phase 1).
2. Name the primary and sole CLI command **`fleet`**. Replace the bash `bin/herdr-fleet` and `bin/herdr-agent` scripts cleanly (templates invoke `command: fleet agent-exec`).
3. House the entire project under `packages/fleet/` with canonical templates in `packages/fleet/templates/`, ADRs in `packages/fleet/docs/adr/`, and Go code in `cmd/fleet/` + `internal/*`. Avoid any references to `dotfiles`-specific files inside Go code (other than the optional `opencode` `.envrc` discovery fallback described in ADR-0005).
4. Build and install `fleet` atomically via `packages/fleet/scripts/install.sh` (temp sibling + `chmod 0755` + `rename(2)`, per [ADR-0027](0027-seamless-cross-platform-fleet-updates.md) §1). `bin/install-herdr.sh` continues to link `oc-opencode`, `paper-mcp`, `worklog-mcp`, and `gdrive-mcp`; its in-place `go build -o "$BIN_DIR/fleet"` path is a remaining consolidation gap noted in ADR-0027.
5. Wire `packages/fleet` into `tests/run.sh packages` (`go test -race ./...` and `go vet ./...`, skipped cleanly if `go` is absent).

## Alternatives and consequences

- **Rust**: remains valid if `fleet` ever links `herdr-core` as a library, but since ADR-0001 communicates exclusively over `hc`'s CLI/JSON contract, Go's compile speed and stdlib HTTP/JSON/exec ergonomics deliver higher iteration velocity with the same single-binary deployment model.
- **Keeping `herdr-fleet`/`herdr-agent` compatibility shims**: avoided per owner choice to keep one canonical CLI surface (`fleet`) and prevent dual-name drift.

## Evidence / History

- Owner decision (2026-12-23): selected Go over Rust/Python and `fleet` as sole command replacing `herdr-fleet`/`herdr-agent`.
- Toolchain verified on WSL2: `go version go1.27.5 linux/amd64`.
- Prior `packages/oc-herdr` Rust prototype was partial (doctor + gen only) and already removed in `84d73b2`/`56de86d`.
