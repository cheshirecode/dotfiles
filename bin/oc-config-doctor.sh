#!/usr/bin/env bash
# oc-config-doctor: guards for the opencode config and its running service.
#
# Incidents it exists for (2026-11-29 gemini-direct arc):
#   1. The long-lived `opencode serve --service` daemon served an older
#      config for hours while `opencode run` kept failing, so every config
#      edit read as "still broken". Four contradictory verdicts came from
#      one stale process. Guard: compare the model the SERVICE reports with
#      the model the FILE declares — a mismatch means "restart the
#      service", not "fix the config again".
#   2. Model ids drifted three ways (models.dev catalog, the key's own
#      Google project catalog, retired ids like gemini-2.5-*). Guard: every
#      id the config references must appear in `opencode models` of the
#      INSTALLED binary — derived from the registry, never a hardcoded list.
#   3. Provider option keys drifted across builds (npm/options vs
#      package/settings). Not guardable by name; the parse check plus the
#      service cross-check catch the consequences.
#
# Exit codes separate the states (ok / broken / stale / unknown):
#   0 ok   1 config broken   2 service stale   3 opencode absent or unreachable

set -uo pipefail

CONFIG="${OC_CONFIG:-$HOME/.config/opencode/opencode.jsonc}"
PROG="oc-config-doctor"
die() { printf '%s: %s\n' "$PROG" "$*" >&2; exit "${2:-1}"; }

# --- opencode present? Absent is a state, not a pass. ---
if ! command -v opencode >/dev/null 2>&1; then
  die "opencode not on PATH — config checks skipped, nothing verified" 3
fi

# --- 1. The file must parse (JSONC: comments + trailing commas). ---
[[ -e "$CONFIG" ]] || die "config not found at $CONFIG" 3
python3 - "$CONFIG" <<'PY' || die "config does not parse (see error above)" 1
import json, re, sys
t = open(sys.argv[1]).read()
out, i, in_str, esc = [], 0, False, False
while i < len(t):
    c = t[i]
    if in_str:
        out.append(c)
        if esc: esc = False
        elif c == '\\': esc = True
        elif c == '"': in_str = False
        i += 1; continue
    if c == '"': in_str = True; out.append(c); i += 1; continue
    if c == '/' and i + 1 < len(t) and t[i+1] == '/':
        while i < len(t) and t[i] != '\n': i += 1
        continue
    if c == '/' and i + 1 < len(t) and t[i+1] == '*':
        i += 2
        while i + 1 < len(t) and not (t[i] == '*' and t[i+1] == '/'): i += 1
        i += 2; continue
    out.append(c); i += 1
j = re.sub(r',\s*([}\]])', r'\1', ''.join(out))
json.loads(j)
PY

# --- 2. Stale-service differential: file vs running service. ---
file_model="$(python3 - "$CONFIG" <<'PY'
import json, re, sys
t = open(sys.argv[1]).read()
out, i, in_str, esc = [], 0, False, False
while i < len(t):
    c = t[i]
    if in_str:
        out.append(c)
        if esc: esc = False
        elif c == '\\': esc = True
        elif c == '"': in_str = False
        i += 1; continue
    if c == '"': in_str = True; out.append(c); i += 1; continue
    if c == '/' and i + 1 < len(t) and t[i+1] == '/':
        while i < len(t) and t[i] != '\n': i += 1
        continue
    if c == '/' and i + 1 < len(t) and t[i+1] == '*':
        i += 2
        while i + 1 < len(t) and not (t[i] == '*' and t[i+1] == '/'): i += 1
        i += 2; continue
    out.append(c); i += 1
cfg = json.loads(re.sub(r',\s*([}\]])', r'\1', ''.join(out)))
print(cfg.get("model", ""))
PY
)"
svc_json="$(python3 - <<'PY' 2>/dev/null
import subprocess, sys

result = subprocess.run(
    ["opencode", "debug", "config"], stdout=subprocess.PIPE,
    stderr=subprocess.DEVNULL, timeout=20,
)
sys.stdout.buffer.write(result.stdout)
sys.exit(result.returncode)
PY
)" || die "opencode debug config unreachable — service state unknown" 3
svc_model="$(printf '%s' "$svc_json" | python3 -c '
import json, sys
d = json.load(sys.stdin)
info = d[0]["info"] if isinstance(d, list) else d
m = info.get("model") or {}
print("{}/{}".format(m.get("providerID",""), m.get("model","")))' 2>/dev/null)"
if [[ -n "$file_model" && -n "$svc_model" && "$file_model" != "$svc_model" ]]; then
  printf '%s: STALE SERVICE — file says %s, running service says %s\n' "$PROG" "$file_model" "$svc_model" >&2
  printf '%s: restart the opencode service (kill the serve process; it respawns on next command)\n' "$PROG" >&2
  exit 2
fi

# --- 3. Model-id drift: every referenced id must exist in the installed binary's registry. ---
python3 - "$CONFIG" "$svc_json" <<'PY' || exit 1
import json, re, subprocess, sys
t = open(sys.argv[1]).read()
out, i, in_str, esc = [], 0, False, False
while i < len(t):
    c = t[i]
    if in_str:
        out.append(c)
        if esc: esc = False
        elif c == '\\': esc = True
        elif c == '"': in_str = False
        i += 1; continue
    if c == '"': in_str = True; out.append(c); i += 1; continue
    if c == '/' and i + 1 < len(t) and t[i+1] == '/':
        while i < len(t) and t[i] != '\n': i += 1
        continue
    if c == '/' and i + 1 < len(t) and t[i+1] == '*':
        i += 2
        while i + 1 < len(t) and not (t[i] == '*' and t[i+1] == '/'): i += 1
        i += 2; continue
    out.append(c); i += 1
cfg = json.loads(re.sub(r',\s*([}\]])', r'\1', ''.join(out)))
referenced = [cfg.get("model", ""), cfg.get("small_model", "")]
for a in (cfg.get("agent") or {}).values():
    if isinstance(a, dict) and a.get("model"):
        referenced.append(a["model"])
referenced = [r for r in referenced if r]
catalog = set(subprocess.run(["opencode", "models"], capture_output=True, text=True,
                             timeout=30).stdout.split())
missing = [r for r in referenced if r not in catalog]
if missing:
    print("model ids not in the installed binary's catalog: " + ", ".join(missing),
          file=sys.stderr)
    sys.exit(1)
print("all referenced model ids present in the catalog")
PY
rc=$?
[[ $rc -eq 0 ]] || exit 1

echo "oc-config-doctor: ok (file model: ${file_model:-unset})"
