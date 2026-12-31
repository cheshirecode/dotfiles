#!/usr/bin/env bash
# Install the Worklog CLI and optionally join an explicitly selected vault.
# Pass --cli-only to install the binary without probing or opening any vault.
#
#   WORKLOG_REMOTE   vault to join: a git URL, or owner/repo for GitHub.
#                    Unset = report the vaults already here and stop.
#   WORKLOG_TARGET   clone path (default: bootstrap.sh probe's SUGGESTED_REPO)
#   WORKLOG_NS       namespace under people/ (default: from the git identity)
#
# Require an explicit remote to avoid cloning the wrong vault.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
case "${1:-}" in
  ""|--cli-only) ;;
  -h|--help) printf 'Usage: bin/install-worklog.sh [--cli-only]\n'; exit 0 ;;
  *) echo "install-worklog: unknown argument: $1" >&2; exit 2 ;;
esac

CLI="${WORKLOG_INSTALL_BIN:-$HOME/.local/bin/worklog}"
"$REPO_ROOT/packages/worklog/scripts/install.sh"
[[ "${1:-}" != "--cli-only" ]] || exit 0

probe="$("$CLI" bootstrap probe)"
vaults="$(sed -n 's/^VAULTS=//p' <<<"$probe")"

remote="${WORKLOG_REMOTE:-}"
if [[ -z "$remote" ]]; then
  echo "install-worklog: WORKLOG_REMOTE unset — no vault cloned."
  if [[ "${vaults:-0}" -gt 0 ]]; then
    echo "install-worklog: vaults already here (path, origin, namespace, author):"
    grep $'^vault\t' <<<"$probe" | cut -f2- | sed 's/^/  /'
    echo "install-worklog: record this instance in each: worklog bootstrap apply --repo <path> --ns <ns>"
  else
    echo "install-worklog: next: WORKLOG_REMOTE=<url> bin/install-worklog.sh, or /worklog init"
  fi
  exit 0
fi

# owner/repo short form -> GitHub HTTPS URL. Anything with a scheme, a colon
# (scp-style SSH) or a leading / or . is already a location git understands.
case "$remote" in
  *://*|*:*|/*|.*) ;;
  */*) remote="https://github.com/$remote.git" ;;
  *) echo "install-worklog: WORKLOG_REMOTE='$remote' is neither a git URL nor owner/repo" >&2; exit 2 ;;
esac

target="${WORKLOG_TARGET:-$(sed -n 's/^SUGGESTED_REPO=//p' <<<"$probe")}"
args=(apply --repo "$target" --remote "$remote")
[[ -n "${WORKLOG_NS:-}" ]] && args+=(--ns "$WORKLOG_NS")
"$CLI" bootstrap "${args[@]}"
echo "install-worklog: next: /worklog init  (inside Claude Code)"
