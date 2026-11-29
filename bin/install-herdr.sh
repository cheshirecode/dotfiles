#!/usr/bin/env bash
# Link oc-* fleet templates into herdr-core's template directory.
# Templates are the lanes an oc-herdr spawn can start; see bin/oc-herdr.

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
SOURCE_DIR="$REPO_ROOT/templates/herdr-core"
TEMPLATE_DIR="${HERDR_TEMPLATE_DIR:-$HOME/.config/herdr-core/templates}"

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

if [[ $DRY_RUN -eq 0 ]]; then
  mkdir -p "$TEMPLATE_DIR"
fi
for src in "$SOURCE_DIR"/*.md; do
  [[ -e "$src" ]] || continue
  link_template "$src" "$TEMPLATE_DIR/$(basename "$src")"
done

# The launcher goes on PATH: herdr children inherit the core's env without
# direnv hooks, so lane templates call oc-opencode, which reloads the
# checkout's .envrc before exec'ing opencode (MCP {env:...} paths resolve).
LAUNCHER_SRC="$REPO_ROOT/bin/oc-opencode"
LAUNCHER_BIN="${OC_OPencode_BIN_DIR:-$HOME/.local/bin/oc-opencode}"
if [[ -x "$LAUNCHER_SRC" || -f "$LAUNCHER_SRC" ]]; then
  if [[ ! -e "$LAUNCHER_BIN" || "$(readlink "$LAUNCHER_BIN" 2>/dev/null)" == "$LAUNCHER_SRC" ]]; then
    if [[ $DRY_RUN -eq 1 ]]; then
      echo "  [dry-run] link $LAUNCHER_SRC to $LAUNCHER_BIN"
    else
      mkdir -p "$(dirname "$LAUNCHER_BIN")"
      ln -sfn "$LAUNCHER_SRC" "$LAUNCHER_BIN"
      echo "  linked launcher: $LAUNCHER_BIN"
    fi
  else
    echo "  launcher exists, not ours: $LAUNCHER_BIN (leave it; remove by hand to adopt)" >&2
  fi
fi
