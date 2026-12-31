# 0002: Shared frontmatter helper

Status: Proposed
Date: 2026-12-30

## Context

The read-only audit of `skills/worklog/bin/` (`/tmp/worklog-bin-audit.md`, §2b and §3) found widespread duplication of YAML frontmatter parsing and task metadata helpers across Python scripts:

- `yaml.safe_load` is imported and invoked independently in **9 scripts**: `_claim.py`, `_index.py`, `_init_scan.py`, `_integrity.py`, `_lint.py`, `_project.py`, `_reconcile_pr.py`, `_task_context.py`, and `okf.py`.
- `FRONTMATTER_RE` (or an equivalent `^---\n...\n---\n` regex) is duplicated across **10 files** (the 9 above plus `auto-slug-link.py` and `_embed.py`), with subtle trailing-newline variations (`\n---\n` vs `\n---\n?` vs capturing delimiters).
- `parse_task_file` is implemented three separate times across `_index.py:35`, `_init_scan.py:24`, and `_task_context.py:9` (with diverging signatures: `pathlib.Path` vs `str`).
- `_ensure_list`, `_parse_pr_numbers`, and `ENG_RE` (`\bENG-\d+\b`) are duplicated verbatim between `_index.py` (lines 28, 51, 59) and `_init_scan.py` (line 18 and list/PR parsing).

In addition to drift risk (a bug fix or edge-case handling in one parser does not propagate to the others), unconditional top-level `import yaml` carries a measurable cold-start penalty on this host (`/tmp/worklog-bin-audit.md`, §3):

- `python3 -c "pass"`: **19.8 ms** median
- `python3 -c "import yaml"`: **38.5 ms** median (**+18.7 ms** cold-start overhead per invocation)

Many invocations read flat `key: value` / simple inline-list task headers that do not require full PyYAML unless nested structures, block scalars, or YAML-specific syntax appear.

## Decision

Extract a single lightweight module `skills/worklog/bin/_frontmatter.py` to own frontmatter splitting, parsing, and common task-field normalization, with lazy `yaml` import and a stdlib fast path.

### 1. Public contract of `skills/worklog/bin/_frontmatter.py` *(planned)*

Provide a small, stdlib-first API:

- `FRONTMATTER_RE`: canonical compiled regex for `---` delimited frontmatter blocks, plus `split_frontmatter(text: str) -> tuple[str | None, str]` returning `(raw_yaml, body)` (or `(None, text)` when absent).
- `ENG_RE`: canonical `re.compile(r"\bENG-\d+\b")` tracker-key matcher.
- `parse_frontmatter(raw_yaml: str) -> dict[str, Any]`: parses YAML header text into a mapping (always returning `dict`, never `None` or non-mapping silently).
- `parse_task_file(source: pathlib.Path | str) -> tuple[dict[str, Any], str]`: accepts either a `Path` or raw file text via explicit helper (`parse_task_text` / `parse_task_file`) so callers do not confuse file paths with document bodies.
- `ensure_list(value: Any) -> list[Any]`: normalizes scalar, `None`, or list frontmatter fields into a list.
- `parse_pr_numbers(value: Any) -> list[int]`: normalizes integer/string/list `pr:` values into deduplicated PR numbers.

### 2. Lazy `yaml` import and stdlib fallback *(planned)*

- Do **not** `import yaml` at module import time in `_frontmatter.py`.
- Implement a conservative pure-stdlib fast path for simple flat `key: value` headers (plain scalars, quoted strings, empty/inline flow lists `[a, b]`, simple `#` comments).
- Immediately fall back to lazy `import yaml; yaml.safe_load(...)` whenever any line uses constructs outside the safe subset: nested indentation, block sequences (`- item`), block scalars (`|`, `>`), anchors/aliases (`&`, `*`), inline mappings (`{...}`), or ambiguous quoting.
- Fail closed on malformed YAML: the stdlib fast path must never guess or silently coerce a construct it cannot prove identical to `yaml.safe_load`.

### 3. Phased adoption *(planned)*

- **Phase 1 (immediate deduplication):** migrate `_index.py`, `_init_scan.py`, and `_task_context.py` to `_frontmatter.py`, removing duplicate `parse_task_file`, `FRONTMATTER_RE`, `_ensure_list`, `_parse_pr_numbers`, and `ENG_RE` (~120–180 lines / ~4–6 KB removed).
- **Phase 2 (follow-on):** adopt `split_frontmatter` / `FRONTMATTER_RE` (and `parse_frontmatter` where appropriate) in `_claim.py`, `_lint.py`, and `okf.py`:
  - `_lint.py` keeps its `_strict_yaml()` duplicate-key loader for validation (built on `split_frontmatter` so delimiter matching is shared).
  - `_claim.py` keeps its targeted frontmatter-block writer (using `split_frontmatter` / canonical delimiter matching).
  - `okf.py` adopts `split_frontmatter` / `parse_frontmatter` for task sync.

## Alternatives and consequences

- **Keep independent parsers in each script:** zero migration work, but guarantees continued drift between `_index.py`, `_init_scan.py`, and `_task_context.py` and preserves +18.7 ms PyYAML cold-start across scripts that only read flat headers.
- **Always call `yaml.safe_load` inside `_frontmatter.py` with no stdlib fast path:** simpler implementation and still deduplicates ~120–180 lines, but forfeits the ~18.7 ms cold-start win on flat-header invocations. (Acceptable fallback if equivalence testing shows real vault files almost always trigger nested YAML.)
- **Write a full custom YAML parser in stdlib:** rejected — high bug surface and unnecessary when PyYAML is available as the lazy fallback.
- **Consequences:** one parse contract across `skills/worklog/bin/`, cleaner tests, and reduced cold-start latency on simple task files. Requires differential tests proving the stdlib fast path matches `yaml.safe_load` byte-for-value on every supported construct.

## Non-Goals

- Changing the worklog task schema (`skills/worklog/task-schema.json`) or adding new frontmatter fields.
- Replacing `_lint.py`'s strict duplicate-key YAML validation with the stdlib fast path.
- Refactoring frozen `skills/worklog/bin/_project.py` (`18a1c5a`).

## Verification

- Differential unit test suite (`skills/worklog/tests/frontmatter/`) comparing `_frontmatter.parse_frontmatter` (stdlib fast path) against `yaml.safe_load` across:
  - flat scalars, booleans, dates, integers, quoted strings with colons, empty values, inline lists, and comments;
  - fallback triggers (block lists, nested `claim:` maps, `|`/`>` block scalars, malformed YAML raising expected errors);
  - all fixture task files in `skills/worklog/tests/`.
- Cold-start micro-benchmark confirming `_frontmatter.py` does not import `yaml` on flat-header fixtures (`"yaml" not in sys.modules`).
- Existing suites `skills/worklog/tests/{frontmatter,init,lint,okf}/` pass unchanged.

## Evidence / History

- `/tmp/worklog-bin-audit.md` (§2b duplicated helper logic, §3 cold-start measurements, §4 Rank 4).
- `3386c14` (`933f882`): single-pass `_lint.py` optimization (prior step reducing redundant YAML parses within `_lint.py`).
- `18a1c5a`: froze `project.sh` / `_project.py` scope (reason `_project.py` is excluded from adoption).
