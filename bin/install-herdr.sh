#!/usr/bin/env bash
# Build packages/fleet, link fleet-* templates into herdr-core's template
# directory, remove superseded bash herdr-fleet/herdr-agent symlinks if ours,
# and link MCP/launcher wrappers onto PATH.

set -euo pipefail

DRY_RUN=0
case "${1:-}" in
  "") ;;
  --dry-run) DRY_RUN=1 ;;
  -h|--help)
    cat <<'EOF'
usage: bin/install-herdr.sh [--dry-run]
  --dry-run  print intended actions without changing files
EOF
    exit 0
    ;;
  *) echo "install-herdr: unknown flag $1" >&2; exit 2 ;;
esac

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FLEET_DIR="$REPO_ROOT/packages/fleet"
SOURCE_DIR="$FLEET_DIR/templates"
TEMPLATE_DIR="${HERDR_TEMPLATE_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/herdr-core/templates}"
BIN_DIR="${HERDR_BIN_DIR:-$HOME/.local/bin}"

[[ -d "$SOURCE_DIR" ]] || { echo "install-herdr: templates missing at $SOURCE_DIR" >&2; exit 1; }

link_template() {
  local src="$1" dst="$2"
  if [[ -L "$dst" && "$(readlink "$dst")" == "$src" ]]; then
    return
  fi
  if [[ -e "$dst" || -L "$dst" ]]; then
    local backup="$dst.pre-dotfiles"
    if [[ -e "$backup" || -L "$backup" ]]; then
      echo "install-herdr: refusing to overwrite existing backup: $backup" >&2
      exit 1
    fi
    if [[ $DRY_RUN -eq 1 ]]; then
      echo "  [dry-run] move $dst to $backup"
    else
      mv "$dst" "$backup"
    fi
  fi
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "  [dry-run] link $src to $dst"
  else
    ln -s "$src" "$dst"
    echo "  linked template: $dst"
  fi
}

link_bin() {
  local src="$1" dst="$2"
  if [[ ! -f "$src" ]]; then
    echo "install-herdr: binary missing at $src" >&2
    exit 1
  fi
  if [[ -L "$dst" && "$(readlink "$dst")" == "$src" ]]; then
    return
  fi
  if [[ ! -e "$dst" && ! -L "$dst" ]]; then
    if [[ $DRY_RUN -eq 1 ]]; then
      echo "  [dry-run] link $src to $dst"
    else
      mkdir -p "$(dirname "$dst")"
      ln -s "$src" "$dst"
      echo "  linked binary: $dst"
    fi
  else
    echo "  binary exists, not ours: $dst (leave it; remove by hand to adopt)" >&2
  fi
}

remove_old_symlink() {
  local old="$1" dst="$2"
  if [[ -L "$dst" && "$(readlink "$dst")" == "$old" ]]; then
    if [[ $DRY_RUN -eq 1 ]]; then
      echo "  [dry-run] remove superseded symlink $dst"
    else
      rm -f "$dst"
      echo "  removed superseded symlink: $dst"
    fi
  fi
}

if [[ $DRY_RUN -eq 0 ]]; then
  mkdir -p "$TEMPLATE_DIR"
fi
for src in "$SOURCE_DIR"/fleet-*.md; do
  [[ -e "$src" ]] || continue
  link_template "$src" "$TEMPLATE_DIR/$(basename "$src")"
done

# Build and install the Go fleet CLI.
if command -v go >/dev/null 2>&1; then
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "  [dry-run] go build -buildvcs=false -o $BIN_DIR/fleet ./cmd/fleet (in $FLEET_DIR)"
  else
    mkdir -p "$BIN_DIR"
    ( cd "$FLEET_DIR" && go build -buildvcs=false -o "$BIN_DIR/fleet" ./cmd/fleet )
    echo "  built binary: $BIN_DIR/fleet"
  fi
else
  echo "  warning: go not found on PATH — skipped building $BIN_DIR/fleet" >&2
fi

# Install the orchestrator guard hooks into harness configs (agy, claude,
# gemini, opencode; codex is reported unsupported). Runs after the build so the
# installed fleet binary is the one the hooks invoke. Dry-run only prints the
# plan: executing a possibly stale installed binary could abort the script
# under set -e before the symlink cleanup below runs.
if [[ $DRY_RUN -eq 1 ]]; then
  echo "  [dry-run] $BIN_DIR/fleet setup --hooks-only"
elif [[ -x "$BIN_DIR/fleet" ]]; then
  "$BIN_DIR/fleet" setup --hooks-only
else
  echo "  warning: fleet binary missing at $BIN_DIR/fleet — skipped harness hook install" >&2
fi

# Clean up superseded bash symlinks if they still point into this repo.
remove_old_symlink "$REPO_ROOT/bin/herdr-fleet" "$BIN_DIR/herdr-fleet"
remove_old_symlink "$REPO_ROOT/bin/herdr-agent" "$BIN_DIR/herdr-agent"

for bin_name in oc-opencode paper-mcp worklog-mcp gdrive-mcp; do
  [[ -f "$REPO_ROOT/bin/$bin_name" ]] || continue
  link_bin "$REPO_ROOT/bin/$bin_name" "$BIN_DIR/$bin_name"
done
