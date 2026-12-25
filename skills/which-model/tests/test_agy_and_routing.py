#!/usr/bin/env python3
"""Tests for Antigravity (agy) Gemini lineup and fast zero-LLM --route mode."""

from __future__ import annotations

import http.server
import importlib.machinery
import importlib.util
import json
import os
import pathlib
import subprocess
import tempfile
import threading
import time
import unittest
from unittest import mock

SCRIPT = pathlib.Path(__file__).resolve().parent.parent / "bin" / "model-catalog"
REQUIRED_ROUTE_KEYS = {
    "harness",
    "model",
    "lane",
    "task_class",
    "scorer",
    "confidence",
    "reason",
}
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


class _MockJevHandler(http.server.BaseHTTPRequestHandler):
    response_code = 200
    response_body = b"{}"
    delay_seconds = 0.0
    last_request_body: bytes | None = None
    request_count = 0

    def do_POST(self) -> None:  # noqa: N802
        type(self).request_count += 1
        length = int(self.headers.get("Content-Length", "0"))
        type(self).last_request_body = self.rfile.read(length) if length else b""
        if self.delay_seconds:
            time.sleep(self.delay_seconds)
        try:
            self.send_response(self.response_code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(self.response_body)))
            self.end_headers()
            self.wfile.write(self.response_body)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def log_message(self, _format: str, *_args: object) -> None:
        return


def _start_mock_server(
    *,
    code: int = 200,
    body: bytes = b"{}",
    delay: float = 0.0,
) -> tuple[http.server.ThreadingHTTPServer, str]:
    handler_cls = type(
        "ConfiguredMockJevHandler",
        (_MockJevHandler,),
        {
            "response_code": code,
            "response_body": body,
            "delay_seconds": delay,
            "last_request_body": None,
            "request_count": 0,
        },
    )
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler_cls)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    host, port = server.server_address
    return server, f"http://{host}:{port}/classify"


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


class RulesRoutingTest(unittest.TestCase):
    def test_rules_classifies_all_task_classes(self) -> None:
        cases = [
            ("grep and inventory all usages of foo", "mechanical_search"),
            ("run a parallel council voter ballot", "cheap_parallel_voter"),
            ("fix a bug and add a unit test in cli.py", "routine_coding"),
            ("multi-file refactor to extract module and split package", "large_refactor"),
            ("long-context audit review of the entire repo transcript", "long_context_review"),
            ("inspect the screenshot visual layout and figma mockup", "visual_design"),
            ("check aria screen reader focus order for accessibility", "a11y_review"),
            ("orchestrate multi-agent wave pipeline for fleet", "orchestration"),
            ("write an architecture design doc ADR and roadmap", "planning"),
            ("final synthesis conflict resolution and verdict", "final_synthesis"),
        ]
        for task, expected_class in cases:
            with self.subTest(expected=expected_class):
                result = mc.route_task(task, "agy", scorer="rules")
                self.assertTrue(REQUIRED_ROUTE_KEYS.issubset(result.keys()))
                self.assertEqual(result["harness"], "agy")
                self.assertEqual(result["task_class"], expected_class)
                self.assertEqual(result["lane"], expected_class)
                self.assertEqual(result["scorer"], "rules")
                self.assertFalse(result["fallback"])
                self.assertEqual(result["subscription_bias"], "gemini-pro")
                self.assertIn(result["subagent_alias"], {"flash_lite", "flash", "pro"})
                self.assertGreater(result["confidence"], 0.35)
                self.assertTrue(result["model"])

    def test_explicit_lane_override_wins(self) -> None:
        result = mc.route_task("simple typo fix", "agy", lane="planning", scorer="rules")
        self.assertEqual(result["task_class"], "planning")
        self.assertEqual(result["lane"], "planning")
        self.assertEqual(result["model"], "Gemini Neon (High)")
        self.assertIn("override", result["reason"])

    def test_unmatched_task_defaults_to_routine_coding(self) -> None:
        result = mc.route_task("do the thing please", "agy", scorer="rules")
        self.assertEqual(result["task_class"], "routine_coding")
        self.assertLessEqual(result["confidence"], 0.4)

    def test_harness_specific_models_for_claude_and_codex(self) -> None:
        claude_res = mc.route_task("grep files for pattern", "claude", scorer="rules")
        self.assertEqual(claude_res["model"], "claude-haiku-5-5")
        self.assertEqual(claude_res["subagent_alias"], "haiku")
        codex_res = mc.route_task("write an architecture ADR", "codex", scorer="rules")
        self.assertEqual(codex_res["model"], "gpt-6.3-astra")

    def test_cli_route_requires_task(self) -> None:
        proc = subprocess.run(
            [str(SCRIPT), "--env", "agy", "--route"],
            capture_output=True,
            text=True,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn("--task", proc.stderr)

    def test_cli_route_rejects_unknown_lane(self) -> None:
        proc = subprocess.run(
            [str(SCRIPT), "--env", "agy", "--route", "--task", "fix a bug", "--lane", "bogus_lane"],
            capture_output=True,
            text=True,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn("unknown lane", proc.stderr.lower())

    def test_typography_does_not_trigger_typo_modifier(self) -> None:
        base_typo = mc.route_task("typography", "agy", scorer="rules")
        grep_only = mc.route_task("grep", "agy", scorer="rules")
        mixed_typo = mc.route_task("typography grep", "agy", scorer="rules")
        fix_typo = mc.route_task("fix a typo", "agy", scorer="rules")
        typo_only = mc.route_task("typo", "agy", scorer="rules")
        # 'typography' alone should only match visual_design (no +0.4 boost to routine/mechanical)
        self.assertEqual(base_typo["task_class"], "visual_design")
        # 'typographical' matches no ROUTE_RULES keyword; with the substring bug it gets +0.4
        # and reports "matched rules keywords for routine_coding: " with confidence > 0.4.
        typographical = mc.route_task("typographical", "agy", scorer="rules")
        self.assertEqual(typographical["task_class"], "routine_coding")
        self.assertLessEqual(typographical["confidence"], 0.4)
        self.assertIn("defaulted to routine_coding", typographical["reason"])
        # 'fix a typo' and 'typo' still trigger both the keyword and the +0.4 modifier.
        self.assertEqual(fix_typo["task_class"], "routine_coding")
        self.assertGreater(fix_typo["confidence"], 0.8)
        self.assertIn("typo", fix_typo["reason"])
        self.assertAlmostEqual(typo_only["confidence"], 0.72, places=2)
        # Adding 'typography' to 'grep' must not give mechanical_search an extra +0.4 boost.
        self.assertEqual(mixed_typo["confidence"], grep_only["confidence"])


class JevRoutingTest(unittest.TestCase):
    def test_jev_honors_explicit_lane_without_http_call(self) -> None:
        body = json.dumps({"task_class": "mechanical_search", "confidence": 0.9}).encode("utf-8")
        server, url = _start_mock_server(code=200, body=body)
        try:
            result = mc.route_task(
                "do something",
                "agy",
                lane="planning",
                scorer="jev",
                jev_url=url,
            )
            count = server.RequestHandlerClass.request_count
        finally:
            server.shutdown()
            server.server_close()

        self.assertEqual(count, 0)
        self.assertEqual(result["task_class"], "planning")
        self.assertEqual(result["lane"], "planning")
        self.assertEqual(result["model"], "Gemini Neon (High)")
        self.assertEqual(result["requested_scorer"], "jev")
        self.assertFalse(result["fallback"])
        self.assertIn("override", result["reason"])

    def test_jev_mock_http_success(self) -> None:
        body = json.dumps({
            "task_class": "orchestration",
            "confidence": 0.91,
            "reason": "system-one matched multi-agent orchestration",
        }).encode("utf-8")
        server, url = _start_mock_server(code=200, body=body)
        try:
            proc = subprocess.run(
                [
                    str(SCRIPT),
                    "--env", "agy",
                    "--route",
                    "--task", "ambiguous coordination prompt",
                    "--scorer", "jev",
                    "--jev-url", url,
                ],
                capture_output=True,
                text=True,
                timeout=5,
            )
        finally:
            server.shutdown()
            server.server_close()

        self.assertEqual(proc.returncode, 0, proc.stderr)
        result = json.loads(proc.stdout)
        self.assertTrue(REQUIRED_ROUTE_KEYS.issubset(result.keys()))
        self.assertEqual(result["scorer"], "jev")
        self.assertEqual(result["requested_scorer"], "jev")
        self.assertFalse(result["fallback"])
        self.assertEqual(result["task_class"], "orchestration")
        self.assertEqual(result["model"], "Orchestrator (Neon)")
        self.assertAlmostEqual(result["confidence"], 0.91, places=3)

    def test_jev_timeout_falls_back_to_rules(self) -> None:
        body = json.dumps({"task_class": "planning", "confidence": 0.88}).encode("utf-8")
        server, url = _start_mock_server(code=200, body=body, delay=0.4)
        try:
            start = time.monotonic()
            result = mc.route_task(
                "grep all references to foo",
                "agy",
                scorer="jev",
                jev_url=url,
            )
            elapsed = time.monotonic() - start
        finally:
            server.shutdown()
            server.server_close()

        self.assertLess(elapsed, 0.38)
        self.assertEqual(result["scorer"], "rules")
        self.assertEqual(result["requested_scorer"], "jev")
        self.assertTrue(result["fallback"])
        self.assertIn("timeout", result["fallback_reason"].lower())
        self.assertEqual(result["task_class"], "mechanical_search")

    def test_jev_http_error_and_invalid_json_fall_back_to_rules(self) -> None:
        cases = [
            (503, b'{"error": "unavailable"}', "HTTP 503"),
            (200, b"not-json", "invalid JSON"),
            (200, json.dumps({"task_class": "nonexistent_lane"}).encode("utf-8"), "unrecognized"),
        ]
        for code, body, expected_fragment in cases:
            with self.subTest(expected=expected_fragment):
                server, url = _start_mock_server(code=code, body=body)
                try:
                    result = mc.route_task(
                        "fix a unit test bug",
                        "agy",
                        scorer="jev",
                        jev_url=url,
                    )
                finally:
                    server.shutdown()
                    server.server_close()
                self.assertEqual(result["scorer"], "rules")
                self.assertEqual(result["requested_scorer"], "jev")
                self.assertTrue(result["fallback"])
                self.assertIn(expected_fragment.lower(), result["fallback_reason"].lower())
                self.assertEqual(result["task_class"], "routine_coding")


if __name__ == "__main__":
    unittest.main()
