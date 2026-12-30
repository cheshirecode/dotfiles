# Lesson: handback/respawn handover staleness

> A lesson in the [lessons-to-guards](../skills/lessons-to-guards/SKILL.md)
> format. Class evidence from the 2026-12-24 fleet coordinator
> takeover/handback cycle on `cheshirecode/dotfiles`.

## Class

**diagnostic-from-wrong-vantage** — handover state is read from a stale
snapshot while the stint mutates the board, and a handback/respawn firing on
that stale state is a silent failure. No scanner sees this (it is a procedure
shape, not a code smell); checked by procedure, like the other
*diagnostic-from-wrong-vantage* guards in this tree (`bin/oc-config-doctor.sh`,
`bin/herdr-pinned-spaces.sh`).

**Signature:** an automation (watch or handback) reads handover state
(orchestrator bridge note, board session list, automation target) that was
written or pinned before the stint, then fires into a board the stint has
since mutated — dead target, drifted prompt, clobbered note, or invisible
mid-stint spawn. The handback reports "done" against a state that no longer
exists.

**Mechanical detector:** none at the regex level. The guard is a four-state
preflight that re-reads live state immediately before a handback fires and
refuses to proceed on a mismatch (`bin/handback-preflight.sh`).

## Incidents (this run)

| # | Incident | Evidence | Hazard |
|---|---|---|---|
| 1 | Both automations (watch + handback) targeted the PREVIOUS dogfood session, not the acting root — retargeting was a takeover-checklist step that could have been skipped; firing into a dead session is silent | automation `target` resolved to a closed `t<NN>`; `fleet get` would have returned the session as non-live | dead target |
| 2 | The watch prompt referenced a worker (`t76`/`fl1-mail-dedup`) that no longer matched the board (`t77` existed) | prompt body named `fl1-mail-dedup`; live board held `t77` | prompt drift vs live board |
| 3 | A worker CLOBBERED the orchestrator bridge note with a one-line completion note (the `t7k` incident) — the handover state was destroyed and only a manual restore saved the handback | bridge note at `<state>/bridge/<lineage>.md` reduced to a one-line body; all `## <MARKER>` section headings gone | destroyed handover state |
| 4 | Workers spawned mid-stint (`t80`/`t81`) were invisible to the handback prompt, which was written pre-stint ("stray workers" only vaguely) | live board held `t80`/`t81`; handback procedure text did not name them | invisible mid-stint spawn |

## Related observations (not the core class, recorded so the guard's
## four-state discipline covers them)

| # | Observation | Evidence |
|---|---|---|
| 5 | `America/Vancouver` is permanently UTC-7 since tzdata 2026b (BC permanent DST); wall-clock labels ("00:40") mislead across stale-tz processes | the bridge note's `- updated:` timestamp and a cron label disagreed by an offset after a station restart |
| 6 | An oc model tier went unavailable (`flash#low` on OpenRouter) and hung spawned sessions idle — recovery was respawn with an explicit different model | spawned sessions idled on a 404 model; `fleet get` showed the `fleet.model` label pointing at the retired tier |

## Guard

`bin/handback-preflight.sh` — run before a handback/respawn fires. Four-state
diagnostics (`ok` / `broken` / `absent` / `unknown`), one line per finding,
exit non-zero on any `broken`. Fast (<5s): one `fleet ls --json --all` call,
no LLM, POSIX bash + python3.

1. **Automations** — every automation whose action targets a fleet-managed
   session: the target session exists *and* is live. Where the platform does
   not expose the automation list (`HC_AUTOMATIONS_JSON` unset), report
   `absent` honestly (hazard 1).
2. **Bridge note** — the orchestrator bridge note exists, is within the
   3072-byte budget (`ADR-0011`), and contains its required section markers
   (`COMMITS` / `OWNER DIRECTIVE` / `HANDBACK` / `PERSONAL-TASKS` / `WINDOWS`).
   The marker floor mirrors the note's current `## <HEADING>` section headings
   — update both together (registry-mirror honesty; a clobbered note loses them
   all — hazard 3).
3. **Board-vs-bridge** — every session the bridge names as expected-live is
   live, and any live fleet session NOT named in the bridge is listed as a
   surprise (exit non-zero on surprises — the handback must not proceed blind
   — hazards 2 and 4).
4. **Procedure addresses** — every fleet address referenced by the handback
   procedure line exists (hazard 1).

A machine without fleet/herdr is `absent`, not `broken` — failing there gets
the guard deleted, and a deleted guard is the recurring-defect shape this
class exists to catch.

## Tests

`tests/handback/test_handback_preflight.sh` — every guard branch provable
red: dead automation target (exists-but-not-live and no-such-session), over
budget, missing section marker (the `t7k` clobber), board/bridge mismatch
(named-not-live), surprise live session, procedure referencing a missing
address. Absent-state cases are their own passes (no fleet, no bridge note,
unset automations JSON). Red-proof at
`/tmp/opencode/handback-guard-redproof.md`.