"""Fast checks built from real CI runs (2026-12-13).

Run: python3 -I skills/pr-digest/tests/test_prdigest.py   (under 1 s, no network)
"""
from __future__ import annotations

import importlib.machinery
import importlib.util
import unittest
from pathlib import Path

BIN = Path(__file__).resolve().parent.parent / "bin"


def load(name: str):
  loader = importlib.machinery.SourceFileLoader(name.replace("-", "_"), str(BIN / name))
  spec = importlib.util.spec_from_loader(loader.name, loader)
  module = importlib.util.module_from_spec(spec)
  loader.exec_module(module)
  return module


CI_LOG = ("Tests (group 2/4)\tUNKNOWN STEP\t2026-12-13T06:03:13.1025861Z #3 ERROR: "
          "registry.example/ci-project/ci-images/opencv-wheels:f0b1a8700ca0: not found")


class PrDigestTest(unittest.TestCase):
  @classmethod
  def setUpClass(cls):
    cls.digest = load("pr-digest")
    cls.rules = cls.digest.load_signatures()

  def test_known_ci_signature_is_labelled(self):
    label = self.digest.classify("Tests (group 2/4)", CI_LOG, self.rules)
    self.assertEqual(label, "missing-image-tag opencv-wheels:f0b1a8700ca0")

  def test_real_test_failure_is_not_labelled(self):
    self.assertIsNone(self.digest.classify("Tests (group 2/4)", "AssertionError: 1 != 2", self.rules))

  def test_superseded_run_is_dropped(self):
    stale = [{"workflowName": "Run Tests", "name": "Unit", "conclusion": "CANCELLED", "startedAt": "2026-12-13T05:56:55Z"},
             {"workflowName": "Run Tests", "name": "Unit", "conclusion": "SUCCESS", "startedAt": "2026-12-13T05:57:42Z"}]
    self.assertEqual([c["conclusion"] for c in self.digest.latest_checks(stale)], ["SUCCESS"])


if __name__ == "__main__":
  unittest.main()
