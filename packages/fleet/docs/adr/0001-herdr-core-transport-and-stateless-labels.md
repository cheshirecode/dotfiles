# 0001: `herdr-core` (`hc`) transport and stateless atomic labels

Status: Accepted.

## Context

`fleet` needs to launch, inspect, steer, wait on, and close persistent interactive coding-agent terminals locally and across remote machines without re-implementing PTY multiplexing, terminal recovery, screen scraping, or SSH forwarding.

In earlier prototypes, attaching labels via a separate `hc label` call after `hc run` left a race window where a newly booted child launcher calling `hc get $HC_TERMINAL_ID --json` could see missing `fleet.harness` / `fleet.model` / `fleet.lane` labels. Separately, `herdr.dev` (including `releases.herdr.dev`) was observed DNS-blackholed network-wide (resolving to `127.0.0.1`), while GitHub remained reachable.

## Decision

1. Delegate all terminal lifecycle, PTY ownership, screen buffers, waiting, and multi-machine transport to `herdr-core` (`hc`). `fleet` never spawns background PTYs directly and never owns a daemon in Phase 1.
2. Pass fleet identity atomically at launch time via repeatable `--label` flags on `hc run --bg --json`:
   - `fleet=1`
   - `fleet.gen=<N>`
   - `fleet.lane=<template-name>`
   - `fleet.harness=<cmd>` (when overridden)
   - `fleet.model=<id>` (when overridden)
   - `fleet.worktree=<path>` (when `--worktree` is used)
   - plus any caller-supplied `--label K=V`
3. Name fleet terminals with the `fl<gen>-<short-lane>-<seq>` prefix so `fleet ls` can identify fleet members cheaply from `hc ls --json` (which omits labels) before enriching each entry via `hc get --json`.
4. Keep `herdr-core` installation independent of `fleet`: when the official CDN (`releases.herdr.dev`) is unreachable, building `github.com/herdrdev/herdr-core` from source (with submodules and Zig) is the supported fallback.

## Alternatives and consequences

- **Own PTYs / tmux / custom daemon**: duplicates what `herdr-core` already provides (terminal persistence, OSC 7/7501/7577 tracking, remote `--on` machines, and desktop app attach).
- **Post-spawn `hc label` calls**: creates a startup race with `fleet agent-exec` reading labels during boot.
- **Separate SQLite state in Phase 1**: adds drift risk against live `hc` state. Phase 1 stays stateless in `hc` labels; Phase 2 introduces `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/` only for durable records `hc` does not model (mail, task board, lineage history across closed tabs).

## Evidence / History

- `gemini-revert-herdr-scratch`: documented `herdr.dev` DNS blackhole and source build of `herdr-core 0.1.23` (`cargo build --locked --release`, Zig 0.16.0, `vendor/ghostty` submodule).
- Commit `e912e96` & isolated `herdr-core 0.1.23` rehearsal (`28 pass, 0 fail`): verified `hc run --label` passes all `fleet.*` labels atomically so the child sees them immediately in `hc get $HC_TERMINAL_ID --json`.
