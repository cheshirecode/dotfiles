# 0019: Shared frontmatter helper

Status: Accepted
Date: 2026-12-30

## Context

YAML frontmatter parsing and task metadata normalization (`yaml.safe_load`, `FRONTMATTER_RE`, `parse_task_file`, `_ensure_list`, `_parse_pr_numbers`, `ENG_RE`) were duplicated across scripts in `skills/worklog/bin/`, and top-level `import yaml` adds ~19 ms cold-start latency.

## Decision

1. **Shared helper (`packages/worklog/bin/_frontmatter.py`).** Exports `FRONTMATTER_RE`, `ENG_RE`, `split_frontmatter`, `parse_frontmatter`, `parse_task_file(path)`, `parse_task_text(text)`, `ensure_list`, and `parse_pr_numbers`. Strict parsing is default; permissive fallback requires explicit opt-in.
2. **Lazy `yaml` import with stdlib fast path.** Flat headers parse in pure stdlib without importing `yaml`. Nested indentation, block sequences/scalars, anchors/aliases, inline mappings, or ambiguous quoting fall back to lazy `import yaml; yaml.safe_load(...)`.
3. **Phase 1 adoption.** `_index.py`, `_init_scan.py`, and `_task_context.py` use `_frontmatter.py`, verified by differential tests under `packages/worklog/tests/frontmatter/test_frontmatter_helper.sh` (including `"yaml" not in sys.modules` on flat headers).

## Open gaps / non-goals

- Phase 2 adoption (`_claim.py`, `_lint.py` keeping `_strict_yaml`, `okf.py`) remains a separate follow-up.
- Changing `skills/worklog/task-schema.json` ([ADR-0002](0002-task-schema-kinds-and-lifecycle.md)), weakening `_lint.py` strict validation, or modifying frozen `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)) are non-goals.

## Evidence

- `107daca` (`packages/worklog/bin/{_frontmatter.py,_index.py,_init_scan.py,_task_context.py}`, `packages/worklog/tests/frontmatter/test_frontmatter_helper.sh`).
- `3386c14` (`933f882`), `18a1c5a`.
- Related: [ADR-0007](0007-integrity-gate-strict-yaml-and-boundary-lint.md), [ADR-0008](0008-okf-sync-and-auto-slug-link.md), [ADR-0014](0014-cold-start-external-scan-and-dedup.md).
