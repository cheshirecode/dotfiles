---
name: oc-herdr
description: "Drive opencode child sessions through herdr from one controlling session: spawn lane children, steer, wait, collect reports. Use when a session should delegate work to persistent opencode agents (coder, mechanic, reviewer, orchestrator lanes); never run raw hc."
---

# oc-herdr

One herdr session controls a fleet of opencode children. The harness
(`bin/oc-herdr`) owns naming, worktrees, lineage, and the recursion cap —
you only compose its commands. Never run raw `hc` or `herdr-app`.

## Commands

| Need | Run |
| --- | --- |
| Check the ground | `oc-herdr doctor` |
| Delegate one task | `oc-herdr spawn [--lane oc-mechanic|oc-reviewer|oc-orchestrator] [--worktree] [--on MACHINE] -- TASK TEXT` |
| Steer a child | `oc-herdr send NAME "additional instruction"` |
| Wait for helpers | `oc-herdr wait --children all` (or `any`; never sleep/poll) |
| Collect a result | `oc-herdr read NAME --lines 100` |
| Fleet status | `oc-herdr ls` (JSON with `--json`) |
| Stop one | `oc-herdr kill NAME` |
| Report (you are a child) | `oc-herdr report "<result or blocker>"` |

## Capability surface (measured 2026-11-29, eight blocked dispatches)

Who may do what — read this before dispatching anything:

| Surface | MCP tools (worklog-memory, paper) | Vault writes | Role |
| --- | --- | --- | --- |
| Parent session | **Yes** — the only surface with tool routing | Yes | orchestrate, verify, checkpoint |
| Task lanes (in-process) | Server visible, **tools not routed** | No | repo work only |
| herdr children | Yes, via `oc-opencode` launcher | **No by policy** | repo work; report via `oc-herdr report` |

- Lanes honestly reporting "worklog-memory not connected" are describing
  their own toolset, not the system's state. Never re-dispatch MCP work to
  a lane to "retry" — the routing does not change.
- herdr children have MCP *connectivity*, not vault *authority*: children
  never checkpoint; the parent aggregates their reports and writes.
- Loop breaker: after **two** identical dispatch failures on the same
  capability, the next action is a parent-primitive call — your own tool,
  or your own shell speaking the service's protocol. Never a third
  dispatch. (Measured: corrective narration alone repeated the dispatch
  seven more times.)

## Rules

- Put the full task in `spawn` — exact spec plus definition of done. A send
  to a booting child can be dropped; the launch task cannot.
- Children never commit. Verify each child's result yourself, then port work
  into the primary checkout and commit by concern.
- `spawn` refuses at the generation cap (children of children). On refusal,
  do the work yourself instead of retrying.
- Headless children die with you; tab-pinned children survive. Spawn
  long-lived work with `--outlive` only when someone owns watching it.
