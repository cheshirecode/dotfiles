#!/usr/bin/env python3
"""ADR and doc budget checker for packages/fleet/docs.

No LLM and no network: every check and every worklist row is computed from
the files themselves. Tokens are estimated as characters / 4, the same on
every machine.

Usage:
  doc-budget.py --check   Exit 0 clean, 1 findings. Verifies:
                            - every ADR starts "# NNNN: <title>" with its own number
                            - every ADR has a "Status:" line in lines 2-6 whose
                              first word matches its README.md row status
                            - every README row is <= 45 tokens (chars/4)
                            - README non-row prose is <= 300 tokens
                            - every local relative markdown link under
                              packages/fleet/docs/ resolves
  doc-budget.py --trim    Print a deslop worklist (near-cap docs, Proposed
                          ADRs, oversized bridge notes, oversized worklog
                          markdown). Never edits anything: the cut is judgment
                          (see ADR 0019).
"""

import os
import pathlib
import re
import sys

DOCS_DIR = pathlib.Path(__file__).resolve().parents[1] / "docs"
ADR_DIR = DOCS_DIR / "adr"
README = ADR_DIR / "README.md"

ROW_TOKEN_CAP = 45          # per README table row, chars/4
PROSE_TOKEN_CAP = 300       # README non-row prose, chars/4
ADR_FILE_CAP = 4500         # --trim soft cap per ADR file, tokens (chars/4)
BRIDGE_MAX_BYTES = 3072     # fleet bridge-note ceiling (ADR 0011)
WORKLOG_MAX_BYTES = 16000   # worklog markdown ceiling (ADR 0019)

HEADER_RE = re.compile(r"^# (\d{4}): .+")
STATUS_RE = re.compile(r"^Status:\s*(\S+)")
ROW_RE = re.compile(r"^\|")
LINK_RE = re.compile(r"\[[^\]]*\]\(([^)\s]+)[^)]*\)")
INLINE_CODE_RE = re.compile(r"`[^`]*`")


def tokens(text):
    return len(text) // 4


def readme_rows():
    """Return {adr_number: (status_word, row_line)} from README.md."""
    rows = {}
    for line in README.read_text(encoding="utf-8").splitlines():
        m = re.search(r"\((\d{4})-[0-9a-z-]+\.md\)", line)
        if not (ROW_RE.match(line) and m):
            continue
        cells = [c.strip() for c in line.strip().strip("|").split("|")]
        if not cells or cells[-1] in ("Status", "---", "--- "):
            continue
        rows[m.group(1)] = (cells[-1], line)
    return rows


def check():
    findings = []

    # README budgets.
    rows = readme_rows()
    for num, (status, line) in sorted(rows.items()):
        if tokens(line) > ROW_TOKEN_CAP:
            findings.append(
                f"README row {num} is {tokens(line)} tokens (cap {ROW_TOKEN_CAP}): {line.strip()[:80]}"
            )
    prose_chars = sum(
        len(l) for l in README.read_text(encoding="utf-8").splitlines()
        if not ROW_RE.match(l)
    )
    if tokens_prose := prose_chars // 4:
        if tokens_prose > PROSE_TOKEN_CAP:
            findings.append(
                f"README non-row prose is {tokens_prose} tokens (cap {PROSE_TOKEN_CAP})"
            )

    # ADR headers and statuses.
    adr_files = sorted(ADR_DIR.glob("[0-9]" * 4 + "-*.md"))
    if not adr_files:
        findings.append(f"no ADR files found in {ADR_DIR}")
    for path in adr_files:
        num = path.name[:4]
        lines = path.read_text(encoding="utf-8").splitlines()
        m = HEADER_RE.match(lines[0]) if lines else None
        if not m:
            findings.append(f"{path.name}: first line is not '# NNNN: <title>'")
        elif m.group(1) != num:
            findings.append(
                f"{path.name}: header number {m.group(1)} does not match filename {num}"
            )
        status_line = next(
            (l for l in lines[1:6] if l.startswith("Status:")), None
        )
        if status_line is None:
            findings.append(f"{path.name}: no 'Status:' line in lines 2-6")
        else:
            word = STATUS_RE.match(status_line).group(1).rstrip(".,")
            if num in rows and rows[num][0] != word:
                findings.append(
                    f"{path.name}: Status '{word}' does not match README '{rows[num][0]}'"
                )
        if num not in rows:
            findings.append(f"{path.name}: no README row")

    for num in sorted(set(rows) - {p.name[:4] for p in adr_files}):
        findings.append(f"README row {num}: no ADR file {num}-*.md")

    # Local relative markdown links across packages/fleet/docs.
    for path in sorted(DOCS_DIR.rglob("*.md")):
        in_fence = False
        for lineno, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
            if line.lstrip().startswith("```"):
                in_fence = not in_fence
                continue
            if in_fence:
                continue
            for target in LINK_RE.findall(INLINE_CODE_RE.sub("", line)):
                if re.match(r"^[a-z]+:", target) or target.startswith("#"):
                    continue
                resolved = (path.parent / target.split("#")[0]).resolve()
                if target.split("#")[0] and not resolved.exists():
                    findings.append(
                        f"{path.relative_to(DOCS_DIR.parent.parent.parent)}:{lineno}: "
                        f"broken link '{target}'"
                    )

    if findings:
        print(f"doc-budget: {len(findings)} finding(s):")
        print("\n".join(f"  - {f}" for f in findings))
        return 1
    print(
        f"doc-budget: ok ({len(rows)} README rows, {len(adr_files)} ADR files, "
        f"links resolve)"
    )
    return 0


def trim():
    worklist = []

    rows = readme_rows()
    proposed = [n for n, (s, _) in sorted(rows.items()) if s == "Proposed"]
    if proposed:
        worklist.append(("Proposed ADRs (promote or finish)", ", ".join(proposed)))

    near = []
    for path in sorted(ADR_DIR.glob("*.md")):
        if path == README:
            continue
        size = tokens(path.read_text(encoding="utf-8"))
        if size >= ADR_FILE_CAP * 95 // 100:
            near.append(f"{path.name} ({size}/{ADR_FILE_CAP} tokens)")
    if near:
        worklist.append(("Near-cap ADRs (>=95% of soft cap)", "; ".join(near)))

    state_dir = os.environ.get(
        "HERDR_FLEET_STATE",
        os.path.join(
            os.environ.get("XDG_STATE_HOME", os.path.expanduser("~/.local/state")),
            "herdr-fleet",
        ),
    )
    bridge = pathlib.Path(state_dir) / "bridge"
    if bridge.is_dir():
        over = [
            f"{p.name} ({p.stat().st_size}>{BRIDGE_MAX_BYTES}B)"
            for p in sorted(bridge.glob("*.md"))
            if p.stat().st_size > BRIDGE_MAX_BYTES
        ]
        worklist.append(
            (f"Oversized bridge notes under {bridge} (>{BRIDGE_MAX_BYTES}B)",
             "; ".join(over) if over else "none")
        )
    else:
        worklist.append(
            (f"Oversized bridge notes (>{BRIDGE_MAX_BYTES}B)", f"no bridge dir at {bridge}")
        )

    worklog_repo = os.environ.get("WORKLOG_REPO", "").strip()
    worklog_dir = worklog_repo or os.environ.get("WORKLOG_DIR", "").strip()
    if worklog_dir and pathlib.Path(worklog_dir).is_dir():
        over = [
            f"{p} ({p.stat().st_size}>{WORKLOG_MAX_BYTES}B)"
            for p in sorted(pathlib.Path(worklog_dir).rglob("*.md"))
            if p.stat().st_size > WORKLOG_MAX_BYTES
        ]
        worklist.append(
            (f"Oversized worklog markdown under {worklog_dir} (>{WORKLOG_MAX_BYTES}B)",
             "; ".join(over) if over else "none")
        )
    else:
        worklist.append(
            ("Oversized worklog markdown", "WORKLOG_REPO/WORKLOG_DIR not set or missing; skipped")
        )

    print("doc-budget --trim worklist (a session judges each line; no auto-trim):")
    for title, detail in worklist:
        print(f"- {title}: {detail}")
    return 0


def main():
    modes = ("--check", "--trim")
    if len(sys.argv) != 2 or sys.argv[1] not in modes:
        print(f"usage: {sys.argv[0]} {'|'.join(modes)}", file=sys.stderr)
        return 2
    return check() if sys.argv[1] == "--check" else trim()


if __name__ == "__main__":
    sys.exit(main())