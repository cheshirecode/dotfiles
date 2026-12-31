# 0003: Status-silent TUI delivery protocol

Status: Accepted.

## Context

`hc run --bg <template> "<task>"` relies on OSC 7501 status reporting from the child TUI to know when the child is ready to receive its initial launch task. Programs that never emit OSC 7501 (including `opencode` and plain shell/stub agents) cause `hc` to withhold the launch task indefinitely: `first_message.sent` stays `false` with reason *"it never reported its status, so it may be showing a dialog; check its screen (hc read t1), then hc send t1"*.

A blind resend risks duplicating the task into a slow-booting agent that did emit status just after the check, while never sending leaves status-silent children idle forever.

## Decision

1. After `hc run --bg --json` returns a terminal address, poll `hc get <address> --json` within a bounded settle window (`HERDR_FLEET_SETTLE`, default `8` seconds):
   - If `first_message.sent == true`, record `task_sent: "auto"` and stop immediately (do not resend).
   - If `state != "live"`, print an error naming the terminal and exit with code `4` (failed before readiness).
2. If the child is still `live` and `first_message.sent` is still `false` after the settle window, deliver the formatted launch task **exactly once** via `hc send <address> <task>` and record `task_sent: "fallback"`.
3. Never blind-resend on timeout or uncertainty. If delivery fails, surface the error so the parent inspects `fleet read <name>` before acting.

For local managed OpenCode launches, Fleet supplies a temporary copy of the
lane template with Core's quiet readiness when the template leaves readiness
at its default. It retains the command, lane instructions and input settings.
An explicit template readiness setting is honored. Other harnesses and
remote template launches use the existing Core readiness policy. A successful
first-message result from Core completes delivery without a Fleet resend.

## Alternatives and consequences

- **Always launch empty and immediately `hc send`**: races slow TUIs and throws away `hc`'s native OSC 7501 readiness tracking for harnesses that support it.
- **Refuse status-silent harnesses**: breaks `opencode` and custom CLI wrappers immediately.
- **Unbounded wait**: hangs `fleet new` forever on status-silent TUIs.

## Evidence / History

- Handover note & `e912e96` live isolated `herdr-core 0.1.23` rehearsal: observed exact `first_message` payload (`"sent": false`, reason `"it never reported its status..."`), verified fallback sent `hello from parent` exactly once (`hello_count=1`), and verified early exit returns exit code `4`.
