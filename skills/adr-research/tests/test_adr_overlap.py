#!/usr/bin/env python3
"""Unit tests for skills/adr-research/bin/adr-overlap."""

from __future__ import annotations

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

TOOL_PATH = Path(__file__).resolve().parents[1] / "bin" / "adr-overlap"


def _write(path: Path, text: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")
    return path


class AdrOverlapTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmpdir = tempfile.TemporaryDirectory()
        self.root = Path(self.tmpdir.name)

        _write(
            self.root / "packages/fleet/docs/adr/README.md",
            "# ADR Index\n\nStatus: Accepted.\n\nHARNESS_ORDER fleet route\n",
        )
        _write(
            self.root
            / "packages/fleet/docs/adr/0002-model-and-harness-agnostic-launcher.md",
            "\n".join(
                [
                    "# 0002: Model- and harness-agnostic launcher",
                    "",
                    "Status: Accepted.",
                    "",
                    "## Decision",
                    "",
                    "Resolve harness and model for `fleet agent-exec` using `HARNESS_ORDER`",
                    "and `DEFAULT_HARNESS` inside `packages/fleet/internal/launcher`.",
                ]
            )
            + "\n",
        )
        _write(
            self.root / "packages/fleet/docs/adr/0018-governor-scopes.md",
            "\n".join(
                [
                    "# 0018: Governor scopes and start queue",
                    "",
                    "Status: Proposed.",
                    "",
                    "## Decision",
                    "",
                    "Queue launches via `fleet supervise` with `FLEET_MAX_CHILDREN`",
                    "and `FLEET_START_QUEUE` in `packages/fleet/internal/governor`.",
                ]
            )
            + "\n",
        )
        _write(
            self.root / "docs/decisions/two-upstreams-boundary.md",
            "\n".join(
                [
                    "# Two upstreams: boundary and publish flow",
                    "",
                    "Status: accepted.",
                    "",
                    "## Context",
                    "",
                    "Public pushes run through `bin/publish-public.sh`.",
                ]
            )
            + "\n",
        )

    def tearDown(self) -> None:
        self.tmpdir.cleanup()

    def _run(self, *args: str) -> subprocess.CompletedProcess[str]:
        tool = Path(os.environ.get("ADR_OVERLAP_BIN", str(TOOL_PATH)))
        return subprocess.run(
            [str(tool), "--root", str(self.root), *args],
            capture_output=True,
            text=True,
            check=False,
        )

    def test_reports_accepted_and_proposed_and_skips_readme(self) -> None:
        proc = self._run(
            "--query",
            "fleet agent-exec HARNESS_ORDER fleet supervise FLEET_MAX_CHILDREN",
            "--json",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        data = json.loads(proc.stdout)

        ids = {m["id"]: m for m in data["matches"]}
        self.assertNotIn("README", ids)
        self.assertIn("ADR-0002", ids)
        self.assertIn("ADR-0018", ids)
        self.assertIn("two-upstreams-boundary", ids)

        self.assertEqual(ids["ADR-0002"]["status"], "Accepted")
        self.assertEqual(ids["ADR-0018"]["status"], "Proposed")
        self.assertEqual(ids["two-upstreams-boundary"]["status"], "Accepted")

    def test_detects_shared_config_keys_commands_and_paths(self) -> None:
        proc = self._run(
            "--query",
            "Update `fleet agent-exec` with `HARNESS_ORDER` and `DEFAULT_HARNESS` "
            "in `packages/fleet/internal/launcher`.",
            "--json",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        data = json.loads(proc.stdout)

        top = data["matches"][0]
        self.assertEqual(top["id"], "ADR-0002")
        self.assertIn("HARNESS_ORDER", top["shared"]["config_keys"])
        self.assertIn("DEFAULT_HARNESS", top["shared"]["config_keys"])
        self.assertIn("fleet agent-exec", top["shared"]["commands"])
        self.assertIn("packages/fleet/internal/launcher", top["shared"]["paths"])
        self.assertGreater(top["score"], 0)

    def test_disposition_amend_for_heavy_contract_overlap(self) -> None:
        draft = _write(
            self.root / "draft-amend.md",
            "\n".join(
                [
                    "# 0099: Replace launcher resolver",
                    "",
                    "Status: Proposed.",
                    "",
                    "Change `fleet agent-exec` resolution for `HARNESS_ORDER` and",
                    "`DEFAULT_HARNESS` in `packages/fleet/internal/launcher`.",
                ]
            )
            + "\n",
        )
        proc = self._run("--draft", str(draft), "--json")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        data = json.loads(proc.stdout)

        self.assertEqual(data["disposition"], "AMEND")
        self.assertTrue(
            any("ADR-0002" in ref for ref in data["cross_references"]),
            f"expected ADR-0002 in cross_references: {data['cross_references']}",
        )

    def test_disposition_extend_for_moderate_overlap(self) -> None:
        proc = self._run(
            "--query",
            "Add diagnostics summarizing HARNESS_ORDER choices for operators "
            "with custom fallback profiles and environment probes.",
            "--json",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        data = json.loads(proc.stdout)

        self.assertEqual(data["disposition"], "EXTEND")
        self.assertEqual(data["matches"][0]["id"], "ADR-0002")

    def test_disposition_new_for_unrelated_topic(self) -> None:
        proc = self._run(
            "--query",
            "Introduce calendar synchronization daemon using CalDAV polling "
            "and encrypted SQLite cache for appointments.",
            "--json",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        data = json.loads(proc.stdout)

        self.assertEqual(data["disposition"], "NEW")

    def test_self_exclusion_when_draft_matches_repo_adr(self) -> None:
        draft = self.root / "packages/fleet/docs/adr/0018-governor-scopes.md"
        proc = self._run("--draft", str(draft), "--json")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        data = json.loads(proc.stdout)

        ids = [m["id"] for m in data["matches"]]
        self.assertNotIn("ADR-0018", ids)
        self.assertEqual(
            Path(data["excluded_draft"]).resolve(),
            draft.resolve(),
        )

    def test_text_output_includes_disposition_and_status(self) -> None:
        proc = self._run(
            "--query",
            "fleet supervise FLEET_MAX_CHILDREN queue",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("Disposition:", proc.stdout)
        self.assertIn("ADR-0018", proc.stdout)
        self.assertIn("Proposed", proc.stdout)


if __name__ == "__main__":
    unittest.main()
