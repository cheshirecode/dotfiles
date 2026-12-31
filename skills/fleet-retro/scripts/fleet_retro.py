#!/usr/bin/env python3
"""fleet_retro: read-only, zero-LLM retrospective collector and prioritizer.

Subcommands:
  retro       Collect commit census, build_id skew (ok/stale/absent/unknown),
              fleet/* branch collisions, optional duplicate-report tally, and
              read-only lessonscan.py summary.
  prioritise  (alias: next) Deterministically parse, classify, and rank open
              action items from ADR-0030 and optional extra ADR/TODO files.

Strictly read-only: never modifies repo files, git refs, mail, or terminals.
"""

from __future__ import annotations

import argparse
import json
import re
import shutil
import subprocess
import sys
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Iterable

DEFAULT_ADR_REL = "packages/fleet/docs/adr/0030-fleet-retro-skill-and-session-lessons.md"

# --- Read-only subprocess helpers ---


def run_cmd(args: list[str], cwd: Path, timeout: int = 20) -> subprocess.CompletedProcess[str]:
    try:
        return subprocess.run(
            args,
            cwd=str(cwd),
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
    except FileNotFoundError as exc:
        return subprocess.CompletedProcess(args=args, returncode=127, stdout="", stderr=str(exc))
    except subprocess.TimeoutExpired as exc:
        return subprocess.CompletedProcess(args=args, returncode=124, stdout=exc.stdout or "", stderr=f"timeout: {exc}")


# --- Retro mode helpers ---


def group_path(path: str) -> str:
    if path.startswith("packages/fleet/docs/adr/") or path.startswith("docs/decisions/"):
        return "docs/adr"
    if path.startswith("packages/fleet/"):
        return "packages/fleet"
    if path.startswith("packages/worklog/"):
        return "packages/worklog"
    if path.startswith("skills/"):
        return "skills"
    return "other"


def collect_commit_census(root: Path, rev_from: str | None, rev_to: str) -> dict:
    rev_range = f"{rev_from}..{rev_to}" if rev_from else rev_to
    log_res = run_cmd(["git", "log", "--oneline", "-n", "200", rev_range], cwd=root)
    if log_res.returncode != 0:
        return {
            "range": rev_range,
            "state": "unknown",
            "commit_count": 0,
            "commits": [],
            "groups": {},
            "error": log_res.stderr.strip() or f"git log exited {log_res.returncode}",
        }
    commits = [line for line in log_res.stdout.splitlines() if line.strip()]
    groups: dict[str, int] = {}
    if rev_from:
        diff_res = run_cmd(["git", "diff", "--name-only", rev_from, rev_to], cwd=root)
        if diff_res.returncode == 0:
            for p in diff_res.stdout.splitlines():
                p = p.strip()
                if p:
                    g = group_path(p)
                    groups[g] = groups.get(g, 0) + 1
    else:
        files_res = run_cmd(["git", "show", "--pretty=", "--name-only", rev_to], cwd=root)
        if files_res.returncode == 0:
            for p in files_res.stdout.splitlines():
                p = p.strip()
                if p:
                    g = group_path(p)
                    groups[g] = groups.get(g, 0) + 1
    return {
        "range": rev_range,
        "state": "ok",
        "commit_count": len(commits),
        "commits": commits,
        "groups": dict(sorted(groups.items())),
    }


_BUILD_ID_PATTERNS = [
    re.compile(r"\bstation:\s*ok\s*\(build_id\s+([0-9a-fA-F]{6,40}|dev)\)"),
    re.compile(r"\bstation:\s*mismatch\b.*?station\s+build_id=([0-9a-fA-F]{6,40}|dev)"),
    re.compile(r"\bbuild_id:\s*([0-9a-fA-F]{6,40}|dev)\b"),
    re.compile(r"\bbuild_id[=\s]+([0-9a-fA-F]{6,40}|dev)\b"),
]


def parse_build_id_from_doctor(text: str) -> tuple[str | None, str | None]:
    """Return (build_id, hint_state) from `fleet doctor` output.

    hint_state may be 'absent', 'mismatch', 'unknown', or None.
    """
    if re.search(r"\bstation:\s*absent\b", text):
        return None, "absent"
    if re.search(r"\bstation:\s*mismatch\b", text):
        m = _BUILD_ID_PATTERNS[1].search(text)
        return (m.group(1) if m else None), "mismatch"
    if re.search(r"\bstation:\s*unknown\b", text):
        return None, "unknown"
    for pat in (_BUILD_ID_PATTERNS[0], _BUILD_ID_PATTERNS[2], _BUILD_ID_PATTERNS[3]):
        m = pat.search(text)
        if m:
            return m.group(1), None
    return None, "unknown"


def check_build_id_skew(
    root: Path,
    rev_to: str = "HEAD",
    doctor_output: str | None = None,
    doctor_file: Path | None = None,
) -> dict:
    head_res = run_cmd(["git", "rev-parse", "--short", rev_to], cwd=root)
    head_sha = head_res.stdout.strip() if head_res.returncode == 0 else None

    if doctor_file is not None:
        try:
            text = doctor_file.read_text(encoding="utf-8")
        except OSError as exc:
            return {
                "state": "unknown",
                "head": head_sha,
                "build_id": None,
                "fleet_commits_ahead": None,
                "detail": f"failed to read doctor file: {exc}",
            }
    elif doctor_output is not None:
        text = doctor_output
    else:
        if shutil.which("fleet") is None:
            return {
                "state": "absent",
                "head": head_sha,
                "build_id": None,
                "fleet_commits_ahead": None,
                "detail": "fleet binary not on PATH",
            }
        doc_res = run_cmd(["fleet", "doctor"], cwd=root, timeout=15)
        if doc_res.returncode == 127:
            return {
                "state": "absent",
                "head": head_sha,
                "build_id": None,
                "fleet_commits_ahead": None,
                "detail": "fleet doctor unavailable",
            }
        text = (doc_res.stdout or "") + "\n" + (doc_res.stderr or "")

    build_id, hint = parse_build_id_from_doctor(text)
    if hint == "absent":
        return {
            "state": "absent",
            "head": head_sha,
            "build_id": None,
            "fleet_commits_ahead": None,
            "detail": "station absent in fleet doctor output",
        }
    if hint == "mismatch":
        return {
            "state": "stale",
            "head": head_sha,
            "build_id": build_id,
            "fleet_commits_ahead": None,
            "detail": "station build_id mismatch reported by fleet doctor",
        }
    if not build_id or build_id == "dev":
        return {
            "state": "unknown",
            "head": head_sha,
            "build_id": build_id,
            "fleet_commits_ahead": None,
            "detail": "build_id omitted, dev, or unparseable in fleet doctor output",
        }

    # Verify build_id resolves to a commit in this repo.
    cat_res = run_cmd(["git", "rev-parse", "--verify", "--quiet", f"{build_id}^{{commit}}"], cwd=root)
    if cat_res.returncode != 0:
        return {
            "state": "unknown",
            "head": head_sha,
            "build_id": build_id,
            "fleet_commits_ahead": None,
            "detail": f"build_id {build_id} not found in git history",
        }

    head_full_res = run_cmd(["git", "rev-parse", "--verify", "--quiet", f"{rev_to}^{{commit}}"], cwd=root)
    build_full = cat_res.stdout.strip()
    head_full = head_full_res.stdout.strip() if head_full_res.returncode == 0 else ""

    if head_full and build_full == head_full:
        return {
            "state": "ok",
            "head": head_sha,
            "build_id": build_id,
            "fleet_commits_ahead": 0,
            "detail": "build_id matches HEAD",
        }

    ahead_res = run_cmd(["git", "log", "--oneline", f"{build_full}..{rev_to}", "--", "packages/fleet"], cwd=root)
    if ahead_res.returncode != 0:
        return {
            "state": "unknown",
            "head": head_sha,
            "build_id": build_id,
            "fleet_commits_ahead": None,
            "detail": f"git log failed comparing {build_id}..{rev_to}",
        }
    ahead_lines = [ln for ln in ahead_res.stdout.splitlines() if ln.strip()]
    if ahead_lines:
        return {
            "state": "stale",
            "head": head_sha,
            "build_id": build_id,
            "fleet_commits_ahead": len(ahead_lines),
            "detail": f"{len(ahead_lines)} newer packages/fleet commit(s) since {build_id}",
        }
    return {
        "state": "ok",
        "head": head_sha,
        "build_id": build_id,
        "fleet_commits_ahead": 0,
        "detail": f"no newer packages/fleet commits since {build_id}",
    }


def _get_live_terminal_names(root: Path, live_names_arg: str | None) -> tuple[set[str], str]:
    if live_names_arg is not None:
        names = {n.strip() for n in live_names_arg.split(",") if n.strip()}
        return names, "flag"
    if shutil.which("fleet") is not None:
        res = run_cmd(["fleet", "ls", "--json"], cwd=root, timeout=10)
        if res.returncode == 0 and res.stdout.strip():
            try:
                data = json.loads(res.stdout)
                items = data if isinstance(data, list) else data.get("sessions", data.get("terminals", []))
                names: set[str] = set()
                for item in items:
                    if isinstance(item, dict):
                        for key in ("name", "key", "terminal", "id"):
                            val = item.get(key)
                            if isinstance(val, str) and val.strip():
                                names.add(val.strip())
                return names, "fleet ls --json"
            except json.JSONDecodeError as exc:
                return set(), f"unavailable (invalid json: {exc.msg})"
    return set(), "unavailable"


def scan_branch_collisions(root: Path, live_names_arg: str | None = None) -> dict:
    br_res = run_cmd(["git", "branch", "--list", "fleet/*", "--format=%(refname:short)"], cwd=root)
    if br_res.returncode != 0:
        return {
            "state": "unknown",
            "branches": [],
            "live_source": "none",
            "collisions": [],
            "error": br_res.stderr.strip(),
        }
    branches = sorted(ln.strip() for ln in br_res.stdout.splitlines() if ln.strip())
    live_names, source = _get_live_terminal_names(root, live_names_arg)
    if source == "unavailable" and branches:
        return {
            "state": "unknown",
            "branches": branches,
            "live_source": source,
            "collisions": [],
            "detail": "could not query live terminal names; pass --live-names to compare",
        }
    collisions = []
    for br in branches:
        short = br[len("fleet/"):] if br.startswith("fleet/") else br
        if short not in live_names:
            collisions.append({"branch": br, "name": short})
    return {
        "state": "collision" if collisions else "ok",
        "branches": branches,
        "live_source": source,
        "live_names": sorted(live_names),
        "collisions": collisions,
    }


_INLINE_REPORT_RE = re.compile(r"<hc\s+from=[\"']([^\"']+)[\"'][^>]*>(.*?)(?:</hc>)?\s*$", re.IGNORECASE)
_MAIL_REPORT_RE = re.compile(r"\[mail\s+from\s+([^\]]+)\]\s*(.*)", re.IGNORECASE)


def tally_duplicate_reports(mail_log: Path) -> dict:
    try:
        lines = mail_log.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
        return {"state": "unknown", "path": str(mail_log), "duplicates": 0, "pairs": [], "error": str(exc)}

    def _norm(s: str) -> str:
        return " ".join(s.strip().lower().split())[:120]

    inline_counts: dict[tuple[str, str], int] = {}
    mail_counts: dict[tuple[str, str], int] = {}
    for line in lines:
        m = _INLINE_REPORT_RE.search(line)
        if m:
            key = (m.group(1).strip().split()[0], _norm(m.group(2)))
            inline_counts[key] = inline_counts.get(key, 0) + 1
            continue
        m = _MAIL_REPORT_RE.search(line)
        if m:
            key = (m.group(1).strip().split()[0], _norm(m.group(2)))
            mail_counts[key] = mail_counts.get(key, 0) + 1

    pairs = []
    total_dups = 0
    for key in sorted(set(inline_counts) & set(mail_counts)):
        dup_n = min(inline_counts[key], mail_counts[key])
        total_dups += dup_n
        pairs.append({
            "from": key[0],
            "summary": key[1],
            "inline_count": inline_counts[key],
            "mail_count": mail_counts[key],
            "duplicate_count": dup_n,
        })
    return {
        "state": "duplicates" if total_dups else "ok",
        "path": str(mail_log),
        "duplicates": total_dups,
        "pairs": pairs,
    }


def summarize_lessonscan(root: Path, skip: bool = False) -> dict:
    if skip:
        return {"state": "skipped", "strict": 0, "advisory": 0}
    scanner = root / "skills" / "lessons-to-guards" / "scripts" / "lessonscan.py"
    target = root / "packages" / "fleet"
    if not scanner.is_file() or not target.is_dir():
        return {"state": "absent", "strict": 0, "advisory": 0, "detail": "lessonscan.py or packages/fleet missing"}
    res = run_cmd([sys.executable, str(scanner), str(target)], cwd=root, timeout=30)
    combined = (res.stdout or "") + "\n" + (res.stderr or "")
    strict_count = len(re.findall(r"\bSTRICT\b", combined))
    advisory_count = len(re.findall(r"\bADVISORY\b", combined))
    return {
        "state": "ok" if res.returncode in (0, 1) else "unknown",
        "returncode": res.returncode,
        "strict": strict_count,
        "advisory": advisory_count,
    }


def run_retro(args: argparse.Namespace) -> dict:
    root = Path(args.root).resolve()
    report = {
        "mode": "retro",
        "root": str(root),
        "census": collect_commit_census(root, args.rev_from, args.rev_to),
        "build_id": check_build_id_skew(
            root,
            rev_to=args.rev_to,
            doctor_output=args.doctor_output,
            doctor_file=Path(args.doctor_file) if args.doctor_file else None,
        ),
        "branch_collisions": scan_branch_collisions(root, args.live_names),
        "lessonscan": summarize_lessonscan(root, skip=args.skip_lessonscan),
    }
    if args.mail_log:
        report["duplicate_reports"] = tally_duplicate_reports(Path(args.mail_log))
    return report


def format_retro_markdown(report: dict) -> str:
    lines = ["# fleet-retro Report", ""]
    c = report["census"]
    lines.append(f"- **Commit census** (`{c['range']}`): state=`{c['state']}`, commits={c['commit_count']}")
    if c.get("groups"):
        grp = ", ".join(f"{k}={v}" for k, v in c["groups"].items())
        lines.append(f"  - Groups: {grp}")
    b = report["build_id"]
    lines.append(
        f"- **build_id skew**: state=`{b['state']}`, build_id=`{b.get('build_id')}`, head=`{b.get('head')}` — {b.get('detail', '')}"
    )
    br = report["branch_collisions"]
    lines.append(
        f"- **Branch collisions**: state=`{br['state']}`, fleet_branches={len(br.get('branches', []))}, collisions={len(br.get('collisions', []))}"
    )
    for col in br.get("collisions", []):
        lines.append(f"  - collision: `{col['branch']}` (name `{col['name']}` not live)")
    if "duplicate_reports" in report:
        d = report["duplicate_reports"]
        lines.append(f"- **Duplicate reports**: state=`{d['state']}`, duplicates={d['duplicates']} (`{d['path']}`)")
    ls = report["lessonscan"]
    lines.append(f"- **lessonscan.py**: state=`{ls['state']}`, strict={ls.get('strict', 0)}, advisory={ls.get('advisory', 0)}")
    return "\n".join(lines) + "\n"


# --- Prioritise mode ---


@dataclass(frozen=True)
class ActionItem:
    rank: int
    tier: str
    score: int
    category: str
    tag: str
    text: str
    citation: str
    reason: str
    owner_only: bool = True
    target_paths: list[str] = field(default_factory=list)
    auto_eligible: bool = False


_CHECKBOX_OPEN_RE = re.compile(r"^\s*[-*]\s+\[\s\]\s+(.+)$")
_ACTION_HEADING_RE = re.compile(r"^#{2,4}\s+.*Action Items\b", re.IGNORECASE)
_ANY_HEADING_RE = re.compile(r"^#{1,4}\s+")
_NUMBERED_ITEM_RE = re.compile(r"^\s*(\d+)\.\s+(.+)$")
_BULLET_ITEM_RE = re.compile(r"^\s*[-*]\s+(?!\[[xX]\])(.+)$")
_LEADING_TAG_RE = re.compile(r"^\*{0,2}\[([^\]]+)\]\s*")
_BOLD_CLEAN_RE = re.compile(r"\*\*([^*]+)\*\*")
_BACKTICK_SPAN_RE = re.compile(r"`([^`]+)`")
_UNQUOTED_TOKEN_RE = re.compile(r"(?<![A-Za-z0-9_./:-])(\.?\.?[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.:#-]+)+)")
_LINE_SUFFIX_RE = re.compile(r"(?::\d+(?:-\d+)?|#L\d+(?:-L\d+)?)$")
_BAD_PATH_CHARS_RE = re.compile(r"[\s<>*?|=()\[\]{}@\"']")
_KNOWN_EXT_RE = re.compile(r"\.(?:go|py|sh|md|json|ya?ml|toml|txt|ts|tsx|js|jsx|cfg|ini|rs|c|h)$", re.IGNORECASE)
_KNOWN_REPO_ROOTS = ("packages/", "skills/", "bin/", "docs/", "tests/", "templates/", "scripts/")
_OWNER_TAGS = frozenset({"owner", "owner-only", "human"})
_OWNER_MARKERS = (
    "owner-only",
    "owner decision",
    "owner approval",
    "human approval",
    "manual approval",
    "owner action",
    "owner required",
)
_AUTO_ELIGIBLE_CATEGORIES = frozenset({"mechanical", "skill", "doc"})


def _normalize_target_path(raw: str) -> str | None:
    """Return a normalized repo-relative path or None if not an explicit repo path."""
    token = raw.strip().rstrip(".,;:()[]")
    if not token:
        return None
    if _BAD_PATH_CHARS_RE.search(token):
        return None
    if "://" in token or token.startswith(("/", "~", "-", "mailto:", "file:")):
        return None
    if token.startswith("fleet/"):
        return None

    had_trailing_slash = token.endswith("/")
    cleaned = _LINE_SUFFIX_RE.sub("", token)
    while cleaned.startswith("./"):
        cleaned = cleaned[2:]
    cleaned = cleaned.rstrip("/")
    if not cleaned or "/" not in cleaned:
        return None

    parts = cleaned.split("/")
    if any(p in ("", ".", "..") for p in parts):
        return None

    has_known_ext = bool(_KNOWN_EXT_RE.search(parts[-1]))
    has_known_root = cleaned.startswith(_KNOWN_REPO_ROOTS)
    if not (has_known_ext or had_trailing_slash or has_known_root):
        return None
    return cleaned


def extract_target_paths(text: str) -> list[str]:
    """Extract normalized repo-relative paths explicitly cited on an item line.

    Returns [] when no explicit repo-relative path is present (never guesses).
    """
    found: list[str] = []
    seen: set[str] = set()

    def _add(candidate: str) -> None:
        norm = _normalize_target_path(candidate)
        if norm and norm not in seen:
            seen.add(norm)
            found.append(norm)

    for m in _BACKTICK_SPAN_RE.finditer(text):
        _add(m.group(1))
    stripped = _BACKTICK_SPAN_RE.sub(" ", text)
    for m in _UNQUOTED_TOKEN_RE.finditer(stripped):
        _add(m.group(1))
    return found


def is_owner_only(category: str, tag: str, text: str) -> bool:
    """Return True when item is owner-only or category is unknown (fail-closed)."""
    if category == "owner" or category not in _AUTO_ELIGIBLE_CATEGORIES:
        return True
    tag_low = tag.strip().lower()
    low = text.lower()
    return tag_low in _OWNER_TAGS or any(m in low for m in _OWNER_MARKERS)


def compute_auto_eligible(category: str, owner_only: bool, target_paths: list[str]) -> bool:
    """Fail-closed eligibility: true only for non-owner known categories with explicit target_paths."""
    return (not owner_only) and bool(target_paths) and (category in _AUTO_ELIGIBLE_CATEGORIES)


def _extract_tag(raw: str) -> tuple[str, str]:
    cleaned = raw.strip()
    m = _LEADING_TAG_RE.match(cleaned)
    if m:
        return m.group(1).strip().lower(), _BOLD_CLEAN_RE.sub(r"\1", cleaned).strip()
    return "", _BOLD_CLEAN_RE.sub(r"\1", cleaned).strip()


def classify_and_score(tag: str, text: str) -> tuple[str, str, int, str]:
    """Return (category, tier, score, reason) deterministically.

    Ranking order (higher score first):
      1. blocker/bug   (100)  open blockers, bugs, [fix], [fix + guard], [bug], [blocker]
      2. feedback/skill (80)  feedback-loop / skill work ([skill], skills/, fleet-retro)
      3. guard/drift    (60)  guards, drift checks, hygiene, [guard], [chore]
      4. doc            (40)  documentation-only ([doc])
      5. owner          (10)  owner-only decisions / approvals / manual ops
    """
    low = text.lower()
    tag_low = tag.lower()

    # Owner-only items always classify as owner and sort last (or excluded).
    if tag_low in _OWNER_TAGS or any(m in low for m in _OWNER_MARKERS):
        reason = f"tag=[{tag_low}]" if tag_low else "owner-only marker"
        return "owner", "owner", 10, reason

    # Explicit doc tag.
    if tag_low in ("doc", "docs"):
        return "doc", "doc", 40, f"tag=[{tag_low}]"

    # Explicit skill tag or skill-implementation item.
    if tag_low == "skill" or (
        ("skill" in low or "skills/fleet-retro" in low or "fleet-retro skill" in low)
        and tag_low in ("", "feat", "skill", "chore")
    ):
        reason = f"tag=[{tag_low}] + skill" if tag_low else "skill/feedback-loop keyword"
        return "skill", "feedback/skill", 80, reason

    # Explicit blocker / bug / fix tags -> highest priority tier.
    if any(tok in tag_low for tok in ("blocker", "bug", "fix", "repro")):
        return "mechanical", "blocker/bug", 100, f"tag=[{tag_low}]"

    # Explicit guard / drift / chore tags.
    if any(tok in tag_low for tok in ("guard", "drift", "chore", "hygiene", "test")):
        # Check if the item explicitly describes reproducing/fixing a live bug/duplicate.
        if any(kw in low for kw in ("reproduce and fix", "blocker", "broken", "regression")):
            return "mechanical", "blocker/bug", 100, f"tag=[{tag_low}] + fix/blocker"
        return "mechanical", "guard/drift", 60, f"tag=[{tag_low}]"

    # Fallback keyword classification for untagged checklist items.
    if any(kw in low for kw in ("blocker", "bug", "fix ", "broken", "crash", "collision", "duplicate")):
        return "mechanical", "blocker/bug", 100, "blocker/bug keyword"
    if any(kw in low for kw in ("feedback-loop", "feedback loop", "retro")):
        return "skill", "feedback/skill", 80, "feedback-loop keyword"
    if any(kw in low for kw in ("guard", "drift", "lessonscan", "hygiene", "pre-push", "triage")):
        return "mechanical", "guard/drift", 60, "guard/drift keyword"
    if any(kw in low for kw in ("document ", "docs ", "readme", "clarify ")):
        return "doc", "doc", 40, "doc keyword"
    return "mechanical", "guard/drift", 60, "default mechanical"


def parse_action_items_from_file(path: Path, root: Path) -> list[tuple[str, int, str, str]]:
    """Return list of (display_path, line_no, tag, text)."""
    try:
        rel = str(path.resolve().relative_to(root.resolve()))
    except ValueError:
        rel = str(path)

    lines = path.read_text(encoding="utf-8").splitlines()
    found: list[tuple[str, int, str, str]] = []
    seen_lines: set[int] = set()
    in_action_section = False

    for idx, line in enumerate(lines, start=1):
        # Always collect unchecked Markdown checkboxes anywhere in the file.
        cb = _CHECKBOX_OPEN_RE.match(line)
        if cb:
            tag, text = _extract_tag(cb.group(1))
            if not re.search(r"\b(done|resolved|completed)\b\s*$", text, re.IGNORECASE):
                found.append((rel, idx, tag, text))
                seen_lines.add(idx)
            continue

        if _ACTION_HEADING_RE.match(line):
            in_action_section = True
            continue
        if in_action_section and _ANY_HEADING_RE.match(line):
            in_action_section = False
            continue

        if in_action_section and idx not in seen_lines:
            nm = _NUMBERED_ITEM_RE.match(line)
            bm = _BULLET_ITEM_RE.match(line)
            raw = nm.group(2) if nm else (bm.group(1) if bm else None)
            if raw is not None:
                tag, text = _extract_tag(raw)
                found.append((rel, idx, tag, text))
                seen_lines.add(idx)

    return found


def prioritise_items(
    root: Path,
    files: Iterable[Path],
    exclude_owner: bool = False,
) -> list[ActionItem]:
    raw_items: list[tuple[str, int, str, str, str, str, int, str]] = []
    for path in files:
        for rel, line_no, tag, text in parse_action_items_from_file(path, root):
            category, tier, score, reason = classify_and_score(tag, text)
            if exclude_owner and category == "owner":
                continue
            raw_items.append((rel, line_no, tag, text, category, tier, score, reason))

    # Sort descending by score, then deterministically by (file, line_no, text).
    raw_items.sort(key=lambda r: (-r[6], r[0], r[1], r[3]))

    items: list[ActionItem] = []
    for i, r in enumerate(raw_items, start=1):
        owner_only = is_owner_only(r[4], r[2], r[3])
        target_paths = extract_target_paths(r[3])
        auto_eligible = compute_auto_eligible(r[4], owner_only, target_paths)
        items.append(
            ActionItem(
                rank=i,
                tier=r[5],
                score=r[6],
                category=r[4],
                tag=r[2],
                text=r[3],
                citation=f"{r[0]}:{r[1]}",
                reason=r[7],
                owner_only=owner_only,
                target_paths=target_paths,
                auto_eligible=auto_eligible,
            )
        )
    return items


def run_prioritise(args: argparse.Namespace) -> dict:
    root = Path(args.root).resolve()
    files: list[Path] = []
    if args.adr:
        for p in args.adr:
            files.append(Path(p) if Path(p).is_absolute() else root / p)
    else:
        default_adr = root / DEFAULT_ADR_REL
        if default_adr.is_file():
            files.append(default_adr)
    for p in args.todo or []:
        files.append(Path(p) if Path(p).is_absolute() else root / p)

    existing = [f for f in files if f.is_file()]
    missing = [str(f) for f in files if not f.is_file()]
    items = prioritise_items(root, existing, exclude_owner=args.exclude_owner)
    return {
        "mode": "prioritise",
        "root": str(root),
        "sources": [str(f) for f in existing],
        "missing_sources": missing,
        "exclude_owner": bool(args.exclude_owner),
        "rule": "blocker/bug (100) > feedback/skill (80) > guard/drift (60) > doc (40) > owner (10)",
        "count": len(items),
        "items": [asdict(it) for it in items],
    }


def format_prioritise_markdown(result: dict) -> str:
    lines = [
        "# Prioritised Action Items",
        "",
        f"Rule: `{result['rule']}` ({result['count']} item(s))",
        "",
        "| # | Score | Tier | Category | Owner | Auto | Target Paths | Item | Citation | Reason |",
        "| --- | ---: | --- | --- | --- | --- | --- | --- | --- | --- |",
    ]
    for it in result["items"]:
        summary = it["text"].replace("|", "\\|")
        if len(summary) > 96:
            summary = summary[:93] + "..."
        targets = ", ".join(f"`{p}`" for p in it["target_paths"]) if it["target_paths"] else "-"
        lines.append(
            f"| {it['rank']} | {it['score']} | {it['tier']} | {it['category']} "
            f"| {str(it['owner_only']).lower()} | {str(it['auto_eligible']).lower()} "
            f"| {targets} | {summary} | `{it['citation']}` | {it['reason']} |"
        )
    if result.get("missing_sources"):
        lines.append("")
        lines.append("Missing sources: " + ", ".join(f"`{m}`" for m in result["missing_sources"]))
    return "\n".join(lines) + "\n"


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="fleet_retro.py",
        description="Read-only, zero-LLM fleet retrospective collector and deterministic prioritizer.",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p_retro = sub.add_parser("retro", help="Collect read-only retrospective evidence.")
    p_retro.add_argument("--root", default=".", help="Repository root (default: .).")
    p_retro.add_argument("--from", dest="rev_from", default=None, help="Base git commit/ref.")
    p_retro.add_argument("--to", dest="rev_to", default="HEAD", help="Target git commit/ref (default: HEAD).")
    p_retro.add_argument("--doctor-output", default=None, help="Literal `fleet doctor` output (offline/test).")
    p_retro.add_argument("--doctor-file", default=None, help="Path to saved `fleet doctor` output.")
    p_retro.add_argument("--live-names", default=None, help="Comma-separated live terminal names (offline/test).")
    p_retro.add_argument("--mail-log", default=None, help="Optional mail/event log path for duplicate tally.")
    p_retro.add_argument("--skip-lessonscan", action="store_true", help="Skip read-only lessonscan.py summary.")
    p_retro.add_argument("--json", action="store_true", help="Emit JSON output.")

    p_prio = sub.add_parser(
        "prioritise",
        aliases=["next"],
        help="Deterministically parse, classify, and rank open action items.",
    )
    p_prio.add_argument("--root", default=".", help="Repository root (default: .).")
    p_prio.add_argument(
        "--adr",
        action="append",
        default=[],
        help="ADR file(s) to parse (defaults to ADR-0030 when omitted).",
    )
    p_prio.add_argument(
        "--todo",
        action="append",
        default=[],
        help="Extra TODO/checklist Markdown file(s) to parse.",
    )
    p_prio.add_argument("--exclude-owner", action="store_true", help="Exclude owner-only items.")
    p_prio.add_argument("--json", action="store_true", help="Emit JSON output.")
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.command == "retro":
        result = run_retro(args)
        if args.json:
            print(json.dumps(result, indent=2, sort_keys=False))
        else:
            print(format_retro_markdown(result), end="")
        return 0
    if args.command in ("prioritise", "next"):
        result = run_prioritise(args)
        if args.json:
            print(json.dumps(result, indent=2, sort_keys=False))
        else:
            print(format_prioritise_markdown(result), end="")
        return 0
    parser.error(f"unknown command: {args.command}")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
