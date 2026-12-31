---
name: fleet
description: Launch, inspect, steer, and coordinate persistent coding-agent sessions through herdr-core.
---

# Fleet

[Session work](#session-work) · [Read by task](#read-by-task)

## Session work

Check `command -v fleet` before the first Fleet command. If missing, use
Go 1.24+ and run `bin/install-herdr.sh` from the dotfiles checkout. If needed,
add `export PATH="$HOME/.local/bin:$PATH"` to the shell configuration for this
terminal or agent and open a new shell. Run `fleet doctor` to check herdr-core
and the chosen harness.

- Preview template and hook setup with `fleet setup --dry-run`, then apply with `fleet setup`.
- Start with `fleet new --brief FILE`. Include Goal, Done when, Report to, and Limits. For a Worklog context pack use `--worklog-context FILE`, or give exact task text after `--`. Use `--worktree` when the brief calls for isolation.
- Verify the live record with `fleet get NAME`, including the requested harness. Use `fleet ls`, `fleet tree`, and `fleet read NAME` as needed. Wait with `fleet await`. Steer with `fleet send NAME "instruction"`.
- Report with `fleet report progress "message"`, using `blocked`, `done`, or `failed` when appropriate. Keep reports within 300 characters and put long details in a file. A done report leaves the tab open for the parent to review and close.
- Use `fleet stop NAME` to interrupt a turn and `fleet close NAME` to remove a reviewed session. The parent verifies and ports changes. Workers commit or push only with explicit authority.

If launch reports `first_message.sent: false`, check the live screen before
intervening. Fleet has a settle and fingerprint check to avoid double delivery.
Sessions outlive the parent by default. Use `--bound` to bind one to a live owner.
The generation cap defaults to two. Generation and tab-cap refusals exit with code 3.

## Read by task

Package docs live under `packages/fleet` in the dotfiles checkout. The links
below also work from an installed or copied skill.

- **Routing** — preview harness and model selection with `fleet route --lane LANE`.
  To inspect the resolved launcher, use `fleet agent-exec --print-cmd`.
  For overrides read [routing precedence](https://github.com/cheshirecode/dotfiles/blob/main/packages/fleet/docs/adr/0025-deterministic-harness-and-model-routing.md#1-explicit-deterministic-precedence).
- **Respawn** — inspect `fleet telemetry NAME`. Use `fleet busy` for a bounded
  deferral and `fleet ready-to-cycle` at a safe boundary. See the [respawn decision](https://github.com/cheshirecode/dotfiles/blob/main/packages/fleet/docs/adr/0008-script-first-context-budget-and-stateless-respawn.md).
- **Handoff** — keep durable context in Worklog and resume pointers in `fleet bridge`.
  Bridge and startup memory each have a 3,072-byte cap. See the [bridge contract](https://github.com/cheshirecode/dotfiles/blob/main/packages/fleet/docs/adr/0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md).
- **Install or configure** — see the [Fleet package guide](https://github.com/cheshirecode/dotfiles/blob/main/packages/fleet/README.md).
  For other commands or flags use the installed binary's `fleet --help`.
