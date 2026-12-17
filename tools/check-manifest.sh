#!/usr/bin/env bash
# Validate manifest/skills.yaml. Council-derived guardrails (#7):
#
#  - type:git entries MUST pin a 40-hex SHA (set INSTALL_SKILLS_ALLOW_MOVING_REF=1
#    on the install path if you really need a moving ref).
#  - type:subpath entries MUST NOT carry a `repo:` field (silently ignored
#    today, which lets typos lie).
#  - install_to paths must be unique (no two entries clobbering each other).
#  - all required keys present.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MANIFEST="$REPO_ROOT/manifest/skills.yaml"

python3 - "$MANIFEST" <<'PY'
import pathlib
import re
import sys

import yaml

manifest = pathlib.Path(sys.argv[1]).resolve()
repo_root = manifest.parent.parent
m = yaml.safe_load(open(manifest))
problems = []
seen_install_to = {}
seen_names = set()

for s in m.get("skills", []):
    name = s.get("name", "?")
    optional = s.get("optional", False)
    if not isinstance(optional, bool):
        problems.append(f"{name}: optional must be boolean when present")
    if not name or name in seen_names:
        problems.append(f"{name}: duplicate or missing name")
    seen_names.add(name)
    for key in ("description", "source", "install_to"):
        if key not in s:
            problems.append(f"{name}: missing required key '{key}'")
    src = s.get("source", {})
    stype = src.get("type")
    if stype not in ("subpath", "git"):
        problems.append(f"{name}: source.type='{stype}' (want 'subpath' or 'git')")
    if stype == "subpath" and src.get("repo"):
        # repo: is silently ignored for subpath sources; tolerating it lets
        # typos lie. Hard fail.
        problems.append(f"{name}: source.type='subpath' must not carry 'repo:' field")
    if stype == "subpath":
        subpath = src.get("path")
        if not subpath:
            problems.append(f"{name}: source.type='subpath' requires source.path")
        else:
            skill_md = repo_root / subpath / "SKILL.md"
            if not skill_md.is_file():
                if optional:
                    continue
                problems.append(f"{name}: source.path '{subpath}' missing SKILL.md (add optional: true only if absence is intentional)")
            else:
                text = skill_md.read_text()
                match = re.match(r"^---\s*\n(.*?)\n---", text, re.DOTALL)
                if not match:
                    problems.append(f"{name}: {skill_md.relative_to(repo_root)} missing YAML frontmatter")
                else:
                    fm = yaml.safe_load(match.group(1)) or {}
                    actual = fm.get("name")
                    if actual != name:
                        problems.append(f"{name}: {skill_md.relative_to(repo_root)} frontmatter name='{actual}'")
    if stype == "git":
        ref = src.get("ref", "")
        if not re.fullmatch(r"[0-9a-f]{40}", ref):
            problems.append(f"{name}: source.ref='{ref}' not a 40-hex SHA (type:git requires SHA pinning)")
        if not src.get("repo"):
            problems.append(f"{name}: source.type='git' requires source.repo")
        gpath = src.get("path")
        if gpath and (gpath.startswith("/") or ".." in pathlib.PurePosixPath(gpath).parts):
            problems.append(f"{name}: source.path '{gpath}' must be a relative path inside the repo")
    inst = s.get("install_to")
    if inst in seen_install_to:
        problems.append(f"{name}: install_to '{inst}' collides with '{seen_install_to[inst]}'")
    seen_install_to[inst] = name

# Coverage runs the other way too. A skill directory that never reaches the
# manifest is still installed by install.sh's blanket symlink loop, but it is
# invisible to bin/install-skills.sh and to every manifest-derived test — the
# canonical set those tests iterate is built FROM this file. So the skill
# drifts silently: present on one install path, absent from the other, with no
# signal. Require an explicit entry, and let optional: true be the way to say
# "ships here, not installed by default".
skills_dir = repo_root / "skills"
if skills_dir.is_dir():
    for skill_md in sorted(skills_dir.glob("*/SKILL.md")):
        dir_name = skill_md.parent.name
        if dir_name not in seen_names:
            problems.append(
                f"{dir_name}: skills/{dir_name}/ has no manifest entry "
                "(add one; use optional: true if it should not install by default)"
            )

if problems:
    print("check-manifest: FAIL")
    for p in problems:
        print(f"  - {p}")
    sys.exit(1)
print(f"check-manifest: OK ({len(seen_names)} skills, install_to unique, refs valid)")
PY
