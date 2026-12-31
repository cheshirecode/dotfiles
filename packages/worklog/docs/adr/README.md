# Architecture Decision Records

Architectural choices for `skills/worklog/`, `packages/worklog-memory-mcp/`, and the `_worklog` vault protocol. ADRs `0001`–`0020` record the accepted existing design; ADR `0021` records a proposed operational follow-up. Fleet-wide coordination ADRs live in [packages/fleet/docs/adr/](../../../../packages/fleet/docs/adr/README.md).

## Architecture Map

```mermaid
flowchart LR
  subgraph Data["1. Data & Schema (0001-0004)"]
    A01["0001 Slug + Trailers"] --> A02["0002 Schema + FSM"]
    A02 --> A03["0003 Layout + NS"]
    A03 --> A04["0004 Relations + Maps"]
  end
  subgraph Safety["2. Durability & Gates (0005-0008)"]
    A05["0005 Checkpoint + Autosave"] --> A06["0006 Provenance + Merge"]
    A06 --> A07["0007 Integrity + Lint"]
    A07 --> A08["0008 OKF + Slug-Link"]
  end
  subgraph Query["3. Index & Locks (0009-0010)"]
    A09["0009 Caches + Search"]
    A10["0010 Claims + Freeze"]
  end
  subgraph Surfaces["4. Surfaces & Ops (0011-0017)"]
    A11["0011 MCP Isolation"]
    A12["0012 PR Bot + Reconcile"]
    A13["0013 History Rewrites"]
    A14["0014 Cold-Start Scan"]
    A15["0015 Budgets + Split"]
    A16["0016 SQL + PII"]
    A17["0017 Bootstrap + Hooks"]
  end
  subgraph Landed["5. Accepted Follow-ups (0018-0020)"]
    P18["0018 Batch Forks"]
    P19["0019 _frontmatter.py"]
    P20["0020 Retire CLIs + Warnings"]
  end
  subgraph Next["6. Proposed (0021)"]
    P21["0021 Space Lifecycle"]
  end
  Data --> Safety --> Query --> Surfaces --> Landed --> Next
```

## Fresh-Session Reading Order

1. **Core model (`0001`–`0004`):** slug join key, `task-schema.json` FSM, code/data split, relations.
2. **Write safety (`0005`–`0008`):** checkpoint vs autosave, provenance/merge recovery, integrity/lint/boundary gates, OKF/wikilinks.
3. **Query, MCP & ops (`0009`–`0020`):** `.cache/` search, frozen `project.sh`, fail-closed MCP env, PR linkage, history rewrites, cold start, budgets, SQL, bootstrap/hooks, subprocess batching, shared frontmatter helper, CLI cleanup.
4. **Open proposal (`0021`):** parked space cadence.

## Index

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
| [0018](0018-batch-pre-commit-and-checkpoint-subprocesses.md) | Batch pre-commit and checkpoint subprocesses | Accepted |
| [0019](0019-shared-frontmatter-helper.md) | Shared frontmatter helper | Accepted |
| [0020](0020-retire-zero-caller-clis-and-lint-warnings.md) | Retire zero-caller CLIs and lint warnings | Accepted |
| [0021](0021-worklog-space-lifecycle-and-maintenance-cadence.md) | Worklog space lifecycle and maintenance cadence | Proposed |

## Format

Each ADR carries: `Status`, `Date`, `Context`, `Decision` (diagram-first), `Edge Cases & Failure Modes`, `Alternatives and consequences`, and `Evidence / History` (plus `Non-Goals` and `Verification` on Proposed records).
