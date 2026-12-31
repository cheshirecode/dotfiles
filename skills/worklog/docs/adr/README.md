# Architecture Decision Records

Architectural choices for `skills/worklog/` and `packages/worklog-memory-mcp/` are recorded here before implementation changes. Fleet-wide coordination and storage ADRs live in [packages/fleet/docs/adr/](../../../../packages/fleet/docs/adr/README.md).

| ADR | Title | Status |
| --- | --- | --- |
| [0001](0001-batch-pre-commit-and-checkpoint-subprocesses.md) | Batch pre-commit and checkpoint subprocesses | Proposed |
| [0002](0002-shared-frontmatter-helper.md) | Shared frontmatter helper | Proposed |
| [0003](0003-retire-zero-caller-clis-and-lint-warnings.md) | Retire zero-caller CLIs and lint warnings | Proposed |
| [0004](0004-worklog-space-lifecycle-and-ownership.md) | Worklog space lifecycle and ownership | Proposed |

## Format

Each ADR follows the repository's decision-record style:

- **Status**: `Proposed` | `Accepted` | `Superseded by NNNN`
- **Date**: `YYYY-MM-DD`
- **Context**: the constraint or observed baseline that forced a choice
- **Decision**: the concrete rule for `worklog`, marking shipped vs planned
- **Alternatives and consequences**: rejected options and tradeoffs
- **Non-Goals**: explicit scope boundaries
- **Verification**: checks and evidence required to accept the change
- **Evidence / History**: commits, audits, or incidents backing the record
