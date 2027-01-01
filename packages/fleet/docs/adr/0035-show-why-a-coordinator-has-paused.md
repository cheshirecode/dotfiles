# 0035: Show why a coordinator has paused

Status: Proposed.

[Context](#context) · [Decision](#decision) · [Rejected alternatives](#alternatives) · [Cheap test](#cheap-test) · [Evidence](#evidence)

<a id="context"></a>
## Context

A seven-day audit of this checkout found two short continuation prompts.
Both went to replacement sessions of the same coordinator after a turn ended.
In each case the chat already showed the result of the previous work. One
replacement checked for new assignments again and asked for a new task.
The other checked approval and identified a separate publication decision.
Neither prompt
followed a recorded active wait, an open question in that turn, or a missing
result. The two cases show uncertainty about the next action in one lineage.
They do not establish why the person prompted or whether a dashboard
change would help.

<a id="decision"></a>
## Decision

Test one read-only line on the existing Sessions row for a resting
coordinator. Show the last confirmed result beside any recorded action that
still needs a person. If a current checkpoint explicitly says the round is
complete and the coordinator awaits new instructions, show that state. If
the evidence is missing, stale, or contradicted by newer activity, show
that the next step is unknown. Use the lineage to find records across a
replacement and keep each record's age visible.

Use existing scoped reports and checkpoint records. An open question can
appear only if the existing question record confirms it is still open. The
row does not answer it or change who can authorize an action. This proposal
adds no store, notification, polling job, or new page. Adopt the line only
if the test below shows it helps.

<a id="alternatives"></a>
## Rejected alternatives

- Treat a resting session or the last completed report as proof that no
  work remains. A turn can end before the larger task finishes.
- Wake the coordinator to produce a fresh summary whenever someone checks
  the row. That repeats the work this proposal tests removing.
- Put the result on a separate page or combine the pending-work stores.
  [ADR-0020](0020-event-driven-dashboard-and-control-hardening.md) already
  provides a Sessions view, and [ADR-0034](0034-separate-pending-stores-and-unified-scan-feed.md)
  keeps each pending-work store under its own writer.

<a id="cheap-test"></a>
## Cheap test

Show reviewers the current Sessions row and a mock-up of the proposed row.
Use fictional records for a completed round awaiting a new instruction,
an open publication decision, and an old checkpoint followed by a
replacement with unknown state. Alternate which version each reader sees
first. Count correctly identified next steps and requests for a status
check. Keep the change only if requests fall, with no increase in wrong
next steps or mistaken approvals.

<a id="evidence"></a>
## Evidence

- The audit streamed 41 local Claude and Codex logs. Two of six prompts of
  five words or fewer matched the continuation pattern. Both followed
  ended turns in one lineage. There were zero matches after a recorded
  active wait, an open question, or a missing result.
- [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md)
  defines checkpoint ownership. [ADR-0016](0016-hardened-respawn-cutover-process-guard-and-storm-limit.md)
  explains why a readable checkpoint can still be stale.
- [ADR-0020](0020-event-driven-dashboard-and-control-hardening.md)
  defines the existing session view and its event-driven updates. It does
  not specify a next-action cue for a resting coordinator.
