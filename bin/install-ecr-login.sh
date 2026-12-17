#!/usr/bin/env bash
# Install a pinned amazon-ecr-credential-helper (docker-credential-ecr-login)
# into ~/.local/bin, which .shell_common puts ahead of /usr/bin on PATH.
#
# Why: the Coder image ships /usr/bin/docker-credential-ecr-login built on
# aws-sdk-go v1, which panics on a sso-session `default` profile ("is
# configured to use SSO but is missing required configuration: sso_region,
# sso_start_url"), so every `docker build` against ECR fails. 0.10.1 reads
# sso-session profiles. Measured 2026-12-01 on four boxes.
#
# The version and its sha256 are pinned here, never fetched at run time: a
# download whose digest differs is discarded. Linux amd64 only; anything else
# is skipped. Never fails the caller: every problem is a warning and exit 0.
#
# ~/.local is on the container overlay and is wiped on every start, so the
# verified binary is cached in ECR_LOGIN_CACHE_DIR (install.sh points it at
# the persistent volume) and only the link is re-made per start.
#
#   ECR_LOGIN_BIN_DIR    where the link goes      (default ~/.local/bin)
#   ECR_LOGIN_CACHE_DIR  where the binary is kept (default ~/.local/share/dotfiles/ecr-login)
#   ECR_LOGIN_BASE_URL   release base URL         (tests point it at file://)
#   ECR_LOGIN_OS / ECR_LOGIN_ARCH   override uname -s / uname -m (tests)

set -uo pipefail

ECR_LOGIN_VERSION=0.10.1
ECR_LOGIN_SHA256=ae5f2c0f1a2283f687e24a529f41d58f29c0a5bcfa0b60d1d3f8dc33b7eac4f2
NAME=docker-credential-ecr-login

warn() { echo "  warning: ecr-login: $*" >&2; }

os="${ECR_LOGIN_OS:-$(uname -s)}"
arch="${ECR_LOGIN_ARCH:-$(uname -m)}"
if [ "$os" != Linux ]; then
  echo "  ecr-login: skipped ($os is not Linux)"
  exit 0
fi
case "$arch" in
  x86_64|amd64) ;;
  *) echo "  ecr-login: skipped ($arch is not amd64)"; exit 0 ;;
esac

bin_dir="${ECR_LOGIN_BIN_DIR:-$HOME/.local/bin}"
cache_dir="${ECR_LOGIN_CACHE_DIR:-$HOME/.local/share/dotfiles/ecr-login}/$ECR_LOGIN_VERSION"
base_url="${ECR_LOGIN_BASE_URL:-https://amazon-ecr-credential-helper-releases.s3.us-east-2.amazonaws.com}"
cached="$cache_dir/$NAME"
link="$bin_dir/$NAME"

digest() {  # <file> -> sha256 hex on stdout, empty when no tool can hash
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" 2>/dev/null | cut -d' ' -f1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" 2>/dev/null | cut -d' ' -f1
  fi
}

if [ "$(digest "$cached")" != "$ECR_LOGIN_SHA256" ]; then
  command -v curl >/dev/null 2>&1 || { warn "curl not found; not installed"; exit 0; }
  mkdir -p "$cache_dir" 2>/dev/null || { warn "cannot create $cache_dir; not installed"; exit 0; }
  tmp="$cache_dir/.$NAME.$$"
  trap 'rm -f "$tmp"' EXIT
  url="$base_url/$ECR_LOGIN_VERSION/linux-amd64/$NAME"
  if ! curl -fsSL --retry 2 -o "$tmp" "$url" 2>/dev/null; then
    warn "download failed ($url); not installed"
    exit 0
  fi
  got="$(digest "$tmp")"
  if [ "$got" != "$ECR_LOGIN_SHA256" ]; then
    warn "sha256 mismatch for $ECR_LOGIN_VERSION (got ${got:-none}); discarded"
    exit 0
  fi
  if ! { chmod 0755 "$tmp" && mv -f "$tmp" "$cached"; }; then
    warn "cannot write $cached"
    exit 0
  fi
  echo "  ecr-login: cached $ECR_LOGIN_VERSION at $cached"
fi

if [ -L "$link" ] && [ "$(readlink "$link")" = "$cached" ]; then
  exit 0
fi
# A regular file is someone's own install: leave it and say so. A symlink
# (including the hand-made one this script replaces) is ours to repoint.
if [ -e "$link" ] && [ ! -L "$link" ]; then
  warn "$link exists and is not a symlink; left alone"
  exit 0
fi
if ! { mkdir -p "$bin_dir" 2>/dev/null && ln -sfn "$cached" "$link" 2>/dev/null; }; then
  warn "cannot link $link"
  exit 0
fi
echo "  ecr-login: linked $link -> $cached"
