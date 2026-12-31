#!/usr/bin/env bash
# Shared by dotfiles setup and package-only Worklog. Keep the caller's shell
# and interpreter untouched. The existence of a partial venv is significant.
DOTFILES_PYTHON_HOME="$HOME/.local/share/dotfiles/python"

dotfiles_has_python_runtime() {
  [[ -e "$DOTFILES_PYTHON_HOME" || -L "$DOTFILES_PYTHON_HOME" ]]
}

dotfiles_select_python() {
  if dotfiles_has_python_runtime; then
    printf '%s\n' "$DOTFILES_PYTHON_HOME/bin/python3"
  else
    type -P python3
  fi
}

dotfiles_python_version_ok() {
  [[ -n "$1" ]] && "$1" -c 'import sys; sys.exit(sys.version_info < (3, 10))' >/dev/null 2>&1
}

dotfiles_python_ok() {
  [[ -n "$1" ]] && "$1" -c 'import sys; sys.exit(1) if sys.version_info < (3, 10) else None; import yaml' >/dev/null 2>&1
}

dotfiles_require_python() {
  DOTFILES_PYTHON="$(dotfiles_select_python)" || DOTFILES_PYTHON=""
  if ! dotfiles_python_ok "$DOTFILES_PYTHON"; then
    printf '%s: %s requires Python 3.10+ with PyYAML. Run bin/install-runtime-deps.sh from the dotfiles checkout.\n' \
      "$1" "${DOTFILES_PYTHON:-python3 on PATH}" >&2
    if [[ "$1" == worklog* ]]; then
      printf 'For standalone Worklog, use Python 3.10+ with PyYAML on PATH. See the Worklog package README.\n' >&2
    fi
    return 1
  fi
}

dotfiles_require_python_version() {
  DOTFILES_PYTHON="$(dotfiles_select_python)" || DOTFILES_PYTHON=""
  if ! dotfiles_python_version_ok "$DOTFILES_PYTHON"; then
    printf '%s: %s requires a working Python 3.10+. Run bin/install-runtime-deps.sh or configure Python for standalone Worklog.\n' \
      "$1" "${DOTFILES_PYTHON:-python3 on PATH}" >&2
    return 1
  fi
}

# The Claude guard uses only the standard library. A launcher or dispatcher
# failure exits 2 so Claude reports a blocking hook error.
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  set -o pipefail
  dotfiles_require_python_version "Worklog guard" || exit 2
  if ! "$DOTFILES_PYTHON" "$@"; then
    printf 'Worklog guard: dispatcher failed with %s. Repair the interpreter or reinstall Worklog hooks.\n' \
      "$DOTFILES_PYTHON" >&2
    exit 2
  fi
fi
