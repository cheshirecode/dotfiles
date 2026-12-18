"""Exercise context boundaries through the actual stateless CLI."""

import json
from pathlib import Path
import subprocess
import sys
import unittest

GUARD = Path(__file__).resolve().parents[1] / "scripts/context_guard.py"


class ContextGuardTest(unittest.TestCase):
    def run_guard(self, units, since, *extra):
        return subprocess.run(
            [sys.executable, str(GUARD), "--session-units", str(units),
             "--since-checkpoint", str(since), *extra],
            capture_output=True, text=True,
        )

    def test_normal_work_with_unknown_meter(self):
        result = self.run_guard(2, 2)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), {
            "action": "continue", "reasons": [],
            "context_pct": None, "context_source": "unknown",
        })

    def test_checkpoint_due_at_three_units(self):
        result = self.run_guard(3, 3)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(json.loads(result.stdout)["action"], "checkpoint")

    def test_checkpoint_does_not_reset_session_limit(self):
        result = self.run_guard(8, 0)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(json.loads(result.stdout)["action"], "handoff")
        self.assertIn("session-unit-limit", json.loads(result.stdout)["reasons"])

    def test_measured_context_boundary(self):
        for percent, action, code in [(49, "continue", 0), (50, "handoff", 1)]:
            with self.subTest(percent=percent):
                result = self.run_guard(1, 1, "--context-pct", str(percent))
                self.assertEqual(result.returncode, code)
                self.assertEqual(json.loads(result.stdout)["action"], action)

    def test_role_change_requires_checkpoint(self):
        result = self.run_guard(1, 0, "--role-switch")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(json.loads(result.stdout)["action"], "checkpoint")

    def test_truncated_read_requires_checkpoint_not_handoff(self):
        result = self.run_guard(1, 0, "--read-truncated")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(json.loads(result.stdout), {
            "action": "checkpoint", "reasons": ["truncated-read"],
            "context_pct": None, "context_source": "unknown",
        })

    def test_truncated_read_with_measured_pressure_hands_off(self):
        result = self.run_guard(1, 0, "--read-truncated", "--context-pct", "50")
        self.assertEqual(json.loads(result.stdout)["action"], "handoff")

    def test_measured_context_replaces_unit_limit(self):
        result = self.run_guard(8, 0, "--context-pct", "20")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(json.loads(result.stdout)["action"], "continue")

    def test_repeated_handoffs_without_progress_stop(self):
        for count, action in [(1, "handoff"), (2, "stop")]:
            with self.subTest(count=count):
                result = self.run_guard(8, 0, "--handoffs-without-progress",
                                        str(count))
                self.assertEqual(result.returncode, 1)
                payload = json.loads(result.stdout)
                self.assertEqual(payload["action"], action)
                self.assertEqual("no-progress-handoffs" in payload["reasons"],
                                 action == "stop")

    def test_handoff_counter_alone_does_not_stop_work(self):
        result = self.run_guard(1, 1, "--handoffs-without-progress", "5")
        self.assertEqual(result.returncode, 0)
        self.assertEqual(json.loads(result.stdout)["action"], "continue")

    def test_unknown_existing_history_requires_handoff(self):
        result = self.run_guard(0, 0, "--history-unknown")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(json.loads(result.stdout)["action"], "handoff")
        self.assertIn("unknown-history", json.loads(result.stdout)["reasons"])

    def test_invalid_observations_emit_no_decision(self):
        for units, since, extra in [(-1, 0, []), (1, 2, []),
                                    (1, 0, ["--context-pct", "101"]),
                                    (1, 0, ["--context-pct", "unknown"]),
                                    (1, 0, ["--handoffs-without-progress", "-1"])]:
            with self.subTest(units=units, since=since, extra=extra):
                result = self.run_guard(units, since, *extra)
                self.assertEqual(result.returncode, 2)
                self.assertEqual(result.stdout, "")


if __name__ == "__main__":
    unittest.main()
