#!/usr/bin/env python3
"""Mechanical doc and structure consistency guard for cheshirecode/dotfiles.

No LLM and no network: every check reads directly from the repo tree.

Checks (exit 1 on any failure):
  1. Relative markdown links resolve to existing paths across:
     README.md, CLAUDE.md, docs/**/*.md, packages/fleet/README.md
     (packages/fleet/docs/** is already covered by doc-budget.py --check).
  2. packages/fleet/README.md structure sync:
     - Every directory under packages/fleet/internal/* is listed in the
       internal/ layout tree.
     - The ADR range stated on the docs/adr/ line (0001-XXXX) matches the
       highest NNNN-*.md file in packages/fleet/docs/adr/.
  3. README.md ## Ecosystem sync:
     - Every directory under packages/* is listed in the ## Ecosystem section.

Advisory warning (does NOT fail / exit 1):
  4. docs/**/*.md files with zero incoming relative markdown links from any
     scanned doc (including packages/fleet/docs/**/*.md).

Usage:
  doc-structure-guard.py [--root PATH]
"""

import argparse
import pathlib
import re
import sys

LINK_RE = re.compile(r"\[[^\]]*\]\(([^)\s]+)[^)]*\)")
INLINE_CODE_RE = re.compile(r"`[^`]*`")
SCHEME_RE = re.compile(r"^[a-zA-Z][a-zA-Z0-9+.-]*:")
ADR_FILE_RE = re.compile(r"^(\d{4})-.*\.md$")
ADR_RANGE_RE = re.compile(r"docs/adr/.*\(0001-(\d{4})\)")
TREE_ENTRY_RE = re.compile(r"[├└]──\s+([A-Za-z0-9_.-]+)/")


def iter_md_links(path):
    """Yield (lineno, target) for markdown links outside fenced/inline code."""
    in_fence = False
    for lineno, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        if line.lstrip().startswith("```"):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        cleaned = INLINE_CODE_RE.sub("", line)
        for target in LINK_RE.findall(cleaned):
            yield lineno, target


def collect_link_check_files(root):
    """Files checked for broken relative markdown links (outside fleet/docs)."""
    files = []
    for rel in ("README.md", "CLAUDE.md", "packages/fleet/README.md"):
        p = root / rel
        if p.is_file():
            files.append(p)
    docs_dir = root / "docs"
    if docs_dir.is_dir():
        files.extend(sorted(docs_dir.rglob("*.md")))
    return files


def check_links(root):
    """Return (findings, incoming_targets_set, files_checked_count)."""
    findings = []
    incoming = set()
    files = collect_link_check_files(root)

    for path in files:
        for lineno, target in iter_md_links(path):
            if SCHEME_RE.match(target) or target.startswith("#"):
                continue
            rel_part = target.split("#", 1)[0]
            if not rel_part:
                continue
            resolved = (path.parent / rel_part).resolve()
            if not resolved.exists():
                rel_src = path.relative_to(root)
                findings.append(f"{rel_src}:{lineno}: broken link '{target}'")
            else:
                incoming.add(resolved)

    # Also gather incoming links from packages/fleet/docs/** for the orphan
    # advisory check (link validity there is owned by doc-budget.py).
    fleet_docs = root / "packages/fleet/docs"
    if fleet_docs.is_dir():
        for path in sorted(fleet_docs.rglob("*.md")):
            for _, target in iter_md_links(path):
                if SCHEME_RE.match(target) or target.startswith("#"):
                    continue
                rel_part = target.split("#", 1)[0]
                if not rel_part:
                    continue
                resolved = (path.parent / rel_part).resolve()
                if resolved.exists():
                    incoming.add(resolved)

    return findings, incoming, len(files)


def extract_internal_tree_entries(fleet_readme_text):
    """Return set of package names listed under internal/ in the layout block."""
    entries = set()
    in_internal = False
    for line in fleet_readme_text.splitlines():
        if not in_internal:
            if re.search(r"[├└]──\s+internal/", line):
                in_internal = True
            continue
        # Stop when we leave the indented internal/ subtree (top-level sibling).
        if re.match(r"^[├└]──\s+", line):
            break
        m = TREE_ENTRY_RE.search(line)
        if m:
            entries.add(m.group(1))
    return entries


def check_fleet_readme_sync(root):
    """Verify packages/fleet/README.md lists all internal/* dirs and ADR range."""
    findings = []
    fleet_readme = root / "packages/fleet/README.md"
    internal_dir = root / "packages/fleet/internal"
    adr_dir = root / "packages/fleet/docs/adr"

    if not fleet_readme.is_file():
        return [f"packages/fleet/README.md: missing"]

    text = fleet_readme.read_text(encoding="utf-8")

    # Check internal/* packages.
    if internal_dir.is_dir():
        actual_pkgs = sorted(
            p.name for p in internal_dir.iterdir()
            if p.is_dir() and not p.name.startswith(".")
        )
        listed_pkgs = extract_internal_tree_entries(text)
        for pkg in actual_pkgs:
            if pkg not in listed_pkgs:
                findings.append(
                    f"packages/fleet/README.md: internal/{pkg}/ missing from layout tree"
                )
    else:
        findings.append("packages/fleet/internal: directory missing")

    # Check ADR range (0001-XXXX).
    if adr_dir.is_dir():
        adr_nums = []
        for p in adr_dir.iterdir():
            if not p.is_file():
                continue
            m = ADR_FILE_RE.match(p.name)
            if m:
                adr_nums.append(int(m.group(1)))
        if adr_nums:
            max_adr = f"{max(adr_nums):04d}"
            range_match = ADR_RANGE_RE.search(text)
            if not range_match:
                findings.append(
                    "packages/fleet/README.md: missing docs/adr/ range '(0001-XXXX)'"
                )
            elif range_match.group(1) != max_adr:
                findings.append(
                    f"packages/fleet/README.md: ADR range says 0001-{range_match.group(1)}, "
                    f"highest file is {max_adr}"
                )
    else:
        findings.append("packages/fleet/docs/adr: directory missing")

    return findings


def extract_ecosystem_section(readme_text):
    """Return text between '## Ecosystem' and the next '## ' heading."""
    lines = readme_text.splitlines()
    in_section = False
    collected = []
    for line in lines:
        if line.startswith("## "):
            if in_section:
                break
            if line.strip() == "## Ecosystem":
                in_section = True
                continue
        if in_section:
            collected.append(line)
    return "\n".join(collected) if in_section else None


def check_root_readme_ecosystem(root):
    """Verify README.md ## Ecosystem lists every packages/* directory."""
    findings = []
    readme = root / "README.md"
    packages_dir = root / "packages"

    if not readme.is_file():
        return ["README.md: missing"]
    if not packages_dir.is_dir():
        return ["packages: directory missing"]

    text = readme.read_text(encoding="utf-8")
    eco = extract_ecosystem_section(text)
    if eco is None:
        return ["README.md: missing '## Ecosystem' section"]

    actual_pkgs = sorted(
        p.name for p in packages_dir.iterdir()
        if p.is_dir() and not p.name.startswith(".")
    )
    for pkg in actual_pkgs:
        if not re.search(rf"packages/{re.escape(pkg)}(?:[/)`\s]|$)", eco):
            findings.append(
                f"README.md: ## Ecosystem missing entry for packages/{pkg}"
            )
    return findings


def find_unlinked_docs(root, incoming):
    """Return sorted relative paths of docs/**/*.md with zero incoming links."""
    docs_dir = root / "docs"
    if not docs_dir.is_dir():
        return []
    unlinked = []
    for path in sorted(docs_dir.rglob("*.md")):
        if path.resolve() not in incoming:
            unlinked.append(str(path.relative_to(root)))
    return unlinked


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Check relative doc links, fleet README sync, and root Ecosystem sync."
    )
    parser.add_argument(
        "--root",
        type=pathlib.Path,
        default=pathlib.Path(__file__).resolve().parents[1],
        help="Repository root to inspect (default: parent of tools/).",
    )
    args = parser.parse_args(argv)
    root = args.root.resolve()

    link_findings, incoming, checked_files = check_links(root)
    fleet_findings = check_fleet_readme_sync(root)
    eco_findings = check_root_readme_ecosystem(root)
    findings = link_findings + fleet_findings + eco_findings

    unlinked = find_unlinked_docs(root, incoming)
    for rel in unlinked:
        print(f"warning: unlinked doc: {rel}")

    if findings:
        print(f"doc-structure-guard: {len(findings)} finding(s):")
        for item in findings:
            print(f"  - {item}")
        return 1

    print(
        f"doc-structure-guard: ok ({checked_files} files checked, "
        f"{len(unlinked)} unlinked warning(s))"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
