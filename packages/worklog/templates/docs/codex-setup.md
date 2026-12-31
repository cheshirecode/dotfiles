# Codex setup — worklog

Codex CLI / Codex App use the same `_worklog` repo as Claude Code. The task file format, slug grammar, and `$WORKLOG_BIN/*` helpers are all shared. The only differences are **how the skill is installed** and **what runs at session boundaries** — Codex has no equivalent of Claude Code's `PreCompact` / `SessionEnd` hooks.

## Install

1. **Clone** `_worklog` under `$PROJECTS_DIR/_worklog` (same as Claude — the repo is machine-shared).
2. **Install the Codex skill file**: install `~/.codex/skills/worklog/SKILL.md` from the exported setup artifact or the current machine's synced skill. It is Codex-native: same protocol and helpers as Claude, but a command surface that routes to mode files and maps tracker work to `update_plan` and documents Codex's no-hooks session-end flow.
3. **`rg --version`** succeeds (required for interactive grep).

## Compaction / session-end story (manual, not hooked)

Codex has no `PreCompact` or `SessionEnd` hooks equivalent. Two consequences:

- **Durable task state** won't auto-save before a conversation summary. Use prompt-level `/worklog sync <slug>` when you made meaningful task progress; use `worklog autosave` only as a slugless safety snapshot for uncommitted edits that do not yet have a clean checkpoint target.
- **Compact kernels** won't auto-dump. Run `worklog compact-kernels` manually before ending a session — it writes `.cache/compact-kernels.md` for the next session to pick up.

Recommended flow at session end:

```bash
cd "$PROJECTS_DIR/_worklog"
# In chat: /worklog sync <slug>
worklog checkpoint <slug>   # shell alternative when the exact save is known
worklog autosave            # optional safety snapshot if dirty worklog edits remain
worklog compact-kernels     # dump per-active-task resume kernels
```

On **session start** (Codex), run `worklog preamble --light` first for a roster without pull or rebuild. Its bounded
roster uses fresh kernel JSON or a read-only raw Markdown fallback. Read
`_worklog/.cache/compact-kernels.md` only when full detail is needed, then
re-read the specific `people/<ldap>/active/<slug>.md` you're resuming. The task
file is authoritative; the kernel is a signpost.

## Codex surface drift check

After editing the vault README, AGENTS.md or Codex skill, run this with your dotfiles checkout path:

```bash
export WORKLOG_REPO="$PROJECTS_DIR/_worklog"
bash /path/to/dotfiles/packages/worklog/bin/codex-surface-check.sh
```

The check only verifies command-menu parity across the repo docs and the local Codex skill. It is deliberately narrow: behavior still belongs to `AGENTS.md` and the helper scripts.

## Everything else

Read `_worklog/AGENTS.md` for protocol, `docs/protocol.md` for deep material, `docs/rag-format.md` for retrieval tiers, `docs/helpers.md` for the helper catalogue. The durable protocol and helpers are shared with Claude Code; the local skill surface differs where the host differs (`update_plan` instead of `TaskCreate`, manual compaction/session-end steps instead of hooks).
