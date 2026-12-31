#!/usr/bin/env bash
# Post-install assertion. Returns non-zero if anything's broken.
#
# Checks (in order):
#   1. Runtime deps on PATH (python3, gh, git, rg, jq, direnv)
#   2. Python ≥ 3.10 (worklog lint helpers depend on 3.10+ syntax)
#   3. PyYAML importable (install-skills.sh uses it)
#   4. Each manifest skill present under Claude, shared-agent, and Cursor roots
#   5. _worklog repo present and on a clean HEAD
#   6. Hooks wired (.claude/settings.json mentions autosave)
#   7. gh auth (warn-only — works for unauth'd public-repo flows)

set -uo pipefail  # no -e: we collect all failures, exit non-zero at the end

# Four states, not three. OK / FAIL / WARN collapsed two different answers
# into WARN: "this is not installed" and "I could not tell". A missing reader
# then read the same as a passing one, which is the defect class CLAUDE.md
# records under "A diagnostic must separate absent from ok".
#
#   OK       checked, healthy
#   FAIL     checked, broken — gates the exit code
#   ABSENT   the thing genuinely is not here; actionable, and not a failure
#            on its own because some of it is optional
#   UNKNOWN  the probe itself could not answer. Never counts as healthy.
#   WARN     present and working, but worth saying
FAIL=0
WARN=0
ABSENT=0
UNKNOWN=0
say()     { printf "  %-7s %s\n" "$1" "$2"; }
ok()      { say "OK"      "$1"; }
fail()    { say "FAIL"    "$1"; FAIL=$((FAIL+1)); }
warn()    { say "WARN"    "$1"; WARN=$((WARN+1)); }
absent()  { say "ABSENT"  "$1"; ABSENT=$((ABSENT+1)); }
unknown() { say "UNKNOWN" "$1"; UNKNOWN=$((UNKNOWN+1)); }

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=packages/worklog/bin/python-runtime.sh
. "$REPO_ROOT/packages/worklog/bin/python-runtime.sh"
MANIFEST="$REPO_ROOT/manifest/skills.yaml"
CLAUDE_SKILLS_DIR="${CLAUDE_SKILLS_DIR:-$HOME/.claude/skills}"
AGENT_SKILLS_DIR="${AGENT_SKILLS_DIR:-$HOME/.agents/skills}"
CURSOR_SKILLS_DIR="${CURSOR_SKILLS_DIR:-$HOME/.cursor/skills}"
SKILL_ROOTS=("$CLAUDE_SKILLS_DIR" "$AGENT_SKILLS_DIR" "$CURSOR_SKILLS_DIR")
PROJECTS_DIR="${PROJECTS_DIR:-$HOME/Documents/projects}"

echo "doctor: runtime deps"
# Require a real executable, not merely a resolvable name. `command -v` also
# succeeds for a shell function, and a Claude Code shell defines `rg` as one
# that dispatches to the bundled ripgrep — so with the binary wiped this
# printed "OK rg rg" (the doubled word is the tell) while no script could run
# it. A path starting with / is the thing scripts actually need.
for tool in gh git rg jq direnv; do
  resolved="$(command -v "$tool" 2>/dev/null)"
  case "$resolved" in
    /*) ok "$tool $resolved" ;;
    "") fail "$tool not on PATH (INSTALL_RUNTIME_DEPS_YES=1 bin/install-runtime-deps.sh)" ;;
    *)  fail "$tool is a shell function or alias, not an executable — no script can run it" ;;
  esac
done

echo "doctor: package deps"
# node_modules is gitignored and per clone, so it does not arrive with a pull
# and a machine can have it in one checkout and not another. When it is absent
# the suite lane SKIPS: neither pass nor fail, and the summary still reads
# green. Measured 2026-09-18: 38 checks hidden behind one skip.
_pkg_seen=0
for _pj in "$REPO_ROOT"/packages/*/package.json; do
  [[ -f "$_pj" ]] || continue
  _pkg_seen=1
  _pd="$(dirname "$_pj")"; _pn="$(basename "$_pd")"
  if [[ -d "$_pd/node_modules" ]]; then
    ok "$_pn node_modules present"
  else
    warn "$_pn node_modules missing — its suite lane skips instead of running (cd packages/$_pn && npm install)"
  fi
done
[[ "$_pkg_seen" -eq 1 ]] || absent "no packages/*/package.json in this checkout"

echo "doctor: tracked-file drift"
# ~/.bashrc is a symlink into this clone, so anything appended to it shows up
# as a modified TRACKED file. The platform re-injects such a block on this
# workspace; it survives a pull, dies on a reset, and can carry content that
# must never be committed. Machine-local shell config belongs in
# ~/.shell_common.local, which is untracked by design.
# Separate "asked and nothing is dirty" from "could not ask". An extracted
# tarball or an exported tree has no .git, and reporting it clean would be a
# confident answer about a question that was never put -- the failure this
# whole section exists to surface.
if ! git -C "$REPO_ROOT" rev-parse --git-dir >/dev/null 2>&1; then
  unknown "$REPO_ROOT is not a git checkout — drift cannot be measured here"
  _drift=""
  _drift_unmeasurable=1
fi
: "${_drift_unmeasurable:=0}"
[[ "$_drift_unmeasurable" -eq 1 ]] || _drift="$(git -C "$REPO_ROOT" status --porcelain 2>/dev/null | awk '$1 ~ /M/ {print $2}')"
if [[ "$_drift_unmeasurable" -eq 1 ]]; then
  :
elif [[ -z "$_drift" ]]; then
  ok "no modified tracked files in $REPO_ROOT"
else
  while read -r _f; do
    [[ -n "$_f" ]] || continue
    case "$_f" in
      .bashrc|.zshrc|.profile|.bash_profile|.shell_common)
        # The case this check exists for: a shell dotfile is a symlink target
        # from $HOME, so an append lands on a tracked file.
        warn "$_f modified — machine-local shell config belongs in ~/.shell_common.local, not a tracked file" ;;
      *)
        # Any other modified file is ordinary uncommitted work. Say what was
        # observed rather than prescribing a fix for a problem it may not be.
        warn "$_f modified — uncommitted work in a checkout other sessions share" ;;
    esac
  done <<< "$_drift"
fi

echo "doctor: python"
DOTFILES_PYTHON="$(dotfiles_select_python)" || DOTFILES_PYTHON=""
python_ready=0
if dotfiles_python_version_ok "$DOTFILES_PYTHON"; then
  ok "$("$DOTFILES_PYTHON" -V) at $DOTFILES_PYTHON"
  if dotfiles_python_ok "$DOTFILES_PYTHON"; then
    ok "PyYAML importable at $DOTFILES_PYTHON"
    python_ready=1
  else
    fail "PyYAML unavailable at $DOTFILES_PYTHON (run bin/install-runtime-deps.sh)"
  fi
else
  fail "${DOTFILES_PYTHON:-python3 on PATH} needs Python 3.10+ (run bin/install-runtime-deps.sh)"
fi

echo "doctor: skills"
if [[ ! -f "$MANIFEST" ]]; then
  fail "manifest/skills.yaml missing"
elif [[ "$python_ready" == 0 ]]; then
  unknown "skill manifest requires a working Python with PyYAML"
else
  # Validation moved to install-skills.sh (council item #3 — install-time is
  # the right layer). Doctor just confirms presence here.
  # Skill-list error capture: a broken manifest used to silently produce an
  # empty list which passed the loop with "0 failures". Now: stderr captured,
  # empty-result-with-stderr = FAIL.
  skill_list_err=$(mktemp)
  skill_list=$("$DOTFILES_PYTHON" -c "
import sys
import yaml
print('\n'.join(f\"{s['name']}\\t{str(bool(s.get('optional'))).lower()}\" for s in yaml.safe_load(open(sys.argv[1]))['skills']))
" "$MANIFEST" 2>"$skill_list_err")
  if [[ -z "$skill_list" ]] && [[ -s "$skill_list_err" ]]; then
    fail "manifest parse error: $(cat "$skill_list_err")"
  fi
  rm -f "$skill_list_err"
  while IFS=$'\t' read -r name optional; do
    [[ -z "$name" ]] && continue
    for skill_root in "${SKILL_ROOTS[@]}"; do
      skill_md="$skill_root/$name/SKILL.md"
      if [[ -f "$skill_md" ]]; then
        ok "$name → $skill_md"
      elif [[ "$optional" == true ]]; then
        ok "$name optional and not installed at $skill_root"
      else
        warn "$name SKILL.md missing at $skill_root (run bin/install-skills.sh)"
      fi
    done
  done <<< "$skill_list"
fi

echo "doctor: worklog"
if [[ -d "$PROJECTS_DIR/_worklog/.git" ]]; then
  ok "_worklog cloned at $PROJECTS_DIR/_worklog"
  if [[ -z "$(git -C "$PROJECTS_DIR/_worklog" status --porcelain 2>/dev/null)" ]]; then
    ok "_worklog tree clean"
  else
    warn "_worklog tree has uncommitted changes"
  fi
else
  warn "_worklog not cloned (run bin/install-worklog.sh)"
fi

echo "doctor: hooks"
settings="$HOME/.claude/settings.json"
# Council item #4: smallest tool that works. jq -e returns non-zero when the
# filter result is false/null/missing; the filter asserts both events exist
# and at least one inner command contains "autosave".
if [[ ! -f "$settings" ]]; then
  warn "hooks not wired ($settings absent — run install-worklog.sh)"
elif ! jq empty "$settings" 2>/dev/null; then
  fail "settings.json malformed (not valid JSON)"
elif jq -e '
    [.hooks.PreCompact[]?.hooks[]?.command | strings] | any(. | contains("autosave"))
  ' "$settings" >/dev/null 2>&1 \
    && jq -e '
    [.hooks.SessionEnd[]?.hooks[]?.command | strings] | any(. | contains("autosave"))
  ' "$settings" >/dev/null 2>&1; then
  ok "Claude Code hooks wired (PreCompact + SessionEnd → autosave)"
else
  warn "hooks not wired (PreCompact + SessionEnd missing autosave commands in $settings)"
fi

echo "doctor: gh auth"
# Wrapped in `direnv exec`, deliberately. A tool shell loads no .envrc, so a
# bare `gh auth status` reports the machine-wide token whatever directory it
# names — see CLAUDE.md, "A tool shell has no direnv". Unwrapped, this check
# could report a healthy login while the tree it is standing in resolves a
# different account entirely.
if ! command -v gh >/dev/null; then
  absent "gh not installed (needed for private repos)"
elif ! command -v direnv >/dev/null; then
  unknown "gh auth unverifiable: direnv missing, so a bare check would report the machine-wide token rather than this tree's"
else
  gh_out="$(direnv exec "$REPO_ROOT" gh auth status 2>&1)"
  gh_rc=$?
  if [[ $gh_rc -eq 0 ]]; then
    ok "gh authenticated as $(printf '%s' "$gh_out" | sed -n 's/.*account \([^ ]*\).*/\1/p' | head -1) in $REPO_ROOT"
  elif printf '%s' "$gh_out" | grep -q 'is blocked'; then
    # direnv refused to load the .envrc, so the token this tree would use was
    # never resolved. That is an unanswered probe, not a rejected credential —
    # reporting it as FAIL is the same absent-vs-broken collapse this check
    # exists to remove. Seen first on a fresh git worktree, whose .envrc has
    # never been approved.
    unknown "gh auth unverifiable: .envrc not approved for $REPO_ROOT (run: direnv allow $REPO_ROOT)"
  elif printf '%s' "$gh_out" | grep -qi 'not logged\|no accounts'; then
    absent "gh not authenticated (gh auth login — needed for private repos)"
  else
    fail "gh auth rejected in $REPO_ROOT: $(printf '%s' "$gh_out" | grep -i 'failed\|error' | head -1)"
  fi
fi

# The identity gate, per vault. A hook that is not installed protects nothing,
# and WORKLOG_IDENTITY_DOMAIN unset makes pre-commit-identity report and skip.
# Both halves must hold, and each can fail in a different way — which is why
# this is read as four states rather than a boolean.
echo "doctor: aws sso"
# Three different things break here and all three present as "SSO is broken",
# which is why they are reported separately rather than as one verdict:
#   ~/.aws/config     root-owned and shipped in the image, so a restart REPLACES
#                     it — the sso-session migration reverts and the next login
#                     mints a token that cannot refresh.
#   ~/.aws/sso/cache  coder-owned and on the container overlay, so a restart
#                     DELETES it — the directory is simply gone and the CLI says
#                     "Token for super does not exist", which reads as an expiry.
#   the token         short-lived by design under sso-session; only the absence
#                     of a refreshToken means a daily login.
# No site value appears below: this checks structure, never account ids or urls.
AWS_CANON="${AWS_CANON:-/workspace/aws-config}"
AWS_CFG="$HOME/.aws/config"
AWS_CACHE="$HOME/.aws/sso/cache"
AWS_PERSIST="${AWS_SSO_CACHE:-/workspace/.aws-sso-cache}"

if [ ! -e "$AWS_CFG" ]; then
  absent "$AWS_CFG not present (no AWS configured here)"
elif [ ! -r "$AWS_CANON" ]; then
  absent "no canonical AWS config at $AWS_CANON — drift after a restart cannot be detected"
elif cmp -s "$AWS_CANON" "$AWS_CFG"; then
  ok "$AWS_CFG matches the canonical copy"
elif grep -q '^\[sso-session' "$AWS_CANON" 2>/dev/null && ! grep -q '^\[sso-session' "$AWS_CFG" 2>/dev/null; then
  fail "$AWS_CFG lost its sso-session block — the image copy was restored; run bin/restore-home-links.sh"
else
  warn "$AWS_CFG differs from $AWS_CANON (not the known revert; diff them)"
fi

if [ -L "$AWS_CACHE" ]; then
  if [ "$(readlink "$AWS_CACHE")" = "$AWS_PERSIST" ]; then
    ok "$AWS_CACHE is linked to the persistent volume (a login survives a restart)"
  else
    warn "$AWS_CACHE links to $(readlink "$AWS_CACHE"), not $AWS_PERSIST"
  fi
elif [ -d "$AWS_CACHE" ]; then
  warn "$AWS_CACHE is a real directory on the overlay — the next restart deletes the login"
else
  absent "$AWS_CACHE not present (no SSO login yet, or a restart removed it)"
fi

# The token: absent is not a failure, it just means log in. No refreshToken IS
# worth flagging, because it is the difference between one login and a daily one.
aws_tok="$(find "$AWS_CACHE/" -maxdepth 1 -name '*.json' 2>/dev/null | head -50)"
if [ -z "$aws_tok" ]; then
  absent "no SSO token cached — run: aws sso login --sso-session <name>"
else
  # EXPIRY, not just the presence of a refreshToken. A refreshToken key proves
  # the sso-session layout is in use; it does NOT prove the token still works.
  # Refresh is bounded by the IAM Identity Center session duration, and once
  # that is reached the CLI fails with "Token has expired and refresh failed"
  # while the cache still looks perfectly healthy. Measured 2026-09-29: a token
  # that had refreshed silently for ~11.6h reported "present and refreshable"
  # here while every aws call returned 255.
  aws_state="$(printf '%s\n' "$aws_tok" | "$DOTFILES_PYTHON" -c '
import json,sys,datetime
now=datetime.datetime.now(datetime.timezone.utc)
best=None
for line in sys.stdin.read().split():
    try: d=json.load(open(line))
    except Exception: continue
    if "accessToken" not in d: continue
    live=False
    try:
        live = datetime.datetime.fromisoformat(d["expiresAt"].replace("Z","+00:00")) > now
    except Exception:
        best = best or "unreadable-expiry"; continue
    if live:
        best = "refreshable" if "refreshToken" in d else "no-refresh"
        if best == "refreshable": break
    elif best is None:
        best = "expired"
print(best or "registration-only")' 2>/dev/null)"
  case "$aws_state" in
    refreshable)      ok     "SSO token present, unexpired and refreshable" ;;
    expired)          fail   "SSO token EXPIRED and refresh failed — the Identity Center session duration was reached; run: aws sso login --sso-session <name>" ;;
    unreadable-expiry) unknown "SSO token cached but its expiresAt could not be read" ;;
    no-refresh)       warn   "SSO token has no refreshToken — expect a login every session (legacy layout?)" ;;
    registration-only) absent "only a client registration cached, no access token — log in" ;;
    *)                unknown "could not read the SSO token cache" ;;
  esac
fi

echo "doctor: vault identity gate"
# Overridable so the states below can be exercised against scratch vaults;
# a check whose failure paths cannot be reached is not a check.
# $WORKLOG_REPO is the clone this machine actually commits to; a Coder
# workspace keeps it at /workspace/worklog, outside both defaults, so a clone
# with no hooks at all passed this section unseen (2026-10-06).
default_vaults="$HOME/Documents/oss/_worklog:$PROJECTS_DIR/_worklog"
case ":$default_vaults:" in
  *":${WORKLOG_REPO:-}:"*) ;;
  *) [[ -n "${WORKLOG_REPO:-}" ]] && default_vaults="$default_vaults:$WORKLOG_REPO" ;;
esac
IFS=':' read -r -a VAULTS <<< "${WORKLOG_VAULTS:-$default_vaults}"
for vault in "${VAULTS[@]}"; do
  short="${vault/#$HOME/~}"
  if [[ ! -d "$vault/.git" ]]; then
    absent "$short not cloned here"
    continue
  fi
  # --local only: an outer (system/global) hooksPath is the platform scanner,
  # and in that CHAIN mode the worklog hooks are links in .git/hooks/.
  hooks="$(git -C "$vault" config --local core.hooksPath 2>/dev/null)"
  case "$hooks" in
    "")  hooks="$vault/.git/hooks" ;;
    /*)  ;;
    *)   hooks="$vault/$hooks" ;;
  esac
  if [[ ! -e "$hooks/pre-commit" ]]; then
    fail "$short worklog hooks not installed: commits skip lint (packages/worklog/bin/install-hooks.sh --data-root=$vault --write --git-hooks-only)"
    continue
  fi
  if [[ ! -e "$hooks/pre-commit-identity" ]]; then
    fail "$short identity hook not installed (bin/install-hooks.sh --write)"
    continue
  fi
  # Resolve the domain the way pre-commit-identity does: WORKLOG_IDENTITY_DOMAIN,
  # else the clone's `git config --local worklog.identityDomain`. Reading only
  # the env var reported a gate the hook enforces as DISARMED.
  cfg_domain="$(git -C "$vault" config --local --get worklog.identityDomain 2>/dev/null)"
  if ! command -v direnv >/dev/null; then
    if [[ -n "$cfg_domain" ]]; then
      ok "$short identity gate armed (worklog.identityDomain)"
    else
      unknown "$short gate unverifiable: direnv missing, so WORKLOG_IDENTITY_DOMAIN cannot be read the way a commit reads it"
    fi
    continue
  fi
  # Read it from the vault, not from here: an export in a parent scope proves
  # nothing about what the consumer sees.
  domain="$(cd "$vault" && direnv exec . sh -c 'printf %s "${WORKLOG_IDENTITY_DOMAIN:-}"' 2>/dev/null)"
  [[ -n "$domain" ]] || domain="$cfg_domain"
  if [[ -n "$domain" ]]; then
    ok "$short identity gate armed"
  else
    fail "$short identity gate DISARMED: hook installed but neither WORKLOG_IDENTITY_DOMAIN nor worklog.identityDomain is set, so it reports and skips"
  fi
done

echo "doctor: dotfiles push gate"
# bin/git-hooks/pre-push is the only thing between a commit and the public
# remote. It was simply not wired in a Coder clone (2026-10-08): .git/hooks
# was empty, nothing reported it, and pushes would have reached GitHub
# unscanned. Judged by the hook's own marker, not by a file existing, so an
# unrelated pre-push reads as unwired. Overridable for the state fixtures.
dot="${DOTFILES_REPO:-$REPO_ROOT}"
if ! git -C "$dot" rev-parse --git-dir >/dev/null 2>&1; then
  absent "no git checkout at $dot"
else
  public=""; private=""
  for r in $(git -C "$dot" remote); do
    if [[ "$(git -C "$dot" config --bool --get "remote.$r.dotfiles-private" 2>/dev/null)" == true ]]; then
      private="$private $r"
    else
      public="$public $r"
    fi
  done
  hooks="$(git -C "$dot" config --local core.hooksPath 2>/dev/null)"
  case "$hooks" in
    "") hooks="$(git -C "$dot" rev-parse --path-format=absolute --git-dir)/hooks" ;;
    /*) ;;
    *)  hooks="$dot/$hooks" ;;
  esac
  if [[ -z "$public" ]]; then
    ok "no public remote; nothing to gate (private:${private:- none})"
  elif grep -qs 'dotfiles-private' "$hooks/pre-push"; then
    ok "push gate armed for${public} (private:${private:- none})"
  else
    fail "pushes to${public} are UNSCANNED: pre-push gate not wired (bin/install-hooks.sh --write)"
  fi
fi

echo "doctor: impeccable on demand"
# The plugin's hooks run its downloaded engine at every session start and after
# every Edit/Write, in every session, and its per-edit check defaults to ON. On
# demand means the plugin stays disabled and the skill is a plain user link.
# Overridable for the state fixtures.
ch="${DOCTOR_CLAUDE_HOME:-$HOME/.claude}"
imp_on="$("$DOTFILES_PYTHON" -c '
import json,sys
try: print(json.load(open(sys.argv[1])).get("enabledPlugins",{}).get("impeccable@impeccable") is True)
except Exception: print("unknown")' "$ch/settings.json" 2>/dev/null)"
if [[ "$imp_on" == True ]]; then
  fail "impeccable plugin ENABLED: its hooks run on every edit in every session (bin/install-impeccable.sh --write)"
elif [[ "$imp_on" == unknown ]]; then
  unknown "impeccable state unreadable: $ch/settings.json missing or not JSON"
elif [[ -e "$ch/skills/impeccable/SKILL.md" ]]; then
  ok "impeccable available on demand; plugin hooks not enabled"
else
  absent "impeccable not set up (bin/install-impeccable.sh --write)"
fi

echo
summary="$FAIL failure(s), $WARN warning(s), $ABSENT absent, $UNKNOWN unknown"
if [[ $FAIL -eq 0 && $UNKNOWN -eq 0 ]]; then
  echo "doctor: $summary — all critical checks passed"
  exit 0
elif [[ $FAIL -eq 0 ]]; then
  # An unanswered probe is not a pass. Exit 2 keeps it distinct from a real
  # failure so a caller can tell "broken" from "could not tell".
  echo "doctor: $summary — nothing failed, but some checks could not answer"
  exit 2
else
  echo "doctor: $summary — fix failures and re-run"
  exit 1
fi
