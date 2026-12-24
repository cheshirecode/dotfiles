## Compose with installed skills

`$skill-name` means invoke that installed owner when its trigger applies. Pass
objective, evidence, constraints, budget, and requested return. Do not preload
owners or duplicate their procedures. Missing optional owners are skipped;
report a missing required capability with the affected check. Skips cost no cycle.

For multi-faceted code search, choose a scoped source or history query using
the [repository search guide](../../../docs/search-tooling.md). Record the
search scope and replay command when passing the evidence on.

| Trigger | Owner | Handoff and replay | Skip when |
| --- | --- | --- | --- |
| Durable work or handoff | `$worklog` | Task context and checkpoint reference | No persistence needed |
| Delegate needs a different model lane | `$which-model` | Preserve requested model; verify availability before dispatch | No selection or dispatch capability |
| Consequential unresolved question after evidence checks ([escalation](protocol.md#escalation)) | `$council` | Decision question and discriminating replay check | Evidence resolves the issue |
| Nontrivial implementation | `$karpathy-guidelines` | Scope, assumptions and behavior checks | Read-only observation |
| Completion evidence | `$evidence-gate` | Criteria mapped to verified evidence | One action with one sufficient check |
| Brittle reusable instructions | `$example-led-instructions` | Smallest example set and acceptance scenario | Standard prose suffices |
| Open-ended ideation | `$brainstorm` | Sources, exclusions and acceptance target | Predetermined idea |
| Multi-PR cleanup | `$ship-hygiene` | Explicit PR scope and refreshed state | One PR |
| PR review or closeout | `$pr-review` | PR identity and task evidence | No PR or unfinished implementation |
