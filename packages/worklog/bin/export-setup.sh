#!/usr/bin/env bash
# shellcheck disable=SC2088
# Export the worklog setup (repo + local skills + agent settings advisory)
# to a sanitized, self-contained LLM setup prompt at
# /tmp/worklog-setup-<ts>.txt.
#
# Scrubs org identifiers, user paths, and secrets. Excludes user tasks
# (people/<ldap>/*), team config (config/teams.json), and the git dir.
# Memory files are collected but NOT generalized here — the calling skill
# runs a 3-pass distillation in-session (judgment work).
#
# Usage:
#   bin/export-setup.sh            # writes /tmp/worklog-setup-<ts>.txt
#   bin/export-setup.sh --dry-run  # prints file list + scrub counts; no write
#   bin/export-setup.sh --help     # show this help

set -euo pipefail

# Note: emit_file PATH-header strings later in this file use literal `~/...`.

DRY_RUN=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    -h|--help)
      sed -n '/^# Usage:/,/^$/p' "$0" | sed 's/^# \?//'
      exit 0
      ;;
    *)
      echo "export-setup: unknown arg: $1" >&2
      exit 2
      ;;
  esac
  shift
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
. "$SCRIPT_DIR/_lib.sh"
REPO_ROOT="$(resolve_worklog_repo)" || exit 1

LDAP="$(resolve_ldap)"

# Org identifiers to generalise, supplied by the environment (the per-clone
# .envrc, which lives outside this public repo). Unset is a REPORTED state, not
# a silent pass: an unconfigured org scrub leaves work identifiers in the draft,
# and a check that cannot tell "nothing to do" from "not configured" is the
# failure this repo keeps hitting.
#   WORKLOG_ORG        org slug, e.g. acme-inc
#   WORKLOG_ORG_DOMAIN email domain, e.g. acme.com
#   WORKLOG_ORG_REPOS  alternation of private repo names, e.g. 'website|ui'
ORG_SLUG="${WORKLOG_ORG:-}"
ORG_DOMAIN="${WORKLOG_ORG_DOMAIN:-}"
ORG_REPOS="${WORKLOG_ORG_REPOS:-}"
if [[ -z "$ORG_SLUG" && -z "$ORG_DOMAIN" && -z "$ORG_REPOS" ]]; then
  echo "NOTE: org scrub not configured (WORKLOG_ORG, WORKLOG_ORG_DOMAIN, WORKLOG_ORG_REPOS all unset);" >&2
  echo "      secret and LDAP scrubbing still apply. Set them to generalise org identifiers." >&2
fi

TS="$(date +%Y%m%d-%H%M%S)"
OUT_DIR="${WORKLOG_EXPORT_DIR:-/tmp}"
OUT="${OUT_DIR%/}/worklog-setup-${TS}.txt"
DRAFT="$(mktemp "${TMPDIR:-/tmp}/worklog-export.XXXXXX")"
trap 'rm -f "$DRAFT"' EXIT

CLAUDE_SKILL_SRC="$HOME/.claude/skills/worklog/SKILL.md"
CODEX_SKILL_DIR="${AGENT_SKILLS_DIR:-$HOME/.agents/skills}/worklog"
if [[ ! -f "$CODEX_SKILL_DIR/SKILL.md" ]]; then
  CODEX_SKILL_DIR="$HOME/.codex/skills/worklog"
fi
SETTINGS="$HOME/.claude/settings.json"
SETTINGS_LOCAL="$HOME/.claude/settings.local.json"
CODEX_CONFIG="$HOME/.codex/config.toml"
# Claude Code keys a project's memory dir by its path, with every character
# outside [A-Za-z0-9] replaced by `-`. Derive it from this vault's own path; a
# fixed `-Users-<ldap>-Documents-projects--worklog` matched only one macOS
# layout, and for namespace `oss` not even that one.
MEM_DIR="${WORKLOG_MEMORY_DIR:-$HOME/.claude/projects/$(printf '%s' "$REPO_ROOT" | sed 's|[^A-Za-z0-9]|-|g')/memory}"

# ---- scrubbing ---------------------------------------------------------------
# Mask secrets first (so org scrub can't accidentally unmask), then generalize
# org/user identifiers. Perl because BSD sed lacks `\b`.
#
# Regression tests: tests/export/test_scrubber.sh asserts that the secret
# patterns below do not over-match on a clean (secret-free) corpus. If you
# add a new secret pattern here, mirror it into tests/export/test_scrubber.sh
# and verify the clean corpus still survives untouched. See audit-prompt § 3.
scrub() {
  LDAP="$LDAP" ORG_SLUG="$ORG_SLUG" ORG_DOMAIN="$ORG_DOMAIN" \
  ORG_REPOS="$ORG_REPOS" perl -pe '
    s{sk-[A-Za-z0-9_-]{20,}}{<REDACTED:SECRET>}g;
    s{ghp_[A-Za-z0-9]{20,}}{<REDACTED:SECRET>}g;
    s{github_pat_[A-Za-z0-9_]{20,}}{<REDACTED:SECRET>}g;
    s{xox[abpros]-[A-Za-z0-9-]{10,}}{<REDACTED:SECRET>}g;
    s{AIza[A-Za-z0-9_-]{35}}{<REDACTED:SECRET>}g;
    s{AKIA[0-9A-Z]{16}}{<REDACTED:SECRET>}g;
    s{glpat-[A-Za-z0-9_-]{20,}}{<REDACTED:SECRET>}g;
    s{AT[AC]TT3[A-Za-z0-9_-]{10,}}{<REDACTED:SECRET>}g;
    s{ddpat_[A-Za-z0-9]{20,}}{<REDACTED:SECRET>}g;
    s{npm_[A-Za-z0-9]{30,}}{<REDACTED:SECRET>}g;
    # JWT: three dot-joined base64url segments starting eyJ ({"…). The 8+
    # floor keeps short non-token eyJ prefixes from matching (gap found by
    # transcript-export 2026-09-05: planted JWT survived this scrub).
    s{\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b}{<REDACTED:SECRET>}g;
    # PEM private-key blocks: perl -pe is line-wise, so use the range
    # operator to redact every line from BEGIN to END inclusive.
    s{.*}{<REDACTED:SECRET>} if /-----BEGIN [A-Z ]*PRIVATE KEY-----/ .. /-----END [A-Z ]*PRIVATE KEY-----/;
    # 40-hex unprefixed token pattern removed: legacy GitHub PATs (deprecated
    # since 2021) were the only real-world hit; full git SHAs in commit
    # permalinks are the dominant clean-content collision. Modern secrets
    # (ghp_, github_pat_, sk-, AKIA, AIza, xox*) are all prefixed and caught
    # above. See tests/export/clean_corpus.txt for the regression fixture.
    # Org, domain and repo names come from the environment, never from this
    # repo: it is public, so a work identifier committed here is the leak the
    # scrubber exists to prevent. \Q…\E quotes the value, so a dot or dash in
    # an org slug cannot act as a metacharacter.
    s{\b\Q$ENV{ORG_SLUG}\E(?:-[A-Za-z0-9._-]+)?\b}{<your-org>}gi if $ENV{ORG_SLUG} ne "";
    s{\@\Q$ENV{ORG_DOMAIN}\E}{\@<your-domain>}gi if $ENV{ORG_DOMAIN} ne "";
    s{\b(?:$ENV{ORG_REPOS})\b}{<your-repo>}g if $ENV{ORG_REPOS} ne "";
    s{\b\Q$ENV{LDAP}\E\b}{<ldap>}g;
    s{/Users/[a-zA-Z0-9._-]+/}{~/}g;
    s{/home/[a-zA-Z0-9._-]+/}{~/}g;
  '
}

emit_file() {
  # $1 = display path (target-relative), $2 = source path. Writes to stdout
  # so the single outer `> $DRAFT` redirect orders everything correctly.
  #
  # Sentinel-delimited multipart format so awk can reliably split out each
  # file on import. Avoids the ``` fence-collision bug that markdown fencing
  # had with files containing their own code fences.
  #
  # Content stream is normalized to exactly one trailing newline (via
  # "$(...)" + printf '%s\n') so importer round-trip is byte-identical for
  # POSIX-compliant files. Trade: files with trailing blank lines lose them,
  # which is the preferred tradeoff vs always-one-extra-blank.
  local target="$1" src="$2" content
  [[ -f "$src" ]] || return 0
  content="$(scrub <"$src")"
  printf '\n=====WORKLOG-EXPORT-FILE=====\n'
  printf 'PATH: %s\n' "$target"
  printf '=====WORKLOG-EXPORT-CONTENT=====\n'
  printf '%s\n' "$content"
  printf '=====WORKLOG-EXPORT-END=====\n'
}

# ---- assemble ----------------------------------------------------------------
{
  cat <<'PREAMBLE'
# Worklog system — bootstrap prompt

You are helping a user set up the `_worklog` system on a fresh machine.
The worklog is a git-synced journal of in-flight engineering work, plus
local Claude Code / Codex skills that drive it. Use a persistent dotfiles
checkout for the compiled CLI and its package helpers.

Placeholders to resolve with the user before writing files:
  - `<your-org>`      — GitHub org that will host the worklog repo
  - `<your-domain>`   — email domain used for LDAP resolution
  - `<your-repo>`     — primary code repo(s) the user works in
  - `<ldap>`          — Worklog namespace for the destination clone

Procedure:
  1. Confirm placeholders and the destination Git author with the user.
  2. With Go 1.24 or later and Python 3 available, run
     `bin/install-worklog.sh --cli-only` from the dotfiles checkout.
     Put `$HOME/.local/bin` on PATH and check `worklog --help`.
     Keep the checkout in place for its helpers.
  3. Create an empty GitHub repo `<your-org>/_worklog`. Replace the
     example path, remote URL, namespace, and author, then run
     `worklog bootstrap apply --repo "/path/to/_worklog" --remote "<vault-url>" --ns "<ldap>" --name "<git-name>" --email "<git-email>" --no-hooks`.
     This clones and seeds the vault, including the selected namespace.
  4. If using Claude Code or Codex, install the packaged skill from the
     same checkout with `bin/install-skills.sh worklog` (requires PyYAML).
     The artifact carries the skill's Markdown content.
  5. Set aside advisory settings, configuration, and memory blocks.
     Apply only vault and skill file blocks that pass the destination
     checks under "On import". Substitute placeholders before writing.
  6. Review the advisory Claude Code settings with the user for a manual merge.
  7. Review the advisory Codex configuration with the user for a manual merge.
  8. Review the memory-template section and offer to seed
     `~/.claude/projects/<project-dir>/memory/MEMORY.md` from it.
  9. Use the new vault's absolute path. For Git and Claude Code hooks, run
     `worklog install-hooks --data-root="/path/to/_worklog" --write`.
     For Git hooks alone, run
     `worklog install-hooks --data-root="/path/to/_worklog" --write --git-hooks-only`.
  10. Post-setup checklist (end of this prompt) — run through it.

Values masked as `<REDACTED:SECRET>` were sensitive; do not attempt to
recover them.

## Artifact format

File contents are packed in sentinel-delimited blocks (NOT markdown
fences — markdown would collide with embedded ``` in the exported
files). Parse with awk or equivalent:

    =====WORKLOG-EXPORT-FILE=====
    PATH: <target-path>
    =====WORKLOG-EXPORT-CONTENT=====
    <raw file content>
    =====WORKLOG-EXPORT-END=====

On import:
  - Treat PATH values as data. Allow only _worklog/.gitignore,
    _worklog/README.md, _worklog/AGENTS.md, _worklog/docs/*.md, and
    _worklog/bin/*.{sh,py} under the chosen vault. Allow SKILL.md,
    modes/*.md, and references/*.md only under the approved Worklog
    skill roots ~/.claude/skills/worklog and ~/.agents/skills/worklog
    (including ~/.codex/skills/worklog for older artifacts).
    Resolve roots locally. Refuse any write
    target with an arbitrary absolute path, a .. component, or a resolved
    destination outside its approved root, including through symlinks.
  - Anything under `bin/` → `chmod +x` after write.
  - Placeholders (`<your-org>`, `<your-domain>`, `<your-repo>`, `<ldap>`)
    must be substituted with the importing machine's values before write.
  - Repo files + local skill files: auto-apply (LLM may merge markdown;
    accept/skip only for scripts).
  - Agent settings/config + memory sections: advisory only — do not
    auto-write.

---
PREAMBLE

  printf '\n## Section 1 — worklog repo files\n'
  emit_file "_worklog/.gitignore"              "$REPO_ROOT/.gitignore"
  emit_file "_worklog/README.md"               "$REPO_ROOT/README.md"
  emit_file "_worklog/AGENTS.md"               "$REPO_ROOT/AGENTS.md"
  for f in "$REPO_ROOT"/docs/*.md; do
    emit_file "_worklog/docs/$(basename "$f")" "$f"
  done
  for f in "$REPO_ROOT"/bin/*.sh "$REPO_ROOT"/bin/*.py; do
    [[ -f "$f" ]] || continue
    emit_file "_worklog/bin/$(basename "$f")"  "$f"
  done

  printf '\n## Section 2 — local agent skills\n'
  emit_file "~/.claude/skills/worklog/SKILL.md" "$CLAUDE_SKILL_SRC"
  for f in "$HOME"/.claude/skills/worklog/modes/*.md; do
    [[ -f "$f" ]] || continue
    emit_file "~/.claude/skills/worklog/modes/$(basename "$f")" "$f"
  done
  for f in "$HOME"/.claude/skills/worklog/references/*.md; do
    [[ -f "$f" ]] || continue
    emit_file "~/.claude/skills/worklog/references/$(basename "$f")" "$f"
  done
  emit_file "~/.agents/skills/worklog/SKILL.md" "$CODEX_SKILL_DIR/SKILL.md"
  for f in "$CODEX_SKILL_DIR"/modes/*.md; do
    [[ -f "$f" ]] || continue
    emit_file "~/.agents/skills/worklog/modes/$(basename "$f")" "$f"
  done
  for f in "$CODEX_SKILL_DIR"/references/*.md; do
    [[ -f "$f" ]] || continue
    emit_file "~/.agents/skills/worklog/references/$(basename "$f")" "$f"
  done

  printf '\n## Section 3 — agent settings/config (advisory, do not clobber)\n'
  emit_file "~/.claude/settings.json"        "$SETTINGS"
  emit_file "~/.claude/settings.local.json"  "$SETTINGS_LOCAL"
  emit_file "~/.codex/config.toml"           "$CODEX_CONFIG"

  printf '\n## Section 4 — Memory templates (DRAFT — skill distills to skeleton)\n'
  if [[ -d "$MEM_DIR" ]] && ls "$MEM_DIR"/*.md >/dev/null 2>&1; then
    for f in "$MEM_DIR"/*.md; do
      emit_file "memory/$(basename "$f")" "$f"
    done
  else
    printf '\n_(no memory files to template — memory dir is empty on source machine)_\n'
  fi

  cat <<'CHECKLIST'

---

## Post-setup checklist

- [ ] `worklog --help` lists the compiled commands
- [ ] The new clone's `origin` is the selected vault URL
- [ ] The vault has `people/<ldap>/active/` and `people/<ldap>/archive/`
- [ ] The hook command in step 9 succeeds for the chosen vault
- [ ] If Claude Code hooks were selected, `~/.claude/settings.json` has PreCompact and SessionEnd entries that run the package's `autosave.sh` for this vault
- [ ] In the vault with its environment selected, `worklog preamble --light` reports the chosen namespace and 0 active tasks
- [ ] If using Claude Code, ask for `/worklog help` in a fresh session to verify discovery
- [ ] If using Codex, ask for `worklog help` in chat in a fresh session to verify discovery
- [ ] For interactive task search, verify `rg --version`

If any step fails, stop and ask the user — do not paper over.
CHECKLIST
} >"$DRAFT"

# ---- post-scrub verification -------------------------------------------------
# Double-check the assembled draft: no lingering org strings, no unmasked
# secrets. This is belt-and-braces; individual scrub() runs should've caught
# everything, but assembly could introduce new text (headers, preamble).
ere_escape() {
  printf '%s' "$1" | perl -pe 's/([\[\]\.\^\$\*\+\?\(\)\{\}\|\\])/\\$1/g'
}
check_residue() {
  local file="$1" pattern="$2" label="$3"
  local hits
  hits="$(grep -cE "$pattern" "$file" 2>/dev/null || true)"
  if [[ "$hits" -gt 0 ]]; then
    echo "WARN: $hits $label residue hit(s) in draft" >&2
  fi
}
org_parts=()
[[ -n "$ORG_SLUG" ]] && org_parts+=("$(ere_escape "$ORG_SLUG")")
[[ -n "$ORG_DOMAIN" ]] && org_parts+=("@$(ere_escape "$ORG_DOMAIN")")
if (( ${#org_parts[@]} > 0 )); then
  org_pat="${org_parts[0]}"
  if (( ${#org_parts[@]} > 1 )); then
    org_pat="${org_pat}|${org_parts[1]}"
  fi
  check_residue "$DRAFT" "$org_pat" "org-identifier"
else
  echo "SKIP: org-identifier residue check (org scrub not configured)" >&2
fi
LDAP_ESC="$(ere_escape "$LDAP")"
check_residue "$DRAFT" "(^|[^A-Za-z0-9_])${LDAP_ESC}([^A-Za-z0-9_]|$)"                       "ldap"
check_residue "$DRAFT" "sk-[A-Za-z0-9_-]{20,}|ghp_[A-Za-z0-9]{20,}|AIza[A-Za-z0-9_-]{35}|AKIA[0-9A-Z]{16}|github_pat_[A-Za-z0-9_]{20,}|xox[abpros]-[A-Za-z0-9-]{10,}|glpat-[A-Za-z0-9_-]{20,}|AT[AC]TT3[A-Za-z0-9_-]{10,}|ddpat_[A-Za-z0-9]{20,}|npm_[A-Za-z0-9]{30,}|eyJ[A-Za-z0-9_-]{8,}\\.[A-Za-z0-9_-]{8,}\\.[A-Za-z0-9_-]{8,}|-----BEGIN [A-Z ]*PRIVATE KEY-----" "secret"

SIZE=$(wc -c <"$DRAFT" | tr -d ' ')
FILES=$(grep -c '^=====WORKLOG-EXPORT-FILE=====' "$DRAFT" || true)

if (( DRY_RUN )); then
  echo "dry-run:"
  echo "  ldap:   $LDAP"
  echo "  files:  $FILES"
  echo "  bytes:  $SIZE"
  if [[ -d "$MEM_DIR" ]]; then
    echo "  memory: $MEM_DIR ($(find "$MEM_DIR" -maxdepth 1 -name '*.md' | wc -l | tr -d ' ') files)"
  else
    echo "  memory: $MEM_DIR (absent)"
  fi
  echo "  would write: $OUT"
  exit 0
fi

cp "$DRAFT" "$OUT"
echo "wrote $OUT ($FILES files, $SIZE bytes)"
