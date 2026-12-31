#!/usr/bin/env bash
# Install runtime dependencies the agent-skill bootstrap requires.
#
# Prepare Git, gh, rg, jq, direnv, gitleaks and Python 3.10+ with PyYAML.
# Provisioning routes are documented in SETUP-CLAUDE.md.
# Noninteractive installation requires INSTALL_RUNTIME_DEPS_YES=1.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=packages/worklog/bin/python-runtime.sh
. "$REPO_ROOT/packages/worklog/bin/python-runtime.sh"

REQUIRED=(gh git rg jq direnv gitleaks)

detect_pkg_manager() {
  case "$(uname -s)" in
    Darwin)
      command -v brew >/dev/null && { echo brew; return; }
      echo "install-runtime-deps: Homebrew not found on macOS — install from https://brew.sh first" >&2
      exit 1
      ;;
    Linux)
      command -v apt-get >/dev/null && { echo apt; return; }
      command -v dnf     >/dev/null && { echo dnf; return; }
      command -v pacman  >/dev/null && { echo pacman; return; }
      command -v apk     >/dev/null && { echo apk; return; }
      echo "install-runtime-deps: no supported package manager (apt/dnf/pacman/apk) found" >&2
      exit 1
      ;;
    *)
      echo "install-runtime-deps: unsupported OS '$(uname -s)' — Mac+Linux+WSL2 only" >&2
      exit 1
      ;;
  esac
}

# Map our canonical names to per-package-manager package names.
pkg_for() {
  local tool="$1" pm="$2"
  case "$tool:$pm" in
    rg:*) echo ripgrep ;;
    python3:pacman) echo python ;;
    yaml:pacman) echo python-yaml ;;
    yaml:apt|yaml:dnf) echo python3-yaml ;;
    yaml:apk) echo py3-yaml ;;
    direnv:apt|direnv:dnf|direnv:pacman|direnv:apk) echo direnv ;;
    # No gitleaks package in apt/pacman (AUR only)/apk — release binary instead.
    gitleaks:apt|gitleaks:pacman|gitleaks:apk) echo "" ;;
    *) echo "$tool" ;;
  esac
}

install_with() {
  local pm="$1"; shift
  local elevate=()
  if [[ "$pm" != brew && "$EUID" != 0 ]]; then
    elevate=(sudo)
  fi
  case "$pm" in
    brew)   brew install "$@" ;;
    apt)    "${elevate[@]+"${elevate[@]}"}" apt-get update -qq &&
              "${elevate[@]+"${elevate[@]}"}" apt-get install -y "$@" ;;
    dnf)    "${elevate[@]+"${elevate[@]}"}" dnf install -y "$@" ;;
    pacman) "${elevate[@]+"${elevate[@]}"}" pacman -S --needed --noconfirm "$@" ;;
    apk)    "${elevate[@]+"${elevate[@]}"}" apk add --no-cache "$@" ;;
  esac
}

install_gitleaks_release() (
  local version=8.30.1 arch expected staging archive actual
  # https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_checksums.txt
  case "$(uname -m)" in
    x86_64)  arch=x64
             expected=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb ;;
    aarch64|arm64) arch=arm64
             expected=e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080 ;;
    *) echo "install-runtime-deps: install gitleaks manually for $(uname -m) and verify its published checksum at https://github.com/gitleaks/gitleaks/releases" >&2
       exit 1 ;;
  esac
  staging="$(mktemp -d)" || exit 1
  trap 'rm -rf "$staging"' EXIT
  archive="gitleaks_${version}_linux_${arch}.tar.gz"
  curl -fsSL "https://github.com/gitleaks/gitleaks/releases/download/v${version}/$archive" -o "$staging/$archive" || exit 1
  actual="$(sha256sum "$staging/$archive")" || exit 1
  if [[ "${actual%% *}" != "$expected" ]]; then
    echo "install-runtime-deps: checksum mismatch for $archive" >&2
    exit 4
  fi
  tar -xz -C "$staging" -f "$staging/$archive" gitleaks || exit 1
  [[ -f "$staging/gitleaks" && ! -L "$staging/gitleaks" ]] || exit 1
  mkdir -p "$local_bin" || exit 1
  install -m 755 "$staging/gitleaks" "$local_bin/gitleaks" || exit 1
  echo "install-runtime-deps: gitleaks $version installed at $local_bin/gitleaks"
)

runtime_marker="$DOTFILES_PYTHON_HOME/.dotfiles-managed"
runtime_marker_value="dotfiles-python-runtime-v1"

check_runtime_ownership() {
  local link rel target
  dotfiles_has_python_runtime || return 0
  if [[ ! -d "$DOTFILES_PYTHON_HOME" || -L "$DOTFILES_PYTHON_HOME" ||
        ! -f "$runtime_marker" || -L "$runtime_marker" ||
        "$(cat "$runtime_marker")" != "$runtime_marker_value" ]]; then
    echo "install-runtime-deps: preserving unowned $DOTFILES_PYTHON_HOME. Inspect and move it aside before retrying." >&2
    return 1
  fi
  while IFS= read -r -d '' link; do
    rel="${link#"$DOTFILES_PYTHON_HOME/"}"
    case "$rel" in
      bin/python|bin/python3) continue ;;
      bin/python3.*) [[ "$rel" =~ ^bin/python3\.[0-9]+$ ]] && continue ;;
      bin/*)
        # Homebrew can add extra interpreter aliases whose targets stay in bin.
        target="$(readlink "$link")"
        if [[ "$rel" == "bin/${link##*/}" && "$target" =~ ^python3(\.[0-9]+)?$ ]]; then
          continue
        fi
        ;;
      lib64) [[ "$(readlink "$link")" == lib ]] && continue ;;
    esac
    echo "install-runtime-deps: preserving unexpected symlink $link. Inspect and move it aside before retrying." >&2
    return 1
  done < <(find "$DOTFILES_PYTHON_HOME" -type l -print0)
}

claim_python_runtime() {
  local parent
  parent="$(dirname "$DOTFILES_PYTHON_HOME")"
  mkdir -p "$parent"
  runtime_lock="$parent/.python-setup-lock"
  if ! mkdir "$runtime_lock"; then
    echo "install-runtime-deps: Python setup is locked at $runtime_lock. If no setup is running, remove the empty lock directory and retry." >&2
    return 1
  fi
  trap 'rmdir "$runtime_lock"' EXIT
  check_runtime_ownership
  if ! dotfiles_has_python_runtime; then
    mkdir "$DOTFILES_PYTHON_HOME"
    printf '%s\n' "$runtime_marker_value" > "$runtime_marker"
  fi
}

local_bin="$HOME/.local/bin"
local_bin_on_path=1
case ":$PATH:" in
  *":$local_bin:"*) ;;
  *) local_bin_on_path=0 ;;
esac
# Discover an already-installed fallback on retries, without changing the
# caller's PATH or the caller Python selected below.
selected="$(dotfiles_select_python)" || selected=""
caller_python="$(type -P python3)" || caller_python=""
python_needed=0
dotfiles_python_ok "$selected" || python_needed=1

missing=()
for tool in "${REQUIRED[@]}"; do
  type -P "$tool" >/dev/null && continue
  if [[ "$tool" == gitleaks && -x "$local_bin/gitleaks" && -f "$local_bin/gitleaks" ]]; then
    continue
  fi
  missing+=("$tool")
done

if (( python_needed || ${#missing[@]} )); then
  if [[ ! -t 0 && "${INSTALL_RUNTIME_DEPS_YES:-}" != 1 ]]; then
    echo "install-runtime-deps: provisioning requires INSTALL_RUNTIME_DEPS_YES=1 in a noninteractive shell." >&2
    exit 4
  fi

  if (( python_needed )); then
    check_runtime_ownership
  fi

  pm=""
  if (( ${#missing[@]} )) || [[ "$(uname -s)" == Darwin ]] ||
      ! dotfiles_python_version_ok "$caller_python" ||
      [[ "$caller_python" == /usr/bin/python3 && "$(uname -s)" == Linux ]]; then
    pm="$(detect_pkg_manager)"
    echo "install-runtime-deps: detected package manager: $pm"
  fi

  packages=()
  release=0
  for tool in "${missing[@]+"${missing[@]}"}"; do
    package="$(pkg_for "$tool" "$pm")"
    if [[ -n "$package" ]]; then
      packages+=("$package")
    else
      release=1
    fi
  done

  if (( release )); then
    for tool in tar sha256sum install mktemp; do
      if ! type -P "$tool" >/dev/null; then
        echo "install-runtime-deps: gitleaks release installation requires $tool. Install it and retry." >&2
        exit 1
      fi
    done
    if ! type -P curl >/dev/null; then
      packages+=("$(pkg_for curl "$pm")")
    fi
  fi

  if (( python_needed )) && [[ "$pm" != brew && -n "$pm" ]]; then
    if ! dotfiles_python_version_ok "$caller_python"; then
      packages+=("$(pkg_for python3 "$pm")")
    fi
    case "$caller_python" in
      /usr/bin/python3|"") packages+=("$(pkg_for yaml "$pm")") ;;
    esac
  fi

  if (( ${#packages[@]} )); then
    echo "install-runtime-deps: installing: ${packages[*]}"
    install_with "$pm" "${packages[@]}"
  fi

  selected="$(dotfiles_select_python)" || selected=""
  if ! dotfiles_python_ok "$selected"; then
    if [[ "$pm" == brew ]]; then
      prefix="$(brew --prefix python)" || prefix=""
      base_python=""
      if [[ -n "$prefix" ]]; then
        for interpreter in "$prefix/libexec/bin/python3" "$prefix/bin/python3"; do
          if dotfiles_python_version_ok "$interpreter"; then
            base_python="$interpreter"
            break
          fi
        done
      fi
      if [[ -z "$base_python" ]]; then
        prefix="$(brew --prefix)" || prefix=""
        [[ -z "$prefix" ]] || base_python="$prefix/bin/python3"
      fi
      if ! dotfiles_python_version_ok "$base_python"; then
        echo 'install-runtime-deps: run brew install python, then retry bin/install-runtime-deps.sh.' >&2
        exit 1
      fi
    else
      base_python="$(type -P python3)" || base_python=""
      if ! dotfiles_python_version_ok "$base_python" && dotfiles_python_version_ok /usr/bin/python3; then
        base_python=/usr/bin/python3
      fi
    fi
    if ! dotfiles_python_version_ok "$base_python"; then
      echo "install-runtime-deps: install Python 3.10+ and retry bin/install-runtime-deps.sh." >&2
      exit 1
    fi
    if [[ "$pm" == apt && "$base_python" == /usr/bin/python3 ]]; then
      install_with apt python3-venv
    fi
    claim_python_runtime
    managed_python="$DOTFILES_PYTHON_HOME/bin/python3"
    # venv preserves existing interpreter aliases on a rerun. Remove stale
    # aliases it owns so it can recreate them with this base Python.
    for alias_path in "$DOTFILES_PYTHON_HOME/bin"/python{,3,3.*}; do
      if [[ -L "$alias_path" && ! "$alias_path" -ef "$base_python" ]]; then
        unlink "$alias_path"
      fi
    done
    "$base_python" -I -m venv "$DOTFILES_PYTHON_HOME"
    if ! "$managed_python" -I -c 'import sys; sys.exit(sys.prefix == sys.base_prefix or sys.version_info < (3, 10))'; then
      echo "install-runtime-deps: could not repair the venv at $DOTFILES_PYTHON_HOME." >&2
      exit 1
    fi
    "$managed_python" -I -m pip install PyYAML
  fi
  if (( release )); then
    if ! type -P curl >/dev/null; then
      echo 'install-runtime-deps: gitleaks release installation requires curl on PATH.' >&2
      exit 1
    fi
    install_gitleaks_release
  fi
fi

dotfiles_require_python install-runtime-deps
echo "install-runtime-deps: Python with PyYAML at $DOTFILES_PYTHON"

if [[ -f "$local_bin/gitleaks" && -x "$local_bin/gitleaks" ]]; then
  export PATH="$local_bin:$PATH"
  if (( ! local_bin_on_path )); then
    echo 'install-runtime-deps: add export PATH="$HOME/.local/bin:$PATH" to your shell configuration and open a new shell.'
  fi
fi
for tool in "${REQUIRED[@]}"; do
  if ! type -P "$tool" >/dev/null; then
    echo "install-runtime-deps: $tool is still missing from PATH." >&2
    exit 1
  fi
done

if ! type -P gcloud >/dev/null; then
  echo "install-runtime-deps: optional tool 'gcloud' not installed (skip unless you need it)"
fi

# Council guardrail (NICE): minimum-version assertions for gh + git.
# Old `gh` has incompatible flags that surface as cryptic install-skills failures.
check_min_version() {
  local tool="$1" min="$2" current
  current=$("$tool" --version 2>/dev/null | head -1 | grep -oE '[0-9]+\.[0-9]+' | head -1 || echo 0)
  printf '%s\n%s\n' "$min" "$current" | sort -V -C 2>/dev/null && return 0
  echo "install-runtime-deps: WARN — $tool $current is older than $min (some features may fail)" >&2
}
command -v gh  >/dev/null && check_min_version gh  2.40 || true
command -v git >/dev/null && check_min_version git 2.30 || true

echo "install-runtime-deps: done"
