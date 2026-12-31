#!/usr/bin/env bash
# Install non-optional agent skills from manifest/skills.yaml into all supported user roots:
# ~/.claude/skills/ for Claude Code, ~/.agents/skills/ for Codex and shared
# discovery, and ~/.cursor/skills/ for Cursor's native discovery surface.
#
# Two source types:
#   - subpath:  copy a directory from this repo (vendored skill).
#   - git:      clone a repo at a pinned SHA, then symlink (Mac/Linux) or
#               copy (WSL fallback) into all three user skill roots.
#
# Mac/Linux uses symlinks (cheap, easy upgrade). WSL2 inherits Linux behavior.
# Windows-native is unsupported — install.sh refuses earlier.
#
# Idempotent. Re-running upgrades to the manifest's current SHA.
#
# Usage:
#   bin/install-skills.sh            # install all skills in manifest
#   bin/install-skills.sh --dry-run  # print actions, don't apply
#   bin/install-skills.sh --include-optional  # include optional skills
#   bin/install-skills.sh <name>     # install a single skill

set -euo pipefail

DRY_RUN=0
INCLUDE_OPTIONAL=0
SINGLE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    --include-optional) INCLUDE_OPTIONAL=1 ;;
    -h|--help)
cat <<EOF
usage: install-skills.sh [--dry-run] [--include-optional] [<name>]
  --dry-run            print intended actions, don't apply.
  --include-optional   include entries marked optional: true.
  <name>      install only this skill (else: install all from manifest).
EOF
      exit 0
      ;;
    -*) echo "install-skills: unknown flag $1" >&2; exit 2 ;;
    *)  SINGLE="$1" ;;
  esac
  shift
done

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=packages/worklog/bin/python-runtime.sh
. "$REPO_ROOT/packages/worklog/bin/python-runtime.sh"
MANIFEST="$REPO_ROOT/manifest/skills.yaml"
[[ -f "$MANIFEST" ]] || { echo "install-skills: manifest not found at $MANIFEST" >&2; exit 1; }

dotfiles_require_python install-skills

SKILLS_DIR="${CLAUDE_SKILLS_DIR:-$HOME/.claude/skills}"
SHARED_SKILLS_DIR="${AGENT_SKILLS_DIR:-$HOME/.agents/skills}"
CURSOR_SKILLS_DIR="${CURSOR_SKILLS_DIR:-$HOME/.cursor/skills}"
SOURCE_CACHE_DIR="${CLAUDE_AGENT_CACHE:-$HOME/.cache/dotfiles-agent-skills}"

# Parse manifest via Python (yaml is stdlib-adjacent; safer than awk on YAML).
"$DOTFILES_PYTHON" - "$MANIFEST" "$SINGLE" "$DRY_RUN" "$SKILLS_DIR" "$SHARED_SKILLS_DIR" "$CURSOR_SKILLS_DIR" "$SOURCE_CACHE_DIR" "$REPO_ROOT" "$INCLUDE_OPTIONAL" <<'PY'
import fcntl, os, sys, shutil, subprocess, pathlib, tempfile
import yaml

manifest_path, single, dry_run, skills_dir, shared_skills_dir, cursor_skills_dir, source_cache_dir, repo_root, include_optional = sys.argv[1:10]
dry = dry_run == "1"
include_optional = include_optional == "1"
skills_dir = pathlib.Path(skills_dir).expanduser()
shared_skills_dir = pathlib.Path(shared_skills_dir).expanduser()
cursor_skills_dir = pathlib.Path(cursor_skills_dir).expanduser()
source_cache_dir = pathlib.Path(source_cache_dir).expanduser()
repo_root = pathlib.Path(repo_root)

m = yaml.safe_load(open(manifest_path))
entries = m["skills"]
if single:
    entries = [e for e in entries if e["name"] == single]
    if not entries:
        sys.stderr.write(f"install-skills: no manifest entry for '{single}'\n")
        sys.exit(2)
else:
    skipped_optional = [e for e in entries if e.get("optional") is True and not include_optional]
    entries = [e for e in entries if e not in skipped_optional]
    for entry in skipped_optional:
        print(f"  SKIP optional {entry['name']}: pass --include-optional or name it explicitly")

SENTINEL = ".installed_from"
import re as _re
import hashlib as _hashlib

def tree_digest(root):
    digest = _hashlib.sha256()
    for path in sorted(root.rglob("*"), key=lambda item: item.as_posix()):
        relative_path = path.relative_to(root).as_posix()
        if relative_path == SENTINEL:
            continue
        relative = relative_path.encode()
        if path.is_symlink():
            digest.update(b"L\0" + relative + b"\0" + os.readlink(path).encode() + b"\0")
        elif path.is_file():
            digest.update(b"F\0" + relative + b"\0")
            digest.update(_hashlib.sha256(path.read_bytes()).digest())
        elif path.is_dir():
            digest.update(b"D\0" + relative + b"\0")
    return digest.hexdigest()

def validate_frontmatter(skill_dir, expected_name):
    """Council item #3: validate SKILL.md frontmatter at install time, not at
    diagnostic time. Returns None on success, error string on failure."""
    skill_md = pathlib.Path(skill_dir) / "SKILL.md"
    if not skill_md.is_file():
        return f"missing SKILL.md at {skill_md}"
    text = skill_md.read_text()
    m = _re.match(r'^---\s*\n(.*?)\n---', text, _re.DOTALL)
    if not m:
        return f"{skill_md}: no YAML frontmatter (must start with ---)"
    block = m.group(1)
    nm = _re.search(r'^name:\s*(\S+)', block, _re.MULTILINE)
    if not nm:
        return f"{skill_md}: frontmatter missing 'name:' field"
    actual = nm.group(1).strip('"\'')
    if actual != expected_name:
        return f"{skill_md}: frontmatter name='{actual}' but manifest says '{expected_name}'"
    return None

def has_our_sentinel(dst, src, source_info, git_identity):
    """True if dst is one of ours (safe to replace).

    A symlink is ours only when it resolves to the current source. Any other
    symlink may be a user-owned link and must remain fail-closed. Copies carry
    a content digest so local edits are not mistaken for installer state.
    """
    if dst.is_symlink():
        try:
            return dst.resolve(strict=True) == src.resolve(strict=True)
        except (OSError, RuntimeError):
            return False
    sentinel = dst / SENTINEL
    if not sentinel.is_file():
        return False
    try:
        lines = sentinel.read_text().splitlines()
    except OSError:
        return False
    if not lines:
        return False
    same_source = lines[0] == source_info
    if git_identity:
        prefix, suffix = git_identity
        same_source = same_source or _re.fullmatch(
            _re.escape(prefix) + r"[0-9a-f]{40}" + _re.escape(suffix), lines[0]
        )
    if not same_source:
        return False
    digest_lines = [line for line in lines[1:] if line.startswith("content-sha256:")]
    if digest_lines:
        return digest_lines[-1].split(":", 1)[1] == tree_digest(dst)
    # Legacy sentinels remain safe only when the installed copy still matches
    # the current source exactly; otherwise ownership is ambiguous.
    return tree_digest(dst) == tree_digest(src)

class SkillRefused(Exception):
    pass

def preflight(destinations, name, src, source_info, git_identity=None, *, allow_identical=True):
    writable = []
    unowned = []
    for dst in destinations:
        if not (dst.is_symlink() or dst.exists()) or has_our_sentinel(dst, src, source_info, git_identity):
            writable.append(dst)
        elif (allow_identical and not dst.is_symlink() and dst.is_dir() and src.is_dir()
              and tree_digest(dst) == tree_digest(src)):
            # The skill is already available. Keep the copy user-owned.
            print(f"  keep identical user copy of {name}: {dst}")
        else:
            unowned.append(str(dst))
    if unowned:
        paths = "\n  ".join(unowned)
        raise SkillRefused(
            f"refusing to replace unowned {name} targets:\n  {paths}\n"
            "  Inspect them and move them aside if safe, then rerun bin/install-skills.sh."
        )
    return writable

def write_sentinel(dst, source_info):
    """Record the installed tree because copytree materializes symlinks."""
    (dst / SENTINEL).write_text(
        f"{source_info}\ncontent-sha256:{tree_digest(dst)}\n"
    )

def install_destinations(entry):
    """Preserve the manifest destination and add shared and Cursor roots."""
    default = f"~/.claude/skills/{entry['name']}"
    claude = pathlib.Path(entry["install_to"]).expanduser()
    if entry["install_to"] == default:
        claude = skills_dir / entry["name"]
    destinations = [
        claude,
        shared_skills_dir / entry["name"],
        cursor_skills_dir / entry["name"],
    ]
    return list(dict.fromkeys(destinations))

def link_or_copy(src, dst, name, source_info):
    if dst.is_symlink() and dst.resolve() == src.resolve():
        print(f"  keep {name}: {dst}")
        return
    if dst.is_symlink() or dst.exists():
        print(f"  refresh {name}: {dst}")
        if not dry:
            if dst.is_symlink(): dst.unlink()
            elif dst.is_dir():    shutil.rmtree(dst)
            else:                  dst.unlink()
    else:
        print(f"  install {name}: {dst}")
    if not dry:
        dst.parent.mkdir(parents=True, exist_ok=True)
        try:
            os.symlink(src.resolve(), dst)
        except OSError:
            shutil.copytree(src, dst)
            write_sentinel(dst, source_info)

def install_subpath(entry):
    src = repo_root / entry["source"]["path"]
    if not src.exists():
        if entry.get("optional") is True:
            print(f"  SKIP optional {entry['name']}: source {src} not present")
            return False
        sys.stderr.write(
            f"install-skills: refusing {entry['name']}: source {src} not present\n"
            f"  Required subpath skills must exist in this repo. Add optional: true\n"
            f"  only if the absence is intentional.\n"
        )
        sys.exit(3)
    # Council item #3: validate source frontmatter BEFORE install. Prevents a
    # malformed SKILL.md from being symlinked into ~/.claude/skills/.
    err = validate_frontmatter(src, entry["name"])
    if err:
        sys.stderr.write(f"install-skills: refusing {entry['name']}: {err}\n")
        sys.exit(3)
    source_info = f"subpath:{entry['source']['path']}"
    destinations = preflight(install_destinations(entry), entry["name"], src, source_info)
    for dst in destinations:
        link_or_copy(
            src,
            dst,
            entry["name"],
            source_info,
        )
    return True

def git(directory, *args, capture=False):
    return subprocess.run(
        ["git", "--no-optional-locks", "-C", str(directory), *args], check=True, text=True,
        stdout=subprocess.PIPE if capture else None,
    ).stdout

def validate_git_skill(checkout, subdir, name):
    source = checkout / subdir
    if not source.resolve().is_relative_to(checkout.resolve()):
        raise SkillRefused(f"{name}: skill path escapes its checkout")
    if not (source / "SKILL.md").resolve().is_relative_to(checkout.resolve()):
        raise SkillRefused(f"{name}: SKILL.md escapes its checkout")
    error = validate_frontmatter(source, name)
    if error:
        raise SkillRefused(error)

def install_git(entry):
    name = entry["name"]
    repo = entry["source"]["repo"]
    ref = entry["source"]["ref"]
    pinned = bool(_re.fullmatch(r"[0-9a-f]{40}", ref))
    if not pinned and not os.environ.get("INSTALL_SKILLS_ALLOW_MOVING_REF"):
        raise SkillRefused(f"{name}: source.ref='{ref}' must be a 40-hex SHA")
    subdir = entry["source"].get("path", "")
    relative = pathlib.PurePosixPath(subdir)
    if relative.is_absolute() or ".." in relative.parts:
        raise SkillRefused(f"{name}: source.path='{subdir}' must stay inside the repo")

    cache = source_cache_dir / name
    skill_dir = cache / subdir
    prefix, suffix = f"git:{repo}@", f":{subdir}" if subdir else ""
    source_info = f"{prefix}{ref}{suffix}"
    url = f"https://github.com/{repo}.git"
    current = False
    if cache.is_symlink():
        raise SkillRefused(f"{name}: preserving symlink at cache path {cache}")
    if cache.exists():
        if not (cache / ".git").is_dir():
            raise SkillRefused(f"{name}: preserving unrecognized cache at {cache}")
        origin = git(cache, "config", "--get", "remote.origin.url", capture=True).strip()
        if origin != url or git(cache, "status", "--porcelain", capture=True):
            raise SkillRefused(f"{name}: preserving modified or foreign cache at {cache}")
        current = pinned and git(cache, "rev-parse", "HEAD", capture=True).strip() == ref
        if current:
            validate_git_skill(cache, subdir, name)
            print(f"  reuse {name}: {cache} at {ref[:12]}")

    destinations = preflight(
        install_destinations(entry), name, skill_dir, source_info,
        (prefix, suffix), allow_identical=current,
    )
    if not current:
        print(f"  {'upgrade' if cache.exists() else 'clone'} {name}: {repo} at {ref[:12]} → {cache}")
        if not dry:
            with tempfile.TemporaryDirectory(prefix=f".{name}-staging-", dir=source_cache_dir) as temp:
                staging = pathlib.Path(temp) / "checkout"
                git(temp, "clone", "--quiet", url, str(staging))
                git(staging, "checkout", "--quiet", "--detach", ref)
                validate_git_skill(staging, subdir, name)
                previous = None
                if cache.exists():
                    backup = pathlib.Path(tempfile.mkdtemp(prefix=f".{name}-previous-", dir=source_cache_dir))
                    previous = backup / name
                    cache.rename(previous)
                try:
                    staging.rename(cache)
                except BaseException:
                    if previous is not None:
                        try:
                            previous.rename(cache)
                        except OSError:
                            print(f"install-skills: prior cache preserved at {previous}", file=sys.stderr)
                        else:
                            backup.rmdir()
                    raise
                if previous is not None:
                    shutil.rmtree(backup)

    for dst in destinations:
        link_or_copy(skill_dir, dst, name, source_info)
    return True

if not dry:
    # Hold the same cache-root lock from skill ownership reads through all
    # mutations. The descriptor closes with the installer, including on error.
    source_cache_dir.mkdir(parents=True, exist_ok=True)
    cache_lock = os.open(source_cache_dir, os.O_RDONLY)
    fcntl.flock(cache_lock, fcntl.LOCK_EX)

# Migrate the retired bundled entry without touching local copies or links
# owned by another checkout. The old manifest wrote an absolute source link.
retired_source = repo_root.resolve() / "skills" / "agentic-dev"
if not single and not retired_source.exists():
    roots = [skills_dir, shared_skills_dir, cursor_skills_dir]
    for root in dict.fromkeys(roots):
        stale = root / retired_source.name
        if stale.is_symlink() and os.readlink(stale) == str(retired_source):
            if dry:
                print(f"  [dry-run] remove retired skill link: {stale}")
            else:
                stale.unlink(missing_ok=True)
                print(f"  removed retired skill link: {stale}")

installed = 0
skipped = len(skipped_optional) if not single else 0
refused = []
failed = []
for entry in entries:
    src_type = entry["source"]["type"]
    try:
        if src_type == "subpath":
            applied = install_subpath(entry)
        elif src_type == "git":
            applied = install_git(entry)
        else:
            print(f"  SKIP {entry['name']}: unknown source.type={src_type}")
            applied = False
    except SkillRefused as exc:
        print(f"install-skills: {exc}", file=sys.stderr)
        refused.append(entry["name"])
    except subprocess.CalledProcessError as exc:
        print(f"install-skills: {entry['name']} Git command failed (exit {exc.returncode})", file=sys.stderr)
        failed.append(entry["name"])
    else:
        installed += int(applied)
        skipped += int(not applied)

action = "planned" if dry else "installed"
print(f"install-skills: {installed} {action}, {skipped} skipped ({'dry-run' if dry else 'applied'})")
if refused:
    print(f"install-skills: refused: {', '.join(refused)}", file=sys.stderr)
if failed:
    print(f"install-skills: Git setup failed: {', '.join(failed)}", file=sys.stderr)
sys.exit(3 if refused else 1 if failed else 0)
PY
