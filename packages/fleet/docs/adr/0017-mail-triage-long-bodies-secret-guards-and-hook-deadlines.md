# 0017: Mail triage, long bodies, secret guards, and hook deadlines

Status: Accepted.

## Context

Fleet mail ([ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md)) is a dumb store-and-forward station, but four failure modes show up as soon as it carries real traffic: a resting recipient is re-rung every tick until it goes insane with notifications; a long message is cut to its inline preview and a reader takes the cut for the whole text; a coordinator edits repos or memory files directly because no hook is watching; and a prompt hook that reads the mail store can hang a person's terminal on a stalled filesystem. Synthesizes source designs 0033, 0049, 0056, 0067, 0070, 0090, 0107, 0109, and 0110.

## Decision

1. **Kinds and triage.** Messages carry a kind (`status`, `note`, `done`, `ask`, `system`); a request for action is an `ask`. The station rings an eligible resting recipient at once. Re-ring backoff (5, 10, 20, then 40 minutes per unread item) was designed here, but `6611dc5` disabled re-ringing of already-delivered station mail (`station.ReRingDelay` currently has 0 production callers). `station.ShouldRingKind` returns `subtreeQuiet || digestDue` for `status`/`done`, so `status`/`done` rings immediately when `subtreeQuiet == true` and only waits for the digest ring when another non-`status`/non-`done` unread item is open; `note`/`ask`/`answer`/`system` (and unknown kinds) ring immediately. A mail receipt proves storage, never a read. *(Unread/read tracking, `canDeliverStatus`, and `station.ShouldRingKind` are wired into both `FlushPending` and `handleMailSend` (`9b88eeb`) in `station.go`.)*
2. **Compact text view.** `fleet mail inbox --text` (default `--unread --limit 20`, `DefaultInboxLimit = 20`; active mailbox compacted under `<4 KiB` / `DefaultCompactBytes = 4096` in `823fbc9`) prints the oldest unread items in one compact `<fleet-mail ...>` wrap per message (sender, id, kind, thread, time, options), folding exact duplicates, and names the command for the rest; the ring line itself names `--text`. Only shown items are marked read. *(`mail.FormatText` and `mail.LoadBody` wired into CLI in `a0adbeb`.)*
3. **Bodies store.** Text over 1,000 characters is kept whole in a private `bodies/` file: sends larger than 256 KiB are rejected before cleaning; the inline text keeps a start plus a pointer line parsed by exactly one parser. Readers (`--text`, thread view) expand the body through the store within per-view limits (8,000 B ordinary, 16,000 B asks), and never mark unread items read without showing them. The body file is opened only as a plain file inside `bodies/` - Go `os.OpenRoot` containment, identity re-checked after open, symlink redirects refused. *(`mail.StoreBody` is wired in `cli.go`; `mail.LoadBody` wired in `a0adbeb`; per-view 8/16 KB caps, rune-safe truncation with a truncation notice, and shown-ID read-marking are wired into `fleet mail inbox --text` via `mail.FormatTextView`.)*
4. **Secret boundary guards.** Hooks refuse explicit prints of `*SECRET*`, `*TOKEN*`, and gateway-access variable names, refuse verbose authenticated requests, and refuse known literal credential values in shell, patch, and file-tool arguments - always with a fixed reason that never quotes the input. Brief, report, mail, and bridge-note writers check the same literals; respawns redact copied notes and handoffs. Preview/staging briefs must carry the `Limits` line `secrets via env vars only; never print them`. *(`hooks.CheckSecrets` wired into `send`, `report`, `mail send` (`a0adbeb`, tightened `8c291a9`), `evaluateEdit`, and `cmdBridgeWrite`; OpenCode v2 default-export plugin shipped in `8c291a9`; deterministic redaction for copied notes and handoffs lives in `hooks.RedactSecrets` surfaced as `bridge.ReadRedacted` and is wired into `fleet cycle`, while the preview-brief line check remains planned.)*
5. **Coordinators change no repo or memory file.** A `PreToolUse` hook classifies the target path (vcs work tree, memory folders, hook config) and, when the caller's role label is `coordinator`, refuses the write: every change, even one line, goes to a worker. Scope by path kind, not an allow list; an allowed call prints nothing and costs no token. *(Shipped in `internal/hooks/hooks.go` and `install.go`, with `install.go` matcher sync matching `evaluateEdit`.)*
6. **Steer notice.** When a person types into a worker tab, the prompt hook files one `status` mail to the parent ("the person gave <worker> a prompt at HH:MMZ: ...") so parent notes go stale loudly. Session-originated prompts (wraps, ring lines, background events, the start prompt) file nothing. *(Implemented: `EvaluateSteerNotice` helper in `769d19f`; `EvaluatePrompt` best-effort wiring in `internal/hooks/hooks.go` in `d5546b2`.)*
7. **Bounded hook deadlines.** Every prompt/tool hook bounds its work: 2 s for the heavier harness hook, 850 ms for the lighter one, from the start of input processing. On deadline the hook returns its documented fallback (event context or completed refusal) and exits without joining a stalled worker; unreadable state degrades to "continue with a notice", never to a tool refusal. Byte limits pass oversized input silently. *(`hooks.ReadWithDeadline` wired into `cmdHook` in `a0adbeb`.)*
8. **Installer warning.** Hook setup compares installed and pending matchers/timeouts and warns once on stderr after replacing a managed hook, so a changed hook cannot ship silently; additions and unchanged hooks stay quiet. *(Implemented in the hook installer and wired through `fleet setup --hooks-only` with `deps.Stderr`: an installed managed hook entry whose matcher or timeout differs from the pending install is updated in place and warned about once on stderr; fresh additions and unchanged hooks stay silent.)*

### Pointer-First Mail Policy

Keep `fleet mail` bodies short (1–2 line summary plus a pointer/reference):

- **512 B soft warn** (`mail.SoftBodyWarnLimit`): warn on stderr, suggesting a short summary plus a pointer to `/tmp/<name>.md` or `worklog-memory`.
- **1024 B default cap** (`mail.DefaultMaxBodyLimit`): reject by default (callers return exit `2`) with the same hint, unless `--allow-long` is explicitly passed (`mail.MaxBodySize` at 256 KiB remains a hard reject even with `--allow-long`).
- **No silent truncation**: never truncate an inline preview without persisting a verified `body_ref` pointing into `bodies/`.
- **External payloads**: keep ephemeral scratch/audit/diff reports in `/tmp/<name>.md` and durable context/decisions in `worklog-memory`; send only the summary and path/slug.
- **No sensitive/PII data in durable mail**: keep sensitive or PII content (lease, tax, health, financial details) out of durable `~/.local/state/herdr-fleet/mail/*.jsonl` mailboxes and `bodies/`; use ephemeral `0600` files outside git or out-of-band transfer instead.

*(Policy constants, `mail.CheckBodySize`, `--allow-long`, and scheduled mail `--deliver-at`/`--in` across any space are wired into `cmdMailSend`.)*

## Alternatives and consequences

- **A count cap on the text view**: the rest re-ring later, one idle turn each.
- **A PostToolUse redactor as the secret boundary**: neither harness contract guarantees the original bytes stay out of all logs; refuse at the boundary instead.
- **An LLM mail summary**: the station stays rules-only; meaning is the reader's job.
- **Consequence**: a body file can outlive its thread's readability window; retention bounds the store ([ADR-0019](0019-bounded-storage-lifecycle-log-deslop-and-sweep.md)) while the pointer stays honest.

## Evidence / History

- Builds on [ADR-0009](0009-dumb-station-mail-and-scoped-hierarchy.md) (station, mailboxes), [ADR-0004](0004-lineage-generation-cap-and-no-commit-workers.md) (no-edit policy), and [ADR-0011](0011-worklog-paired-respawn-and-3kb-bridge-memory-cap.md) (bridge cap).
- Source designs 0033, 0049, 0056, 0067, 0070, 0090, 0107, 0109, 0110; disposition table in [ADR-0007](0007-phased-roadmap-sessions-coordination-controls-dashboard.md).
- Implemented: `9b88eeb` (`ShouldRingKind`), `823fbc9` (mailbox compaction), `a0adbeb`/`8c291a9` (bodies, secrets, hook deadlines, installer warning), `632ad20` (orchestrator guard read-only inspection per [ADR-0032](0032-orchestrator-guard-read-only-inspection-boundary.md)), `769d19f` (`EvaluateSteerNotice`), `d5546b2` (`EvaluatePrompt` steer-notice wiring). Future work / separate follow-up: §4 preview-brief `Limits` line check (`ReRingDelay` remains disabled per `6611dc5`).
