# Codex setup — worklog

Codex uses the same vault and compiled Worklog command as Claude Code.
This repository wires the automatic autosave hooks for Claude Code.

## Install

1. Open the vault or follow the [vault setup](../README.md).
2. From the dotfiles checkout, run `bin/install-skills.sh worklog`.
   It installs the whole skill, including `modes/` and `references/`,
   to the shared `~/.agents/skills/worklog` directory. For a manual
   `~/.codex/skills/worklog` installation, copy the complete skill directory
   with its relative files. Restart Codex after installation.
3. Check that `rg --version` succeeds for interactive searches.

## Compaction / session-end story (manual, not hooked)

With this repo's manual Codex workflow:

- **Durable task state** won't auto-save before a conversation summary. Use prompt-level `/worklog sync <slug>` when you made meaningful task progress; use `worklog autosave` only as a slugless safety snapshot for uncommitted edits that do not yet have a clean checkpoint target.
- **Compact kernels** won't auto-dump. Run `worklog compact-kernels` manually before ending a session — it writes `.cache/compact-kernels.md` for the next session to pick up.

Recommended flow at session end:

```bash
cd "$PROJECTS_DIR/_worklog"
# In chat: /worklog sync <slug>
slug=example-task          # replace with the selected task slug
worklog checkpoint "$slug" # shell alternative for an authorized task checkpoint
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
CODEX_SKILL_PATH="$HOME/.agents/skills/worklog/SKILL.md" \
  bash /path/to/dotfiles/packages/worklog/bin/codex-surface-check.sh
```

The check only verifies command-menu parity across the repo docs and the local Codex skill. It is deliberately narrow: behavior still belongs to `AGENTS.md` and the helper scripts.

## Everything else

Read `_worklog/AGENTS.md` for protocol, `docs/protocol.md` for deep material, `docs/rag-format.md` for retrieval tiers, `docs/helpers.md` for the helper catalogue. The durable protocol and helpers are shared with Claude Code; the local skill surface differs where the host differs (`update_plan` instead of `TaskCreate`, manual compaction/session-end steps instead of hooks).
