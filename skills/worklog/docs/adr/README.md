# Architecture Decision Records

Architectural choices for `skills/worklog/`, `packages/worklog-memory-mcp/`, and the `_worklog` vault protocol are recorded here. ADRs 0001–0017 document the existing accepted design; ADRs 0018–0021 record proposed follow-ups. Fleet-wide coordination and storage ADRs live in [packages/fleet/docs/adr/](../../../../packages/fleet/docs/adr/README.md).

| ADR | Title | Status |
| --- | --- | --- |
| [0001](0001-slug-join-key-and-git-trailer-authority.md) | Slug join key and git trailer authority | Accepted |
| [0002](0002-task-schema-kinds-and-lifecycle.md) | Task schema, kinds, and lifecycle FSM | Accepted |
| [0003](0003-vault-layout-namespaces-and-editing-rules.md) | Vault layout, namespaces, and editing rules | Accepted |
| [0004](0004-task-relations-and-integration-maps.md) | Task relations and integration maps | Accepted |
| [0005](0005-checkpoint-autosave-and-compaction-durability.md) | Checkpoint, autosave, and compaction durability | Accepted |
| [0006](0006-provenance-collision-and-merge-damage-recovery.md) | Provenance, collisions, and merge-damage recovery | Accepted |
| [0007](0007-integrity-gate-strict-yaml-and-boundary-lint.md) | Integrity gate, strict YAML, and boundary lint | Accepted |
| [0008](0008-okf-sync-and-auto-slug-link.md) | OKF sync and body-only auto-slug-link | Accepted |
| [0009](0009-derived-caches-indexing-and-search.md) | Derived caches, indexing, and semantic search | Accepted |
| [0010](0010-claims-locking-and-project-runner-freeze.md) | Advisory claim mutex and project runner freeze | Accepted |
| [0011](0011-mcp-server-boundary-and-vault-isolation.md) | MCP server boundary and vault env isolation | Accepted |
| [0012](0012-pr-bot-and-github-linkage.md) | PR bot and read-only GitHub reconciliation | Accepted |
| [0013](0013-history-rewrite-and-recovery-safety.md) | History rewrite and pre-op tag recovery safety | Accepted |
| [0014](0014-cold-start-external-scan-and-dedup.md) | Cold-start external scan order and dedup | Accepted |
| [0015](0015-doc-budget-templates-and-ownership-split.md) | Doc budget, templates, and ownership split | Accepted |
| [0016](0016-sql-libraries-and-pii-safety.md) | Per-slug SQL libraries and PII safety | Accepted |
| [0017](0017-multi-harness-surface-bootstrap-and-export.md) | Multi-harness surface, bootstrap, and export | Accepted |
| [0018](0018-batch-pre-commit-and-checkpoint-subprocesses.md) | Batch pre-commit and checkpoint subprocesses | Proposed |
| [0019](0019-shared-frontmatter-helper.md) | Shared frontmatter helper | Proposed |
| [0020](0020-retire-zero-caller-clis-and-lint-warnings.md) | Retire zero-caller CLIs and lint warnings | Proposed |
| [0021](0021-worklog-space-lifecycle-and-maintenance-cadence.md) | Worklog space lifecycle and maintenance cadence | Proposed |

## Format

Each ADR follows the repository's decision-record style:

- **Status**: `Proposed` | `Accepted` | `Superseded by NNNN`
- **Date**: `YYYY-MM-DD`
- **Context**: the constraint or observed failure that forced a choice
- **Decision**: the concrete rule implemented by `worklog`, marking shipped vs planned
- **Edge Cases & Failure Modes**: concrete invariants, guards, and historical incidents grounded in code/tests
- **Alternatives and consequences**: rejected options and tradeoffs
- **Evidence / History**: commits, scripts, tests, or audits backing the record
