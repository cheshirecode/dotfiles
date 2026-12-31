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
    return 1
  fi
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  dotfiles_require_python worklog || exit 1
  exec "$DOTFILES_PYTHON" "$@"
fi
