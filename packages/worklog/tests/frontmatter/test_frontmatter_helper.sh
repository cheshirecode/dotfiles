#!/usr/bin/env bash
# test_frontmatter_helper.sh — ADR-0019 differential & lazy-import tests.
#
# Verifies:
#   1. _frontmatter exports the full ADR-0019 contract.
#   2. Flat headers parse via pure stdlib with 'yaml' NOT in sys.modules
#      (including when importing _index, _init_scan, and _task_context).
#   3. parse_frontmatter matches yaml.safe_load exactly across flat, nested,
#      block, date, boolean, quoting, CRLF, EOF, and edge-case fixtures.
#   4. Malformed YAML raises yaml.YAMLError by default and supports opt-in
#      degradation / custom fallback callbacks.

set -euo pipefail

WORKLOG_BIN="$(cd "$(dirname "$0")/../../bin" && pwd)"
cd "$(dirname "$0")/../.."

FIXTURE="tests/frontmatter/round_trip.md"
[[ -f "$FIXTURE" ]] || { echo "missing $FIXTURE" >&2; exit 2; }

# 1. Cold-start lazy-import checks (fresh interpreter, no yaml imported yet).
python3 - "$WORKLOG_BIN" <<'PY'
import pathlib
import sys
import tempfile

sys.path.insert(0, sys.argv[1])

import _frontmatter as fm

expected_exports = {
    "FRONTMATTER_RE",
    "ENG_RE",
    "split_frontmatter",
    "parse_frontmatter",
    "parse_task_file",
    "parse_task_text",
    "ensure_list",
    "parse_pr_numbers",
}
missing = expected_exports - set(dir(fm))
assert not missing, f"missing exports: {sorted(missing)}"
assert "yaml" not in sys.modules, "importing _frontmatter must not import yaml"

flat_doc = (
    "---\n"
    "# leading comment\n"
    "slug: sample-task\n"
    "status: in-progress\n"
    "kind: impl\n"
    "repos: [_worklog, ui, website]\n"
    "pr: [42, 43]\n"
    "empty_list: []\n"
    "project: worklog-automation\n"
    "linear: ENG-1234\n"
    "count: 0\n"
    "neg: -7\n"
    "flag_t: true\n"
    "flag_f: false\n"
    "nothing: null\n"
    "tilde: ~\n"
    "blank:\n"
    "quoted_d: \"a colon: here\"\n"
    "quoted_s: '2026-04-25'\n"
    "---\n"
    "Body text.\n"
)

raw, body = fm.split_frontmatter(flat_doc)
assert raw is not None and body == "Body text.\n"
parsed = fm.parse_frontmatter(raw)
assert parsed["slug"] == "sample-task"
assert parsed["repos"] == ["_worklog", "ui", "website"]
assert parsed["pr"] == [42, 43]
assert parsed["empty_list"] == []
assert parsed["count"] == 0 and type(parsed["count"]) is int
assert parsed["neg"] == -7 and type(parsed["neg"]) is int
assert parsed["flag_t"] is True
assert parsed["flag_f"] is False
assert parsed["nothing"] is None
assert parsed["tilde"] is None
assert parsed["blank"] is None
assert parsed["quoted_d"] == "a colon: here"
assert parsed["quoted_s"] == "2026-04-25"
assert "yaml" not in sys.modules, "flat parse_frontmatter must not import yaml"

parsed2, body2 = fm.parse_task_text(flat_doc)
assert parsed2 == parsed and body2 == "Body text.\n"
assert "yaml" not in sys.modules, "flat parse_task_text must not import yaml"

with tempfile.TemporaryDirectory() as tmp:
    p = pathlib.Path(tmp) / "task.md"
    p.write_text(flat_doc)
    parsed3, body3 = fm.parse_task_file(p)
    assert parsed3 == parsed and body3 == "Body text.\n"
    assert "yaml" not in sys.modules, "flat parse_task_file must not import yaml"

# CRLF and EOF without trailing newline stay on the fast path too.
crlf_doc = "---\r\nslug: crlf-task\r\nstatus: done\r\n---\r\nbody"
assert fm.parse_task_text(crlf_doc) == ({"slug": "crlf-task", "status": "done"}, "body")
eof_doc = "---\nslug: eof-task\n---"
assert fm.parse_task_text(eof_doc) == ({"slug": "eof-task"}, "")
assert "yaml" not in sys.modules, "CRLF/EOF flat docs must not import yaml"

# Migrated Phase 1 modules must not import yaml at module import time.
import _index  # noqa: F401
import _init_scan  # noqa: F401
import _task_context  # noqa: F401

assert "yaml" not in sys.modules, "importing Phase 1 modules must not import yaml"

# Helper utilities.
assert fm.ensure_list(None) == []
assert fm.ensure_list("a") == ["a"]
assert fm.ensure_list(["a", "b"]) == ["a", "b"]
assert fm.parse_pr_numbers(None) == []
assert fm.parse_pr_numbers([43, "#42", "PR 42", True]) == [42, 43]
assert fm.ENG_RE.findall("see ENG-12 and ENG-999") == ["ENG-12", "ENG-999"]

print("frontmatter helper: lazy import & contract checks passed")
PY

# 2. Differential equality vs yaml.safe_load + strictness/fallback checks.
python3 - "$WORKLOG_BIN" "$FIXTURE" <<'PY'
import pathlib
import sys
import tempfile

import yaml

sys.path.insert(0, sys.argv[1])
import _frontmatter as fm
import _index
import _init_scan
import _task_context

cases = [
    ("empty", ""),
    ("whitespace", "   \n\n  "),
    ("comment-only", "# just a comment\n"),
    ("flat-scalars", "slug: foo\nstatus: in-progress\ncount: 42\nneg: -3\nzero: 0\nflag: true\nother: false\nnone1: null\nnone2: ~\nempty:\n"),
    ("flat-flow-lists", "repos: [_worklog, ui, website]\npr: [1, 2, 3]\nempty: []\n"),
    ("quoted-strings", 'a: "colon: inside"\nb: "escaped \\"quote\\""\nc: \'it\'\'s fine\'\nd: "2026-04-25"\n'),
    ("dates", "created: 2026-04-25\nlast_updated: 2026-12-31\nts: 2026-12-31T10:20:30Z\n"),
    ("yaml11-bools-nulls", "y1: yes\nn1: no\non1: on\noff1: off\nt1: True\nf1: False\nu1: Null\nu2: NULL\n"),
    ("numeric-edge", "oct: 0123\nhex: 0x10\nfl: 3.14\ninf: .inf\nnan: .nan\n"),
    ("unquoted-url-colon", "notion: https://www.notion.so/page-123\n"),
    ("inline-comment", "slug: foo # trailing comment\n"),
    ("inline-map", "meta: {owner: alice, ttl: 60}\n"),
    ("block-list-of-maps", "related:\n  - slug: peer-a\n    note: first\n  - slug: peer-b\n    note: second\n"),
    ("zero-indent-block-list", "items:\n- alpha\n- beta\n"),
    ("nested-claim", "claim:\n  owner: alice\n  expires: 2026-12-31\n"),
    ("block-scalar-literal", "summary: |\n  line one\n  line two\n"),
    ("block-scalar-folded", "summary: >\n  folded\n  text\n"),
    ("anchors-aliases", "base: &b\n  env: prod\nchild: *b\n"),
    ("quoted-flow-list", 'repos: ["a,b", \'c\']\n'),
    ("duplicate-keys", "slug: first\nslug: second\n"),
    ("crlf", "slug: crlf\r\nstatus: done\r\n"),
    ("non-dict-list", "- one\n- two\n"),
    ("non-dict-scalar", "just-a-string\n"),
]

for name, raw in cases:
    expected_raw = yaml.safe_load(raw)
    expected = expected_raw if isinstance(expected_raw, dict) else {}
    actual = fm.parse_frontmatter(raw)
    assert actual == expected, f"mismatch in {name!r}: actual={actual!r} expected={expected!r}"
    for key in expected:
        assert type(actual[key]) is type(expected[key]), (
            f"type mismatch in {name!r}[{key!r}]: {type(actual[key])} vs {type(expected[key])}"
        )

# Real repository fixture.
fixture_text = pathlib.Path(sys.argv[2]).read_text()
raw_fix, body_fix = fm.split_frontmatter(fixture_text)
assert raw_fix is not None
assert fm.parse_frontmatter(raw_fix) == yaml.safe_load(raw_fix)
assert "## Context" in body_fix

# split_frontmatter edge cases.
assert fm.split_frontmatter("no frontmatter here") == (None, "no frontmatter here")
assert fm.split_frontmatter("---\nslug: a\n---") == ("slug: a", "")
assert fm.split_frontmatter("---\nslug: a\n---\n") == ("slug: a", "")
assert fm.split_frontmatter("---\nslug: a\n---not-end\n---\nbody") == (
    "slug: a\n---not-end",
    "body",
)

# Malformed YAML: strict by default, opt-in degradation / custom fallback.
malformed = "slug: broken\nrelated: [unterminated\n"
try:
    fm.parse_frontmatter(malformed)
except yaml.YAMLError:
    pass
else:
    raise AssertionError("parse_frontmatter must raise yaml.YAMLError by default")

assert fm.parse_frontmatter(malformed, strict=False) == {}

malformed_doc = f"---\n{malformed}---\nBody\n"
assert fm.parse_task_text(malformed_doc) == ({}, "Body\n")
try:
    fm.parse_task_text(malformed_doc, strict=True)
except yaml.YAMLError:
    pass
else:
    raise AssertionError("parse_task_text(strict=True) must raise yaml.YAMLError")

fallback_fm, fallback_body = fm.parse_task_text(
    malformed_doc,
    on_error=_init_scan.parse_frontmatter_fallback,
)
assert fallback_fm["slug"] == "broken" and fallback_body == "Body\n"

# Migrated module smoke checks on malformed file.
with tempfile.TemporaryDirectory() as tmp:
    bad = pathlib.Path(tmp) / "bad.md"
    bad.write_text(malformed_doc)
    assert _index.parse_task_file(bad) == ({}, "Body\n")
    init_fm, init_body = _init_scan.parse_task_file(bad)
    assert init_fm["slug"] == "broken" and init_body == "Body\n"
    assert _task_context.parse_task_file(malformed_doc) == ({}, "Body\n")

print(f"frontmatter helper: {len(cases)} differential cases + strictness checks passed")
PY
