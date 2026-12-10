# Council: model tiering per stage

Read this before choosing a model for a council stage. In Claude Code the Agent tool's
`model` argument takes `haiku`, `sonnet`, `opus` or `fable`; use only those.

| Stage | Model | Why |
|---|---|---|
| 1 research, judgment angle | `sonnet` | trade-off reading of code and docs |
| 1 research, inventory/grep angle | `haiku` | mechanical search and listing |
| 3 discussion | `haiku` | structured cross-check of supplied findings |
| 4 collation | orchestrator, no sub-agent | dedupe and tag only |
| 5 voting | `haiku` | criterion application against a fixed list |
| 6 tally | orchestrator | already holds the context |

Rules:

- Never use `opus` or `fable` for a council sub-agent.
- Escalate one step (haiku -> sonnet) only to retry a malformed or empty return, once.
- Prefer 2 angles. A third angle must test a real blind spot the first two cannot.
- If the user names a model or agent count, that wins.
- Budget: about $50 per 2-3 months across councils, so one council should stay under $5.
