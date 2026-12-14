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
(public) content. Both mains are merged and both are pushed.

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

- `bin/publish-public.sh` classifies each non-merge commit GitHub `main`
  cannot reach. One whose patch-id matches any commit GitHub `main` holds is
  already published and skipped. That has to cover all of GitHub `main`, not
  only the commits GitLab lacks (`git cherry`): after a merge back, GitHub
  `main` is an ancestor of GitLab `main`, so `git cherry` would offer every
  published original again. Of the rest: clean content and a public identity
  is published as is; clean content and a work identity is cherry-picked and
  re-authored to the identity in `.gitconfig.cheshireCode`; content that
  fails `leak-guard --range-content` or `gitleaks` is private and kept back.
- It fast-forwards only when every commit the push would carry was itself
  classified clean. After a merge back, a GitLab commit's ancestry holds the
  merge commit (work committer) and the originals of re-authored commits, so
  publishing falls back to cherry-picking onto GitHub `main`.
- The pre-push gate (`bin/git-hooks/pre-push`) scans every commit a public
  remote would gain with `leak-guard --range` (added lines plus author and
  committer identities) and `gitleaks`. A push to GitHub that would carry a
  GitLab commit object with a work identity is refused there.

### How the two mains stay in step

The directions are asymmetric because the identities are.

- **GitHub into GitLab: merge.** On a GitLab clone's `main`:

  ```sh
  git fetch github
  git merge --no-ff github/main
  git push origin main
  ```

  Everything on GitHub is general by construction, so GitLab may hold its
  commit objects unchanged. Where a machine has a GitLab `pushidentity` rule
  (`bin/push-identity.sh`), its allow list must include every identity GitHub
  `main` carries: the public author identities and GitHub's own web-flow
  committer address, which commits made in the GitHub web UI carry. List them
  with `git log --format='%ae%n%ce' github/main | sort -u` before the first
  merge. GitLab `main` already holds commits authored under the public
  identity.

- **GitLab into GitHub: publish, never merge.** After the merge above:

  ```sh
  bin/publish-public.sh            # dry run: read the plan
  bin/publish-public.sh --apply
  ```

  GitHub `main` only ever advances by fast-forward over commits that passed
  the gate, the commits its scratch worktree builds included. A GitLab
  commit with a work identity reaches GitHub as a re-authored cherry-pick,
  never as itself, so `origin/main` is never pushed to or merged into GitHub.
  The pre-push gate scans every commit the push carries again; `bin/doctor.sh`
  fails in a clone where it is not wired.

Run them in that order: merge GitHub into GitLab first, then publish. A
cherry-picked copy that comes back on the next merge has the same patch as
its original, so the merge is clean and the original is not offered again.

## Consequences

- The two histories differ by design. After a round trip with no private
  commit, no conflict and no refusal, the two trees agree; `git diff
  origin/main github/main` is then the first place to look for content still
  held back on GitLab, not proof that nothing is.
- A direct commit to GitHub `main` is no longer lost work: the next merge
  brings it to GitLab.
- GitLab history grows a re-authored duplicate of each published commit after
  the merge back. That is the cost of keeping work identities off GitHub
  without rewriting GitLab.
