#!/usr/bin/env bash
# Host setup entry point. See --help for core and legacy routes.

set -euo pipefail

CORE=0
SKIP_DEPS=0
NO_WORKLOG=0
NO_GWS=0
DRY_RUN=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --core)       CORE=1 ;;
    --skip-deps)  SKIP_DEPS=1 ;;
    --no-worklog) NO_WORKLOG=1 ;;
    --no-gws)     NO_GWS=1 ;;
    --dry-run)    DRY_RUN=1 ;;
    -h|--help)
      # HELP-START
      cat <<'EOF'
Usage: bin/install.sh [--core] [--dry-run] [--skip-deps] [--no-worklog] [--no-gws]

  --core        Prepare runtime dependencies and install default manifest skills.
  --dry-run     Preview the selected route.
  --skip-deps   Use existing runtime dependencies (requires Python with PyYAML).
  --no-worklog  Skip Worklog install and vault setup on the legacy route.
  --no-gws      Skip Google Workspace CLI setup on the legacy route.

Without --core, install runtime dependencies, skills, Worklog (Go 1.24+),
agent instructions, Fleet and Google Workspace CLI, then run doctor.
--no-worklog and --no-gws are accepted with --core for compatibility.
EOF
      # HELP-END
      exit 0
      ;;
    *) echo "install: unknown flag $1" >&2; exit 2 ;;
  esac
  shift
done

on_err() {
  echo "install: a setup step failed. Resolve the reported issue and rerun your command. To diagnose, run bin/doctor.sh." >&2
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

stages=7
if (( CORE )); then
  stages=2
  if (( NO_WORKLOG || NO_GWS )); then
    echo 'install: --no-worklog and --no-gws are implicit in --core.'
  fi
fi

echo "=== install: detected $OS ==="
[[ $DRY_RUN -eq 1 ]] && echo "    (dry-run mode — printing actions, not executing)"

if [[ $SKIP_DEPS -eq 0 ]]; then
  echo
  echo "=== 1/$stages runtime deps ==="
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "  [dry-run] would run: bin/install-runtime-deps.sh"
  else
    run_step bin/install-runtime-deps.sh
  fi
else
  echo "=== 1/$stages runtime deps SKIPPED (--skip-deps) ==="
fi

echo
echo "=== 2/$stages agent skills ==="
skill_args=()
if (( DRY_RUN )); then
  skill_args=(--dry-run)
fi
skills_rc=0
run_step bin/install-skills.sh "${skill_args[@]+"${skill_args[@]}"}" || skills_rc=$?
if (( skills_rc )); then
  echo "install: skill step exited $skills_rc. Review its summary and rerun after resolving the reported issues." >&2
  exit "$skills_rc"
fi

if (( CORE )); then
  case ":$PATH:" in
    *":$HOME/.local/bin:"*) ;;
    *) cat <<'EOF'
Add this line to the shell configuration used by your terminal or agent, then open a new shell.
  export PATH="$HOME/.local/bin:$PATH"
EOF
       ;;
  esac
  echo 'First-use setup for optional tools and skill commands is in SETUP-CLAUDE.md.'
  echo 'To set up Git hooks for this clone, run bin/install-hooks.sh --write.'
  if (( DRY_RUN )); then
    echo 'install: core preview complete'
  else
    echo 'install: core setup complete'
  fi
  exit 0
fi

if [[ $NO_WORKLOG -eq 0 ]]; then
  echo
  echo "=== 3/7 worklog ==="
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "  [dry-run] would run: bin/install-worklog.sh"
  else
    run_step bin/install-worklog.sh
  fi
else
  echo "=== 3/7 worklog SKIPPED (--no-worklog) ==="
fi

echo
echo "=== 4/7 agents & global instructions ==="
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
