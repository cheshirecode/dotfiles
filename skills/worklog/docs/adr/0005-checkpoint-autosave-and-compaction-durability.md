# 0005: Checkpoint, autosave, and compaction durability

Status: Accepted
Date: 2026-12-30

## Context

Long-running LLM sessions hit context compaction (`PreCompact`) and abrupt exits (`SessionEnd`), while normal engineering work produces structured per-task milestones. A single save mechanism cannot serve both: slugless hook snapshots must never block session shutdown, whereas per-slug checkpoints must enforce lint, OKF sync, integrity checks, and structured trailers. Meanwhile, resuming after compaction previously cost 6–7 tool turns of prose preamble and ~2.86 s of per-task shell-outs.

## Decision

1. **Two-layer durability model.**
   - **Durability layer (`autosave.sh` + `autosave-flush.sh`):** slugless snapshot triggered by `PreCompact` / `SessionEnd` hooks or manually. Stages `people/$LDAP/` by default (`WORKLOG_AUTOSAVE_WIDE=1` for full tree), emits `Worklog-Trigger:` and `Worklog-Paths:` trailers, amends consecutive unpushed `autosave:` commits (`autosave_can_amend_head`), and debounces pushes within 10 s (touching `.cache/autosave-push-pending` for `autosave-flush.sh`).
   - **Audit-trail layer (`checkpoint.sh` + `checkpoint-batch.sh`):** per-slug (or atomic multi-slug JSON-stdin) commit updating `last_updated`, `status`, `next_action`, `pr:`, syncing OKF fields (`okf.py`), heartbeating claims (`_claim.py tick`), auto-linking body slugs (`auto-slug-link.py --apply`), running `_integrity.py` + `lint.sh`, emitting `Worklog-*` trailers, and pushing via `push_with_retry`.
2. **One-shot session preamble (`preamble.sh`).** Replaces 6–7 prose turns with a single `KEY=VAL` + bounded top-15 `### roster` call:
   - `--minimal` (alias `--light`): resolves `LDAP`, `PROJECTS_DIR`, `INSTANCE`, namespace, and roster with no network pull.
   - `--full`: adds a 5-minute rate-limited pull (`.cache/preamble-pull-stamp`) and dirty-tree check (`detect_dirty_worklog`).
3. **Single-pass resume kernels (`.cache/compact-kernels.{md,json}`).** `compact-kernels.sh` builds both human `.md` and tracker-hydration `.json` in one ~300 ms Python pass (`_task_context.py`, replacing 50 ms × 55 tasks ≈ 2.86 s) with a 1-hour freshness marker. Since 2026-12-13, `compact-kernels.sh` is **not** wired to `PreCompact`/`SessionEnd` hooks (saving ~0.55 s per hook fire); `preamble.sh` rebuilds on demand when stale and falls back to raw Markdown if unavailable.
4. **Offline-first context packs (`context.sh`) vs opt-in ref verification (`verify-refs.sh`).** `context.sh <slug> [--for=resume|review|compact] [--tracker=none|claude|codex|cursor|all]` emits either Markdown or `worklog-context/v1` compact JSON (<20 lines, omitting body and PR queries) and stays local/offline for recovery. `verify-refs.sh` is deliberately separate and opt-in: it checks unchecked `## Next` `!NNNN` (GitLab) / `KEY-NNNN` (Jira) refs over the network, exiting `3` when stale refs exist and degrading to `unchecked` (exit `0`) when credentials/network are absent.
5. **Watermark-filtered transcript capture (`_dump_transcript.py` / `transcript-dump.sh`).** On status flips or archive, appends only Claude JSONL messages newer than `mtime(people/$LDAP/transcripts/<slug>.md)` converted via `_transcript_to_markdown.py`.

## Edge Cases & Failure Modes

- **Autosave hook refusal must never block or go silent:** If a pre-commit gate rejects `autosave.sh`, `commit_refused()` prints the hook error to stderr and exits `0` so Claude `PreCompact`/`SessionEnd` hooks never hang, while preventing silent "looks saved" failure.
- **Autosave never pulls before committing:** The tree is dirty by definition; pulling with `--autostash` caused the 2026-12-12 conflict-marker incident. Instead, `autosave.sh` commits locally first and lets `push_with_retry` merge safely.
- **`verify-refs.sh` exit `3` under `pipefail`:** Exit `3` is a verdict ("stale refs found"), not a crash; callers must capture output before parsing. Missing tokens check `/user` or `/myself` once per forge and mark remaining refs `unchecked` rather than failing or falsely passing.
- **Transcript path sanitization:** Claude Code replaces every non-alphanumeric character in `cwd` with `-` (not just `/`). `_dump_transcript.py` silently skips (exit `0`) when `CLAUDE_CODE_SESSION_ID` and `WORKLOG_TRANSCRIPT_JSONL` are unset or `WORKLOG_NO_TRANSCRIPT=1`.
- **Subject truncation with multibyte UTF-8:** `checkpoint.sh` truncates `next_action` commit subjects at 60 characters on word boundaries (`3386c14` replaced two `python3 -c` forks with pure bash UTF-8 slicing).

## Alternatives and consequences

- **Run `verify-refs.sh` inside `context.sh --for=resume`:** Rejected — breaks session recovery when tokens are expired or offline.
- **Run `compact-kernels.sh` on every `PreCompact`/`SessionEnd`:** Rejected — added ~0.55 s latency to every hook fire even when no resume followed.
- **Consequence:** Compaction and shutdown stay fast and non-blocking, while `checkpoint.sh` preserves full audit rigor.

## Evidence / History

- `skills/worklog/bin/checkpoint.sh`, `checkpoint-batch.sh`, `autosave.sh`, `autosave-flush.sh`, `preamble.sh`, `compact-kernels.sh`, `context.sh`, `verify-refs.sh`, `_dump_transcript.py`.
- `skills/worklog/references/preamble.md`, `skills/worklog/references/protocol.md`.
- Tests: `skills/worklog/tests/{checkpoint,batch,autosave,compact_kernels,context,verify_refs,transcript,pipeline}/`.
