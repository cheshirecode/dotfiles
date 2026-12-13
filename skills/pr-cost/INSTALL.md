# Install PR cost hooks

Annotates a newly created GitHub PR with estimated AI session cost. Default is
**ledger only** (`~/.local/share/pr-cost/ledger.jsonl`). GitHub comments stay
off unless `PR_COST_HOOK_LIVE=1`.

Collector:

```bash
python3 skills/pr-cost/scripts/pr_cost_collect.py from-hook --harness <cursor|claude|codex>
```

## Cursor (installed on this machine)

User-global:

- `~/.cursor/hooks.json` — `afterShellExecution` matcher `\bgh\s+pr\s+create\b`
- `~/.cursor/hooks/pr-cost-from-hook.sh` — fail-open wrapper → collector `--harness cursor`

Reload: Cursor watches `hooks.json`. If it does not fire, restart Cursor and
check the Hooks output channel.

Versioned copy: `adapters/cursor/`.

## Claude Code (not installed on this machine)

A hook `matcher` is a tool name, not a permission rule. Claude Code reads
`Bash(gh pr create:*)` as a regular expression on the tool name, so it never
matches and the hook never runs. Narrow by command with the `if` field:

```json
"PostToolUse": [{"matcher": "Bash", "hooks": [{"type": "command",
  "if": "Bash(gh pr create *)",
  "command": "~/.claude/hooks/pr-cost-from-hook.sh"}]}]
```

- `~/.claude/hooks/pr-cost-from-hook.sh` → `adapters/claude/v1/pr_cost_from_hook.py`
- The Claude hook payload has no cost or token fields, so each row says
  "Hook payload did not include enough data". The entry was removed on
  2026-12-13 for that reason. Wire it again only with an adapter that reads
  usage from `transcript_path`.

Existing worklog `PreCompact` / `SessionEnd` hooks must stay. Do not set
`attribution.pr`.

## Codex (opt-in, not on PATH)

Codex has no native PR-create hook. Prepend only in shells where Codex runs `gh`:

```bash
export PATH="$(git rev-parse --show-toplevel)/skills/pr-cost/adapters/codex/bin:$PATH"
```

See `adapters/codex/README.md`. Do not shadow the real `gh` globally.

## Enable live PR comments (off by default)

```bash
export PR_COST_HOOK_LIVE=1
```

The collector posts an idempotent `gh pr comment`. Duplicate `pr_url` +
`session_id` rows are skipped.

To dogfood a cost comment on an open PR, follow "Comment cost on an open PR"
in [SKILL.md](SKILL.md). That recipe sums `message.usage` from the session
JSONL and runs `annotate` with `PR_COST_HOOK_LIVE=1`.

Codex sessions expose running totals as `event_msg.type = token_count` in
`~/.codex/sessions/**/rollout-*.jsonl`. Read the last one with
`scripts/codex_session_usage.py`.

## Verify without a live PR

```bash
python3 -m unittest discover -s skills/pr-cost/tests -q
```

That suite includes a `from-hook` fixture that writes a temp ledger and fails
if `gh` is invoked while `PR_COST_HOOK_LIVE` is unset.
