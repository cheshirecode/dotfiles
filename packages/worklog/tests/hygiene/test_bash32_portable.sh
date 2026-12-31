#!/usr/bin/env bash
# macOS runs /bin/bash 3.2; the suite here runs on bash 5, so a bash-4-only
# construct passes every test and breaks only on the Mac. Measured
# 2026-12-12: checkpoint.sh's integrity_gate printed "path:"10: under bash
# 3.2 because a quoted replacement in a pattern substitution keeps its
# quotes there, and test_merge_damage.sh failed 3 cases on the Mac only.
# Earlier: mapfile died with rc 127 in related-search.sh (2bdaaac).
#
# Static lint over every *.sh and every bash-shebang script under
# packages/worklog/ (extensionless ones too). Refused, named by file:line:
#   quoted replacement in a pattern substitution (bash 3.2 keeps the quotes)
#   @ transforms, case-modification expansions, associative arrays (-A),
#   the array-reading builtins, the pipe-stderr and append-both shorthands,
#   coprocesses (none exist in bash 3.2)
# Full-line comments are skipped. The patterns below are spelled so that
# this file does not match itself; each one is proved live by a planted
# control before the tree is scanned.
set -uo pipefail
unset BASH_ENV ENV

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
SH_COUNT="$(find "$ROOT" -type f -name '*.sh' | wc -l | tr -d ' ')"

python3 - "$ROOT" "$TMP" "$SH_COUNT" <<'PY'
import os, re, sys

root, tmp, sh_count = sys.argv[1], sys.argv[2], int(sys.argv[3])
RULES = [
    ("quoted replacement in a pattern substitution",
     re.compile(r'\$\{[#!]?\w+(\[[^]]*\])?//?[^/}]*/[^}]*["\']')),
    ("@ transform", re.compile(r'\$\{\w+(\[[^]]*\])?@[QEPAaKkUuL]\}')),
    ("case-modification expansion", re.compile(r'\$\{\w+(\[[^]]*\])?(,|\^)')),
    ("associative array (-A)",
     re.compile(r'\b(decl[a]re|loc[a]l|typ[e]set)\s+(-\w+\s+)*-\w*A')),
    ("array-reading builtin", re.compile(r'(^|[\s;&|(])(map[f]ile|read[a]rray)\b')),
    ("pipe-stderr shorthand", re.compile(r'[|]&')),
    ("append-both redirection", re.compile(r'&>[>]')),
    ("coprocess", re.compile(r'(^|[\s;&|(])co[p]roc\b')),
    ("negative substring offset", re.compile(r'\$\{\w+(\[[^]]*\])?:\s+-\d+|\$\{\w+(\[[^]]*\])?:\(-\d+\)')),
]

def is_bash(path):
    if path.endswith(".sh"):
        return True
    try:
        with open(path, "rb") as f:
            first = f.readline(200)
    except OSError:
        return False
    return first.startswith(b"#!") and re.search(rb"\bbash\b", first) is not None

def scan(path):
    out = []
    with open(path, encoding="utf-8", errors="replace") as f:
        for n, line in enumerate(f, 1):
            if line.lstrip().startswith("#"):
                continue
            for what, rx in RULES:
                if rx.search(line):
                    out.append((n, what, line.strip()))
    return out

passed = failed = 0
def ck(name, ok, detail=""):
    global passed, failed
    if ok:
        passed += 1; print(f"  PASS  {name}")
    else:
        failed += 1; print(f"  FAIL  {name}")
        if detail:
            print("\n".join("        " + l for l in detail.splitlines()))

# Planted controls: one line per rule, built by concatenation so the literal
# never appears in this file. Line N must be caught by rule N, and only it.
D = "$"
controls = [
    'printf "%s" "' + D + '{out//"' + D + '1:"/"' + D + 'FILE:"}"',
    'echo "' + D + '{x@Q}"',
    'echo "' + D + '{x,,}" "' + D + '{y^^}"',
    'decl' + 'are -A seen',
    'map' + 'file -t lines < f',
    'cmd |' + '& tee log',
    'cmd &>' + '> log',
    'co' + 'proc worker { cat; }',
    'echo "' + D + '{raw' + ': -1}"',
]
plant = os.path.join(tmp, "planted.sh")
with open(plant, "w") as f:
    f.write("#!/usr/bin/env bash\n# a comment naming nothing\n" + "\n".join(controls) + "\n")
hits = scan(plant)
for i, (what, _) in enumerate(RULES):
    line = i + 3
    got = [w for n, w, _ in hits if n == line]
    ck(f"control: {what} caught at planted.sh:{line}", got == [what], f"got {got}")
# Portable spellings stay quiet (no false positive on the fix itself).
quiet = os.path.join(tmp, "quiet.sh")
with open(quiet, "w") as f:
    f.write('l="' + D + 'FILE:' + D + '{l#"' + D + '1:"}"\n'
            'echo "' + D + '{arr[@]}" "' + D + '{#arr[@]}" "' + D + '{x:-a,b}" "' + D + '{x//a/b}"\n'
            'a || b; cmd 2>&1 | tee log; cmd >> log 2>&1\n')
ck("portable spellings are not flagged", scan(quiet) == [], repr(scan(quiet)))

files = []
for d, dirs, names in os.walk(root):
    dirs[:] = [x for x in dirs if x not in (".git", "__pycache__", "node_modules")]
    for name in names:
        p = os.path.join(d, name)
        if os.path.isfile(p) and is_bash(p):
            files.append(p)
files.sort()
rel = [os.path.relpath(p, root) for p in files]
ck(f"scanned {len(files)} scripts, at least the {sh_count} *.sh files",
   len(files) >= sh_count > 0)
ck("bin/checkpoint.sh is among them", "bin/checkpoint.sh" in rel)

findings = [f"packages/worklog/{r}:{n}: {what}: {text}"
            for p, r in zip(files, rel) for n, what, text in scan(p)]
ck("no bash-3.2-incompatible construct in packages/worklog", not findings,
   "\n".join(findings))

print(f"bash32-portable: {passed} passed, {failed} failed")
# Inert-lane floor: 9 controls + quiet + 3 tree checks.
sys.exit(0 if failed == 0 and passed >= 13 else 1)
PY
