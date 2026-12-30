# Repo rules and hard-won lessons

> Discipline specific to this checkout. Not a general guide to Claude Code or
> software engineering — the harness ships that, and a local copy only drifts
> from it. Rationales and worked examples:
> [docs/agent-guidance-rationale.md](docs/agent-guidance-rationale.md).

<!-- Append new entries at the END. Caching matches a prefix, so an edit
     invalidates from its line onward; the two growing lists sit last for that
     reason and tests/run.sh static enforces it. -->

## Commit hygiene

One concern per commit. Split guidance text (this file, README) from
behavioural guards (bin/*.sh, manifest, hooks): the diff lenses differ.
Corrections live forward — no retroactive rebase or force-push.

## Checkout and branch discipline

When the user targets `oss/dotfiles`, commit directly to `main` unless they ask
for a branch or PR. Prefer a worktree; in a checkout another session may use,
commit before a long verification — a peer's reset destroys uncommitted work.

Temporary agent worktrees (`.codex/worktrees/**`) are scratch only. Port work
back into the primary checkout, validate there, and push from there. A detached
HEAD in a scratch worktree must not turn a direct-main request into a branch.

## Git safety (preconditions, not suggestions)

Never force-push `main`, rewrite published history, or commit secrets or large
binaries. Review the diff first.

Conventional types: `feat` `fix` `refactor` `test` `docs` `style` `perf`
`chore` `ci` `build` `a11y`. Imperative subject, no trailing period.

`git commit --amend` is for unpushed commits only: if
`git config --get branch.$(git branch --show-current).remote` returns a remote
and `git rev-list @{push}..HEAD` is empty, it is already pushed — do not amend.

`git reset --soft HEAD~1` is the default for "undo my commit".

`git reset --hard HEAD~1` DISCARDS work. All three must hold: branch unpushed
(else `git revert`); the user explicitly typed `--hard`; tree clean or they
accept losing it. Absent all three, refuse. Same for `rm -rf` and force-push:
establish target and authority first.

Never a bare `git commit` in a checkout another session may use — it writes
whatever a peer staged. Use `git commit -- <path>`. If a partial commit fails
there, build it on a temporary `GIT_INDEX_FILE` (procedure in the rationale
doc).

Unstaging: `git rm --cached <path>` for a staged ADD absent from HEAD (nothing
to restore), `git reset -- <path>` for a staged DELETE present in HEAD.

## Search tooling

`zg` (zvec-grep) replaces bare `rg` for shell searches here — read
[docs/search-tooling.md](docs/search-tooling.md) first (the exit-code
difference from `rg` breaks `||` fallbacks).

## Machine-local secrets

One file per machine: `~/.env.secrets`, dotenv format, mode 0600, generated
empty by `install.sh` from `templates/env.secrets.example`. Read one key with
`bin/env-secret.sh KEY`, or hand one key to one command with
`bin/with-secrets.sh KEY -- cmd`. Read
[docs/machine-local-secrets.md](docs/machine-local-secrets.md) before adding a
credential anywhere else.

Never source the file globally. `.envrc` gives each directory tree its own
identity, so a credential exported in a login shell reaches every tree,
including work checkouts.

`.shell_common.*` is ignored as a class and must never be tracked; every
suffixed variant is machine-local by definition. `.shell_common` itself stays
tracked.

**A tool shell has no direnv, so `gh` uses the machine-wide token whatever
directory it names.** Wrap it: `direnv exec . gh <args>`. `gh auth status` in
an interactive terminal proves nothing about the shell a tool runs in.

**`direnv exec` in a test or check:** scrub `DIRENV_DIFF DIRENV_DIR
DIRENV_WATCHES DIRENV_FILE` too. Never build the blocked state with `deny`;
only an unapproved `.envrc` blocks. `direnv status` "Found RC allowed": 0
allowed, 1 not allowed, 2 denied.

## Fable 5.1 prompt alignment

The harness already ships the autonomy, delivering-work, progress-update,
tool-batching and compaction blocks — do not duplicate them here. Three items
it does not carry are adopted verbatim in
[docs/fable-alignment.md](docs/fable-alignment.md): **Scoped changes and
tests**, **Targeted edits over whole-file rewrites**, and **Search before
answering from familiarity**.

## Repo identity (public repo; enforced by a check)

`cheshirecode` is the only account or org name allowed in tracked files. No
employer org, no work account, no personal SSH host alias (`git@host-<owner>:`
names an owner). Describe a hazard by shape; use placeholder owners in
fixtures. Real values live in the per-clone `.envrc`: `WORKLOG_ORG`,
`WORKLOG_ORG_DOMAIN`, `WORKLOG_ORG_REPOS`, `WORKLOG_FORGE_NAMESPACE`,
`WORKLOG_IDENTITY_DOMAIN`. Unset is reported, never silently skipped.

- **Some occurrences are load-bearing.** The literal inside a deny pattern,
  sanitizer, or its corpus IS the match; parameterise, and check defaults and
  tests before touching any literal.
- **A history rewrite does not scrub authors.** Fix with `--mailmap`; on GitHub
  `refs/pull/*` is read-only and survives a rewrite — only delete-and-recreate
  clears it.

`bin/leak-guard.sh` enforces the account-name and home-path half: `--tree` in
the suite, `--staged` in the pre-commit hook, `--range` in the pre-push hook
for any remote not marked `remote.<name>.dotfiles-private`. In a two-upstream
copy, `origin` is private and canonical; `github` is public and is published
to only through `bin/publish-public.sh`
([docs/decisions/two-upstreams-boundary.md](docs/decisions/two-upstreams-boundary.md)).
In a GitHub-only copy, `origin` is the public repository: never mark it
private, and expect every push to be scanned. Check `git remote -v` and the
repository's visibility before setting the mark. Read
[docs/two-upstreams.md](docs/two-upstreams.md) before pushing to a public
remote.

## Test discipline

Match the intended record precisely — an assertion matching a summary instead
of the target row passes while the defect remains. The recurring defect shape
is
**a pattern that matches something adjacent to what was meant** (worked
examples in the rationale doc). All fail silent, and a suite asserting only
"runs clean" stays green while the tool is wrong.

- **Prove a new test red before shipping it.** Run it against unfixed code and
  confirm *which* assertions fail; a test passing both ways certifies the bug.
- **Prefer the silent failure when building a fixture.** If a wrong input can
  404 loudly or return a confident wrong value, build around the latter.
- **A check nothing runs is not coverage.** Glob test directories in the runner
  so a new fixture is wired up by existing.
- **Verify the red, not just its existence.** `ImportError`, `SyntaxError` or a
  signature `TypeError` means suspect the fixture.
- **Prove red on a copy, not by editing tracked files.** Copy the tree
  somewhere disposable, drop its `.git`, mutate there.
- **One mutation, one assertion.** Revert or mutate one file per run and record
  which assertion fired.

## Checks that fail silent

Each stayed green while the thing it guarded was broken, sharing the shape
above: the check measures something adjacent to what was meant.

- **`pipefail` inverts a `linter | grep` gate.** Capture the output and
  `test -n` on it.
- **Quieting a check removes coverage. Classify, don't filter.** A carve-out
  must name one literal case, never a file, glob or pattern class.
- **A diagnostic must separate absent from ok.** Four states: ok, broken,
  absent, unknown.
- **Assert what was consumed, not the wall clock.** Assert tokens, bytes, rows
  or calls.
- **Per-mode CI hides composition bugs.** Run the composition.
- **Never print a secret to check it.** Use `test -n`, or ask the tool that
  holds the credential (`gh auth status`).
- **State a cited claim at its source's strength.** A hedge lost in restatement
  reads as authoritative.
- **Verify from where a value is READ, not where it is SET.** Run the check
  from the consumer's cwd.
- **Do not infer behaviour from a filename.** Check the mechanism.
- **Concurrent test runs agree for the wrong reason.** Commit, then run once.
- **Re-measure before documenting a limitation.** "Cannot do X" ages into
  wrong, and no agreement pin catches prose.
- **Never key a check to a value that drifts on its own.** Key on something the
  subject itself carries — compute the count, match a marker in the source,
  assert the exit code. Then add the inert-lane guard: fail when *fewer* cases
  ran than expected.
- **A spawn is not evidence of the spawn.** `fleet new` accepting the task
  proves nothing about which harness actually came up. After every spawn, read
  the live record (`fleet get NAME`) and assert the `fleet.harness` label
  against what the handoff designated — when the handoff names a harness
  degraded, pass `--harness` explicitly instead of trusting the lane default.
  The failure mode is delayed: the error surfaces as a peer-error mail minutes
  later, after the spawn chain has moved on.
- **Confirm a peer still exists before acting on its error mail.** Stations
  re-deliver notifications; a peer-error mail for a terminal already closed is
  not a new incident. `fleet get NAME` first — absent is a state, not a
  failure (diagnostic must separate absent from ok).
- **Verify the push target's reachability, not the final tree.** `git ls-files`
  and `git ls-tree main` inspect only the tip tree and miss blobs reachable
  from intermediate commits (added then deleted, or arriving on a merge side).
  Check `git rev-list --objects <base>..main` (see the rationale doc for the
  worked example).
