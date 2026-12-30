#!/usr/bin/env python3
"""Unit tests for doc-budget.py WORKLOG_REPO / WORKLOG_DIR resolution."""

import contextlib
import importlib.util
import io
import os
import pathlib
import tempfile
import unittest
from unittest import mock

SCRIPT_PATH = pathlib.Path(__file__).resolve().parent / "doc-budget.py"


def load_doc_budget():
    spec = importlib.util.spec_from_file_location("doc_budget", SCRIPT_PATH)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class TestDocBudgetWorklogEnv(unittest.TestCase):
    def setUp(self):
        self.mod = load_doc_budget()

    def _run_trim(self, env_updates):
        env = dict(os.environ)
        for k in ("WORKLOG_REPO", "WORKLOG_DIR"):
            env.pop(k, None)
        env.update(env_updates)
        buf = io.StringIO()
        with mock.patch.dict(os.environ, env, clear=True):
            with contextlib.redirect_stdout(buf):
                rc = self.mod.trim()
        self.assertEqual(rc, 0)
        return buf.getvalue()

    def _worklog_line(self, output):
        for line in output.splitlines():
            if "Oversized worklog markdown" in line:
                return line
        self.fail(f"no worklog line in output:\n{output}")

    def test_prefers_worklog_repo_over_worklog_dir(self):
        with tempfile.TemporaryDirectory() as repo_dir, tempfile.TemporaryDirectory() as alt_dir:
            repo_big = pathlib.Path(repo_dir) / "repo-big.md"
            repo_big.write_text("x" * (self.mod.WORKLOG_MAX_BYTES + 100), encoding="utf-8")
            alt_big = pathlib.Path(alt_dir) / "alt-big.md"
            alt_big.write_text("y" * (self.mod.WORKLOG_MAX_BYTES + 100), encoding="utf-8")

            out = self._run_trim({"WORKLOG_REPO": repo_dir, "WORKLOG_DIR": alt_dir})
            line = self._worklog_line(out)
            self.assertIn(repo_dir, line)
            self.assertIn("repo-big.md", line)
            self.assertNotIn("alt-big.md", line)

    def test_falls_back_to_worklog_dir_when_repo_unset_or_empty(self):
        with tempfile.TemporaryDirectory() as alt_dir:
            alt_big = pathlib.Path(alt_dir) / "alt-big.md"
            alt_big.write_text("y" * (self.mod.WORKLOG_MAX_BYTES + 100), encoding="utf-8")

            for repo_val in (None, "", "   "):
                env = {"WORKLOG_DIR": alt_dir}
                if repo_val is not None:
                    env["WORKLOG_REPO"] = repo_val
                out = self._run_trim(env)
                line = self._worklog_line(out)
                self.assertIn(alt_dir, line)
                self.assertIn("alt-big.md", line)

    def test_reports_skipped_when_unset_or_missing(self):
        out = self._run_trim({})
        line = self._worklog_line(out)
        self.assertIn("skipped", line.lower())

        with tempfile.TemporaryDirectory() as tmp:
            missing = str(pathlib.Path(tmp) / "does-not-exist")
            out_missing = self._run_trim({"WORKLOG_REPO": missing})
            line_missing = self._worklog_line(out_missing)
            self.assertIn("skipped", line_missing.lower())


if __name__ == "__main__":
    unittest.main()
