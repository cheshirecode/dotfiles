#!/usr/bin/env python3
"""Tests for Antigravity (agy) Gemini lineup catalog support and no-routing guard."""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

SCRIPT = pathlib.Path(__file__).resolve().parent.parent / "bin" / "model-catalog"
EXPECTED_AGY_DISPLAY_NAMES = {
    "Gemini Neon (Low)",
    "Gemini Neon (Medium)",
    "Gemini Neon (High)",
    "Gemini Neon (XHigh)",
    "Gemini Carbon (Low)",
    "Gemini Carbon (Medium)",
    "Gemini Carbon (High)",
    "Gemini Helium (Low)",
    "Gemini Helium (Medium)",
    "Gemini Helium (High)",
    "Gemini Helium (XHigh)",
    "Gemini Hydrogen (Low)",
    "Gemini Hydrogen (Medium)",
    "Gemini Hydrogen (High)",
    "Gemini Hydrogen (XHigh)",
    "Orchestrator (Neon)",
    "Orchestrator (Carbon)",
}


def load():
    loader = importlib.machinery.SourceFileLoader("model_catalog_agy_test", str(SCRIPT))
    spec = importlib.util.spec_from_loader("model_catalog_agy_test", loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


mc = load()


class AgyCatalogTest(unittest.TestCase):
    def test_agy_is_first_class_env_and_provider(self) -> None:
        self.assertIn("agy", mc.ENVS)
        self.assertIn("agy", mc.PROVIDERS)

    def test_agy_snapshot_contains_full_gemini_lineup(self) -> None:
        with mock.patch.dict(os.environ, {"WHICH_MODEL_OFFLINE": "1"}, clear=True):
            catalog = mc.build_catalog("agy", "agy")
            cross = mc.build_catalog("claude", "agy")
        names = {m["display_name"] for m in catalog["models"]}
        self.assertEqual(names, EXPECTED_AGY_DISPLAY_NAMES)
        for model in catalog["models"]:
            with self.subTest(model=model["display_name"]):
                self.assertEqual(model["provider"], "google")
                self.assertEqual(model["availability"], "selectable_here")
                self.assertIsNone(model["input_price_per_mtok"])
                self.assertIsNone(model["output_price_per_mtok"])
                self.assertIsNone(model["context_window"])
                self.assertIsNone(model["max_output"])
        for model in cross["models"]:
            self.assertEqual(model["availability"], "requires_harness_check")

        source = catalog["sources"][0]
        self.assertEqual(source["kind"], "agy-reference-snapshot")
        self.assertEqual(source["subscription_bias"], "gemini-pro")
        self.assertEqual(
            set(source["subagent_aliases"].keys()),
            {"flash_lite", "flash", "pro", "inherit"},
        )

    def test_detect_env_recognizes_agy_session_marker(self) -> None:
        with mock.patch.dict(os.environ, {"AGY_SESSION_ID": "sess-123"}, clear=True):
            self.assertEqual(mc.detect_env(), "agy")

    def test_cli_env_agy_outputs_valid_catalog(self) -> None:
        with tempfile.TemporaryDirectory() as cache:
            proc = subprocess.run(
                [str(SCRIPT), "--env", "agy"],
                env={**os.environ, "WHICH_MODEL_CACHE_HOME": cache, "WHICH_MODEL_OFFLINE": "1"},
                capture_output=True,
                text=True,
                timeout=10,
            )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        payload = json.loads(proc.stdout)
        self.assertEqual(payload["catalog"]["environment"], "agy")
        names = {m["display_name"] for m in payload["catalog"]["models"]}
        self.assertEqual(names, EXPECTED_AGY_DISPLAY_NAMES)

    def test_cli_rejects_route_flag(self) -> None:
        proc = subprocess.run(
            [str(SCRIPT), "--env", "agy", "--route", "--task", "fix a bug"],
            capture_output=True,
            text=True,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn("unrecognized arguments", proc.stderr.lower())
        self.assertIn("--route", proc.stderr)

    def test_agy_dynamic_probe_parses_tab_output_and_active_model(self) -> None:
        cli_output = (
            "Fetching available models...\n"
            "gemini-4-neon-high\tGemini Neon (High)\n"
            "claude-opus-5-5-medium\tClaude Opus 5.5 (Medium)\n"
        )
        cli = subprocess.CompletedProcess([], 0, cli_output, "")
        with tempfile.TemporaryDirectory() as home:
            settings_dir = pathlib.Path(home) / ".gemini" / "antigravity-cli"
            settings_dir.mkdir(parents=True)
            (settings_dir / "settings.json").write_text(
                json.dumps({"model": "Gemini Helium (Medium)"}), encoding="utf-8"
            )
            with mock.patch.dict(os.environ, {"HOME": home}, clear=True), \
                    mock.patch.object(mc.subprocess, "run", return_value=cli):
                catalog = mc.build_catalog("agy", "agy")
        self.assertEqual(catalog["sources"][0]["kind"], "agy-cli")
        self.assertEqual(catalog["sources"][0]["active_model"], "Gemini Helium (Medium)")
        by_id = {m["id"]: m for m in catalog["models"]}
        self.assertEqual(by_id["gemini-4-neon-high"]["provider"], "google")
        self.assertEqual(by_id["gemini-4-neon-high"]["subagent_alias"], "pro")
        self.assertEqual(by_id["claude-opus-5-5-medium"]["provider"], "anthropic")
        self.assertEqual(by_id["gemini-4-neon-high"]["confidence"], "fresh")

    def test_agy_dynamic_probe_falls_back_to_snapshot_on_failure(self) -> None:
        import contextlib
        import io
        stderr = io.StringIO()
        with mock.patch.dict(os.environ, {}, clear=True), \
                mock.patch.object(mc.subprocess, "run", side_effect=FileNotFoundError()), \
                contextlib.redirect_stderr(stderr):
            catalog = mc.build_catalog("agy", "agy")
        self.assertEqual(catalog["sources"][0]["kind"], "agy-cli")
        self.assertIn("not found", catalog["sources"][0]["error"])
        self.assertEqual(catalog["sources"][-1]["kind"], "agy-reference-snapshot")
        self.assertEqual({m["display_name"] for m in catalog["models"]}, EXPECTED_AGY_DISPLAY_NAMES)
        self.assertIn("not found", stderr.getvalue())


if __name__ == "__main__":
    unittest.main()
