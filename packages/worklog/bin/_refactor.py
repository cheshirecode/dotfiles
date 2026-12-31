"""Plan and commit a vault-wide task rename without replaying partial edits."""
from __future__ import annotations

import os
import re
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

from yaml import SafeLoader, YAMLError, compose
from yaml.nodes import MappingNode, ScalarNode, SequenceNode

from _frontmatter import FRONTMATTER_RE
from _integrity import problems
from _reconcile_pr import authoritative_prs
from okf import _parse_frontmatter


class Refusal(Exception):
    """A failed precondition that leaves the task untouched."""


def git(*args: str) -> str:
    return subprocess.run(
        ["git", *args], check=True, stdout=subprocess.PIPE, text=True,
    ).stdout.rstrip("\n")


def task_paths():
    for name in git("ls-files", "-z", "--", "people").split("\0"):
        path = Path(name)
        if len(path.parts) == 4 and path.parts[2] in {"active", "archive"} and path.suffix == ".md":
            yield path


def require_clean_main(head: str) -> None:
    if git("status", "--porcelain", "--untracked-files=no"):
        raise Refusal("working tree dirty; commit or stash first")
    if git("branch", "--show-current") != "main":
        raise Refusal("apply requires the vault's main branch")
    git("fetch", "-q", "origin", "main")
    if git("rev-parse", "HEAD") != head or git("rev-parse", "FETCH_HEAD") != head:
        raise Refusal("HEAD must match origin/main; reconcile local and remote commits first")


def read(path: Path) -> str:
    return path.read_bytes().decode("utf-8")


def fields(node):
    if isinstance(node, MappingNode):
        return {key.value: value for key, value in node.value if isinstance(key, ScalarNode)}
    return {}


def rewrite(text: str, old: str, new: str, *, source: bool = False) -> str:
    match = FRONTMATTER_RE.match(text)
    end = match.start(2) if match else 0
    frontmatter, body = text[:end], text[end:]
    if old in frontmatter:
        raw = match[1]
        mapping = fields(compose(raw, Loader=SafeLoader))
        keys = ["parent_slug", "supersedes", "superseded_by", "reopens"]
        if source:
            keys.append("slug")
        nodes = [mapping.get(key) for key in keys]
        related = mapping.get("related")
        if isinstance(related, SequenceNode):
            nodes.extend(fields(entry).get("slug") for entry in related.value)
        replacements = set()
        for node in nodes:
            if not isinstance(node, ScalarNode) or node.value != old:
                continue
            start, stop = node.start_mark.index, node.end_mark.index
            if raw[start:stop] == old:
                replacements.add((start, stop))
            elif raw[start:stop] in (f"'{old}'", f'"{old}"'):
                replacements.add((start + 1, stop - 1))
            else:
                raise Refusal(f"cannot safely rewrite a YAML alias or nonliteral slug value {old!r}")
        for start, stop in sorted(replacements, reverse=True):
            raw = raw[:start] + new + raw[stop:]
        frontmatter = frontmatter[:match.start(1)] + raw + frontmatter[match.end(1):]
    # Hyphens are part of the slug. Preserve external URLs, but update local
    # Markdown targets and wikilinks alongside standalone body mentions.
    pattern = rf"(?P<url>[a-z][a-z0-9+.-]*://[^\s<>`]+)|(?<![\w-]){re.escape(old)}(?![\w-])"
    return frontmatter + re.sub(pattern, lambda token: token["url"] or new, body)


def rewrite_task(path, text, old, new, *, source=False):
    try:
        return rewrite(text, old, new, source=source)
    except (Refusal, YAMLError) as exc:
        raise Refusal(f"{path}: {exc}") from exc


def write(path: Path, text: str, mode: int, *, create: bool = False) -> None:
    # Do not leave a truncated task if a write fails.
    fd, name = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(text.encode("utf-8"))
        os.chmod(name, mode)
        if create:
            os.link(name, path)
        else:
            os.replace(name, path)
    finally:
        Path(name).unlink(missing_ok=True)


def commit_rename(head, source, dest, original, renamed, changes, message):
    source_mode = stat.S_IMODE(source.stat().st_mode)
    affected = []
    created = removed = staged = False
    try:
        write(dest, renamed, source_mode, create=True)
        created = True
        for path, before, after in changes:
            mode = stat.S_IMODE(path.stat().st_mode)
            if read(path) != before:
                raise Refusal(f"{path} changed during the rename; run a new dry run")
            write(path, after, mode)
            affected.append((path, before, after, mode))
        if read(source) != original:
            raise Refusal(f"{source} changed during the rename; run a new dry run")
        source.unlink()
        removed = True
        # The new path needs an index entry for --only. The other paths are
        # tracked and the commit takes them directly from the working tree.
        git("add", "-N", "--", str(dest))
        staged = True
        if git("rev-parse", "HEAD") != head:
            raise Refusal("HEAD changed during the rename; run a new dry run")
        git("commit", "--only", "-q", "-m", message, "--", str(source), str(dest),
            *(str(path) for path, *_ in changes))
    except (Exception, KeyboardInterrupt):
        if removed:
            write(source, original, source_mode, create=True)
        for path, before, after, mode in affected:
            if path.is_file() and read(path) == after:
                write(path, before, mode)
            else:
                print(f"refactor: {path} changed during rollback; inspect it before retrying", file=sys.stderr)
        if created and dest.is_file() and read(dest) == renamed:
            dest.unlink()
        if staged:
            git("reset", "-q", "HEAD", "--", str(dest))
        raise


def main(owner: str, old: str, new: str, apply: str) -> int:
    for slug in (old, new):
        if not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", slug):
            raise Refusal(f"invalid slug {slug!r}; use lowercase kebab case")
    head = git("rev-parse", "HEAD")
    if apply == "1":
        require_clean_main(head)
    source = Path("people", owner, "active", old + ".md")
    paths = sorted(task_paths())
    if source not in paths or not source.is_file() or source.is_symlink():
        archived = source.parent.parent / "archive" / source.name
        if archived.is_file():
            raise Refusal(f"{archived} is archived; only active tasks can be renamed")
        raise Refusal(f"no active file for old slug {old!r} under {source.parent}/")
    dest = source.with_name(new + ".md")
    for state in ("active", "archive"):
        for existing in Path("people").glob(f"*/{state}/{dest.name}"):
            raise Refusal(f"new slug {new!r} already has a file at {existing}")

    original = read(source)
    match = FRONTMATTER_RE.match(original)
    metadata = _parse_frontmatter(match[1]) if match else {}
    if metadata.get("slug") != old:
        raise Refusal(f"{source}: frontmatter slug must match {old!r}")
    status = metadata.get("status")
    if status not in {"draft", "ready", "in-progress", "in-review", "blocked", "shipping"}:
        raise Refusal(f"{source}: expected an active task status, found {status!r}")
    renamed = rewrite_task(source, original, old, new, source=True)
    renamed_fm = FRONTMATTER_RE.match(renamed)
    if renamed_fm is None or _parse_frontmatter(renamed_fm[1]).get("slug") != new:
        raise Refusal(f"{source}: unable to rewrite its frontmatter slug")
    changes = []
    for path in paths:
        if path == source or path.is_symlink() or not path.is_file():
            continue
        before = read(path)
        after = rewrite_task(path, before, old, new)
        if after != before:
            changes.append((path, before, after))
    for path, text in [(source, original), *((path, before) for path, before, _ in changes)]:
        damage = problems(text)
        if damage:
            line, message = damage[0]
            raise Refusal(f"{path}:{line}: {message}")

    if changes:
        print(f"{len(changes)} file(s) reference {old!r}:")
        for path, *_ in changes:
            print(f"  {path}")
    else:
        print(f"No other files reference {old!r}.")
    print(f"Plan: rename {source} → {dest}; rewrite {old!r} → {new!r} in {len(changes)} files.", flush=True)
    if apply == "0":
        print("DRY RUN — re-run with --apply.")
        return 0

    trailers = [f"Worklog-Slug: {new}", f"Worklog-Previous-Slug: {old}", f"Worklog-Status: {status}"]
    for field in ("kind", "linear", "project"):
        value = metadata.get(field)
        if value is not None and re.fullmatch(r"[^\r\n]+", str(value)):
            trailers.append(f"Worklog-{field.title()}: {value}")
    prs = authoritative_prs(Path.cwd(), old)
    if not prs:
        prs = re.findall(r"\d+", str(metadata.get("pr", "")))
    if prs:
        trailers.append("Worklog-PR: " + ",".join(map(str, prs)))
    message = [f"{new}: rename (was {old})"]
    next_action = str(metadata.get("next_action") or "").splitlines()
    if next_action and next_action[0] != "—":
        message.append(f"next: {next_action[0]}")
    message.append("\n".join(trailers))
    commit_rename(head, source, dest, original, renamed, changes, "\n\n".join(message))

    # Replaying the rename against a changed remote could miss newly added
    # references. Keep the complete commit if publication is rejected.
    push = ("push", "origin", "HEAD:refs/heads/main")
    try:
        git(*push)
    except subprocess.CalledProcessError:
        print(f"refactor: rename commit {git('rev-parse', '--short', 'HEAD')} is local.",
              file=sys.stderr)
        print(f"refactor: if the remote has not advanced, retry with: git {' '.join(push)}",
              file=sys.stderr)
        return 1
    print(f"refactor: committed and pushed the rename and {len(changes)} reference file(s).")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(*sys.argv[1:]))
    except Refusal as exc:
        print(f"refactor: {exc}", file=sys.stderr)
        sys.exit(2)
    except subprocess.CalledProcessError as exc:
        print(f"refactor: git {exc.cmd[1]} failed (exit {exc.returncode})", file=sys.stderr)
        sys.exit(1)
    except (OSError, ValueError, YAMLError) as exc:
        print(f"refactor: {exc}", file=sys.stderr)
        sys.exit(1)
