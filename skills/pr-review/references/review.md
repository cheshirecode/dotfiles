# REVIEW entry point

Code review. Triggers: "review PR #N", "/pr-review N", "do a pr review".

Read [preflight.md](preflight.md), then select self-check or other-review from ownership.
Both modes inspect [title-body.md](title-body.md); other-review reports its
findings without making corrections.

## Self-check mode (own PR)

Run this fast. Verify your own work without pretending to attack yourself.

**Depth budget:** keep collection compact; count CLI invocations separately from
HTTP requests, including the final refresh. Neither has a hard three-call cap.
Default to no test execution and a 500-line diff budget; report uncovered scope
or deepen as warranted. Fresh ownership, identity and CI evidence take priority.

1. Use the current forge snapshot from preflight. Check out the verified head only
   when local source, edits, tests or browser validation require it.
2. Apply [title-body.md](title-body.md) for leak scanning, title accuracy,
   and body coherence. Fix only within the shared authorization rules.
3. Quick CI check: did the latest run pass? If not, verify inherited (abbreviated: just merge-base comparison + control PR on same base).
4. Refresh as required by preflight before the verdict: **correct**,
   **correct with N fixable items**, or **blocked**.

Self-check may fix issues in place (edit files, amend PR body).

### Self-check output

```
=== self-check #N ===
Verdict: correct / correct with N items / blocked

Fixed:
  - <item> (<command>)

Flagged:
  - <item> (<evidence>)

What I checked:
  - <commands/runs>
```

## Other-review mode (others' PR)

Attack assumptions. Every finding must be verified. Manufacturing a finding is worse than missing one.

For a clean PR, give the requester a private verdict and what you checked.
Post nothing to the PR.

**Depth budget:** full battery — diff fetch, grep sweeps, isolated regression
replay, CI status investigation.

### How to attack

- Find the load-bearing assumption — the one fact that, if false, makes the change wrong. Attack that first. Not style.
- For fixes: what invariant does this restore? What else writes to that invariant?
- For boundaries: do both sides agree (reader/writer, config/query)?
- For new tests: check whether the test **actually fails without the change**.
  In an isolated checkout, retain the new tests and fixtures and revert only the
  implementation. Confirm the intended assertion fails, restore the implementation,
  and rerun. Stashing the entire patch may remove the test and prove nothing.
- For constants/enums/config keys: check reachability. Unreachable branches hide silent misclassification later.
- Ask: second call, empty input, retry. Construct the interleaving that breaks concurrency/cache/ordering changes.
- Prefer one proven finding over five arguable ones.

### Scope discipline

- Review what the diff changes. Do not redesign the feature.
- A latent trap that the diff makes possible IS in scope. Say what would have to change for it to bite.
- Note adjacent problems as follow-ups. Do not fold them into this review.
- If the PR text claims something the diff contradicts — "not in this diff", "no production impact" — that is a finding. Often high-value, because reviewers rely on that text.

### Voice rules

Write simple technical English:

- Short sentences, ~20 words. One idea per sentence. Active voice.
- Plain facts. No idioms, no metaphor, praise padding, throat-clearing.
- Explain as if to someone new. Assume no context.
- Keep exact commands, paths, identifiers, error text unchanged.
- Cite `file:line` for every claim. Quote the line when short.
- State the consequence in user/operator terms, not just mechanism.
- No "great work", no "just", no "simply".
- Never summarize what the PR does.

Structure each finding: claim → evidence → consequence → smallest fix. Order matters.

### Output before posting

1. Re-verify every anchor at the PR's current head. Heads move.
2. Re-read each finding and strike any sentence you did not verify.
3. Drop findings that turned out wrong. Do not soften them into vague concerns.
4. **Require explicit authorization before posting anything; existing authorization counts.** Post each finding only as an inline comment on the exact line at the verified PR head. Keep unanchorable findings in the private report. Never post a summary comment or review body. With no findings, post nothing.
5. Reply to reviewers in their existing threads. Never reply as if you were the repo owner.

### Other-review output (to human, not posted to PR)

```
=== other-review #N ===
Verdict: correct / correct with findings / blocked

What I checked:
  - <commands/runs>

Findings:
  [HIGH] Claim — verified/unverified/could not determine
    Evidence: <command output + file:line reference>
    Consequence: <user/operator impact>
    Fix: <smallest correction>

  [MEDIUM] ...

Considered but dropped:
  - <finding>: <reason — e.g., "already fixed in commit X", "belongs to parent PR Y">
```
