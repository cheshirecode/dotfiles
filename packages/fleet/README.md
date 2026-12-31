# fleet

`fleet` is a model- and harness-agnostic CLI for managing persistent coding-agent sessions through `herdr-core` (`hc`). It gives people and agents one interface to launch, steer, inspect, coordinate, and close sessions across `claude`, `codex`, `opencode`, `gemini`, `agy`, or any custom CLI.

This project lives under `packages/fleet/` in `dotfiles` and is structured to be self-contained so it can be extracted cleanly later (`git subtree split -P packages/fleet`).

## Quick start

```sh
# Build and install fleet + link fleet-* templates into herdr-core
bin/install-herdr.sh

# Verify core, templates, and available harnesses
fleet doctor

# Launch a session with a structured brief
fleet new --role coder --harness claude --brief path/to/brief.md --worktree

# Inspect and steer
fleet ls
fleet tree
fleet telemetry fl0-coder-1 --json
fleet await --children any
fleet read fl0-coder-1 --lines 100
fleet send fl0-coder-1 "run the unit tests and report"
fleet stop fl0-coder-1
fleet close fl0-coder-1
```

## Architecture & Decisions

All design decisions—including the earlier bash `herdr-fleet`/`herdr-agent` work and the `oc-herdr` lessons—are recorded in [docs/adr/README.md](docs/adr/README.md).

## Layout

```text
packages/fleet/
├── docs/adr/          # Architecture Decision Records (0001-0033)
├── templates/         # Canonical herdr-core lane templates (fleet-*.md)
├── cmd/fleet/         # CLI entrypoint
├── internal/
│   ├── agent/         # Harness/model resolution, adapters, direnv guard
│   ├── board/         # Internal fleet kanban board
│   ├── bridge/        # Bridge-note storage and size cap
│   ├── brief/         # Structured brief parser (Goal/Done when/Report to/Limits)
│   ├── cli/           # Subcommand routing, formatting, exit codes
│   ├── config/        # XDG paths and CRLF-safe KEY=VALUE config parser
│   ├── hc/            # Typed wrapper over `hc` JSON API
│   ├── hooks/         # Session hook guards and installer
│   ├── lineage/       # Lineage hierarchy and generation cap tracking
│   ├── mail/          # Station mail envelopes and triage helpers
│   ├── merge/         # Optimistic batch merge queue for worktrees
│   ├── pending/       # Read-only unified pending-work feed (board, start, merge)
│   ├── quota/         # Quota tracking and backoff helpers
│   ├── router/        # Deterministic harness/model routing and catalog cache
│   ├── serve/         # Event-driven read-only live fleet dashboard
│   ├── servicehb/     # Per-service heartbeat freshness records (ADR-0018 §5)
│   ├── startqueue/    # FIFO start queue backed by atomic JSON files
│   ├── station/       # Mail daemon, cutover, and process probes
│   ├── sweep/         # Bounded storage sweep and cleanup
│   ├── telemetry/     # Per-harness context/idle probe (opencode footer, agy unknown)
│   └── worktree/      # Git worktree isolation
└── go.mod             # Zero external dependencies (stdlib-only)
```

## Configuration & State

- Config: `${XDG_CONFIG_HOME:-~/.config}/herdr-fleet/config` (override with `HERDR_FLEET_CONFIG`; start from [config.example](config.example))
- Templates: `${HERDR_TEMPLATE_DIR:-${XDG_CONFIG_HOME:-~/.config}/herdr-core/templates}`
- Station runtime uses a usable, short `$XDG_RUNTIME_DIR/herdr-fleet`. With no usable runtime directory, the socket and PID files move to a short directory under `/tmp` keyed by user and Fleet state directory. When upgrading a running station that uses the old shared `/tmp/herdr-fleet` path, stop it using the old binary before replacing it, then start the new station. Existing mail and other durable state stay under the same state root.
- State (Phase 2+): `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/`

## Development

```sh
cd packages/fleet
go test -race ./...
go vet ./...
go build -o ~/.local/bin/fleet ./cmd/fleet
```
