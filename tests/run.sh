#!/usr/bin/env bash
# Test harness for cheshirecode/dotfiles. Same script for local + CI.
#
#   tests/run.sh static         lint scripts + manifest
#   tests/run.sh fixtures       run the routine regression fixtures
#   tests/run.sh worklog-skill  Python lint and disposable vault checks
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
# WORKLOG_BIN can point at installed helpers outside the tree under test.
WL_HERMETIC=(env -u BASH_ENV -u ENV -u CODER_WORKSPACE_ID -u WORKLOG_BIN -u WORKLOG_LDAP -u WORKLOG_NS -u WORKLOG_REPO)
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
  local out script scripts=()
  if command -v shellcheck >/dev/null; then
    while IFS= read -r -d '' script; do
      case "$script" in
        *.sh) scripts+=("$script") ;;
        bin/*|*/bin/*)
          if head -1 "$script" | grep -qE '^#!.*(bash|/sh|[[:space:]]sh)([[:space:]]|$)'; then
            scripts+=("$script")
          fi ;;
      esac
    done < <(git ls-files -z '*.sh' 'bin/*' '*/bin/*')
    if [ "${#scripts[@]}" -eq 0 ]; then
      fail "shellcheck discovery found no tracked shell scripts"
    elif out="$(shellcheck --severity=warning "${scripts[@]}" 2>&1)"; then
      ok "shellcheck ${#scripts[@]} tracked shell scripts"
    else
      fail_with_output "shellcheck" "$out"
    fi
  elif [ "${CI:-}" = true ]; then
    fail "shellcheck is required in CI"
  else
    say SKIP "shellcheck not installed"
  fi

  if out="$(./tools/check-manifest.sh 2>&1)"; then
    ok "check-manifest"
  else
    fail_with_output "check-manifest" "$out"
  fi
  if out="$(python3 tools/check-skill-opt-ins.py 2>&1)"; then
    ok "check-skill-opt-ins"
  else
    fail_with_output "check-skill-opt-ins" "$out"
  fi
  if out="$(python3 tools/doc-structure-guard.py 2>&1)"; then
    ok "doc-structure-guard"
  else
    fail_with_output "doc-structure-guard" "$out"
  fi
  if out="$(bin/leak-guard.sh --tree 2>&1)"; then
    ok "no work identifiers or hardcoded home paths in tracked files"
  else
    fail_with_output "no work identifiers or hardcoded home paths in tracked files" "$out"
  fi
  if out="$(bin/leak-guard.sh --authors 2>&1)"; then
    ok "no work identities in commit author or committer headers"
  else
    fail_with_output "no work identities in commit author or committer headers" "$out"
  fi
  if out="$(python3 - <<'PY' 2>&1
import pathlib, sys
p = pathlib.Path("packages/fleet/scripts/install.sh")
if not p.is_file():
    sys.exit(f"missing {p}")
lines = [
    (i + 1, line.strip())
    for i, line in enumerate(p.read_text(encoding="utf-8").splitlines())
    if line.strip() and not line.strip().startswith("#")
]
reload_lines = [i for i, l in lines if "station reload" in l]
if reload_lines:
    sys.exit(f"{p} calls 'station reload' on line(s) {reload_lines}; must use 'station restart'")
mv_lines = [i for i, l in lines if "mv -f" in l]
restart_lines = [i for i, l in lines if "station restart" in l]
if not mv_lines:
    sys.exit(f"{p} missing 'mv -f' install step")
if not restart_lines:
    sys.exit(f"{p} missing 'station restart' after binary install")
if restart_lines[0] <= mv_lines[0]:
    sys.exit(f"{p} calls 'station restart' (line {restart_lines[0]}) before 'mv -f' (line {mv_lines[0]})")
PY
)"; then
    ok "fleet install.sh calls station restart (not reload) after mv -f"
  else
    fail_with_output "fleet install.sh calls station restart (not reload) after mv -f" "$out"
  fi
  if out="$(python3 - <<'PY' 2>&1
import pathlib, re, sys
root = pathlib.Path("packages/fleet")
if not root.is_dir():
    sys.exit(f"missing {root}")
pat = re.compile(r"//\s*gitleaks\s*:\s*allow\b")
scanned = 0
hits = []
for p in sorted(root.rglob("*")):
    if not p.is_file() or p.suffix.lower() in {".md", ".txt"}:
        continue
    try:
        text = p.read_text(encoding="utf-8")
    except UnicodeDecodeError:
        continue
    scanned += 1
    for i, line in enumerate(text.splitlines(), 1):
        if pat.search(line):
            hits.append(f"{p}:{i}: {line.strip()}")
if scanned == 0:
    sys.exit(f"no source files scanned under {root}")
if hits:
    sys.exit("found gitleaks:allow suppression(s) in packages/fleet/:\n" + "\n".join(hits))
PY
)"; then
    ok "no '// gitleaks:allow' suppressions in packages/fleet/"
  else
    fail_with_output "no '// gitleaks:allow' suppressions in packages/fleet/" "$out"
  fi
}

test_fixtures() {
  echo "=== routine fixtures ==="
  local t out label
  # Discover the publication and Worklog hook groups. Other entries cover
  # selected routine behaviors. Run specialist fixtures from their own dirs.
  for t in \
    tests/install/test_runtime_python.sh \
    tests/install/test_runtime_gitleaks.sh \
    tests/install/test_runtime_deps_apt.sh \
    tests/install/test_*skill_ownership.sh \
    tests/install/test_retired_skill_link.sh \
    tests/install/test_coder_clone_dedupe.sh \
    tests/install/test_claude_home_survives.sh \
    tests/install/test_push_identity_after_start_hooks.sh \
    tests/install/test_cheshirecode_identity.sh \
    tests/install/test_secret_files_untracked.sh \
    tests/doctor/test_gh_auth_blocked_envrc.sh \
    tests/doctor/test_gws_doctor.sh \
    tests/doctor/test_oc_config_doctor.sh \
    tests/fleet/test_*.sh \
    tests/handback/test_*.sh \
    tests/herdr/test_windows_worker.sh \
    tests/leakguard/test_*.sh \
    tests/pushidentity/test_*.sh \
    tests/shell/test_homebrew_path_order.sh \
    packages/worklog/tests/hooks/test_*.sh \
    packages/worklog/tests/hygiene/test_bash32_portable.sh \
    packages/worklog/tests/hygiene/test_runner_drops_bash_env.sh \
    packages/worklog/tests/checkpoint/test_*.sh \
    packages/worklog/tests/lint/test_external_refs_ban.sh \
    packages/worklog/tests/lint/test_file_scope.sh \
    packages/worklog/tests/pipeline/test_*.sh \
    packages/worklog/tests/push/test_*.sh \
    packages/worklog/tests/refactor/test_*.sh; do
    if [[ ! -f "$t" ]]; then
      fail "routine fixture missing: $t"
      continue
    fi
    label="${t%.sh}"
    if out=$("${WL_TIMEOUT[@]}" "${WL_HERMETIC[@]}" bash "$t" 2>&1); then
      ok "$label"
    else
      fail_with_output "$label" "$out"
    fi
  done
}

test_worklog_skill() {
  echo "=== worklog skill ==="
  local out
  if command -v ruff >/dev/null; then
    if out="$(ruff check packages/worklog/bin/ 2>&1)"; then
      ok "ruff packages/worklog/bin/"
    else
      fail_with_output "ruff packages/worklog/bin/" "$out"
    fi
  elif [ "${CI:-}" = true ]; then
    fail "ruff is required in CI"
  else
    say SKIP "ruff not installed"
  fi

  if out=$("${WL_HERMETIC[@]}" bash packages/worklog/tests/bootstrap/test_bootstrap.sh 2>&1); then
    ok "Worklog bootstrap and identity across scratch vaults"
  else
    fail_with_output "Worklog bootstrap and identity across scratch vaults" "$out"
  fi
  if out=$("${WL_HERMETIC[@]}" bash packages/worklog/bin/e2e.sh 2>&1); then
    ok "worklog e2e suite (scratch repo, end to end)"
  else
    fail_with_output "worklog e2e suite" "$out"
  fi
}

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
