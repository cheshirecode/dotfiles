# 0005: Checkpoint, autosave, and compaction durability

Status: Accepted
Date: 2026-12-30

## Current startup modes

`worklog preamble --light` skips cache rebuilds, autosave, and pull.
`--minimal` refreshes missing, stale, or mismatched kernels, and `--full`
adds the autosave and pull path. See the [current preamble contract](../../../../skills/worklog/references/preamble.md).

## Context

Long-running LLM sessions hit context compaction (`PreCompact`) and abrupt exits (`SessionEnd`), while normal engineering work produces structured per-task milestones. A single save mechanism cannot serve both: slugless hook snapshots must never block session shutdown, whereas per-slug checkpoints must enforce lint, OKF sync, integrity checks, and structured trailers. Meanwhile, resuming after compaction previously cost 6–7 tool turns of prose preamble and ~2.86 s of per-task shell-outs.

## Decision

```mermaid
sequenceDiagram
  participant H as Session / Hook
  participant A as autosave.sh (Durability)
  participant C as checkpoint.sh (Audit Trail)
  participant P as preamble.sh / context.sh
  H->>A: PreCompact / SessionEnd (slugless)
  A->>A: stage people/$LDAP/, amend unpushed autosave, 10s debounce
  H->>C: milestone / status flip (per-slug)
  C->>C: pull_before_edit -> edit -> okf -> claim tick -> slug-link -> lint -> push
  H->>P: fresh / post-compact session
  P->>P: refresh missing/stale/mismatched kernels in minimal/full mode
  P->>P: emit top-15 roster from fresh kernels or raw tasks
```

1. **Two-layer durability.**
   - **Durability layer (`autosave.sh` + `autosave-flush.sh`):** slugless hook snapshot staging `people/$LDAP/` (`WORKLOG_AUTOSAVE_WIDE=1` for full tree), emitting `Worklog-Trigger:` + `Worklog-Paths:`, amending consecutive unpushed `autosave:` commits (`autosave_can_amend_head`), and debouncing pushes within 10 s (`.cache/autosave-push-pending`).
   - **Audit-trail layer (`checkpoint.sh` + `checkpoint-batch.sh`):** per-slug (or atomic multi-slug JSON-stdin) commit running `okf.py`, `_claim.py tick`, `auto-slug-link.py`, `_integrity.py`, `lint.sh`, trailers, and `push_with_retry`.
2. **One-shot preamble (`preamble.sh`).** Emits `KEY=VAL` + top-15 `### roster` (`--minimal`/`--light` offline; `--full` adds 5-min `.cache/preamble-pull-stamp` pull + `detect_dirty_worklog`).
3. **On-demand resume kernels (`.cache/compact-kernels.{md,json}`).** Single ~300 ms Python pass (`compact-kernels.sh`, replacing ~2.86 s per-slug loop). Removed from hooks on 2026-12-13 (saved ~0.55 s/hook). The `--minimal` and `--full` preambles attempt a rebuild when kernels are missing, stale, or mismatched. The roster falls back to raw Markdown when usable kernels are unavailable.
4. **Offline recovery context.** `context.sh --for=compact` (`worklog-context/v1`) stays local. Resume and review may query GitHub for linked PRs when a repository resolves. The local task and commit context remains available if enrichment fails. The separate `verify-refs.sh` check is opt-in and network-bound (`!NNNN` / `KEY-NNNN`), exiting `3` on stale refs and degrading to `unchecked` (exit `0`) without tokens.
5. **Watermark transcript capture (`_dump_transcript.py`).** Appends only Claude JSONL messages newer than `mtime(transcripts/<slug>.md)` on status flip or archive.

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
