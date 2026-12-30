# Agent guidance rationale

The rules live in [CLAUDE.md](../CLAUDE.md) (same file as `AGENTS.md`, by
symlink). This doc holds the rationales, procedures and worked examples that
were moved out of it to keep the always-loaded file small. Each entry below
points back at the rule it supports.

## Commit hygiene

The split-guidance rule exists because of one past commit, kept as the
reason: `98cd75f` bundled a posture preamble with `git reset --hard`
preconditions. Guidance text and behavioural guards draw different review
lenses, so they commit separately. Retroactive rebase and force-push were
judged net-negative; corrections live forward.

## Git safety: the partial-commit recovery procedure

The rule is: never a bare `git commit` in a checkout another session may use;
use `git commit -- <path>`. If a partial commit fails there — seen as
`fatal: unable to read <sha>` for an object that reads fine — build the
commit on a temporary index instead of trusting the checkout's index:

```
export GIT_INDEX_FILE=$(mktemp)
git read-tree HEAD
git update-index --add -- <paths>
tree=$(git write-tree)
new=$(git commit-tree $tree -p HEAD -m "subject")
git update-ref refs/heads/$(git branch --show-current) $new
```

## Search tooling

`zg` replaces bare `rg` because its exit-code convention differs from `rg`
(see [search-tooling.md](search-tooling.md) for the exact difference): it
breaks `||` fallbacks, and the ranked lanes cannot express "not here".

## Machine-local secrets: the direnv gaps

Two measured tool-shell behaviours back the wrap-and-scrub rules (direnv
2.37.1, 2026-09-18):

- `direnv exec` first **reverts the caller's `DIRENV_DIFF`**, which is why a
  test or check must scrub `DIRENV_DIFF DIRENV_DIR DIRENV_WATCHES
  DIRENV_FILE` and not just the exported variables themselves.
- A `direnv deny`-ed `.envrc` is skipped **silently** and the command runs;
  only an unapproved one blocks. So never build the blocked state with
  `deny` — a silent skip looks like a pass.

Known open gap (unfixed): `bin/doctor.sh`'s gh probe reads OK with the
machine-wide token in a denied tree.

## Repo identity: the two-upstream shape

In a two-upstream copy, `origin` is private and canonical and `github` is
public. The two remotes share no history after the common base, and the two
are never merged in either direction — public publication goes only through
`bin/publish-public.sh`. Details:
[two-upstreams.md](two-upstreams.md) and
[decisions/two-upstreams-boundary.md](decisions/two-upstreams-boundary.md).

A history rewrite does not scrub authors: `--replace-text` leaves author and
committer metadata untouched. Enumerate them with
`git log --all --format='%an <%ae>'` and fix with `--mailmap`. On GitHub,
`refs/pull/*` is read-only and survives a rewrite; only
delete-and-recreate clears it.

## Test discipline: worked examples

All of these are the same defect shape — **a pattern that matches something
adjacent to what was meant** — and all failed silently:

- a greedy `sed 's/.*"state":"\([a-z]*\)".*/\1/p'` taking the *last*
  `"state"` in a one-line payload rather than the object's own
- an unanchored `![0-9]{4}` matching the first four digits of five-digit refs
- a body cap applied to `resume` while the adjacent `review` branch printed
  the same body whole; the constant's `RESUME_` prefix made it read as
  deliberate
- extension globs (`*.md`, `*.py`, `*.sh`) skipping nine extensionless
  shebang scripts, so a new check could not see a defect in `bin/crew-radar`

Measured cost of one: a stale-ref checker reported 19 stale refs where the
truth was 45, missing 58% with no error surfaced.

Behind "verify the red, not just its existence": under zsh,
`git show "$base:path"` lost part of the path to a `:s/…/…/` history
modifier and truncated the target to zero bytes, producing a confident
`ImportError` that read like a genuine red. Put the whole `rev:path` in one
variable.

Behind "one mutation, one assertion": a signature change crashes every test
in the file and proves nothing about behaviour; follow a crash with a
targeted mutation that keeps the interface.

## Checks that fail silent: the worked examples

- **pipefail gate**: under `set -o pipefail`,
  `if linter | grep -q PATTERN` passes exactly when the linter finds
  problems — the gate is inverted. Capture the output and `test -n` on it.
- **cited claim strength**: a reference claimed guidance "caps a single
  response at 25,000 tokens" where the source suggests "something like"
  that, and carried an invented "tenfold".
- **read vs set**: an export in a parent scope, checked from that parent,
  passes while the consumer one directory down sees nothing — a clone whose
  own `.envrc` lacked `source_up` left the org scrub disabled.
- **filename inference**: a leftover `.loop_state.json.lock` read as
  blocking; `state_lock` uses `fcntl.flock` on a descriptor, so the file is
  inert and a non-blocking acquire succeeds.
- **concurrent runs**: two suites in one checkout share fixture temp paths,
  so a collision hits both identically — they agree for the wrong reason.
- **secret echo guard**: `${VAR:-placeholder}` expands to the value when
  `VAR` is set, so an echo "guard" prints the secret; use `test -n`, or ask
  the tool that holds the credential (`gh auth status`).
- **quieting a check**: a file, glob or pattern class silently exempts
  everything later added to it, so a carve-out must name one literal case.
- **absent vs ok**: collapsing the four states (ok, broken, absent, unknown)
  lets a missing reader read as a passing one.
- **wall clock**: a timed pipeline measures its slowest participant, so the
  assertion turns on the harness.
- **spawn ≠ spawned (fleet lanes, 2026-12-25)**: a personal-tasks orchestrator
  running `fleet new --role mechanic` during an agy quota outage got a spawn
  that *accepted*, but the lane template's default harness was the degraded
  one. The failure surfaced minutes later as a peer-error mail showing the
  provider's quota screen, not at the spawn step. Classification:
  diagnostic-from-wrong-vantage (assumed state) — the orchestrator assumed the
  lane default was healthy instead of reading the constraint the handoff
  already carried. Guard: after every spawn, assert `fleet get NAME`'s
  `fleet.harness` label against the harness the handoff designates, and pass
  `--harness` explicitly whenever a handoff names one degraded. Red-check: the
  same read on the failed spawn returned `fleet.harness: agy` before any mail
  arrived — the guard fires at the spawn step, not minutes later.
- **stale peer-error mail (same run)**: the station re-delivered the error
  notification for the first, already-closed worker under the same mail id;
  a second read of `fleet get` returned not_found, which is the absent state,
  not a new failure. Single incident — kept as a rule note, not a class:
  before acting on peer-error mail, confirm the terminal still exists.
- **final tree vs reachability (blob incident, 2026-12-30)**: commit `678fce7`
  committed the 13.7 MB built binary `packages/fleet/fleet` (blob
  `3442cdab157c40fd486103f9c00ddc826c5a7743`) and commit `977ba25` deleted it,
  so when the merge-queue drain worker verified `main`'s final tree
  (`git ls-files` clean, `git ls-tree main` empty) every check passed while
  the blob stayed reachable from intermediate commits — and the push published
  it to the public repo. Shape: the check measured something adjacent to what
  was meant (the tip tree rather than the object graph pushed). Guard: check
  the push target's reachability before pushing, e.g.
  `git rev-list --objects 3386c14..main | grep 3442cdab` (on the pre-rewrite
  `main` this returned
  `3442cdab157c40fd486103f9c00ddc826c5a7743 packages/fleet/fleet`; on the
  rewritten `main` it returns nothing).
