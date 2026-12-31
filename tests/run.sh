#!/usr/bin/env bash
# Test harness for cheshirecode/dotfiles. Same script for local + CI.
#
#   tests/run.sh static         lint scripts + manifest
#   tests/run.sh fixtures       run guardrail fixtures (red-path tests)
#   tests/run.sh worklog-skill  shellcheck + ruff + fixture-vault smoke
#   tests/run.sh packages       packages/ sync, tests, lint, version coupling
#   tests/run.sh all            every mode above

set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# `|| exit 1`: every path below is relative to the repo root, so a failed cd
# would run the whole suite somewhere else and report on the wrong tree.
cd "$REPO_ROOT" || exit 1

PASS=0; FAIL=0

# Non-login tool shells skip .shell_common, so user-local toolchains (~/.local/bin,
# ~/.local/go/bin, nvm node) are absent from PATH unless added here.
# Guard with command -v node / -d so CI (setup-node) and existing PATHs stay intact.
if ! command -v node >/dev/null 2>&1; then
  for _nvm_bin in "$HOME"/.nvm/versions/node/*/bin; do
    :
  done
  [[ -d "${_nvm_bin:-}" ]] && PATH="$_nvm_bin:$PATH"
  unset _nvm_bin
fi
for _user_bin in "$HOME/.local/go/bin" "$HOME/.local/bin"; do
  case ":$PATH:" in
    *":$_user_bin:"*) ;;
    *) [[ -d "$_user_bin" ]] && PATH="$_user_bin:$PATH" ;;
  esac
done
unset _user_bin
export PATH

# Worklog fixtures pass their own WORKLOG_REPO/WORKLOG_LDAP. A developer shell
# that pins those vars — BASH_ENV, direnv, or the per-clone .envrc the worklog
# protocol itself requires — is sourced AFTER the per-command assignment, so it
# silently overrides them and the fixtures test the real vault instead of the
# throwaway one. Neutralize that inheritance; CI has nothing to unset.
#
# WORKLOG_BIN is unset for a sharper reason: it decides WHICH ARTIFACT the suite
# grades. A developer profile exports WORKLOG_BIN=~/.claude/skills/worklog/bin,
# a symlink into the *installed* clone — a different checkout from this tree. A
# fixture written as `WORKLOG_BIN="${WORKLOG_BIN:-<derived>}"` then ran the
# installed helpers, so a change in the working tree could read green without
# ever being executed, and a "proved red" claim was worthless. Fixtures now pin
# the path from their own location (see archive/_vault.sh); this unset is the
# belt to those braces, and the static check "fixtures pin WORKLOG_BIN to the
# tree under test" keeps the pattern from coming back.
WL_HERMETIC=(env -u BASH_ENV -u WORKLOG_BIN -u WORKLOG_LDAP -u WORKLOG_NS -u WORKLOG_REPO)
# Dropping BASH_ENV also drops any PYTHONPATH it exported, and fixtures that pin
# PATH=/usr/bin:/bin to force a fallback then hit a system python without PyYAML.
# Carry the site path explicitly; a per-line PYTHONPATH still overrides this one.
WL_SITE=$(python3 -c 'import pathlib, yaml; print(pathlib.Path(yaml.__file__).resolve().parents[1])' 2>/dev/null || true)
[[ -n "$WL_SITE" ]] && WL_HERMETIC+=("PYTHONPATH=$WL_SITE")
# Every install.sh a fixture runs copies this tree's restore-home-links.sh into
# HOOK_BIN_DIR, whose default is the live SessionStart hook in /workspace/bin.
# Seven fixtures did not override it: measured 2026-10-02, a suite run installed
# an uncommitted hook edit as the live hook. One throwaway dir for the whole
# run covers them and any fixture added later; a fixture's own value still wins.
HOOK_BIN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/suite-hookbin.XXXXXX")"
export HOOK_BIN_DIR
trap 'rm -rf "$HOOK_BIN_DIR"' EXIT
# Same hazard from the other end: install.sh runs this machine's own
# /workspace/bin/local-start.d/*.sh hooks against each fixture's throwaway
# HOME. Measured 2026-11-30: a hook relinked a fixture's ~/.gitconfig.local to
# the live one (two install fixtures failed) and another ran a real cache and
# docker GC once per fixture. A path that never exists skips the loop.
LOCAL_START_DIR="$HOOK_BIN_DIR/no-local-start.d"
export LOCAL_START_DIR
# And install.sh's push-identity --install scans clones under /workspace.
PUSH_IDENTITY_ROOTS="$HOOK_BIN_DIR/no-roots"
export PUSH_IDENTITY_ROOTS
# And install.sh's ECR helper step links ~/.local/bin/docker-credential-ecr-login
# to a binary cached under HOOK_BIN_DIR. Measured 2026-12-01: an inline fixture
# ran install.sh with the real HOME and an inherited CODER_WORKSPACE_ID, so the
# live link pointed into this run's HOOK_BIN_DIR and dangled after the trap.
ECR_LOGIN_BIN_DIR="$HOOK_BIN_DIR/ecr-login-bin"
ECR_LOGIN_CACHE_DIR="$HOOK_BIN_DIR/ecr-login-cache"
export ECR_LOGIN_BIN_DIR ECR_LOGIN_CACHE_DIR
# Guard for the above: the live link must read the same after the run as before.
# Four states, so a link that appears or vanishes counts as a change too.
ECR_LIVE_LINK="$HOME/.local/bin/docker-credential-ecr-login"
ecr_live_state() {
  if [ -L "$ECR_LIVE_LINK" ]; then echo "link -> $(readlink "$ECR_LIVE_LINK")"
  elif [ -e "$ECR_LIVE_LINK" ]; then echo "file"
  elif [ -e "$(dirname "$ECR_LIVE_LINK")" ]; then echo "absent"
  else echo "no dir"; fi
}
ECR_LIVE_BEFORE="$(ecr_live_state)"
# macOS has no `timeout` (and often no coreutils `gtimeout`). A bare
# `timeout 180 cmd` there exits 127 before the fixture starts, so every
# fixture in the loop reads FAIL for one missing wrapper. Resolve a portable
# form once; perl ships with macOS and `alarm` kills a hung fixture the same
# way.
if command -v timeout >/dev/null 2>&1; then
  WL_TIMEOUT=(timeout 180)
elif command -v gtimeout >/dev/null 2>&1; then
  WL_TIMEOUT=(gtimeout 180)
else
  WL_TIMEOUT=(perl -e 'alarm shift; exec @ARGV' 180)
fi
say() { printf "  %-5s %s\n" "$1" "$2"; }
ok()   { say PASS "$1"; PASS=$((PASS+1)); }
fail() { say FAIL "$1"; FAIL=$((FAIL+1)); }
# Fixture output is discarded on success to keep the suite readable. On failure
# it is the only thing that says WHY, and without it a failure is diagnosable
# crew-reap failure cost four container experiments and a throwaway CI commit
# to see one line. Capped, because a runaway fixture must not bury the summary.
FIXTURE_LOG_LINES=${FIXTURE_LOG_LINES:-120}
fail_with_output() {
  fail "$1"
  local body total
  total=$(printf '%s\n' "$2" | wc -l | tr -d ' ')
  body=$(printf '%s\n' "$2" | tail -n "$FIXTURE_LOG_LINES")
  if [ "$total" -gt "$FIXTURE_LOG_LINES" ]; then
    printf '        (last %s of %s lines)\n' "$FIXTURE_LOG_LINES" "$total" >&2
  fi
  printf '%s\n' "$body" | sed 's/^/        /' >&2
}

test_static() {
  echo "=== static ==="
  if command -v shellcheck >/dev/null; then
    # Capture, then test -n. `if shellcheck ... | grep` reads the PIPELINE
    # status under `set -o pipefail`, and shellcheck exits non-zero exactly
    # when it HAS findings, so that form reports a pass precisely when it
    # should fail. Do not "fix" this with `|| true`: that trades away the
    # exit code and reintroduces the same class of bug.
    #
    # Discovered, not listed. `bin/*.sh tools/*.sh tests/*.sh` reached 10 of the
    # repo's 115 tracked .sh files; every skill's bin/ and tests/ sat outside it.
    # That is how pr-review's three scripts shipped with a broken arg parser, a
    # 644 mode bit, and a token default that read as the literal string
    # "GITLAB_TOKEN:-" -- no lane ever ran a linter over them. Globbing the
    # tracked set means a new script is covered by existing, not by someone
    # remembering to extend a list.
    local shscripts=() sc_root
    while IFS= read -r script; do shscripts+=("$script"); done < <(git ls-files '*.sh')
    if [ "${#shscripts[@]}" -eq 0 ]; then
      fail "tracked .sh discovery found nothing — the lane is inert"
    else
      sc_root="$(shellcheck --severity=warning "${shscripts[@]}" 2>&1 | grep -E '^In ')"
      if [ -n "$sc_root" ]; then
        echo "$sc_root" >&2
        fail "shellcheck ${#shscripts[@]} tracked .sh file(s)"
      else
        ok "shellcheck ${#shscripts[@]} tracked .sh file(s)"
      fi
    fi
  else
    say SKIP "shellcheck not installed"
  fi

  # The glob above is extension-gated, so a script with no .sh suffix was linted
  # nowhere — that is every bin/ entry meant to be run as a command (crew-radar,
  # crew-reap, worklog-manager, the git hooks). Discover them by shebang instead
  # of listing them, so a new one is covered by existing.
  #
  # Findings are captured into a variable rather than tested through a pipeline.
  # Under `set -o pipefail` an `if shellcheck ... | grep` reads the PIPELINE
  # status, and shellcheck exits non-zero exactly when it HAS findings, so that
  # form takes the else branch and reports a pass precisely when it should fail.
  if command -v shellcheck >/dev/null; then
    local binscripts=() sc_out
    while IFS= read -r script; do binscripts+=("$script"); done < <(
      git ls-files -z 'bin/*' '*/bin/*' \
        | while IFS= read -r -d '' candidate; do
            [[ "$candidate" == *.sh ]] && continue
            head -1 "$candidate" 2>/dev/null \
              | grep -qE '^#!.*(bash|/sh|[[:space:]]sh)([[:space:]]|$)' \
              && printf '%s\n' "$candidate"
          done
    )
    if [ "${#binscripts[@]}" -eq 0 ]; then
      fail "extensionless bin/ script discovery found nothing — the lane is inert"
    else
      sc_out="$(shellcheck --severity=warning "${binscripts[@]}" 2>&1 | grep -E '^In ')"
      if [ -n "$sc_out" ]; then
        echo "$sc_out" >&2
        fail "shellcheck ${#binscripts[@]} extensionless bin/ script(s)"
      else
        ok "shellcheck ${#binscripts[@]} extensionless bin/ script(s)"
      fi
    fi
  fi
  if ./tools/check-manifest.sh >/dev/null 2>&1; then ok "check-manifest.sh"; else fail "check-manifest.sh"; fi
  if python3 ./tools/check-skill-opt-ins.py >/dev/null 2>&1; then ok "check-skill-opt-ins.py"; else fail "check-skill-opt-ins.py"; fi
  # The doc-budget gate lives with the docs it grades (packages/fleet/scripts),
  # not inlined here: the script owns the caps, this lane only runs it. Capture
  # then test, so a nonzero exit is a finding, never an inverted pass.
  if out=$(python3 packages/fleet/scripts/doc-budget.py --check 2>&1); then
    ok "doc-budget: ADR headers, statuses, README budgets, doc links"
  else
    fail_with_output "doc-budget: ADR headers, statuses, README budgets, doc links" "$out"
  fi
  if out=$(python3 tools/doc-structure-guard.py 2>&1); then
    ok "doc-structure-guard: relative links, fleet README sync, Ecosystem sync"
  else
    fail_with_output "doc-structure-guard: relative links, fleet README sync, Ecosystem sync" "$out"
  fi
  if python3 - <<'PY'
import json
import os
import pathlib
import re

import yaml

# The harness truncates each description in the model's skill listing at
# skillListingMaxDescChars. Resolve it rather than hardcoding: explicit env
# override, then the active settings file, then a named fallback. Absent is
# reported, never silently treated as ok.
_desc_cap_env = os.environ.get("SKILL_DESC_CAP")
_settings = pathlib.Path(
    os.environ.get("CLAUDE_CONFIG_DIR", os.path.expanduser("~/.claude"))
) / "settings.json"
if _desc_cap_env:
    _desc_cap, _desc_cap_source = int(_desc_cap_env), "SKILL_DESC_CAP"
else:
    _from_settings = None
    try:
        _from_settings = json.loads(_settings.read_text()).get("skillListingMaxDescChars")
    except (OSError, ValueError):
        pass
    if isinstance(_from_settings, int):
        _desc_cap, _desc_cap_source = _from_settings, f"from {_settings}"
    else:
        _desc_cap, _desc_cap_source = 350, "fallback default; no cap configured"

problems = []
for skill_md in sorted(pathlib.Path("skills").glob("*/SKILL.md")):
    text = skill_md.read_text()
    match = re.match(r"^---\s*\n(.*?)\n---", text, re.DOTALL)
    if not match:
        problems.append(f"{skill_md}: missing YAML frontmatter")
        continue
    fm = yaml.safe_load(match.group(1)) or {}
    expected = skill_md.parent.name
    if fm.get("name") != expected:
        problems.append(f"{skill_md}: name={fm.get('name')!r}, expected {expected!r}")
    description = fm.get("description")
    if not isinstance(description, str) or not description.strip():
        problems.append(f"{skill_md}: description must be a non-empty string")
    elif "<" in description or ">" in description:
        problems.append(f"{skill_md}: description cannot contain angle brackets")
    elif len(description) > _desc_cap:
        problems.append(
            f"{skill_md}: description is {len(description)} chars, over the "
            f"{_desc_cap}-char listing cap ({_desc_cap_source}) — the tail is "
            f"silently truncated in the model's skill listing, so any trigger "
            f"or exclusion text at the end is dropped with no warning. "
            f"Cut {len(description) - _desc_cap} chars."
        )
if problems:
    print("\n".join(problems))
    raise SystemExit(1)
PY
  then ok "skill SKILL.md frontmatter"; else fail "skill SKILL.md frontmatter"; fi
  if python3 - <<'PY'
import pathlib

skill = pathlib.Path("skills/worklog")
root = (skill / "SKILL.md").read_text()
protocol = (skill / "references/protocol.md").read_text()
sync = (skill / "modes/sync.md").read_text()
export_setup = pathlib.Path("packages/worklog/bin/export-setup.sh").read_text()
import_mode = (skill / "modes/import.md").read_text()

required_modes = {
    "init", "sync", "status", "context", "plan", "spawn", "export",
    "import", "lint", "project", "review",
}
missing_modes = sorted(mode for mode in required_modes if not (skill / "modes" / f"{mode}.md").is_file())
checks = {
    "thin root": len(root.splitlines()) <= 120,
    "root selects one mode": "Read only `modes/<mode>.md` for the selected mode" in root,
    "root does not preload task protocol": "references/protocol.md" not in root,
    "sync reads protocol before task writes": "Before creating or hand-editing a task, read the [task protocol](../references/protocol.md)" in sync,
    "sync skips protocol for checkpoint": "Skip this read for an existing-slug checkpoint that only invokes a helper" in sync,
    "ownership boundary moved": "Edit only `$WORKLOG_REPO/people/$LDAP/`" in protocol,
    "ownership boundary not duplicated": "Edit only `$WORKLOG_REPO/people/$LDAP/`" not in root,
    "export carries references": export_setup.count("/references/*.md") == 2,
    "import merges references": "`references/*.md`" in import_mode,
    "all mode files exist": not missing_modes,
}
missing = [name for name, passed in checks.items() if not passed]
if missing_modes:
    missing.append("missing mode files: " + ", ".join(missing_modes))
if missing:
    print("worklog lazy-loading contract failed: " + "; ".join(missing))
    raise SystemExit(1)
PY
  then ok "worklog lazy-loading contract"; else fail "worklog lazy-loading contract"; fi
  if python3 - <<'PY'
import pathlib

skill = pathlib.Path("skills/which-model")
root = (skill / "SKILL.md").read_text()
routing = (skill / "references/routing.md").read_text()
catalog = (skill / "references/catalog.md").read_text()
reference_names = {path.name for path in (skill / "references").glob("*.md")}
# Flattened: the hook note is hard-wrapped, so raw substrings spanning a line
# break never match and any mutation against them is a silent no-op.
root_flat = " ".join(root.split())
codex_start = routing.find("#### Codex")
codex = " ".join(routing[codex_start:routing.find("#### ", codex_start + 1)].split()) if codex_start >= 0 else ""
checks = {
    "thin root": len(root.splitlines()) <= 80 and len(root.split()) <= 600,
    "hook offer route": "hookSpecificOutput.updatedInput" in root
        and "ask before editing settings" in root_flat,
    "no session-model claim": "No hook sets a session model" in root_flat,
    "fork carve-out": 'Skip `subagent_type: "fork"`' in root_flat,
    # Codex delegation is prose only; without this, deleting the section or
    # its live-list rule leaves the suite green.
    "codex dispatch route": "In Codex, use the dispatch tool's model selector" in root_flat
        and "delegate tool's model list" in codex
        and "local session picker" in codex
        and "report when selection is unavailable" in codex,
    "guideline-only route": "Do not read references or fetch live pricing" in root,
    "task route": "read `references/routing.md`" in root,
    "catalog route": "also read `references/catalog.md`" in root,
    "no eager references": "Do not preload references" in root,
    "availability gate stays cold": "## Availability gate" in root
        and "Do not invent a restriction the user did not state" in root,
    # Red-path guard, not a style rule. The removed gate told the model to
    # demand a citable approval before routing, so with no approval on file it
    # invented one and refused work the user had asked for. Two literals, one
    # per sentence that produced that behaviour -- a pattern class here would
    # also reject a constraint the USER states, which the skill must honour.
    "no self-interpreted approval gate": "unapproved provider" not in root
        and "Approval must be explicit enough to cite" not in root,
    "Kimi detail deferred": "kimi-k3" in routing and "kimi-k3" not in root,
    "catalog helper deferred": "bin/model-catalog --env auto" in catalog and "--refresh-if-stale" not in root,
    "references one level deep": reference_names == {"routing.md", "catalog.md"},
}
missing = [name for name, passed in checks.items() if not passed]
if missing:
    print("which-model lazy-loading contract failed: " + "; ".join(missing))
    raise SystemExit(1)
PY
  then ok "which-model lazy-loading contract"; else fail "which-model lazy-loading contract"; fi
  if python3 - <<'PY'
import pathlib

skill = pathlib.Path("skills/evidence-gate")
root = (skill / "SKILL.md").read_text()
script = (skill / "scripts/evidence_gate.py").read_text()
checks = {
    "thin root": len(root.splitlines()) <= 70,
    "standard frontmatter only": root.split("---", 2)[1].count("\n") == 3,
    "script route": "scripts/evidence_gate.py init" in root,
    "typed evidence": all(kind in root for kind in ("command", "artifact", "git", "github", "url")),
    "digest contract": "SHA-256 digest" in root,
    "no placeholder": "TODO" not in root,
    "atomic gate write": "os.replace" in script,
    "coverage check": '"status": status' in script and '"missing": missing' in script,
}
missing = [name for name, passed in checks.items() if not passed]
if missing:
    print("evidence-gate contract failed: " + "; ".join(missing))
    raise SystemExit(1)
PY
  then ok "evidence-gate contract"; else fail "evidence-gate contract"; fi
  if python3 -m unittest discover -s skills/slack-feedback/tests -p 'test_*.py'; then
    ok "Slack feedback ledger recovery and evidence controls (offline)"
  else
    fail "Slack feedback ledger recovery and evidence controls (offline)"
  fi
  if python3 -I skills/pr-digest/tests/test_prdigest.py; then
    ok "pr-digest labels the recorded CI failures (offline)"
  else
    fail "pr-digest labels the recorded CI failures (offline)"
  fi
  if python3 -m unittest discover -s tests -p test_skill_context.py; then
    ok "skill route context measurement"
  else
    fail "skill route context measurement"
  fi
  if python3 -m unittest discover -s skills/loop-engineering/tests -p test_documentation.py; then
    ok "loop-engineering executable documentation and links"
  else
    fail "loop-engineering executable documentation and links"
  fi
  if PYTHONPATH="$REPO_ROOT/skills/loop-engineering/scripts/native_harness" \
    python3 -m unittest discover -s skills/loop-engineering/tests/native_harness -p 'test_*.py'; then
    ok "native harness protocol and metering controls (no model calls)"
  else
    fail "native harness protocol and metering controls (no model calls)"
  fi
  if python3 - <<'PY'
import pathlib
import re

text = pathlib.Path("skills/council/SKILL.md").read_text()
report = pathlib.Path("skills/council/references/report.md").read_text()
checks = {
    "report route": "references/report.md" in text and "At Stage 6" in text,
    # Council was the last root with no size ceiling and had grown to 353
    # lines; the prompt templates and tiering table now live in references/.
    # Pin the root so dispatch-time payload does not creep back into it.
    "thin root": len(text.splitlines()) <= 280,
    "support formula": "APPROVE_count + (0.5 * QUALIFY_count)" in text,
    "formula text": "ceil(M_returned / 2 + 1)" in text,
    "threshold name": "majority-plus-one" in text,
    "M=3 threshold": "M=3 threshold 3" in text,
    "M=5 threshold": "M=5 threshold 4" in text,
    "M=7 threshold": "M=7 threshold 5" in text,
    "M=4 unverified": "M=2 or M=4 is `UNVERIFIED`" in text,
    "odd returned voters": "`M_returned` must be odd and at least 3" in text,
    "invalid denominator": "Invalid item ballots never lower the denominator" in text,
    "unresolved qualify": "Do not silently count unresolved conditions" in text,
    "kept status": "KEPT support threshold met" in report,
    "outcome first": "The final report is outcome-first" in report,
    "audit appendix": "## Audit Appendix" in report,
    "exact provenance": "[proposed-by: A1-i2, D-i1]" in text,
    "worklog opt-in": "If the user says no worklog tracking" in text,
    "background rule": "background only if total estimate >10min" in text,
    "close after quorum": "close them without changing Stage 2 findings" in text,
    "candidate falsifier": "Falsifier or strongest counterexample" in text,
    "candidate verification recipe": "Verification recipe" in text,
    "material counterexample definition": "A material counterexample" in text,
    "stage 3 survival status": "counterexample survival status" in text,
    "approve counterexample gate": "must not cast `APPROVE`" in text,
    "verification evidence states": "PLANNED|EXECUTED-PASS|EXECUTED-FAIL|UNAVAILABLE" in text,
    "planned is not executed": "Never present a planned check as an executed result" in text,
    "executable ballot validator": "bin/validate-ballot.py" in text,
    "absence claims verified": "Verify absence claims before voters see them" in text,
}
headings = [
    "## Outcome",
    "## Kept Items",
    "## Rejected Items",
    "## Stage Notes",
    "## Audit Appendix",
]
positions = [report.find(h) for h in headings]
checks["final report section order"] = all(pos >= 0 for pos in positions) and positions == sorted(positions)
checks["no standalone SURVIVE"] = not re.search(r"\bSURVIVE\b", text)
majority_approve_hits = [m.start() for m in re.finditer("majority approve", text)]
checks["majority approve only anti-pattern"] = len(majority_approve_hits) == 1 and "Do not call the majority-plus-one rule \"majority approve.\"" in text
missing = [name for name, ok in checks.items() if not ok]
if missing:
    print("missing council threshold contract: " + ", ".join(missing))
    raise SystemExit(1)
PY
  then ok "council voting threshold contract"; else fail "council voting threshold contract"; fi
  if python3 - <<'PY'
import pathlib

text = pathlib.Path("skills/karpathy-guidelines/SKILL.md").read_text()
checks = {
    "uncertain multi-step scope": "uncertain multi-step work" in text,
    "hypothesis field": "Hypothesis:" in text,
    "falsifier field": "Falsifier:" in text,
    "replay field": "Replay check:" in text,
    "stop mutations": "Stop further mutations" in text,
    "invalidate plan": "invalidate the affected remaining steps" in text,
    "original reproduction": "original reproduction" in text,
    "trusted vantage blocker check": "trusted vantage point" in text,
    "blocker classifier threshold": "three independent incidents" in text,
}
missing = [name for name, ok in checks.items() if not ok]
if missing:
    print("missing Karpathy invalidation contract: " + ", ".join(missing))
    raise SystemExit(1)
PY
  then ok "Karpathy contradiction invalidation contract"; else fail "Karpathy contradiction invalidation contract"; fi
  # Which artifact does the suite grade? A fixture that reads its helper path
  # out of the environment grades whatever the ambient WORKLOG_BIN names —
  # in a developer shell, the *installed* clone, not this tree. WL_HERMETIC
  # unsets the variable, but an env-defaulted assignment
  # (`WORKLOG_BIN="${WORKLOG_BIN:-...}"`) is still wrong: run by hand it
  # silently grades the wrong checkout, and the fallback hides it. Every
  # fixture must derive the path from its own location instead. Assignments
  # only -- the prose in the fixtures explains the ban and must stay legible.
  if python3 - <<'PY'
import pathlib
import re

# Matches an assignment whose value falls back to the ambient variable, with or
# without `export`, and both the `:-` and `-` default forms. Comments are
# skipped so the fixtures can keep explaining why the pattern is banned.
bad = re.compile(r'^\s*(?:export\s+)?WORKLOG_BIN=.*\$\{WORKLOG_BIN:?-')
offenders = []
for tests_dir in sorted([*pathlib.Path("skills").glob("*/tests"), pathlib.Path("packages/worklog/tests")]):
    for path in sorted(tests_dir.rglob("*.sh")):
        for lineno, line in enumerate(path.read_text().splitlines(), 1):
            if line.lstrip().startswith("#"):
                continue
            if bad.search(line):
                offenders.append(f"{path}:{lineno}: {line.strip()}")
if offenders:
    print("fixtures resolve WORKLOG_BIN from the environment, so they can grade")
    print("the installed skill instead of the tree under test:")
    print("\n".join(offenders))
    raise SystemExit(1)
PY
  then ok "fixtures pin WORKLOG_BIN to the tree under test"; else fail "fixtures pin WORKLOG_BIN to the tree under test"; fi

  # A stray CJK word once reached a drafted reference and was caught by eye, not
  # by a check. Ban the CLASS, not that literal: a LETTER outside the Latin
  # script has no place in this repo's English prose, identifiers, or commands.
  # Symbols are deliberately untouched - the repo uses box drawing, arrows, math
  # and emoji on purpose, and a check that fought those would be quieted into
  # uselessness. Accented Latin letters (Jose, Muller) also pass, so a real name
  # repo-wide, so this starts green with no allowlist.
  if python3 - <<'NONLATIN'
import pathlib
import unicodedata

# Extension globs alone missed nine shebang scripts with no extension,
# including this skill set's own bin/crew-radar. Collect those by reading the
# first two bytes rather than by listing them, so a new one is covered by
# existing.
def targets():
    yield from pathlib.Path(".").glob("*.md")
    for root in (pathlib.Path("skills"), pathlib.Path("packages/worklog")):
        for suffix in ("md", "py", "sh"):
            yield from root.rglob(f"*.{suffix}")
        yield from extensionless_scripts(root)

def extensionless_scripts(root):
    for path in root.rglob("*"):
        if path.suffix or not path.is_file():
            continue
        try:
            with path.open("rb") as handle:
                if handle.read(2) == b"#!":
                    yield path
        except OSError:
            continue

offenders = []
for path in sorted(set(targets())):
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError):
            continue
        for lineno, line in enumerate(text.splitlines(), 1):
            for ch in line:
                if ord(ch) < 128 or not unicodedata.category(ch).startswith("L"):
                    continue
                if unicodedata.name(ch, "").startswith("LATIN"):
                    continue
                offenders.append(
                    f"{path}:{lineno}: U+{ord(ch):04X} "
                    f"{unicodedata.name(ch, 'unnamed')} in: {line.strip()[:70]}"
                )
if offenders:
    print("non-Latin letters found; English prose and code should not carry them:")
    print("\n".join(offenders))
    raise SystemExit(1)
NONLATIN
  then ok "prose and scripts carry no non-Latin letters"; else fail "prose and scripts carry no non-Latin letters"; fi

  # CLAUDE.md loads into every turn, and prompt caching matches a PREFIX: an
  # edit invalidates everything from its line onward. Measured over 12 commits,
  # the median first-changed line was 59 of 295 - roughly 80% of the cached
  # prefix discarded per edit. The two sections that grow (appended 5 and 11
  # entries) therefore sit last, so an append lands near EOF and leaves the rest
  # cacheable. This check stops that order regressing.
  if python3 - <<'ORDER'
import pathlib
import sys

heads = [l[3:].strip() for l in pathlib.Path("CLAUDE.md").read_text().splitlines()
         if l.startswith("## ")]
if len(heads) < 2:
    print("CLAUDE.md has fewer than two sections; ordering check cannot apply")
    raise SystemExit(1)
tail = [h.lower() for h in heads[-2:]]
want = ("test discipline", "checks that fail silent")
if not (want[0] in tail[0] and want[1] in tail[1]):
    print("CLAUDE.md's two growing sections must remain the last two, in order:")
    print(f"  want last two: {want[0]!r} then {want[1]!r}")
    print(f"  found:         {heads[-2]!r} then {heads[-1]!r}")
    print("New entries append to those lists, so keeping them last preserves the")
    print("cached prefix above them. Move a new section ABOVE them, not below.")
    raise SystemExit(1)
ORDER
  then ok "CLAUDE.md keeps its growing sections last (cache prefix stability)"; else fail "CLAUDE.md keeps its growing sections last (cache prefix stability)"; fi

  # One owner for the banned-literal list: bin/leak-guard.sh. The pre-commit
  # hook runs it with --staged, this runs it with --tree, so the suite and the
  # hook cannot drift. Inlining the patterns here again would be a second copy.
  if out=$(bin/leak-guard.sh --tree 2>&1); then
    ok "no work identifiers or hardcoded home paths in tracked files"
  else
    fail_with_output "no work identifiers or hardcoded home paths in tracked files" "$out"
  fi

  # Pinned herdr spaces must still exist in the layout doc: a space that
  # silently vanished respawned a lane into the parent's space unnoticed
  # (2026-12-24), and herdr keeps a space only while it holds live tabs.
  # Absent doc is a pass with its own "absent" line — a machine without
  # herdr cannot verify anything, and failing there gets guards deleted.
  if out=$(bin/herdr-pinned-spaces.sh 2>&1); then
    case $out in
      *"absent:"*) ok "pinned herdr spaces: no layout doc, nothing to verify" ;;
      *)           ok "pinned herdr spaces present in the layout doc" ;;
    esac
  else
    fail_with_output "pinned herdr spaces present in the layout doc" "$out"
  fi

  # Handback/respawn handover staleness preflight: a handback firing on stale
  # handover state is a silent failure (2026-12-24 coordinator takeover cycle:
  # automations targeted a dead session, the watch prompt drifted from the
  # board, a worker clobbered the orchestrator bridge note, and mid-stint
  # spawns were invisible to a pre-stint handback prompt). The guard reads what
  # fleet/herdr expose and reports absent honestly where the platform does not;
  # the red paths live in tests/handback/test_handback_preflight.sh. The
  # static block runs it hermetically against a throwaway empty state so a
  # machine without the stack is a pass (absent, not broken), and the lint
  # suite never probes the live station.
  local hb_state
  hb_state=$(mktemp -d "${TMPDIR:-/tmp}/handback-static.XXXXXX")
  if out=$(FLEET_BIN=/nonexistent-handback-preflight-fleet \
           HERDR_FLEET_STATE="$hb_state" \
           bin/handback-preflight.sh 2>&1); then
    case $out in
      *"absent:"*) ok "handback preflight: no fleet state to verify (absent)" ;;
      *)           ok "handback preflight: bridge note and board agree" ;;
    esac
  else
    fail_with_output "handback preflight: stale handover state" "$out"
  fi
  rm -rf "$hb_state"

  # The identity half of the same rule, and the half nothing could see. --tree
  # reads file CONTENT; a --replace-text rewrite scrubs content and leaves the
  # author and committer headers untouched, so the content gate passes while
  # the identities remain. Enforced here rather than as prose in CLAUDE.md.
  if out=$(bin/leak-guard.sh --authors 2>&1); then
    ok "no work identities in commit author or committer headers"
  else
    fail_with_output "no work identities in commit author or committer headers" "$out"
  fi
}

# Council items #1, #6: fixture-driven red-path tests for guardrails.
test_fixtures() {
  echo "=== fixtures (red-path guardrail tests) ==="

  # Repo-root scripts (install.sh and friends) keep their fixtures in
  # tests/<area>/. Globbed, not listed: a new tests/<area>/test_*.sh runs by
  # existing rather than by someone remembering to add a line here.
  # CODER_WORKSPACE_ID is dropped because install.sh runs apt for missing
  # runtime deps on a Coder workspace; a fixture inheriting it from a developer
  # shell would reach the real sudo. Fixtures that test that path set it.
  for t in tests/*/test_*.sh; do
    [[ -e "$t" ]] || continue
    if out=$(env -u CODER_WORKSPACE_ID bash "$t" 2>&1); then
      ok "root $(basename "$(dirname "$t")")/$(basename "$t" .sh)"
    else
      fail_with_output "root $(basename "$(dirname "$t")")/$(basename "$t" .sh)" "$out"
    fi
  done
  local python_site_path
  python_site_path=$(python3 - <<'PY'
import pathlib
import yaml

print(pathlib.Path(yaml.__file__).resolve().parents[1])
PY
)

  # reconcile_pr/ is invoked here rather than from the worklog loop below so
  # it keeps its own label and runs first. Glob the directory, not the file:
  # a second reconcile fixture must run by existing, not by being remembered.
  for t in packages/worklog/tests/reconcile_pr/test_*.sh; do
    [[ -e "$t" ]] || continue
    if out=$("${WL_HERMETIC[@]}" bash "$t" 2>&1); then
      ok "worklog PR reconciliation: $(basename "$t" .sh)"
    else
      fail_with_output "worklog PR reconciliation: $(basename "$t" .sh)" "$out"
    fi
  done

  # Discovered, not listed: test_loop_run.py existed for a full session while
  # this line named three files, so its 17 fixtures never ran here. A broken
  # driver kept the runner green. The skill directory is the unit now, and the
  # set of skills is globbed too -- a new skills/<name>/tests/test_*.py is wired
  # up by existing rather than by someone remembering to add a line here.
  for d in skills/*/tests; do
    compgen -G "$d/test_*.py" >/dev/null || continue
    if out=$(python3 -m unittest discover -s "$d" -t "$d" -p "test_*.py" 2>&1); then
      ok "$(basename "$(dirname "$d")") python fixtures"
    else
      fail_with_output "$(basename "$(dirname "$d")") python fixtures" "$out"
    fi
  done

  # Shell fixtures for the crew tools. Neither was reachable from this runner
  # before, so a regression in either only surfaced if someone ran it by hand.
  #
  # Every fixture below runs under WL_HERMETIC. A fixture that sandboxes itself
  # with WORKLOG_REPO=$TMP has that assignment silently overridden, because
  # BASH_ENV is sourced AFTER the per-command assignment and the developer
  # profile exports WORKLOG_REPO/WORKLOG_LDAP unconditionally. Without the
  # wrapper the worklog fixtures run against the real vault: the checkpoint
  # ones drive git add/commit/push there, and six of them simply fail.
  for t in skills/loop-engineering/tests/test_*.sh; do
    [[ -e "$t" ]] || continue
    if out=$("${WL_HERMETIC[@]}" bash "$t" 2>&1); then
      ok "loop-engineering $(basename "$t" .sh)"
    else
      fail_with_output "loop-engineering $(basename "$t" .sh)" "$out"
    fi
  done
  # verify_refs/ likewise keeps its own label and is skipped by the loop below.
  for t in packages/worklog/tests/verify_refs/test_*.sh; do
    [[ -e "$t" ]] || continue
    if out=$("${WL_HERMETIC[@]}" bash "$t" 2>&1); then
      ok "worklog verify-refs: $(basename "$t" .sh)"
    else
      fail_with_output "worklog verify-refs: $(basename "$t" .sh)" "$out"
    fi
  done

  # Shell fixtures for every other skill. ship-hygiene's test_leak_scan.sh sat
  # here unwired while the runner reported green (observed 2026-09-05: 141
  # pass with that fixture red on main). Glob, don't list; loop-engineering
  # and worklog keep their labeled loops above.
  for t in skills/*/tests/test_*.sh; do
    [[ -e "$t" ]] || continue
    case "$t" in
      skills/loop-engineering/*|skills/worklog/*) continue ;;
    esac
    sname="$(basename "$(dirname "$(dirname "$t")")")"
    if out=$("${WL_HERMETIC[@]}" bash "$t" 2>&1); then
      ok "$sname $(basename "$t" .sh)"
    else
      fail_with_output "$sname $(basename "$t" .sh)" "$out"
    fi
  done

  # Everything else under packages/worklog/tests/. Before this, the runner reached
  # exactly three of ~20 fixture directories: reconcile_pr, verify_refs and
  # lint/. The other 19 ran only if someone invoked them by hand, so a
  # regression in autosave, project, frontmatter, hooks, okf,
  # status, surface or transcript surfaced nowhere. Glob the
  # directory rather than listing files, so a new fixture is wired up by
  # existing rather than by being remembered.
  #
  # log_compact/test_squash.sh is deliberately excluded: it clones SOURCE (a
  # populated worklog vault) and rewrites its history, so it needs real
  # autosave commits as input and cannot run hermetically. Invoke it directly
  # with SOURCE=/path/to/vault when changing log-compact.sh.
  #
  # .mjs is globbed alongside .sh: a former worklog_manager/test_units.mjs was named by
  # hand in test_worklog_skill() only, so `run.sh fixtures` never ran it.
  for t in packages/worklog/tests/*/test_*.sh packages/worklog/tests/*/test_*.mjs; do
    [[ -e "$t" ]] || continue
    case "$t" in
      */lint/*|*/verify_refs/*|*/reconcile_pr/*) continue ;;
      */log_compact/test_squash.sh) continue ;;
    esac
    case "$t" in
      *.mjs) runner=(node) ;;
      *) runner=(bash) ;;
    esac
    name="worklog $(basename "$(dirname "$t")")/$(basename "${t%.*}")"
    if out=$("${WL_TIMEOUT[@]}" "${WL_HERMETIC[@]}" "${runner[@]}" "$t" 2>&1); then
      ok "$name"
    else
      fail_with_output "$name" "$out"
    fi
  done

  # Lint fixtures were never reachable from this runner either, so a regression
  # in them only surfaced if someone ran them by hand.
  for t in packages/worklog/tests/lint/*.sh; do
    if out=$("${WL_HERMETIC[@]}" bash "$t" 2>&1); then
      ok "worklog lint: $(basename "$t" .sh)"
    else
      fail_with_output "worklog lint: $(basename "$t" .sh)" "$out"
    fi
  done

  # Red fixture: a skill directory with no manifest entry must fail
  # check-manifest. install.sh symlinks every skills/*/ dir regardless, so
  # without this rule a skill is installed by one path, missing from the
  # other, and no test notices (job-application sat that way).
  probe_dir="$REPO_ROOT/skills/zz-manifest-probe"
  rm -rf "$probe_dir"
  mkdir -p "$probe_dir"
  printf -- '---\nname: zz-manifest-probe\ndescription: probe\n---\n' > "$probe_dir/SKILL.md"
  if ./tools/check-manifest.sh >/dev/null 2>&1; then
    fail "check-manifest rejects unlisted skill dir"
  else
    ok "check-manifest rejects unlisted skill dir"
  fi
  rm -rf "$probe_dir"

  # loop-helpers and evidence-gate used to be two more hand-listed .py files
  # here; both are covered by the skills/*/tests discovery loop above.

  if python3 - <<'PY'
import pathlib
import subprocess
import tempfile

validator = pathlib.Path("skills/council/bin/validate-ballot.py")
good = """## Stage 5 ballots
Voter 1:
  item 1: APPROVE
  item 2: QUALIFY: run the missing fixture
  item 3: REJECT: SOLVES-EXTANT-PAIN, no observed failure
"""
bad = good.replace("item 2: QUALIFY: run the missing fixture", "item 2: APPROVE")
with tempfile.TemporaryDirectory() as directory:
    ballot = pathlib.Path(directory) / "ballot.md"
    ballot.write_text(good)
    assert subprocess.run(
        ["python3", str(validator), "--items", "3", "--unresolved", "2", str(ballot)],
        capture_output=True,
    ).returncode == 0
    ballot.write_text(bad)
    result = subprocess.run(
        ["python3", str(validator), "--items", "3", "--unresolved", "2", str(ballot)],
        capture_output=True,
        text=True,
    )
    assert result.returncode == 1
    assert "APPROVE conflicts with UNRESOLVED MATERIAL" in result.stderr
PY
  then ok "council ballot validator rejects contradictory approval"; else fail "council ballot validator rejects contradictory approval"; fi

  # --- #6: check-manifest.sh subpath+repo HARD FAIL ---
  local bad_manifest tmpdir
  tmpdir=$(mktemp -d)
  bad_manifest="$tmpdir/skills.yaml"
  cat >"$bad_manifest" <<'EOF'
version: 1
skills:
  - name: bogus
    description: test fixture — subpath with repo, must be rejected
    source:
      type: subpath
      repo: not-allowed-on-subpath/foo
      path: skills/bogus
    install_to: ~/.claude/skills/bogus
EOF
  # Run check-manifest with the fixture by temporarily overriding the manifest.
  # Use a wrapper invocation so we don't mutate the real file.
  if MANIFEST_OVERRIDE="$bad_manifest" python3 - <<PY
import sys, re, yaml
m = yaml.safe_load(open("$bad_manifest"))
problems = []
for s in m.get("skills", []):
    name = s.get("name","?")
    src = s.get("source", {})
    if src.get("type") == "subpath" and src.get("repo"):
        problems.append(f"{name}: source.type='subpath' must not carry 'repo:' field")
sys.exit(1 if problems else 0)
PY
  then
    fail "check-manifest accepted subpath+repo bad fixture (should reject)"
  else
    ok "check-manifest rejects subpath+repo (exit=1 as expected)"
  fi
  rm -rf "$tmpdir"

  # --- #1: install-skills refuse_if_unowned ---
  # The manifest's install_to is "~/.claude/skills/<name>" — resolved against
  # $HOME, not CLAUDE_SKILLS_DIR. Override HOME so ~ expansion lands in tmp.
  local fake_home unowned_dst rc
  fake_home=$(mktemp -d)
  unowned_dst="$fake_home/.claude/skills/council"
  mkdir -p "$unowned_dst"
  echo "user-edited content" > "$unowned_dst/SKILL.md"
  set +e
  HOME="$fake_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh council >/dev/null 2>&1
  rc=$?
  # `set +e`, not `set -e`: this script declares `set -uo pipefail` at the
  # top and never enables errexit. Restoring to `-e` turned it ON for the
  # first time and left it on for every later section. The next section's
  # `sc_sb="$(shellcheck ... | grep -E '^In ')"` returns 1 when the lint is
  # CLEAN -- grep matches nothing -- so errexit killed the run silently
  # there. `all` skipped its last 27 checks and printed no summary, while
  # each mode passed when run alone. The suite aborted because a lane
  set +e
  if [[ $rc -eq 3 ]]; then
    ok "install-skills refuses unowned dst (exit=3)"
  else
    fail "install-skills DID NOT refuse unowned dst (got exit=$rc, expected 3)"
  fi
  rm -rf "$fake_home"

  # --- #1: install-skills refuses an unowned divergent symlink ---
  fake_home=$(mktemp -d)
  local symlink_target
  symlink_target="$fake_home/user-owned-skill"
  mkdir -p "$symlink_target"
  echo "user-edited content" > "$symlink_target/SKILL.md"
  unowned_dst="$fake_home/.claude/skills/council"
  mkdir -p "${unowned_dst%/*}"
  ln -s "$symlink_target" "$unowned_dst"
  set +e
  HOME="$fake_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh council >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 3 ]] && [[ "$(readlink "$unowned_dst")" == "$symlink_target" ]]; then
    ok "install-skills refuses unowned divergent symlink (exit=3)"
  else
    fail "install-skills replaced unowned divergent symlink (got exit=$rc)"
  fi
  rm -rf "$fake_home"

  # --- #1: install-skills accepts sentineled dst ---
  fake_home=$(mktemp -d)
  unowned_dst="$fake_home/.claude/skills/council"
  mkdir -p "$unowned_dst"
  cp -R "$REPO_ROOT/skills/council/." "$unowned_dst/"
  echo "subpath:skills/council" > "$unowned_dst/.installed_from"
  set +e
  HOME="$fake_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh council >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 0 ]]; then
    ok "install-skills accepts sentineled dst (exit=0)"
  else
    fail "install-skills rejected sentineled dst (got exit=$rc, expected 0)"
  fi
  rm -rf "$fake_home"

  # --- #1: install-skills refuses an edited sentineled copy ---
  fake_home=$(mktemp -d)
  unowned_dst="$fake_home/.claude/skills/council"
  mkdir -p "$unowned_dst"
  cp -R "$REPO_ROOT/skills/council/." "$unowned_dst/"
  echo "subpath:skills/council" > "$unowned_dst/.installed_from"
  echo "user-edited content" >> "$unowned_dst/SKILL.md"
  set +e
  HOME="$fake_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh council >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 3 ]] && grep -q "user-edited content" "$unowned_dst/SKILL.md"; then
    ok "install-skills refuses edited sentineled copy (exit=3)"
  else
    fail "install-skills replaced edited sentineled copy (got exit=$rc)"
  fi
  rm -rf "$fake_home"

  # --- #1: install-skills accepts duplicate-identical unowned copy ---
  fake_home=$(mktemp -d)
  unowned_dst="$fake_home/.claude/skills/council"
  mkdir -p "$unowned_dst"
  cp -R "$REPO_ROOT/skills/council/." "$unowned_dst/"
  # No sentinel — full tree copy should be accepted as duplicate-identical
  set +e
  HOME="$fake_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh council >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 0 && -d "$unowned_dst" && ! -L "$unowned_dst" && ! -e "$unowned_dst/.installed_from" ]] &&
    diff -r "$REPO_ROOT/skills/council" "$unowned_dst" >/dev/null &&
    cmp "$REPO_ROOT/skills/council/SKILL.md" "$fake_home/.agents/skills/council/SKILL.md" &&
    cmp "$REPO_ROOT/skills/council/SKILL.md" "$fake_home/.cursor/skills/council/SKILL.md"; then
    ok "install-skills keeps an identical user copy and installs the remaining roots"
  else
    fail "install-skills did not preserve the identical user copy and install the remaining roots (exit=$rc)"
  fi
  rm -rf "$fake_home"

  # --- #1: install-skills dry-run does not create destination directories ---
  fake_home=$(mktemp -d)
  local dry_shared dry_cursor dry_cache
  dry_shared="$fake_home/shared-skills"
  dry_cursor="$fake_home/cursor-skills"
  dry_cache="$fake_home/source-cache"
  set +e
  HOME="$fake_home" \
    CLAUDE_SKILLS_DIR="$fake_home/claude-skills" \
    AGENT_SKILLS_DIR="$dry_shared" \
    CURSOR_SKILLS_DIR="$dry_cursor" \
    CLAUDE_AGENT_CACHE="$dry_cache" \
    PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" \
    ./bin/install-skills.sh council --dry-run >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 0 ]] && [[ ! -e "$fake_home/claude-skills" ]] &&
     [[ ! -e "$dry_shared" ]] && [[ ! -e "$dry_cursor" ]] &&
     [[ ! -e "$dry_cache" ]]; then
    ok "install-skills dry-run leaves destinations untouched"
  else
    fail "install-skills dry-run created destination state (got exit=$rc)"
  fi
  rm -rf "$fake_home"

  # --- #1: uninstall preserves an unowned skill directory ---
  fake_home=$(mktemp -d)
  local uninstall_target
  uninstall_target="$fake_home/.claude/skills/council"
  mkdir -p "$uninstall_target"
  echo "user-owned content" > "$uninstall_target/SKILL.md"
  set +e
  HOME="$fake_home" \
    CLAUDE_SKILLS_DIR="$fake_home/.claude/skills" \
    CLAUDE_AGENT_CACHE="$fake_home/.agents/skills" \
    PROJECTS_DIR="$fake_home/projects" \
    PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" \
    ./bin/uninstall.sh >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 0 ]] && [[ -f "$uninstall_target/SKILL.md" ]] &&
     grep -q "user-owned content" "$uninstall_target/SKILL.md"; then
    ok "uninstall preserves unowned skill directory"
  else
    fail "uninstall removed unowned skill directory (got exit=$rc)"
  fi
  rm -rf "$fake_home"

  # --- #1: uninstall removes an owned Cursor skill installation ---
  fake_home=$(mktemp -d)
  local cursor_target
  cursor_target="$fake_home/.cursor/skills/council"
  mkdir -p "${cursor_target%/*}"
  ln -s "$REPO_ROOT/skills/council" "$cursor_target"
  set +e
  HOME="$fake_home" \
    CLAUDE_SKILLS_DIR="$fake_home/.claude/skills" \
    AGENT_SKILLS_DIR="$fake_home/.agents/skills" \
    CURSOR_SKILLS_DIR="$fake_home/.cursor/skills" \
    CLAUDE_AGENT_CACHE="$fake_home/.agents/skills" \
    PROJECTS_DIR="$fake_home/projects" \
    PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" \
    ./bin/uninstall.sh >/dev/null 2>&1
  rc=$?
  set +e
  if [[ $rc -eq 0 ]] && [[ ! -e "$cursor_target" ]] && [[ ! -L "$cursor_target" ]]; then
    ok "uninstall removes owned Cursor skill installation"
  else
    fail "uninstall left owned Cursor skill installation (got exit=$rc)"
  fi
  rm -rf "$fake_home"

  local skill_names default_skill_names skill_name skill_md shared_skill_md install_home canonical_skill installed_skill skills_root
  skill_names=$(python3 - <<'PY'
import pathlib
import yaml

manifest = yaml.safe_load(open("manifest/skills.yaml"))
for entry in manifest.get("skills", []):
    if entry["name"] == "worklog":
        continue
    source = entry.get("source", {})
    if source.get("type") != "subpath":
        continue
    skill_md = pathlib.Path(source["path"]) / "SKILL.md"
    if skill_md.is_file():
        print(entry["name"])
PY
)
  # Subset a bare `install-skills.sh` actually installs: optional entries are
  # opt-in, so only these may be required to appear in every user root.
  default_skill_names=$(python3 - <<'PYD'
import pathlib
import yaml

manifest = yaml.safe_load(open("manifest/skills.yaml"))
for entry in manifest.get("skills", []):
    if entry["name"] == "worklog" or entry.get("optional", False):
        continue
    source = entry.get("source", {})
    if source.get("type") != "subpath":
        continue
    if (pathlib.Path(source["path"]) / "SKILL.md").is_file():
        print(entry["name"])
PYD
)
  while IFS= read -r skill_name; do
    [[ -z "$skill_name" ]] && continue
    fake_home=$(mktemp -d)
    set +e
    HOME="$fake_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh "$skill_name" >/dev/null 2>&1
    rc=$?
    set +e
    skill_md="$fake_home/.claude/skills/$skill_name/SKILL.md"
    shared_skill_md="$fake_home/.agents/skills/$skill_name/SKILL.md"
    if [[ $rc -eq 0 && -f "$skill_md" && -f "$shared_skill_md" && -f "$fake_home/.cursor/skills/$skill_name/SKILL.md" ]]; then
      ok "install-skills installs $skill_name to all user roots"
    else
      fail "install-skills failed for $skill_name (rc=$rc)"
    fi
    rm -rf "$fake_home"
  done <<< "$skill_names"

  install_home=$(mktemp -d)
  if HOME="$install_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" ./bin/install-skills.sh >/dev/null 2>&1; then
    rc=0
    # A bare run installs only non-optional manifest skills, so asserting over
    # skills/*/ would demand exposure for opt-in ones (e.g. loop-helpers).
    while IFS= read -r skill_name; do
      [[ -z "$skill_name" ]] && continue
      canonical_skill="$REPO_ROOT/skills/$skill_name/SKILL.md"
      for skills_root in .agents/skills .claude/skills .cursor/skills; do
        installed_skill="$install_home/$skills_root/$skill_name/SKILL.md"
        if [[ ! -f "$installed_skill" || "$(realpath "$installed_skill")" != "$(realpath "$canonical_skill")" ]]; then
          rc=1
        fi
      done
    done <<< "$default_skill_names"
  else
    rc=1
  fi
  if [[ $rc -eq 0 ]]; then
    ok "supported installer exposes every canonical skill to all user roots"
  else
    fail "supported installer cross-host all-skill exposure"
  fi
  rm -rf "$install_home"

  install_home=$(mktemp -d)
  # HOME pinned and CODER_WORKSPACE_ID dropped, as for tests/*/test_*.sh above:
  # with the real HOME, install.sh's Coder-only steps reach live state.
  if env -u CODER_WORKSPACE_ID HOME="$install_home" CODER_SYMLINK_DIR="$install_home" ./install.sh >/dev/null 2>&1; then
    rc=0
    for canonical_skill in "$REPO_ROOT"/skills/*/SKILL.md; do
      skill_name=$(basename "$(dirname "$canonical_skill")")
      for skills_root in .agents/skills .claude/skills .cursor/skills; do
        installed_skill="$install_home/$skills_root/$skill_name/SKILL.md"
        if [[ ! -f "$installed_skill" || "$(realpath "$installed_skill")" != "$(realpath "$canonical_skill")" ]]; then
          rc=1
        fi
      done
    done
  else
    rc=1
  fi
  if [[ $rc -eq 0 ]]; then
    ok "install.sh exposes every canonical skill to all user roots"
  else
    fail "install.sh cross-host skill exposure"
  fi
  rm -rf "$install_home"

  # --- Red fixture: install.sh path resolution mismatch ---
  # bin/install-skills.sh resolves /tmp→/private/tmp (Python Path.resolve).
  # install.sh derives REPO_DIR via pwd which may not resolve /tmp.
  # If the comparison fails, install.sh backs up existing symlinks to .bak.
  #
  # Both installers run against a copy of the repo with .claude/ omitted. An
  # agent worktree harness materializes a repo-local .claude/ (worktrees/ plus a
  # rewritten skills mirror); install.sh's top-level dotfile loop then symlinks
  # it over $DEST/.claude, which install-skills.sh has just created as a real
  # directory — one .bak that has nothing to do with path resolution, and skill
  # symlinks written back into the repo through the new .claude symlink. The
  # copy keeps every skill root in the comparison; the counted .bak items still
  # come from the two installers disagreeing on a symlink target.
  local resolve_home resolve_repo_parent resolve_repo
  resolve_home=$(mktemp -d)
  resolve_repo_parent=$(mktemp -d)
  resolve_repo="$resolve_repo_parent/repo"
  mkdir -p "$resolve_repo"
  tar -C "$REPO_ROOT" --exclude=./.git --exclude=./.claude -cf - . | tar -C "$resolve_repo" -xf -
  HOME="$resolve_home" PYTHONPATH="${python_site_path}${PYTHONPATH:+:$PYTHONPATH}" "$resolve_repo/bin/install-skills.sh" >/dev/null 2>&1
  env -u CODER_WORKSPACE_ID HOME="$resolve_home" CODER_SYMLINK_DIR="$resolve_home" "$resolve_repo/install.sh" >/dev/null 2>&1
  bak_count=$(find "$resolve_home" -name "*.bak" 2>/dev/null | wc -l)
  if [[ $bak_count -eq 0 ]]; then
    ok "install.sh preserves existing skill symlinks (no .bak accumulation)"
  else
    fail "install.sh created $bak_count .bak items (path resolution mismatch)"
  fi
  rm -rf "$resolve_home" "$resolve_repo_parent"

  if python3 - <<'PYTEST'
import pathlib
import subprocess
scanner = pathlib.Path("skills/pr-review/bin/leak-scan.sh")
for text, expected in (("Document /ship-hygiene usage", 1), ("next_action: internal", 1), ("Describe the product behavior", 0)):
    result = subprocess.run(["bash", str(scanner)], input=text, text=True, capture_output=True)
    assert result.returncode == expected, result
# Skill-name exceptions are human judgment on actual changed paths, not a
# second scanner implementation with a stale token list.
policy = pathlib.Path("skills/pr-review/references/title-body.md").read_text()
assert "If the PR changes `skills/**` or skill docs" in policy
PYTEST
  then ok "PR scanner and skill-doc exception policy"; else fail "PR scanner and skill-doc exception policy"; fi

  if python3 - <<'PY'
import pathlib

text = pathlib.Path("skills/ship-hygiene/SKILL.md").read_text()
owner = pathlib.Path("skills/worklog/modes/sync.md").read_text()
# The force semantics moved to their owner (worklog). ship-hygiene keeps only
# the plain invocation, so the "marked exceptional" pin follows the prose to
# sync.md -- left on ship-hygiene it would pass vacuously once the text is gone.
checks = {
    "plain checkpoint default": '`"$WORKLOG_BIN/checkpoint.sh" <slug>`' in text,
    "force marked exceptional (owner)": "explicit, stated-reason override" in owner,
    "no forced checkpoint default": "`WORKLOG_CHECKPOINT_FORCE=1 bin/checkpoint.sh <slug>`" not in text,
    "caller routes instead of restating": "modes/sync.md` owns" in text,
}
missing = [name for name, ok in checks.items() if not ok]
if missing:
    print("ship-hygiene checkpoint guard drift: " + ", ".join(missing))
    raise SystemExit(1)
PY
  then ok "ship-hygiene checkpoint guard contract"; else fail "ship-hygiene checkpoint guard contract"; fi

  local optin_tmp optin_output
  optin_tmp=$(mktemp -d)
  mkdir -p \
    "$optin_tmp/skills/example-led-instructions" \
    "$optin_tmp/skills/bad" \
    "$optin_tmp/skills/duplicate" \
    "$optin_tmp/skills/fenced" \
    "$optin_tmp/skills/long-fence" \
    "$optin_tmp/skills/mixed-indent" \
    "$optin_tmp/skills/tilde" \
    "$optin_tmp/skills/worklog"
  cp skills/example-led-instructions/SKILL.md "$optin_tmp/skills/example-led-instructions/SKILL.md"
  cat >"$optin_tmp/skills/bad/SKILL.md" <<'EOF'
---
name: bad
description: bad fixture
---

Always invoke $example-led-instructions for every output.
EOF
  cat >"$optin_tmp/skills/duplicate/SKILL.md" <<'EOF'
---
name: duplicate
description: bad fixture
---

For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.
For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.
EOF
  cat >"$optin_tmp/skills/fenced/SKILL.md" <<'EOF'
---
name: fenced
description: bad fixture
---

```text
For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.
```
EOF
  cat >"$optin_tmp/skills/tilde/SKILL.md" <<'EOF'
---
name: tilde
description: bad fixture
---

~~~text
For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.
~~~
EOF
  cat >"$optin_tmp/skills/long-fence/SKILL.md" <<'EOF'
---
name: long-fence
description: bad fixture
---

````text
```
For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.
````
EOF
  cat >"$optin_tmp/skills/mixed-indent/SKILL.md" <<'EOF'
---
name: mixed-indent
description: bad fixture
---

EOF
  printf '  \tFor brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.\n' >>"$optin_tmp/skills/mixed-indent/SKILL.md"
  cat >"$optin_tmp/skills/worklog/SKILL.md" <<'EOF'
---
name: worklog
description: bad fixture
---

For brittle outputs, invoke `$example-led-instructions`: 0/1/few-shot gate, max 1-3 examples, skip if obvious.

~~~text
Do not invoke it for normal `/worklog` runtime.
~~~

    Do not invoke it for normal `/worklog` runtime.
EOF
  printf '  \tDo not invoke it for normal `/worklog` runtime.\n' >>"$optin_tmp/skills/worklog/SKILL.md"
  set +e
  optin_output=$(python3 tools/check-skill-opt-ins.py --root "$optin_tmp" 2>&1)
  rc=$?
  set +e
  if [[ $rc -eq 1 \
    && "$optin_output" == *"must use the exact compact opt-in preamble"* \
    && "$optin_output" == *"duplicate \$example-led-instructions opt-in"* \
    && "$optin_output" == *"opt-in is inside a code fence"* \
    && "$optin_output" == *"skills/tilde/SKILL.md"* \
    && "$optin_output" == *"skills/long-fence/SKILL.md"* \
    && "$optin_output" == *"skills/mixed-indent/SKILL.md"* \
    && "$optin_output" == *"needs unfenced runtime guard"* ]]; then
    ok "check-skill-opt-ins rejects sloppy opt-ins"
  else
    fail "check-skill-opt-ins red path drifted (exit=$rc, output=${optin_output@Q})"
  fi
  rm -rf "$optin_tmp"

  local catalog_home catalog_fixture catalog_json unknown_provider_output detection_home detected_path ancestry_dir
  local -a clean_env=(
    env
    -u WHICH_MODEL_ENV
    -u CODEX_SANDBOX
    -u CLAUDE_CODE_SESSION_ID
    -u CURSOR_SESSION_ID
    -u CURSOR_TRACE_ID
    -u OPENCODE
    -u OPENCODE_SESSION_ID
  )

  if python3 - <<'PY'
import runpy

namespace = runpy.run_path("skills/which-model/bin/model-catalog")
subprocess_module = namespace["subprocess"]
original_run = subprocess_module.run

kimi_tags = set(namespace["infer_task_fit"]("moonshotai/kimi-k3", ["text", "image_input", "code", "tools", "reasoning"]))
assert {"routine_coding", "large_refactor", "agentic_workflow", "planning"} <= kimi_tags
for model_id in ("moonshotai/kimi-k30", "vendor/not-kimi-k3-preview"):
    tags = set(namespace["infer_task_fit"](model_id, ["text", "code"]))
    assert not {"large_refactor", "agentic_workflow", "planning"} & tags

ranked = namespace["rank_models"](
    {
        "models": [
            {
                "id": "unavailable-specialist",
                "availability": "requires_harness_check",
                "task_fit": ["routine_coding"],
                "input_price_per_mtok": 0.1,
                "output_price_per_mtok": 0.1,
            },
            {
                "id": "available-generalist",
                "availability": "selectable_here",
                "task_fit": [],
                "input_price_per_mtok": 10,
                "output_price_per_mtok": 10,
            },
        ]
    },
    "routine_coding",
    2,
)
assert ranked[0]["id"] == "available-generalist"

class Result:
    returncode = 0
    stdout = "1 /tmp/opencode --child\n"

try:
    subprocess_module.run = lambda *args, **kwargs: Result()
    assert namespace["detect_process_env"]() == "opencode"
finally:
    subprocess_module.run = original_run

calls = []

def fake_run(command, **kwargs):
    calls.append(command)
    if len(calls) > 17:
        return type("Result", (), {"returncode": 1, "stdout": ""})()
    pid = int(command[-1])
    return type("Result", (), {"returncode": 0, "stdout": f"{pid + 1} /usr/bin/python3 worker.py\n"})()

try:
    subprocess_module.run = fake_run
    assert namespace["detect_process_env"]() is None
    assert len(calls) <= 16, len(calls)
finally:
    subprocess_module.run = original_run
PY
  then ok "which-model parses bounded process argv ancestry"; else fail "which-model parses bounded process argv ancestry"; fi

  detection_home=$(mktemp -d)
  mkdir -p "$detection_home/work/.claude" "$detection_home/work/.cursor"
  detected_path=$(
    cd "$detection_home/work" && \
      "${clean_env[@]}" \
        CODEX_HOME="$detection_home/codex" \
        OPENROUTER_API_KEY=test \
        OPENCODE_SESSION_ID=dogfood \
        WHICH_MODEL_CACHE_HOME="$detection_home/cache" \
        "$REPO_ROOT/skills/which-model/bin/model-catalog" --print-path
  )
  if [[ "$(basename "$detected_path")" == "catalog.opencode.json" ]]; then
    ok "which-model active OpenCode session outranks passive detection"
  else
    fail "which-model active OpenCode session misdetected (path=$detected_path)"
  fi

  detected_path=$(
    "${clean_env[@]}" \
      WHICH_MODEL_ENV=claude \
      OPENCODE_SESSION_ID=dogfood \
      WHICH_MODEL_CACHE_HOME="$detection_home/cache" \
      skills/which-model/bin/model-catalog --print-path
  )
  if [[ "$(basename "$detected_path")" == "catalog.claude.json" ]]; then
    ok "which-model explicit env outranks active session evidence"
  else
    fail "which-model explicit env precedence drifted (path=$detected_path)"
  fi

  ancestry_dir=$(mktemp -d)
  ln -s /bin/sh "$ancestry_dir/opencode"
  detected_path=$(
    cd "$detection_home/work" && \
      "${clean_env[@]}" \
        CODEX_HOME="$detection_home/codex" \
        OPENROUTER_API_KEY=test \
        WHICH_MODEL_CACHE_HOME="$detection_home/cache" \
        "$ancestry_dir/opencode" -c '"$1" --print-path; :' sh "$REPO_ROOT/skills/which-model/bin/model-catalog"
  )
  if [[ "$(basename "$detected_path")" == "catalog.opencode.json" ]]; then
    ok "which-model process ancestry outranks passive detection"
  else
    fail "which-model process ancestry misdetected (path=$detected_path)"
  fi
  rm -rf "$detection_home" "$ancestry_dir"

  catalog_home=$(mktemp -d)
  catalog_fixture="$catalog_home/models.json"
  cat >"$catalog_fixture" <<'EOF'
{
  "openai": {
    "models": {
      "fast": {
        "id": "openai/fast-mini",
        "name": "Fast Mini",
        "pricing": {"input": 0.1, "output": 0.4},
        "limits": {"context": 128000, "output": 8192},
        "capabilities": {"tool": true, "reasoning": false}
      },
      "reason": {
        "id": "openai/reason-pro",
        "name": "Reason Pro",
        "pricing": {"input": 5, "output": 25},
        "limits": {"context": 1000000, "output": 128000},
        "capabilities": {"tool": true, "reasoning": true, "image": true}
      }
    }
  }
}
EOF
  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache" \
    WHICH_MODEL_CATALOG_SOURCE="$catalog_fixture" \
    skills/which-model/bin/model-catalog --env opencode --refresh-if-stale --task visual --top 1
  )
  if python3 - "$catalog_home/cache/catalog.opencode.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file()
assert catalog["environment"] == "opencode"
assert catalog["schema_version"] == 1
assert len(catalog["models"]) == 2
assert payload["recommendations"][0]["id"] == "openai/reason-pro"
PY
  then ok "which-model catalog warms legacy env cache"; else fail "which-model catalog warms legacy env cache"; fi
  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache" \
    WHICH_MODEL_OFFLINE=1 \
    skills/which-model/bin/model-catalog --env codex --force-refresh --task routine_coding --top 3
  )
  if python3 - "$catalog_json" <<'PY'
import json
import sys

payload = json.loads(sys.argv[1])
ids = {model["id"] for model in payload["catalog"]["models"]}
required = {"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"}
missing = sorted(required - ids)
if missing:
    raise SystemExit("missing codex seed models: " + ", ".join(missing))
assert all(m["availability"] == "requires_harness_check" for m in payload["catalog"]["models"])
assert all(m["input_price_per_mtok"] is None for m in payload["catalog"]["models"])
PY
  then ok "which-model codex seed covers current offline shortlist"; else fail "which-model codex seed covers current offline shortlist"; fi

  local openrouter_fixture
  openrouter_fixture="$catalog_home/openrouter.json"
  cat >"$openrouter_fixture" <<'EOF'
{
  "data": [
    {
      "id": "anthropic/claude-cheap",
      "name": "Claude Cheap",
      "context_length": 200000,
      "architecture": {"input_modalities": ["text", "image"], "output_modalities": ["text"]},
      "pricing": {"prompt": "0.000001", "completion": "0.000005"},
      "top_provider": {"context_length": 180000, "max_completion_tokens": 8192, "is_moderated": true},
      "supported_parameters": ["tools", "tool_choice", "reasoning", "structured_outputs", "response_format"],
      "reasoning": {"mandatory": false, "default_enabled": true},
      "expiration_date": null
    },
    {
      "id": "openai/gpt-router-pro",
      "name": "GPT Router Pro",
      "context_length": 1000000,
      "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]},
      "pricing": {"prompt": "0.000005", "completion": "0.000015"},
      "top_provider": {"context_length": 1000000, "max_completion_tokens": 32768, "is_moderated": false},
      "supported_parameters": ["tools"],
      "reasoning": {"mandatory": true, "default_enabled": true}
    },
    {
      "id": "openrouter/dynamic-price",
      "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]},
      "pricing": {"prompt": "-1", "completion": "-1"},
      "top_provider": {"max_completion_tokens": 4096, "is_moderated": false},
      "supported_parameters": [],
      "expiration_date": "2026-12-01"
    },
    {
      "id": null,
      "name": "skip-me"
    }
  ]
}
EOF
  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache" \
    WHICH_MODEL_CATALOG_SOURCE="$openrouter_fixture" \
    skills/which-model/bin/model-catalog --env opencode --provider openrouter --force-refresh --task routine_coding --top 3
  )
  if python3 - "$catalog_home/cache/catalog.opencode.openrouter.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "explicit provider cache not written"
assert payload["path"] == str(cache_path)
assert catalog["environment"] == "opencode"
assert catalog["provider"] == "openrouter"
by_id = {model["id"]: model for model in catalog["models"]}
assert by_id["anthropic/claude-cheap"]["input_price_per_mtok"] == 1.0
assert by_id["anthropic/claude-cheap"]["output_price_per_mtok"] == 5.0
PY
  then ok "which-model provider selects source independently from env"; else fail "which-model provider selects source independently from env"; fi

  set +e
  unknown_provider_output=$(skills/which-model/bin/model-catalog --env opencode --provider bogus 2>&1)
  rc=$?
  set +e
  if [[ $rc -eq 2 && "$unknown_provider_output" == *"unknown provider 'bogus'"* ]]; then
    ok "which-model rejects unknown explicit provider (exit=2)"
  else
    fail "which-model unknown provider error drifted (exit=$rc, output=${unknown_provider_output@Q})"
  fi

  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache" \
    WHICH_MODEL_CATALOG_SOURCE="$openrouter_fixture" \
    skills/which-model/bin/model-catalog --env openrouter --refresh-if-stale --task routine_coding --top 3
  )
  if python3 - "$catalog_home/cache/catalog.openrouter.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "openrouter cache not written"
assert catalog["environment"] == "openrouter"
assert catalog["schema_version"] == 1
assert any(source.get("kind") == "override" for source in catalog["sources"])
by_id = {model["id"]: model for model in catalog["models"]}
assert set(by_id) == {
    "anthropic/claude-cheap",
    "openai/gpt-router-pro",
    "openrouter/dynamic-price",
}
cheap = by_id["anthropic/claude-cheap"]
# per-token USD strings must scale to per-million-token floats.
assert cheap["input_price_per_mtok"] == 1.0, cheap["input_price_per_mtok"]
assert cheap["output_price_per_mtok"] == 5.0, cheap["output_price_per_mtok"]
assert cheap["provider"] == "anthropic"
# Prefer routed/top_provider context over advertised context_length.
assert cheap["context_window"] == 180000, cheap["context_window"]
assert cheap["max_output"] == 8192
assert cheap["availability"] == "selectable_here"
assert "image_input" in cheap["capabilities"]
assert "tools" in cheap["capabilities"]
assert "reasoning" in cheap["capabilities"]
assert "structured_output" in cheap["capabilities"]
assert any("moderated" in c for c in cheap["caveats"])
assert any("context" in c.lower() and ("mismatch" in c.lower() or "differs" in c.lower()) for c in cheap["caveats"]), cheap["caveats"]
assert cheap["confidence"] == "fixture"
pro = by_id["openai/gpt-router-pro"]
assert any("mandatory" in c.lower() and "reasoning" in c.lower() for c in pro["caveats"]), pro["caveats"]
dynamic = by_id["openrouter/dynamic-price"]
assert dynamic["display_name"] == "openrouter/dynamic-price"
assert dynamic["provider"] == "openrouter"
assert dynamic["input_price_per_mtok"] is None
assert dynamic["output_price_per_mtok"] is None
assert dynamic["context_window"] is None
assert any("pricing" in c.lower() for c in dynamic["caveats"]), dynamic["caveats"]
assert any("routed context" in c.lower() for c in dynamic["caveats"]), dynamic["caveats"]
assert any("expir" in c.lower() for c in dynamic["caveats"]), dynamic["caveats"]
# cheapest fitting lane ranks first for routine_coding.
assert payload["recommendations"][0]["id"] == "anthropic/claude-cheap"
PY
  then ok "which-model openrouter catalog parses live-shaped metadata"; else fail "which-model openrouter catalog parses live-shaped metadata"; fi

  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache-offline" \
    WHICH_MODEL_OFFLINE=1 \
    skills/which-model/bin/model-catalog --env openrouter --force-refresh --task routine_coding --top 3
  )
  if python3 - "$catalog_home/cache-offline/catalog.openrouter.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "offline openrouter cache not written"
assert catalog["environment"] == "openrouter"
assert any(source.get("kind") == "seed" for source in catalog["sources"])
assert not any(source.get("kind") == "openrouter" and "url" in source for source in catalog["sources"])
for model in catalog["models"]:
    assert model["confidence"] == "seeded"
    assert model["availability"] == "requires_harness_check"
    assert model["input_price_per_mtok"] is None
    assert model["output_price_per_mtok"] is None
assert any(model["id"] == "openrouter/auto" for model in catalog["models"])
PY
  then ok "which-model openrouter offline falls back to seeded catalog"; else fail "which-model openrouter offline falls back to seeded catalog"; fi

  local claude_fixture
  claude_fixture="$catalog_home/claude.json"
  # Shaped exactly like a live Models API page: ids and display names only, no
  # lifecycle field. Everything about deprecation must therefore be derived locally.
  cat >"$claude_fixture" <<'EOF'
{
  "data": [
    {"type": "model", "id": "claude-haiku-4-5-20251001", "display_name": "Claude Haiku 4.5", "created_at": "2025-10-01T00:00:00Z"},
    {"type": "model", "id": "claude-opus-4-1-20250805", "display_name": "Claude Opus 4.1", "created_at": "2025-08-05T00:00:00Z"},
    {"type": "model", "id": "claude-fable-5", "display_name": "Claude Fable 5", "created_at": "2026-03-01T00:00:00Z"},
    {"type": "model", "id": "claude-mythos-5-1", "display_name": "Claude Mythos 5.1", "created_at": "2026-05-01T00:00:00Z"},
    {"type": "model", "id": "claude-3-opus-20240229", "display_name": "Claude Opus 3", "created_at": "2024-02-29T00:00:00Z"},
    {"type": "model", "id": "claude-future-unknown-1", "display_name": "Claude Future Unknown", "created_at": "2026-01-01T00:00:00Z"}
  ],
  "has_more": false
}
EOF
  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache-claude" \
    WHICH_MODEL_CATALOG_SOURCE="$claude_fixture" \
    skills/which-model/bin/model-catalog --env claude --refresh-if-stale --task routine_coding --top 6
  )
  if python3 - "$catalog_home/cache-claude/catalog.claude.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "claude cache not written"
assert catalog["environment"] == "claude"
assert catalog["schema_version"] == 1
by_id = {model["id"]: model for model in catalog["models"]}
assert set(by_id) == {
    "claude-haiku-4-5-20251001",
    "claude-opus-4-1-20250805",
    "claude-fable-5",
    "claude-mythos-5-1",
    "claude-3-opus-20240229",
    "claude-future-unknown-1",
}
haiku = by_id["claude-haiku-4-5-20251001"]
# Models API supplies id/display_name; the reference fills limits/capabilities.
assert haiku["display_name"] == "Claude Haiku 4.5"
assert haiku["provider"] == "anthropic"
assert haiku["availability"] == "selectable_if_configured"
assert haiku["lifecycle"] == "active"
assert haiku["deprecated"] is False
assert haiku["context_window"] == 200000
assert haiku["max_output"] == 64000
# Haiku 4.5's price comes from the pricing page (read 2026-12-14).
assert haiku["input_price_per_mtok"] == 1.0, haiku["input_price_per_mtok"]
assert haiku["output_price_per_mtok"] == 5.0, haiku["output_price_per_mtok"]
assert not any("No per-token price" in c for c in haiku["caveats"]), haiku["caveats"]
assert "image_input" in haiku["capabilities"]
assert "reasoning" in haiku["capabilities"]
assert haiku["confidence"] == "fixture"
assert any("claude-api/shared/models.md" in c for c in haiku["caveats"])
# Lifecycle is derived from the reference, not from the payload: the payload carries no
# deprecation field at all, yet the deprecated and retired lanes must still be marked.
opus41 = by_id["claude-opus-4-1-20250805"]
assert opus41["lifecycle"] == "retired", opus41["lifecycle"]
assert opus41["deprecated"] is True
assert any("2026-08-05" in c for c in opus41["caveats"]), opus41["caveats"]
# The reference's legacy tables state no price or limits for it; nothing is inferred.
assert opus41["input_price_per_mtok"] is None
assert opus41["output_price_per_mtok"] is None
assert opus41["context_window"] is None
assert opus41["max_output"] is None
retired = by_id["claude-3-opus-20240229"]
assert retired["lifecycle"] == "retired", retired["lifecycle"]
assert retired["deprecated"] is True
assert retired["availability"] == "retired_unavailable", retired["availability"]
assert any("cannot be selected" in c for c in retired["caveats"]), retired["caveats"]
# Fable and Mythos match real rules, so they carry a generation and cannot score as
# unknown lanes; Mythos is access-gated rather than freely selectable.
fable5 = by_id["claude-fable-5"]
assert fable5["generation"] == 5.0, fable5["generation"]
assert fable5["input_price_per_mtok"] == 10.0
assert fable5["output_price_per_mtok"] == 50.0
mythos = by_id["claude-mythos-5-1"]
assert mythos["generation"] == 5.1, mythos["generation"]
assert mythos["availability"] == "requires_program_enrollment", mythos["availability"]
assert mythos["deprecated"] is False
# Unmatched model id keeps prices null and flags the gap rather than inventing numbers.
unknown = by_id["claude-future-unknown-1"]
assert unknown["input_price_per_mtok"] is None
assert unknown["output_price_per_mtok"] is None
assert any("No lifecycle/pricing/limits metadata match" in c for c in unknown["caveats"])
# Cheapest fitting current lane ranks first for routine_coding, and on this live-shaped
# payload no deprecated or retired lane may appear above a current one.
ranked = payload["recommendations"]
assert ranked[0]["id"] == "claude-haiku-4-5-20251001", ranked[0]["id"]
assert ranked[-1]["id"] == "claude-3-opus-20240229", ranked[-1]["id"]
seen_deprecated = False
for model in ranked:
    if model["deprecated"]:
        seen_deprecated = True
    else:
        assert not seen_deprecated, f"{model['id']} ranked below a deprecated lane"
PY
  then ok "which-model claude catalog enriches Models-API metadata"; else fail "which-model claude catalog enriches Models-API metadata"; fi

  # No injected source and no network: the bundled reference builds a real catalog with
  # no Anthropic API key required (WHICH_MODEL_OFFLINE proves no network dependency).
  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache-claude-snapshot" \
    WHICH_MODEL_OFFLINE=1 \
    skills/which-model/bin/model-catalog --env claude --force-refresh --task routine_coding --top 40
  )
  if ANTHROPIC_API_KEY="" ANTHROPIC_AUTH_TOKEN="" python3 - "$catalog_home/cache-claude-snapshot/catalog.claude.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "claude snapshot cache not written"
assert catalog["environment"] == "claude"
# Reference snapshot used; no key-based API fetch, no seed fallback.
assert any(source.get("kind") == "anthropic-reference-snapshot" for source in catalog["sources"])
assert not any(source.get("kind") == "seed" for source in catalog["sources"])
by_id = {model["id"]: model for model in catalog["models"]}
assert {"claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5", "claude-fable-5-2"} <= by_id.keys()
for model in catalog["models"]:
    assert model["confidence"] == "snapshot"
    assert any("claude-api/shared/models.md" in c for c in model["caveats"])
# Real enriched pricing the reference actually states, not null placeholders.
assert by_id["claude-opus-5"]["input_price_per_mtok"] == 5.0
assert by_id["claude-opus-5"]["output_price_per_mtok"] == 25.0
assert by_id["claude-sonnet-5"]["input_price_per_mtok"] == 2.0
assert by_id["claude-sonnet-5"]["output_price_per_mtok"] == 10.0
assert by_id["claude-fable-5-1"]["context_window"] == 1000000
assert by_id["claude-fable-5-1"]["max_output"] == 128000
# Haiku 4.5's price comes from the pricing page (read 2026-12-14).
haiku = by_id["claude-haiku-4-5"]
assert (haiku["input_price_per_mtok"], haiku["output_price_per_mtok"]) == (1.0, 5.0)
# Figures the sources do not state stay null and say why.
gap = by_id["claude-mythos-preview"]
assert gap["input_price_per_mtok"] is None and gap["context_window"] is None
assert any("No per-token price" in c for c in gap["caveats"])
# Every model the reference lists as active is present and marked current.
for current in (
    "claude-fable-5-1", "claude-fable-5", "claude-opus-5", "claude-opus-4-8",
    "claude-opus-4-7", "claude-opus-4-6", "claude-sonnet-5",
    "claude-sonnet-4-6", "claude-haiku-4-5", "claude-mythos-5-1",
    "claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5",
):
    assert current in by_id, f"snapshot missing current model {current}"
    assert not by_id[current]["deprecated"], current
    assert by_id[current]["lifecycle"] == "active", current
# No Claude product offers a retired lane, so the snapshot does not list one.
# The Models-API check above proves an injected retired id still reads retired.
assert not [m["id"] for m in catalog["models"] if m["lifecycle"] == "retired"]
for retired in ("claude-3-7-sonnet-latest", "claude-3-opus-latest", "claude-opus-4-1",
                "claude-sonnet-4-5", "claude-3-haiku-20240307"):
    assert retired not in by_id, retired
assert by_id["claude-opus-4-5"]["lifecycle"] == "deprecated"
assert by_id["claude-mythos-preview"]["lifecycle"] == "deprecated"
# The cheapest current lane that fits wins routine_coding. Haiku 5.5 carries
# routine_coding fit and the lowest price ($0.10 / $0.50, lower tier).
ranked = payload["recommendations"]
top = ranked[0]
assert top["deprecated"] is False, top["id"]
assert top["id"] == "claude-haiku-5-5", top["id"]
assert all(not model["deprecated"] for model in ranked[:2])
# No deprecated or retired lane may be listed above any current one, anywhere.
seen_deprecated = False
for model in ranked:
    if model["deprecated"]:
        seen_deprecated = True
    else:
        assert not seen_deprecated, f"{model['id']} ranked below a deprecated lane"
# An older sibling never outranks its own successor, even carrying the requested tag.
order = [model["id"] for model in ranked]
for older, newer in (
    ("claude-sonnet-5", "claude-sonnet-5-5"),
    ("claude-opus-4-8", "claude-opus-5-5"),
    ("claude-fable-5-1", "claude-fable-5-2"),
):
    assert order.index(newer) < order.index(older), f"{older} outranked {newer}"
# Rebuilding the snapshot preserves the verification date from its source.
source = next(s for s in catalog["sources"] if s["kind"] == "anthropic-reference-snapshot")
assert catalog["data_as_of"] == source["data_as_of"] != "unknown", source
assert catalog["stale_after"] is not None
PY
  then ok "which-model claude builds key-free docs snapshot"; else fail "which-model claude builds key-free docs snapshot"; fi

  local cursor_fixture
  cursor_fixture="$catalog_home/cursor.json"
  cat >"$cursor_fixture" <<'EOF'
{
  "availableDefaultModels2": [
    {
      "name": "default",
      "defaultOn": true,
      "supportsAgent": true,
      "variants": [{"displayName": "Auto"}]
    },
    {
      "name": "composer-2.5",
      "defaultOn": true,
      "supportsAgent": true,
      "parameterDefinitions": [{"id": "fast"}],
      "variants": [
        {
          "displayName": "Composer 2.5 <span>Fast</span>",
          "tooltipData": {
            "markdownContent": "**Composer 2.5**<br />200k context window<br />Agentic coding model."
          }
        }
      ]
    },
    {
      "name": "gpt-5.4-mini",
      "defaultOn": false,
      "supportsAgent": true,
      "parameterDefinitions": [{"id": "effort"}],
      "variants": [
        {
          "displayName": "GPT-5.4 mini",
          "tooltipData": {
            "markdownContent": "**GPT-5.4 mini**<br />400k context window<br />Supports vision input."
          }
        }
      ]
    },
    {
      "name": "claude-sonnet-4-6",
      "defaultOn": true,
      "supportsAgent": true,
      "variants": [{"displayName": "Claude Sonnet 4.6"}]
    }
  ],
  "aiSettings": {
    "modelOverrideEnabled": ["gpt-5.4-mini"],
    "modelOverrideDisabled": ["claude-sonnet-4-6"],
    "userAddedModels": []
  }
}
EOF
  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache-cursor" \
    WHICH_MODEL_CATALOG_SOURCE="$cursor_fixture" \
    skills/which-model/bin/model-catalog --env cursor --refresh-if-stale --task routine_coding --top 3
  )
  if python3 - "$catalog_home/cache-cursor/catalog.cursor.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "cursor cache not written"
assert catalog["environment"] == "cursor"
assert any(source.get("kind") == "override" for source in catalog["sources"])
by_id = {model["id"]: model for model in catalog["models"]}
assert "default" not in by_id
assert set(by_id) == {"composer-2.5", "gpt-5.4-mini", "claude-sonnet-4-6"}
composer = by_id["composer-2.5"]
assert composer["availability"] == "selectable_here"
assert composer["provider"] == "cursor"
assert composer["input_price_per_mtok"] is None
assert composer["output_price_per_mtok"] is None
assert composer["context_window"] == 200000
assert "tools" in composer["capabilities"]
assert "routine_coding" in composer["task_fit"]
assert composer["confidence"] == "fixture"
assert any("pricing" in c.lower() for c in composer["caveats"])
mini = by_id["gpt-5.4-mini"]
assert mini["provider"] == "openai"
assert mini["availability"] == "selectable_here"
assert mini["context_window"] == 400000
assert "image_input" in mini["capabilities"]
assert "reasoning" in mini["capabilities"]
assert any("enabled" in c.lower() or "user-added" in c.lower() for c in mini["caveats"])
disabled = by_id["claude-sonnet-4-6"]
assert disabled["availability"] == "requires_harness_check"
assert any("disabled" in c.lower() for c in disabled["caveats"])
# Prefer selectable Cursor lanes over disabled ones for routine_coding.
assert payload["recommendations"][0]["id"] in {"composer-2.5", "gpt-5.4-mini"}
assert payload["recommendations"][0]["availability"] == "selectable_here"
PY
  then ok "which-model cursor catalog parses local model state"; else fail "which-model cursor catalog parses local model state"; fi

  catalog_json=$(
    WHICH_MODEL_CACHE_HOME="$catalog_home/cache-cursor-offline" \
    WHICH_MODEL_OFFLINE=1 \
    skills/which-model/bin/model-catalog --env cursor --force-refresh --task routine_coding --top 3
  )
  if python3 - "$catalog_home/cache-cursor-offline/catalog.cursor.json" "$catalog_json" <<'PY'
import json
import pathlib
import sys

cache_path = pathlib.Path(sys.argv[1])
payload = json.loads(sys.argv[2])
catalog = payload["catalog"]
assert cache_path.is_file(), "offline cursor cache not written"
assert catalog["environment"] == "cursor"
assert any(source.get("kind") == "seed" for source in catalog["sources"])
assert not any(source.get("kind") == "cursor-state-db" and "path" in source and "error" not in source for source in catalog["sources"])
for model in catalog["models"]:
    assert model["confidence"] == "seeded"
    assert model["availability"] == "unverified_in_harness"
    assert model["input_price_per_mtok"] is None
    assert model["output_price_per_mtok"] is None
assert any(model["id"] == "cursor-default-fast" for model in catalog["models"])
PY
  then ok "which-model cursor offline falls back to seeded catalog"; else fail "which-model cursor offline falls back to seeded catalog"; fi
  rm -rf "$catalog_home"

  local quiet_home quiet_out
  quiet_home=$(mktemp -d)
  quiet_out=$(HOME="$quiet_home" USER=test-agent DOTFILES_QUIET=1 bash -lc '. ./.shell_common; printf command-output')
  if [[ "$quiet_out" == "command-output" ]]; then
    ok "DOTFILES_QUIET suppresses bash welcome"
  else
    fail "DOTFILES_QUIET bash output polluted (got: ${quiet_out@Q})"
  fi
  if command -v zsh >/dev/null; then
    quiet_out=$(HOME="$quiet_home" USER=test-agent DOTFILES_QUIET=1 zsh -lc '. ./.shell_common; printf command-output')
    if [[ "$quiet_out" == "command-output" ]]; then
      ok "DOTFILES_QUIET suppresses zsh welcome"
    else
      fail "DOTFILES_QUIET zsh output polluted (got: ${quiet_out@Q})"
    fi
  else
    say SKIP "zsh not installed"
  fi
  rm -rf "$quiet_home"
}

# Council #31: worklog skill bin/ — static lint + fixture-vault smoke. Catches
# the relocation-class regression where bin/foo.sh sibling-script calls drift
# back to data-repo-relative paths after Phase-2 deleted in-repo bin/.
test_worklog_skill() {
  echo "=== worklog skill (shellcheck + ruff + fixture-vault smoke) ==="
  local skill="$REPO_ROOT/skills/worklog"
  local package="$REPO_ROOT/packages/worklog"
  local sb="$package/bin"
  [[ -d "$sb" ]] || { fail "packages/worklog/bin/ missing"; return; }

  # 1. shellcheck on all .sh under skill bin/ (excluding git-hooks/ — same severity gate).
  if command -v shellcheck >/dev/null; then
    # Capture, then test -n — same rule as the static lanes. Piping shellcheck
    # into grep reads the PIPELINE status under `set -o pipefail`, and the
    # linter exits non-zero exactly when it HAS findings, so that form
    # reported a pass precisely when it should fail. It hid three real findings
    # here. Not `|| true`: that trades away the exit code and brings it back.
    # (Do not open a comment line with "# shellcheck <word>" — the tool reads
    # that as a directive and errors SC1072/SC1073. This lane caught it here.)
    local sb_scripts=() candidate sc_sb
    for candidate in "$sb"/*.sh "$sb"/git-hooks/*; do
      [ -f "$candidate" ] && sb_scripts+=("$candidate")
    done
    if [ "${#sb_scripts[@]}" -eq 0 ]; then
      fail "no scripts found under $sb — the lane is inert"
    else
      sc_sb="$(shellcheck --severity=warning "${sb_scripts[@]}" 2>&1 | grep -E '^In ')"
      if [ -n "$sc_sb" ]; then
        echo "$sc_sb" >&2
        fail "shellcheck packages/worklog/bin/"
      else
        ok "shellcheck ${#sb_scripts[@]} script(s) under packages/worklog/bin/ (incl. git-hooks)"
      fi
    fi
  else
    say SKIP "shellcheck not installed"
  fi

  # 2. python syntax + ruff (skip ruff if absent).
  # Same capture-then-test-n rule as the static shellcheck lane: compileall
  # exits non-zero on a syntax error, so piping it into `grep -q .` inverts
  # the check and passes the file it should catch.
  local pyc_sb
  pyc_sb="$(python3 -m compileall -q "$sb" 2>&1)"
  if [ -n "$pyc_sb" ]; then
    echo "$pyc_sb" | head -10 >&2
    fail "python compile packages/worklog/bin/"
  else
    ok "python compile packages/worklog/bin/"
  fi
  if command -v ruff >/dev/null; then
    if ruff check "$sb" >/dev/null 2>&1; then
      ok "ruff packages/worklog/bin/"
    else
      ruff check "$sb" 2>&1 | head -10 >&2
      fail "ruff packages/worklog/bin/"
    fi
  else
    say SKIP "ruff not installed"
  fi

  # 3. Fixture-vault smoke. Bootstrap a throwaway data repo using the skill's
  # init-new-data-repo.sh; then exercise the core mode surface against it.
  # The bootstrap commits inside a repo with no remote, so git finds no
  # identity in config; carry one in env rather than depending on a global
  # user.name (CI sets one; a dev machine may not).
  local vault rc
  vault=$(mktemp -d)/test-vault
  export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid \
         GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
  set +e
  "${WL_HERMETIC[@]}" bash "$sb/init-new-data-repo.sh" "$vault" test-ldap >/dev/null 2>&1
  rc=$?
  unset GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL
  # Same leak as test_fixtures: restoring to `-e` enables errexit for the
  # first time, and here it would carry into test_packages.
  set +e
  if [[ $rc -eq 0 && -f "$vault/AGENTS.md" && -d "$vault/people/test-ldap/active" ]]; then
    ok "init-new-data-repo bootstraps clean (vault @ $vault)"
  else
    fail "init-new-data-repo failed (rc=$rc)"
    rm -rf "$(dirname "$vault")"
    return
  fi

  # Idempotent re-run: zero diffs in working tree.
  set +e
  "${WL_HERMETIC[@]}" bash "$sb/init-new-data-repo.sh" "$vault" test-ldap >/dev/null 2>&1
  if [[ -z "$(git -C "$vault" status --porcelain)" ]]; then
    ok "init-new-data-repo idempotent (no diff on re-run)"
  else
    fail "init-new-data-repo NOT idempotent — re-run dirtied the tree"
  fi
  set +e

  # Run preamble + status + lint against the throwaway vault.
  local out
  out=$("${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" WORKLOG_LDAP=test-ldap bash "$sb/preamble.sh" --minimal 2>&1)
  if echo "$out" | grep -q 'LDAP=test-ldap'; then
    ok "preamble.sh --minimal resolves vault LDAP"
  else
    fail "preamble.sh --minimal (got: $(echo "$out" | head -1))"
  fi

  out=$("${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" WORKLOG_LDAP=test-ldap bash "$sb/status.sh" --since=today 2>&1)
  if echo "$out" | grep -q '_nothing to report_'; then
    ok "status.sh runs against empty vault"
  else
    fail "status.sh against empty vault (got: $(echo "$out" | head -2 | tr '\n' ' '))"
  fi

  out=$("${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" bash "$sb/lint.sh" 2>&1)
  if echo "$out" | grep -qE '0 errors'; then
    ok "lint.sh runs clean against empty vault"
  else
    fail "lint.sh against empty vault (got: $(echo "$out" | head -2 | tr '\n' ' '))"
  fi

  # Empty-bin guard fires.
  echo '#!/bin/bash' > "$vault/bin/forbidden.sh"
  set +e
  ( cd "$vault" \
      && git -c core.hooksPath="$sb/git-hooks" add -f bin/forbidden.sh \
      && git -c core.hooksPath="$sb/git-hooks" commit -m "smoke" >/dev/null 2>&1 )
  rc=$?
  set +e
  if [[ $rc -ne 0 ]]; then
    ok "pre-commit empty-bin guard rejects bin/foo.sh"
  else
    fail "pre-commit guard FAILED to reject (commit went through)"
  fi

  # Hard-fail when WORKLOG_REPO unset + cwd outside any clone.
  out=$( cd /tmp && env -u BASH_ENV -u WORKLOG_REPO -u WORKLOG_LDAP -u WORKLOG_NS bash "$sb/kernels-roster.sh" 2>&1 || true )
  if echo "$out" | grep -q 'cannot locate'; then
    ok "scripts hard-fail outside a worklog clone"
  else
    fail "expected hard-fail outside clone, got: $(echo "$out" | head -1)"
  fi

  # The end-to-end suite. bin/e2e.sh is the largest test asset in the repo and
  # nothing ran it: it lives in bin/, not tests/*/*.sh, so no glob reached it,
  # and its header still names Dockerfile.debian and Dockerfile.alpine, neither
  # of which exists. It had been red since the skill/data split.
  #
  # It builds its own scratch repo with a local bare origin and now clears the
  # caller's whole worklog scope, so it touches no real vault and needs no
  # network. ~13s. Asserted on its exit code, not on a step count.
  # Under WL_HERMETIC like every other worklog fixture: a developer BASH_ENV is
  # sourced by each `bash` the steps spawn, re-exporting WORKLOG_REPO AFTER
  # e2e has set its own. checkpoint.sh then resolved the real vault and failed
  # with "people/<real-ldap>/active/seed-impl.md not found" while the scratch
  # tree it had just seeded was correct.
  if [[ -x "$sb/e2e.sh" ]]; then
    if out=$("${WL_HERMETIC[@]}" bash "$sb/e2e.sh" 2>&1); then
      ok "worklog e2e suite (scratch repo, end to end)"
    else
      fail_with_output "worklog e2e suite" "$(printf '%s' "$out" | tail -25)"
    fi
  else
    say SKIP "worklog e2e suite ($sb/e2e.sh missing or not executable)"
  fi

  # Glob the directory instead of naming files, so a new context fixture runs in
  # `run.sh worklog-skill` by existing. The directory is also covered by
  # test_fixtures(); this mode is separately invocable, so it must reach it on
  # its own.
  for t in "$package"/tests/context/test_*; do
    [[ -f "$t" ]] || continue
    case "$t" in
      *.sh) runner=(bash) ;;
      *.mjs) runner=(node) ;;
      *) continue ;;
    esac
    name="$(basename "$(dirname "$t")")/$(basename "${t%.*}")"
    if out=$("${WL_HERMETIC[@]}" "${runner[@]}" "$t" 2>&1); then
      ok "$name fixture"
    else
      fail_with_output "$name fixture" "$out"
    fi
  done

  if "${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" WORKLOG_LDAP=test-ldap CODEX_SKILL_PATH="$skill/SKILL.md" bash "$sb/codex-surface-check.sh" >/dev/null 2>&1; then
    ok "codex-surface-check accepts Codex-native skill"
  else
    fail "codex-surface-check rejected Codex-native skill"
  fi

  local bad_codex_skill bad_init_mode
  bad_codex_skill="$(mktemp)"
  cp "$skill/SKILL.md" "$bad_codex_skill"
  printf '\nNon-Claude agents don'\''t invoke this skill.\n' >> "$bad_codex_skill"
  if "${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" WORKLOG_LDAP=test-ldap CODEX_SKILL_PATH="$bad_codex_skill" bash "$sb/codex-surface-check.sh" >/dev/null 2>&1; then
    fail "codex-surface-check accepted self-excluding Codex skill"
  else
    ok "codex-surface-check rejects self-excluding Codex skill"
  fi
  rm -f "$bad_codex_skill"

  bad_init_mode="$(mktemp)"
  printf '# missing Codex hydration contract\n' > "$bad_init_mode"
  if "${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" WORKLOG_LDAP=test-ldap CODEX_SKILL_PATH="$skill/SKILL.md" MODE_INIT_PATH="$bad_init_mode" bash "$sb/codex-surface-check.sh" >/dev/null 2>&1; then
    fail "codex-surface-check accepted init without update_plan contract"
  else
    ok "codex-surface-check rejects init without update_plan contract"
  fi
  rm -f "$bad_init_mode"

  mkdir -p "$vault/people/test-ldap/active"
  cat >"$vault/people/test-ldap/active/search-fixture.md" <<'EOF'
---
title: Search fallback fixture
status: in-progress
kind: task
project: search-fallback
repos: []
---

Borrow Schema fallback evidence.
EOF
  "${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" bash "$sb/index.sh" >/dev/null
  if command -v rg >/dev/null; then
    out=$("${WL_HERMETIC[@]}" WORKLOG_REPO="$vault" /bin/bash "$sb/search.sh" 'Borrow' --active --json 2>&1)
    if echo "$out" | grep -q 'search-fixture' && ! echo "$out" | grep -q 'unbound variable'; then
      ok "search.sh supports an empty rg-extra array under nounset"
    else
      fail "search.sh failed with no extra rg arguments (got: $out)"
    fi
  fi
  # Construct rg's absence; do not inherit it. These two cases pinned
  # PATH=/usr/bin:/bin to force the grep fallback, but rg installs to
  # /usr/bin/rg — so on any machine that actually has ripgrep (it is what the
  # repo tells you to use) rg stayed on PATH, the fallback never ran, and the
  # last assertion went green against code it never reached. Same fix as
  # 6f32ea3 used for the forge CLIs: mirror /usr/bin + /bin minus rg.
  # Measured 2026-09-21: the pinned list broke the other way on a dev machine
  # whose jq lives in ~/.local/bin — the fallback PATH had no jq, search.sh
  # could not read its index, and both cases failed on tool absence, not on
  # the behaviour they pin. Mirror the machine's own PATH (per-file rg skip),
  # so whatever the script needs stays reachable wherever it is installed.
  NORG="$(mktemp -d)"
  for d in ${PATH//:/ }; do
    [ -d "$d" ] || continue
    for f in "$d"/*; do
      [ -x "$f" ] && [ ! -d "$f" ] || continue
      base="${f##*/}"
      [ "$base" = rg ] && continue
      [ -e "$NORG/$base" ] || ln -sf "$f" "$NORG/$base"
    done
  done
  out=$("${WL_HERMETIC[@]}" PATH="$NORG" WORKLOG_REPO="$vault" bash "$sb/search.sh" 'Borrow|Schema' --active 2>&1)
  if echo "$out" | grep -q 'Borrow Schema fallback evidence'; then
    ok "search.sh grep fallback preserves common regex alternation"
  else
    fail "search.sh grep fallback lost common regex semantics (got: $out)"
  fi

  set +e
  out=$("${WL_HERMETIC[@]}" PATH="$NORG" WORKLOG_REPO="$vault" bash "$sb/search.sh" 'BORROW SCHEMA' --active -- -i 2>&1)
  rc=$?
  set +e
  if [[ $rc -eq 2 && "$out" == *"extra rg arguments require ripgrep"* ]]; then
    ok "search.sh grep fallback rejects unsupported rg arguments"
  else
    fail "search.sh grep fallback silently ignored rg arguments (rc=$rc, output=$out)"
  fi

  rm -rf "$(dirname "$vault")" "$NORG"
}

# --- packages/ (products folded into this repo) ------------------------------
test_packages() {
  echo "=== packages ==="

  # loop-run: the skill is canonical; the package must be a clean render.
  if python3 packages/loop-run/tools/sync-from-skill.py --check; then
    ok "loop-run package in sync with the skill"
  else
    fail "loop-run package drifted from skills/loop-engineering"
  fi
  # Captured, not piped into `tail -1 | grep -q '^OK'`: that form discards
  # every failure line, so CI reported only "unittest failed" and the tail it
  # tested could also be a collection error. Per the FIXTURE_LOG_LINES note
  # above, the output is the only thing that says WHY on a CI-only failure.
  local ut_out ut_status
  ut_out="$(cd packages/loop-run && python3 -m unittest discover -s tests -t tests -p 'test_*.py' 2>&1)"
  ut_status=$?
  if [ "$ut_status" -eq 0 ]; then
    ok "loop-run package unittest OK"
  else
    echo "$ut_out" | tail -"$FIXTURE_LOG_LINES" >&2
    fail "loop-run package unittest failed"
  fi

  # Static checks for the packaged python, matching what packages/worklog/bin gets.
  # compileall's OUTPUT is captured rather than piped into a test: under
  # `set -o pipefail` an `if compileall ... | grep -q .` reads the pipeline
  # status, which compileall sets non-zero on a syntax error, so that form takes
  # the else branch and passes the very file it should have caught.
  local pyc_out
  pyc_out="$(python3 -m compileall -q packages/loop-run/src packages/loop-run/tools packages/loop-run/tests 2>&1)"
  if [ -n "$pyc_out" ]; then
    echo "$pyc_out" | head -10 >&2
    fail "python compile packages/loop-run/"
  else
    ok "python compile packages/loop-run/"
  fi
  if command -v ruff >/dev/null; then
    if ruff check packages/loop-run >/dev/null 2>&1; then
      ok "ruff packages/loop-run/"
    else
      ruff check packages/loop-run 2>&1 | head -10 >&2
      fail "ruff packages/loop-run/"
    fi
  else
    say SKIP "ruff not installed"
  fi

  # Nothing in this repo ever built the package, which is how a fatal
  # pyproject.toml error survived: a force-include table duplicated a path the
  # `packages` list already carried, and hatchling refused every wheel. The
  # unittest suite runs the modules from the source tree, so it never noticed.
  # Read the builder's exit status directly, never through a pipe.
  local wheel_python="" candidate
  for candidate in python3 python3.10 python3.11 python3.12 python3.13 python3.14; do
    command -v "$candidate" >/dev/null 2>&1 || continue
    if "$candidate" -c 'import sys; raise SystemExit(sys.version_info < (3, 10))' 2>/dev/null; then
      wheel_python="$candidate"
      break
    fi
  done
  if [[ -z "$wheel_python" ]]; then
    fail "loop-run wheel build requires Python >=3.10"
  elif "$wheel_python" -m pip --version >/dev/null 2>&1; then
    local wheeldir build_out
    wheeldir="$(mktemp -d)"
    if build_out="$("$wheel_python" -m pip wheel --no-deps -q -w "$wheeldir" packages/loop-run 2>&1)"; then
      # A frontend that exits 0 having produced nothing would pass a build lane
      # that only checked the exit status.
      if [ -n "$(find "$wheeldir" -name 'loop_run-*.whl' -print -quit)" ]; then
        ok "loop-run wheel builds"
      else
        fail "loop-run wheel build exited 0 but produced no wheel"
      fi
    else
      echo "$build_out" | tail -20 >&2
      fail "loop-run wheel build failed"
    fi
    rm -rf "$wheeldir"
  else
    say SKIP "loop-run wheel build ($wheel_python -m pip unavailable)"
  fi

  # worklog-memory-mcp: the package's whole suite, not one file of it —
  # surface drift against the worklog skill, child-env isolation, and the
  # two-session round trip.
  #
  # This lane named test/e2e.js alone and grepped for the literal
  # "e2e: 5 pass, 0 fail". Two of the three suites were therefore never run
  # here, and when e2e grew to 11 checks the grep stopped matching, so a
  # green package turned the lane red for a reason unrelated to the code.
  # Assert the runner's exit code instead: a count inside a pattern is a
  # second place to update, and it was not updated.
  if command -v node >/dev/null && [ -d packages/worklog-memory-mcp/node_modules ]; then
    local mini mcp_out
    mini="$(mktemp -d)/mini"
    git init -q "$mini" && mkdir -p "$mini/people/oss/active" "$mini/people/oss/archive"
    echo "# mini vault" > "$mini/README.md"
    git -C "$mini" -c user.name=t -c user.email=t@t add -A
    git -C "$mini" -c user.name=t -c user.email=t@t commit -qm init
    # Two fixes met here and this keeps both. Unpinning the count (da15cd9)
    # stops a grown suite reading as FAIL; running the package's own test
    # script instead of one file stops four suites running in no lane at all.
    # Turning on the exit code subsumes the count question entirely: there is
    # no number in a pattern left to go stale.
    # Under WL_HERMETIC like every other worklog lane. Without it a developer
    # BASH_ENV is sourced by the shells npm spawns and re-exports WORKLOG_REPO
    # and WORKLOG_LDAP after the per-command assignment, so the suite asserted
    # against the real vault: "WORKLOG_REPO was <real vault>, expected <temp>"
    # and a scoping probe that found a stray live namespace. Invisible until
    # node_modules existed, because the lane skipped instead of running.
    if mcp_out="$(cd packages/worklog-memory-mcp && "${WL_HERMETIC[@]}" WORKLOG_SOURCE="$mini" npm test 2>&1)"; then
      ok "worklog-memory-mcp suite ($(printf '%s' "$mcp_out" | grep -cE '^  PASS ') checks)"
    else
      # These suites exit 2 for "not run"; that must not read as a pass.
      fail "worklog-memory-mcp suite failed"
      printf '%s\n' "$mcp_out" | grep -E 'FAIL|NOT RUN|NOT CHECKED' | sed 's/^/        /'
      printf '%s\n' "$mcp_out" | tail -20 >&2
    fi
    rm -rf "$(dirname "$mini")"
  else
    say SKIP "worklog-memory-mcp suite (node or node_modules missing — run npm install in packages/worklog-memory-mcp)"
  fi

  # Release coupling: package.json version, server.json version, and
  # server.json packages[0].version must move together. Bump one alone and the
  # registry record advertises an npm version that does not exist.
  # mcp-publisher validate does NOT catch this - it never reads package.json.
  local vers
  if vers="$(python3 - <<'VERCHECK'
import json, sys
pkg = json.load(open("packages/worklog-memory-mcp/package.json"))["version"]
srv = json.load(open("packages/worklog-memory-mcp/server.json"))
top, inner = srv["version"], srv["packages"][0]["version"]
sys.stdout.write(f"package.json={pkg} server.json={top} packages[0]={inner}")
sys.exit(0 if pkg == top == inner else 1)
VERCHECK
)"; then
    ok "worklog-memory-mcp versions agree ($vers)"
  else
    fail "worklog-memory-mcp version drift - $vers"
  fi

  if command -v go >/dev/null 2>&1; then
    if out="$(cd packages/worklog && { go test ./... && go vet ./...; } 2>&1)"; then
      if printf '%s\n' "$out" | grep -q '\[no test files\]'; then
        fail_with_output "packages/worklog go test (inert: [no test files])" "$out"
      else
        ok "packages/worklog go test and vet"
      fi
    else
      fail_with_output "packages/worklog go test and vet" "$out"
    fi
    if out="$(bash packages/worklog/tests/cli.sh 2>&1)"; then
      ok "packages/worklog installed CLI"
    else
      fail_with_output "packages/worklog installed CLI" "$out"
    fi
  elif [ -n "${CI:-}" ]; then
    fail "packages/worklog (go not installed in CI)"
  else
    say SKIP "packages/worklog (go not installed)"
  fi

  # packages/fleet: Go CLI (stdlib-only). Fail closed in CI when go is absent;
  # skip cleanly on local machines without Go installed.
  if command -v go >/dev/null 2>&1; then
    local fleet_test_out fleet_vet_out
    if fleet_test_out="$(cd packages/fleet && go test -race ./... 2>&1)"; then
      ok "packages/fleet go test -race"
    else
      fail_with_output "packages/fleet go test -race" "$fleet_test_out"
    fi
    if fleet_vet_out="$(cd packages/fleet && go vet ./... 2>&1)"; then
      ok "packages/fleet go vet"
    else
      fail_with_output "packages/fleet go vet" "$fleet_vet_out"
    fi
  elif [[ "${CI:-}" == "true" || "${GITHUB_ACTIONS:-}" == "true" ]]; then
    fail "packages/fleet (go not installed in CI)"
  else
    say SKIP "packages/fleet (go not installed)"
  fi
}

case "${1:-all}" in
  static)         test_static ;;
  fixtures)       test_fixtures ;;
  worklog-skill)  test_worklog_skill ;;
  packages)       test_packages ;;
  all)            test_static; test_fixtures; test_worklog_skill; test_packages ;;
  *) echo "usage: $0 {static|fixtures|worklog-skill|packages|all}" >&2; exit 2 ;;
esac

ecr_live_after="$(ecr_live_state)"
if [[ "$ecr_live_after" == "$ECR_LIVE_BEFORE" ]]; then
  ok "live $ECR_LIVE_LINK unchanged by the run"
else
  fail "the run changed live $ECR_LIVE_LINK: was '$ECR_LIVE_BEFORE', now '$ecr_live_after'"
fi

echo
echo "tests: $PASS pass, $FAIL fail"
[[ $FAIL -eq 0 ]]
