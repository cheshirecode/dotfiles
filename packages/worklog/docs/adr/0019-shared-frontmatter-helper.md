# 0019: Shared frontmatter helper

Status: Accepted
Date: 2026-12-30

## Context

`/tmp/worklog-bin-audit.md` (§2b, §3) documented heavy duplication of YAML frontmatter parsing and task metadata normalization across `skills/worklog/bin/`:

- `yaml.safe_load` is called independently in **9 scripts**: `_claim.py`, `_index.py`, `_init_scan.py`, `_integrity.py`, `_lint.py`, `_project.py`, `_reconcile_pr.py`, `_task_context.py`, and `okf.py`.
- `FRONTMATTER_RE` (`^---\n...\n---\n`) is duplicated across **10 files** (adding `auto-slug-link.py` and `_embed.py`) with subtle delimiter/newline differences.
- `parse_task_file` is duplicated across `_index.py:35`, `_init_scan.py:24`, and `_task_context.py:9` (with diverging `Path` vs `str` signatures).
- `_ensure_list`, `_parse_pr_numbers`, and `ENG_RE` (`\bENG-\d+\b`) are duplicated verbatim between `_index.py` and `_init_scan.py`.

Unconditional top-level `import yaml` also adds **+18.7 ms** median cold-start latency (`38.5 ms` vs `19.8 ms` bare `python3`).

## Decision

```mermaid
flowchart TD
  Mod["skills/worklog/bin/_frontmatter.py (no top-level import yaml)"]
  Mod --> Split["split_frontmatter + FRONTMATTER_RE + ENG_RE"]
  Split --> Fast{"Flat key:value / flow-list only?"}
  Fast -- "yes" --> Std["Pure-stdlib parser (~19.8 ms, no yaml import)"]
  Fast -- "nested / block / ambiguous" --> Lazy["Lazy import yaml -> yaml.safe_load (~38.5 ms)"]
  Mod --> P1["Phase 1: _index.py, _init_scan.py, _task_context.py"]
  Mod --> P2["Phase 2: _claim.py, _lint.py (keeps _strict_yaml), okf.py"]
```

1. **Extract `skills/worklog/bin/_frontmatter.py` *(implemented `107daca`)*.** Export one contract: `FRONTMATTER_RE`, `ENG_RE`, `split_frontmatter`, `parse_frontmatter`, `parse_task_file(path)` / `parse_task_text(text)`, `ensure_list`, and `parse_pr_numbers`.
2. **Lazy `yaml` import + conservative stdlib fast path *(implemented `107daca`)*.** Parse provably flat headers in stdlib; fall back immediately to lazy `import yaml; yaml.safe_load(...)` on nested indentation, block sequences (`- item`), block scalars (`|`, `>`), anchors/aliases, inline mappings (`{...}`), or ambiguous quoting.
3. **Phased adoption *(Phase 1 implemented `107daca`; Phase 2 future work)*.** Phase 1 migrated `_index.py`, `_init_scan.py`, and `_task_context.py` with tests under `packages/worklog/tests/frontmatter/test_frontmatter_helper.sh`. Phase 2 (sharing `split_frontmatter` / `FRONTMATTER_RE` across `_claim.py`, `_lint.py`, and `okf.py`) remains a separate follow-up.

## Edge Cases & Failure Modes

- **Stdlib fast-path divergence from PyYAML:** Subtle YAML types (booleans like `yes`/`no`, unquoted `YYYY-MM-DD` dates parsed as `datetime.date` by `yaml.safe_load`, colons inside unquoted strings, escaped quotes) can silently disagree with `yaml.safe_load`. The fast path must restrict itself to provably equivalent flat constructs and fall back to PyYAML on any ambiguity.
- **Malformed frontmatter tolerance vs strictness:** `_init_scan.py` intentionally uses a permissive line fallback on `yaml.YAMLError` ([ADR-0014](0014-cold-start-external-scan-and-dedup.md)), whereas `_lint.py` must reject malformed YAML ([ADR-0007](0007-integrity-gate-strict-yaml-and-boundary-lint.md)). `_frontmatter.py` must expose strict parsing by default and require explicit opt-in for permissive fallback.
- **Files with CRLF or missing trailing newline after closing `---`:** `okf.py` matches `\n---\n?` while `_index.py` matches `\n---\n`; `split_frontmatter` must handle end-of-file closing delimiters cleanly without corrupting body-only rewriters like `auto-slug-link.py`.

## Alternatives and consequences

- **Keep independent parsers in each script:** Zero migration effort, but guarantees continued drift and preserves +18.7 ms PyYAML overhead everywhere.
- **Always call `yaml.safe_load` with no stdlib fast path:** Still deduplicates ~120–180 lines (safe fallback if real vault files routinely contain nested `related:` / `claim:` blocks that trigger PyYAML anyway).
- **Consequence:** Single parse contract across `skills/worklog/bin/` and lower cold-start cost on flat task headers, contingent on differential equivalence tests against `yaml.safe_load`.

## Non-Goals

- Changing `skills/worklog/task-schema.json` ([ADR-0002](0002-task-schema-kinds-and-lifecycle.md)).
- Replacing `_lint.py`'s strict validation or modifying frozen `_project.py` ([ADR-0010](0010-claims-locking-and-project-runner-freeze.md)).

## Verification

- Differential unit tests under `skills/worklog/tests/frontmatter/` asserting exact equality between `_frontmatter.parse_frontmatter` and `yaml.safe_load` across all task fixtures and edge cases (dates, booleans, colons, block lists, nested `claim:` maps, malformed YAML).
- Assertion that `"yaml" not in sys.modules` on flat-header fixtures.
- Existing `skills/worklog/tests/{frontmatter,init,lint,okf}/` suites pass unchanged.

## Evidence / History

- `107daca` (2026-12-31): landed Phase 1 (`packages/worklog/bin/{_frontmatter.py,_index.py,_init_scan.py,_task_context.py}` and `packages/worklog/tests/frontmatter/test_frontmatter_helper.sh`). Phase 2 adoption (`_claim.py`, `_lint.py`, `okf.py`) remains a separate follow-up.
- `/tmp/worklog-bin-audit.md` (§2b, §3, §4 Rank 4).
- `3386c14` (`933f882`), `18a1c5a`.
- Builds on [ADR-0007](0007-integrity-gate-strict-yaml-and-boundary-lint.md), [ADR-0008](0008-okf-sync-and-auto-slug-link.md), [ADR-0014](0014-cold-start-external-scan-and-dedup.md).
