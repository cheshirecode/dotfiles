# 0011: Worklog-paired respawn and 3 KB bridge memory cap

Status: Accepted.

## Context

Stateless respawn (`ADR-0008`) solves context bloat inside a single session, but creates two opposing risks:

1. **Losing in-flight context**: cycling a session without an external checkpoint drops decisions, verification results, and the exact next step.
2. **Startup memory bloat**: stuffing durable history back into harness instruction/memory files (`CLAUDE.md`, `GEMINI.md`, `AGENTS.md`, or ad-hoc bridge notes) silently burns startup tokens on every turn, eats into `RESPAWN_TOKENS`, and drifts from Worklog as the single source of truth.

Both failure modes weaken multi-generation reliability. A clear contract is needed separating durable knowledge (Worklog) from the tiny ephemeral handoff note bridging one respawn generation to the next.

## Decision

### 1. Worklog-paired respawn
- Every `fleet cycle` and station auto-respawn **must** pair with `worklog-memory` (via MCP/CLI checkpoint or an explicit Worklog slug pointer in the brief/bridge note).
- Durable task state, architectural decisions, open questions, and verification evidence live in **Worklog**, never in chat transcripts or oversized memory files.

### 2. Per-lineage bridge note (`packages/fleet/internal/bridge`)
- To close the immediate handoff gap across a respawn (e.g., exact next command, failing test name, active branch/worktree, Worklog slug), each lineage may maintain a short bridge note stored at:
  - `${XDG_STATE_HOME:-~/.local/state}/herdr-fleet/bridge/<sanitized-lineage>.md`
- Lineage identifiers are sanitized deterministically (rejecting path traversal / empty names) so bridge files never escape the state directory.

### 3. Hard 3072-byte (3 KB) ceiling across all harnesses
- Enforce a hard maximum of **`3072` bytes (3 KB)** on:
  - every per-lineage bridge note, and
  - every harness-startup memory file across every harness in `HARNESS_ORDER`, present and future (currently `opencode`, `agy`, `claude`, `codex`, `gemini`).
- Exact enforcement semantics:
  - **Write rejects over-cap input**: if payload length `> 3072` bytes, `fleet bridge write` fails with a non-zero exit code (`2` for invalid flags/usage or `3` for over-cap payload) and writes nothing. **Never silently truncate.**
  - **80% soft warning (`2457 B`)**: notes at or above `SoftWarnBytes` (`(MaxBytes * 80) / 100 = 2457` B, shipped in `823fbc9`) emit a non-fatal near-cap warning (`near_cap: true` in JSON when `2457 <= bytes <= max_bytes`).
  - **Read and check report exact byte counts**: checking an oversized file reports its exact byte size and limit, and exits non-zero.
  - **Separate `absent` from `ok`**: a missing bridge note or memory file reports `absent` (never collapsed into `ok` or `0` bytes silently treated as healthy).

### 4. CLI surface
- `fleet bridge write [--lineage ID] (--file F | - | stdin)`
  - Accepts `--file F`, explicit stdin marker `-`, or implicit stdin when omitted; validates lineage and checks byte length `<= 3072` before atomic write.
  - Exits `0` on success, `2` on invalid args/missing input, `3` when input exceeds `3072` bytes.
- `fleet bridge read [--lineage ID]`
  - Prints the bridge note content and reports `absent` distinctly (non-zero when missing or unreadable).
- `fleet bridge check [--lineage ID | --all | --path FILE] [--max-bytes 3072] [--json]`
  - Reports exact `bytes`, `max_bytes`, optional `near_cap` (`>= 80%` / `2457 B` and `<= max_bytes`), and four-state `state` (`CheckResult.State`): `ok` | `over-cap` | `absent` | `unknown`.
  - Exits `0` for `ok` and unconditionally `0` for `absent`; exits `3` on `over-cap` and `1` on `unknown`.
  - Note: `fleet bridge read` exits non-zero when absent because it is a consumer expecting content to load, whereas `fleet bridge check` reports `absent` as a distinct four-state diagnostic (`ok` | `over-cap` | `absent` | `unknown`) with exit `0`.

### 5. `fleet doctor` integration
- `fleet doctor` inspects bridge notes and configured harness-startup memory files and reports byte budget status using the same four states: `ok`, `over-cap`, `absent`, `unknown`.
- Oversized files surface exact byte counts and recommend trimming into Worklog rather than silently passing.

### 6. Codification across fleet instructions
- `skills/fleet/SKILL.md` and `packages/fleet/templates/fleet-*.md` instruct every harness (`opencode`, `agy`, `claude`, `codex`, `gemini`) to:
  1. checkpoint durable state, decisions, and evidence to Worklog before cycling, and
  2. keep bridge notes and startup memory files `<= 3072` bytes, storing only pointers and immediate next steps.

## Alternatives and consequences

- **Full transcript replay on respawn**: preserves raw context, but immediately defeats `RESPAWN_TOKENS` and carries stale dead ends into the fresh generation.
- **Silent truncation at 3072 bytes**: keeps file sizes under cap, but silently drops trailing constraints, warnings, or Worklog pointers -- the exact failure shape that hides defects.
- **Hard 3 KB cap + Worklog source of truth (chosen)**: bounds startup token cost predictably across every harness, forces durable knowledge into one queryable place (Worklog), and surfaces bloat loudly at write/check/doctor time.
- **Consequence**: sessions hitting the cap must distill details into Worklog and write only a concise pointer + next action into the bridge note.

## Evidence / History

- Owner architectural directive (2026-12-23): enforce a hard `<= 3 KB` (`3072`-byte) memory ceiling across harnesses and pair every `fleet` respawn with Worklog checkpointing.
- Builds on `ADR-0005` (XDG state directory layout), `ADR-0006` (Go package boundary), `ADR-0008` (stateless respawn and Worklog durability), and `ADR-0010` (ready-to-cycle safe boundaries).
