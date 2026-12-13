"""Fast checks built from real CI runs (2026-12-13).

Run: python3 -I skills/pr-digest/tests/test_prdigest.py   (under 1 s, no network)
"""
from __future__ import annotations

import importlib.machinery
import importlib.util
import sys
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


def main() -> int:
  failures = []
  digest = load("pr-digest")
  rules = digest.load_signatures()
  label = digest.classify("Tests (group 2/4)", CI_LOG, rules)
  if label != "missing-image-tag opencv-wheels:f0b1a8700ca0":
    failures.append(f"CI signature: got {label!r}")
  if digest.classify("Tests (group 2/4)", "AssertionError: 1 != 2", rules) is not None:
    failures.append("CI signature labelled a real test failure")
  stale = [{"workflowName": "Run Tests", "name": "Unit", "conclusion": "CANCELLED", "startedAt": "2026-12-13T05:56:55Z"},
           {"workflowName": "Run Tests", "name": "Unit", "conclusion": "SUCCESS", "startedAt": "2026-12-13T05:57:42Z"}]
  if [c["conclusion"] for c in digest.latest_checks(stale)] != ["SUCCESS"]:
    failures.append("superseded run not dropped")
  for failure in failures:
    print("FAIL", failure)
  print("ok" if not failures else f"{len(failures)} failed")
  return 1 if failures else 0


if __name__ == "__main__":
  sys.exit(main())
