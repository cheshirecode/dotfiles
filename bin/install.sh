#!/usr/bin/env bash
# One-shot installer entry point. Detects OS, then orchestrates:
#   1. install-runtime-deps.sh  — python/gh/git/rg/jq/direnv
#   2. install-skills.sh        — symlink/copy agent skills from manifest
#   3. install-worklog.sh       — clone _worklog repo + wire hooks
#   4. install-opencode.sh        — link OpenCode & Claude agents and global instructions
#   5. install-herdr.sh           — link fleet-* templates, herdr-agent, herdr-fleet
#   6. install-gws.sh             — install Google Workspace CLI + wire its skills
#   7. doctor.sh                  — verify
#
# Refuses Windows-native. WSL2 is the supported Windows path.
#
# Usage:
#   bin/install.sh                # full install
#   bin/install.sh --skip-deps    # skip package-manager step (CI environments
#                                 # that already have deps baked into the image)
#   bin/install.sh --no-worklog   # don't clone _worklog (skills-only install)
#   bin/install.sh --no-gws       # skip gws install (lighter bootstrap)

set -euo pipefail

SKIP_DEPS=0
NO_WORKLOG=0
NO_GWS=0
DRY_RUN=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-deps)  SKIP_DEPS=1 ;;
    --no-worklog) NO_WORKLOG=1 ;;
    --no-gws)     NO_GWS=1 ;;
    --dry-run)    DRY_RUN=1 ;;
    -h|--help)
      # HELP-START
      cat <<'EOF'
install.sh — one-shot installer entry point. Detects OS and orchestrates:
  1. install-runtime-deps.sh
  2. install-skills.sh
  3. install-worklog.sh
  4. install-opencode.sh
  5. install-herdr.sh
  6. install-gws.sh
  7. doctor.sh

Refuses Windows-native. WSL2 is the supported Windows path.

Usage:
  bin/install.sh                # full install
  bin/install.sh --skip-deps    # skip package-manager step (CI images that
                                # bake deps in)
  bin/install.sh --no-worklog   # don't clone _worklog (skills-only install)
  bin/install.sh --no-gws       # skip gws install (lighter bootstrap)
  bin/install.sh --dry-run      # print intended actions; do nothing
EOF
      # HELP-END
      exit 0
      ;;
    *) echo "install: unknown flag $1" >&2; exit 2 ;;
  esac
  shift
done

# Council guardrail: ERR trap → tell the user where we stopped so they
# can run bin/doctor.sh and re-run install.sh idempotently. Don't leave
# them guessing about a half-applied install.
on_err() {
  echo >&2
  echo "install: FAILED partway through. The install is idempotent — fix the" >&2
  echo "  underlying issue and re-run bin/install.sh. To diagnose: bin/doctor.sh" >&2
}
trap on_err ERR

# OS gate.
OS="$(uname -s)"
case "$OS" in
  Darwin|Linux) ;;  # supported
  MINGW*|MSYS*|CYGWIN*)
    cat >&2 <<EOF
install: native Windows is not supported.

Use WSL2:
  1. Install WSL2: https://learn.microsoft.com/windows/wsl/install
  2. Launch Ubuntu (or your distro of choice).
  3. git clone this repo INSIDE WSL2 (not on /mnt/c/) and re-run bin/install.sh.
EOF
    exit 1
    ;;
  *)
    echo "install: unsupported OS '$OS'" >&2
    exit 1
    ;;
esac

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# Run sub-scripts in a subshell with explicit cwd; never globally chdir.
# Council guardrail: any future sub-script that reads $PWD won't see a
# surprise from install.sh's perspective.
run_step() {
  ( cd "$REPO_ROOT" && "$@" )
}

echo "=== install: detected $OS ==="
[[ $DRY_RUN -eq 1 ]] && echo "    (dry-run mode — printing actions, not executing)"

if [[ $SKIP_DEPS -eq 0 ]]; then
  echo
  echo "=== 1/6 runtime deps ==="
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "  [dry-run] would run: bin/install-runtime-deps.sh"
  else
    run_step bin/install-runtime-deps.sh
  fi
else
  echo "=== 1/6 runtime deps SKIPPED (--skip-deps) ==="
fi

echo
echo "=== 2/6 agent skills ==="
if [[ $DRY_RUN -eq 1 ]]; then
  run_step bin/install-skills.sh --dry-run
else
  run_step bin/install-skills.sh
fi

if [[ $NO_WORKLOG -eq 0 ]]; then
  echo
  echo "=== 3/6 worklog ==="
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "  [dry-run] would run: bin/install-worklog.sh"
  else
    run_step bin/install-worklog.sh
  fi
else
  echo "=== 3/6 worklog SKIPPED (--no-worklog) ==="
fi

echo
echo "=== 4/6 agents & global instructions ==="
if [[ $DRY_RUN -eq 1 ]]; then
  echo "  [dry-run] would run: bin/install-opencode.sh"
else
  run_step bin/install-opencode.sh
fi

echo
echo "=== 5/7 herdr fleet templates & CLI ==="
if [[ $DRY_RUN -eq 1 ]]; then
  run_step bin/install-herdr.sh --dry-run
else
  run_step bin/install-herdr.sh
fi

if [[ $NO_GWS -eq 0 ]]; then
  echo
  echo "=== 6/7 gws (Google Workspace CLI) ==="
  if [[ $DRY_RUN -eq 1 ]]; then
    run_step bin/install-gws.sh --dry-run
  else
    run_step bin/install-gws.sh
  fi
else
  echo "=== 6/7 gws SKIPPED (--no-gws) ==="
fi

echo
echo "=== 7/7 doctor ==="
if [[ $DRY_RUN -eq 1 ]]; then
  echo "  [dry-run] would run: bin/doctor.sh"
else
  # doctor exits 2 when nothing failed but some probe could not answer — a
  # fresh machine whose .envrc is not approved yet is the ordinary case. That
  # is not a failed install, and under `set -e` a bare call would abort here
  # and fire the ERR trap, telling the user the install died when it did not.
  # 1 still aborts, because 1 means something is actually broken.
  doctor_rc=0
  run_step bin/doctor.sh || doctor_rc=$?
  if [[ $doctor_rc -eq 2 ]]; then
    echo
    echo "install: some diagnostics could not answer (see UNKNOWN above)."
    echo "         The install itself completed. Re-run bin/doctor.sh once they can."
  elif [[ $doctor_rc -ne 0 ]]; then
    exit "$doctor_rc"
  fi
fi

echo
echo "install: done"
