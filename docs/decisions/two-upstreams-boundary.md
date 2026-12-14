# Two upstreams: what each holds and how they stay in step

Status: accepted.

## Context

`main` exists twice: on GitLab (`origin`, private, canonical) and on GitHub
(`github`, public). [docs/two-upstreams.md](../two-upstreams.md) made GitHub a
downstream copy that nothing is pulled from. In practice commits landed on
GitHub `main` directly, so the two mains split: each held work the other
lacked, and a patch-id comparison (`git cherry`) showed GitHub-only changes
with no equivalent on GitLab. Cherry-picking those back one by one is what the
old rule asked for, and it did not happen.

The boundary the human set: GitLab is for work, GitHub is for general
(public) content. A first version of this decision merged GitHub `main` back
into GitLab `main`. On 2026-12-14 the human replaced that: **the two mains
share no new history.** Every GitLab commit made from now on carries the
work identity. GitLab `main` was rewritten so that the two-upstreams work it
held is under that identity; earlier GitLab commits after the common base,
copied from GitHub before this decision, keep the public identity and are
not rewritten again. The two mains still share `c094474` and its ancestors, which
were published and are never rewritten. Nothing after them is common to both.

## Decision

### What is work and what is general

- **General, on both remotes:** every tracked file. The tracked tree is public
  by construction: `bin/leak-guard.sh --tree` runs in the suite and `--staged`
  in the pre-commit hook, so a tracked file naming an employer, a work
  account or a home path fails a check before it can be published.
- **Work, GitLab only:**
  1. **Work identities.** Commits made in a GitLab clone carry the work author
     and committer. Those commit objects never reach GitHub; their content
     does, re-authored (see below).
  2. **Commits that fail the public gate.** A commit that `leak-guard --range`
     or `gitleaks` rejects, typically one made deliberately with
     `DOTFILES_NO_HOOK=1`, is private. It stays on GitLab.
  3. **Machine-local values.** `.envrc`, `~/.env.secrets` and the
     `WORKLOG_*` org values are untracked and never in either history.

There are no work-only paths. Work content that would need one belongs in a
separate repository, not in a carve-out of this tree: a path exemption from
`leak-guard --tree` would silently cover everything later added under it.

### How a commit is classified

Mechanically, per commit, by checks that already exist. No new manifest.

- `bin/publish-public.sh` classifies each non-merge commit after the sync
  point (below) that GitHub does not already hold. Of those: clean content
  and a public identity is cherry-picked unchanged; clean content and a work
  identity is cherry-picked and re-authored to the identity in
  `.gitconfig.cheshireCode`; content that fails `leak-guard --range-content`
  or `gitleaks` is private and kept back. A merge is never published.
- It builds every planned pick in a scratch worktree on each run, the dry
  run included. A pick that conflicts fails the run, dry or not, and nothing
  is pushed. A pick that applies empty is already on GitHub by content and is
  skipped.
- The pre-push gate (`bin/git-hooks/pre-push`) scans every commit a public
  remote would gain with `leak-guard --range` (added lines plus author and
  committer identities) and `gitleaks`. A push to GitHub that would carry a
  GitLab commit object with a work identity is refused there.

### What counts as already on the other side

No commit object crosses between the mains, so sameness is decided by
content, in three layers, each computed from the two histories. Nothing is
stored outside them.

1. **The sync point.** The newest commit on GitLab `main` (first-parent)
   whose tree equals the tree of a commit on GitHub `main` (first-parent),
   paired with the newest such GitHub commit. Everything up to the pair is on
   both sides. With no newer match it is the shared ancestor `c094474`.
   Only commits after the pair are compared; history before it is never
   offered again, however its patches differ: a GitLab copy that needed a
   conflict resolved, so its patch-id no longer matches its GitHub original,
   is not picked again once the trees have met after it.
2. **Patch-id**, after the sync point, both ways, one to one: a GitLab
   commit whose `git patch-id --stable` equals that of a GitHub commit after
   the sync point is already published, and the reverse. Each match consumes
   the commit it matched, so a change made, reverted and made again on one
   side is matched once per copy the other side holds, not every time.
3. **The `-x` line.** A GitHub commit copied to GitLab carries
   `(cherry picked from commit <github sha>)` in its message. That line maps
   the GitLab copy to its original even when the copy needed a conflict
   resolved and its patch differs. It names only a GitHub commit, which is
   public and never rewritten. Published copies on GitHub name no GitLab
   commit: GitLab hashes are private and may be rewritten.

4. **Content.** A copy can still differ in patch from its original without an
   `-x` line: a GitLab commit published past a private commit that changed
   nearby context. So each remaining commit is also applied in a scratch
   worktree on the other side's tip; one that applies empty is already there
   and is skipped, in both directions.

The mapping therefore lives in the two histories themselves: trees, patches,
the `-x` line in GitLab messages, and the result of applying a commit.

### How the two mains stay in step

The directions are asymmetric because the identities are, but neither is a
merge.

- **GitHub into GitLab: cherry-pick, re-authored.** On a GitLab clone's
  `main`, list the non-merge commits GitHub holds that GitLab lacks (a PR's
  merge commit is never copied; its commits are), then copy each one:

  ```sh
  git fetch github
  bin/publish-public.sh --incoming     # lists the GitHub-only commits
  git cherry-pick -x <sha>             # for each, oldest first
  git commit --amend --no-edit --reset-author
  git push origin main
  ```

  When a pick conflicts, resolve it and run `git cherry-pick --continue`
  before the amend. `--reset-author` puts the copy under the work identity,
  so no new GitLab commit carries a GitHub identity and the `pushidentity`
  allow list needs no public entry. `-x` records the original for layer 3
  above, and the amend keeps that line.

- **GitLab into GitHub: publish.**

  ```sh
  bin/publish-public.sh            # dry run: build the picks, print the plan
  bin/publish-public.sh --apply
  ```

  A GitLab commit reaches GitHub only as a cherry-pick re-authored to the
  public identity, never as itself, so `origin/main` is never pushed to or
  merged into GitHub. The pre-push gate scans every commit the push carries
  again; `bin/doctor.sh` fails in a clone where it is not wired.

Either order works: each direction skips what the other already copied. After
a round trip with no private commit the trees agree again and the sync point
moves up to the two tips.

## Consequences

- The two histories differ by design. After a round trip with no private
  commit, no conflict and no refusal, the two trees agree; `git diff
  origin/main github/main` is then the first place to look for content still
  held back on GitLab, not proof that nothing is.
- A direct commit to GitHub `main` is not lost work: `--incoming` lists it
  until a copy reaches GitLab.
- Each change exists twice, as two unrelated commits under two identities.
  That is the cost of keeping the work identity off GitHub and every public
  identity off GitLab.
- A private commit on GitLab keeps the trees apart, so the sync point stays
  where it was and layers 2 and 3 carry the comparison until the private
  content is removed or the trees otherwise meet again.
