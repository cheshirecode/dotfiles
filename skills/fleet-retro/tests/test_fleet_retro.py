#!/usr/bin/env python3
"""Unit tests for skills/fleet-retro/scripts/fleet_retro.py."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "fleet_retro.py"
sys.path.insert(0, str(SCRIPT.parent))

import fleet_retro  # noqa: E402


def _git(cwd: Path, *args: str) -> str:
    res = subprocess.run(
        ["git", *args],
        cwd=str(cwd),
        check=True,
        capture_output=True,
        text=True,
    )
    return res.stdout.strip()


def _init_fixture_repo(tmp: Path) -> tuple[str, str]:
    """Create a disposable git repo with a base commit and a newer packages/fleet commit."""
    _git(tmp, "init", "-b", "main")
    _git(tmp, "config", "user.name", "Test User")
    _git(tmp, "config", "user.email", "test@example.invalid")

    fleet_file = tmp / "packages" / "fleet" / "a.txt"
    fleet_file.parent.mkdir(parents=True, exist_ok=True)
    fleet_file.write_text("v1\n", encoding="utf-8")
    _git(tmp, "add", ".")
    _git(tmp, "commit", "-m", "chore: initial commit")
    base_sha = _git(tmp, "rev-parse", "--short", "HEAD")

    fleet_file.write_text("v2\n", encoding="utf-8")
    _git(tmp, "add", ".")
    _git(tmp, "commit", "-m", "fix(fleet): update a")
    head_sha = _git(tmp, "rev-parse", "--short", "HEAD")
    return base_sha, head_sha


class TestRetroMode(unittest.TestCase):
    def test_build_id_stale_and_ok_and_absent_and_unknown(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            base_sha, head_sha = _init_fixture_repo(repo)

            # Stale: doctor reports base_sha while HEAD has newer packages/fleet commit.
            stale = fleet_retro.check_build_id_skew(
                repo,
                rev_to="HEAD",
                doctor_output=f"fleet: ok (core 0.1; build_id: {base_sha}; station: ok (build_id {base_sha}))",
            )
            self.assertEqual(stale["state"], "stale")
            self.assertEqual(stale["fleet_commits_ahead"], 1)

            # Ok: doctor reports head_sha.
            ok = fleet_retro.check_build_id_skew(
                repo,
                rev_to="HEAD",
                doctor_output=f"fleet: ok (core 0.1; build_id: {head_sha}; station: ok (build_id {head_sha}))",
            )
            self.assertEqual(ok["state"], "ok")
            self.assertEqual(ok["fleet_commits_ahead"], 0)

            # Absent: station absent.
            absent = fleet_retro.check_build_id_skew(
                repo,
                rev_to="HEAD",
                doctor_output="fleet: ok (core 0.1; station: absent)",
            )
            self.assertEqual(absent["state"], "absent")

            # Unknown: unparseable output.
            unknown = fleet_retro.check_build_id_skew(
                repo,
                rev_to="HEAD",
                doctor_output="no build info here",
            )
            self.assertEqual(unknown["state"], "unknown")

    def test_branch_collision_detected_and_clean(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            _init_fixture_repo(repo)
            _git(repo, "branch", "fleet/fl2-coder-1")
            _git(repo, "branch", "fleet/fl2-live-1")

            # fl2-coder-1 is NOT live -> collision.
            coll = fleet_retro.scan_branch_collisions(repo, live_names_arg="fl2-live-1")
            self.assertEqual(coll["state"], "collision")
            self.assertEqual(len(coll["collisions"]), 1)
            self.assertEqual(coll["collisions"][0]["branch"], "fleet/fl2-coder-1")

            # Both live -> ok.
            clean = fleet_retro.scan_branch_collisions(repo, live_names_arg="fl2-coder-1,fl2-live-1")
            self.assertEqual(clean["state"], "ok")
            self.assertEqual(clean["collisions"], [])

    def test_duplicate_report_tally(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            log = Path(td) / "events.log"
            log.write_text(
                "\n".join([
                    '<hc from="fl2-mechanic-1">done fix foo</hc>',
                    "[mail from fl2-mechanic-1] done fix foo",
                    '<hc from="fl2-coder-1">only inline</hc>',
                ]),
                encoding="utf-8",
            )
            res = fleet_retro.tally_duplicate_reports(log)
            self.assertEqual(res["state"], "duplicates")
            self.assertEqual(res["duplicates"], 1)
            self.assertEqual(res["pairs"][0]["from"], "fl2-mechanic-1")


class TestPrioritiseMode(unittest.TestCase):
    def test_ranks_deterministically_and_separates_categories(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            doc = root / "sample.md"
            doc.write_text(
                "\n".join([
                    "# Sample ADR",
                    "",
                    "### Prioritized Action Items",
                    "",
                    "1. **[owner] Approve production rollout** — owner-only decision.",
                    "2. **[doc] Document CLI usage** — clarify usage text.",
                    "3. **[guard] Warn on build_id drift** — extend doctor check.",
                    "4. **[feat] Implement fleet-retro skill** under skills/fleet-retro/.",
                    "5. **[fix + guard] Skip occupied fleet/* branches in nextName** — avoids collision.",
                    "",
                    "- [x] Already finished item should be ignored",
                    "- [ ] **[bug] Fix duplicate mail delivery** — live bug",
                ]),
                encoding="utf-8",
            )

            items = fleet_retro.prioritise_items(root, [doc])
            # Checked item excluded -> 6 items.
            self.assertEqual(len(items), 6)

            # Tier order: blocker/bug > feedback/skill > guard/drift > doc > owner.
            self.assertEqual([it.tier for it in items], [
                "blocker/bug",
                "blocker/bug",
                "feedback/skill",
                "guard/drift",
                "doc",
                "owner",
            ])
            self.assertEqual([it.category for it in items], [
                "mechanical",
                "mechanical",
                "skill",
                "mechanical",
                "doc",
                "owner",
            ])
            # Citations include exact file:line.
            self.assertTrue(all(it.citation.startswith("sample.md:") for it in items))

            # Repeat call yields identical order.
            items2 = fleet_retro.prioritise_items(root, [doc])
            self.assertEqual(items, items2)

            # exclude_owner drops only the owner item.
            no_owner = fleet_retro.prioritise_items(root, [doc], exclude_owner=True)
            self.assertEqual(len(no_owner), 5)
            self.assertTrue(all(it.category != "owner" for it in no_owner))

    def test_cli_next_alias_json(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            todo = root / "TODO.md"
            todo.write_text("- [ ] **[doc] Update guide**\n- [ ] **[fix] Patch crash**\n", encoding="utf-8")
            res = subprocess.run(
                [sys.executable, str(SCRIPT), "next", "--root", str(root), "--todo", "TODO.md", "--json"],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 0, msg=res.stderr)
            payload = json.loads(res.stdout)
            self.assertEqual(payload["count"], 2)
            self.assertEqual(payload["items"][0]["tier"], "blocker/bug")
            self.assertEqual(payload["items"][1]["tier"], "doc")
            for item in payload["items"]:
                self.assertIn("owner_only", item)
                self.assertIn("target_paths", item)
                self.assertIn("auto_eligible", item)

    def test_auto_dispatch_schema_owner_and_paths_and_fail_closed(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            todo = root / "TODO.md"
            todo.write_text(
                "\n".join([
                    "- [ ] **[owner] Approve rollout** — touches `packages/fleet/internal/cli/cli.go:42` (owner-only decision).",
                    "- [ ] **[fix] Patch nextName** in `packages/fleet/internal/cli/cli.go:4503` and `./skills/fleet-retro/`.",
                    "- [ ] **[guard] Check hygiene** — run `lessonscan.py` and avoid `fleet/<name>` collisions.",
                    "- [ ] **[doc] Clarify `usageGet`** in packages/fleet/internal/cli/cli.go:2246-2260.",
                ]),
                encoding="utf-8",
            )
            res = subprocess.run(
                [sys.executable, str(SCRIPT), "prioritise", "--root", str(root), "--todo", "TODO.md", "--json"],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 0, msg=res.stderr)
            payload = json.loads(res.stdout)
            self.assertEqual(payload["count"], 4)

            required_keys = {"owner_only", "target_paths", "auto_eligible"}
            for item in payload["items"]:
                self.assertTrue(required_keys.issubset(item.keys()), msg=f"missing keys in {item}")

            by_tag = {item["tag"]: item for item in payload["items"]}

            # Owner-only item: owner_only=True, auto_eligible=False even with an explicit path.
            owner = by_tag["owner"]
            self.assertIs(owner["owner_only"], True)
            self.assertEqual(owner["target_paths"], ["packages/fleet/internal/cli/cli.go"])
            self.assertIs(owner["auto_eligible"], False)

            # Mechanical item with explicit backticked paths (line suffix and ./ + trailing / normalized).
            fix = by_tag["fix"]
            self.assertIs(fix["owner_only"], False)
            self.assertEqual(fix["target_paths"], ["packages/fleet/internal/cli/cli.go", "skills/fleet-retro"])
            self.assertIs(fix["auto_eligible"], True)

            # Item with no explicit repo-relative path (bare filename and branch glob ignored): fail-closed.
            guard = by_tag["guard"]
            self.assertIs(guard["owner_only"], False)
            self.assertEqual(guard["target_paths"], [])
            self.assertIs(guard["auto_eligible"], False)

            # Doc item with unbackticked explicit repo path and line range.
            doc = by_tag["doc"]
            self.assertIs(doc["owner_only"], False)
            self.assertEqual(doc["target_paths"], ["packages/fleet/internal/cli/cli.go"])
            self.assertIs(doc["auto_eligible"], True)

            # Unknown category fails closed for both owner_only and auto_eligible.
            self.assertIs(fleet_retro.is_owner_only("unknown", "", "plain text"), True)
            self.assertIs(
                fleet_retro.compute_auto_eligible("unknown", False, ["packages/fleet/internal/cli/cli.go"]),
                False,
            )

            # Markdown output surfaces owner_only, auto_eligible, and target_paths.
            md = fleet_retro.format_prioritise_markdown(payload)
            self.assertIn("| Owner | Auto | Target Paths |", md)
            self.assertIn("`packages/fleet/internal/cli/cli.go`", md)


if __name__ == "__main__":
    unittest.main()
