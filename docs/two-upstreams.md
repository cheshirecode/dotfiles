# Two upstreams: private canonical, public general

| Remote | Host | Visibility | Role |
|---|---|---|---|
| `origin` | GitLab | private | Canonical. `main` tracks `origin/main`; every commit lands here. |
| `github` | GitHub | public | General content only. Receives only commits that pass the public gate. Shares no history with `origin` after the common base; nothing is merged either way. |

What is work and what is general, and the order the two mains are synced in,
is decided in
[decisions/two-upstreams-boundary.md](decisions/two-upstreams-boundary.md):
GitHub-only commits reach `main` as `cherry-pick -x` copies re-authored to
the work identity (`bin/publish-public.sh --incoming` lists them), and GitLab
commits reach GitHub only through `bin/publish-public.sh`.

## GitHub-only copy

A copy may have no GitLab remote. Then `origin` is the public GitHub
repository, and `main` tracks it directly.

- Do not set `remote.origin.dotfiles-private`. That mark skips the scan, so
  commits would reach the public repository unscanned.
- Every push passes the gate below, so install `gitleaks` first —
  `bin/install-runtime-deps.sh` does it (package manager on brew/dnf, the
  upstream release binary elsewhere); a missing scanner blocks every push.
- `bin/publish-public.sh` does not apply. Push `main`, or open a PR from a
  branch.

## The gate

`bin/git-hooks/pre-push`, wired by `bin/install-hooks.sh --write`, decides by
destination:

- A remote with `git config remote.<name>.dotfiles-private true` takes
  anything. The setting is machine-local, so each clone marks its own private
  remote once: `git config remote.origin.dotfiles-private true`.
- Every other remote is public. Each commit it would gain must pass
  `bin/leak-guard.sh --range` (added lines and author/committer identities)
  and `gitleaks`. A missing scanner blocks the push.

A gate that is not wired blocks nothing, so `bin/doctor.sh` fails when a
public remote exists and `pre-push` is not the gate. Run it after cloning.

An unmarked remote counts as public, so a fresh clone that forgot the mark
gets a blocked GitLab push, never a leaked GitHub one.

The pre-commit hook still runs `leak-guard --staged`. A commit meant only for
GitLab passes it deliberately with `DOTFILES_NO_HOOK=1`, which also marks it,
at the moment it is made, as not publishable.

## Publishing

Push to GitLab first, then publish from `origin/main`:

```sh
bin/publish-public.sh            # dry run: classify, try every pick, print the plan
bin/publish-public.sh --apply    # publish
bin/publish-public.sh --incoming # the other way: GitHub commits main lacks
```

It compares only commits after the sync point (the newest pair of commits
whose trees are equal), and skips one GitHub already holds by patch-id, by a
`(cherry picked from commit ...)` line, or because it applies empty there.
It checks each remaining commit on its own with `leak-guard --range` and
gitleaks, then:

- **A clean commit** is cherry-picked onto `github/main` in a scratch
  worktree, re-authored to the public identity when it carries the work
  one. The two mains share no history after their common base, so `main`
  is never pushed to `github` directly. (While `github/main` is an ancestor
  of the source, as in a fresh pair, the leading clean commits are
  fast-forwarded instead and keep their hashes.)
- **A private commit** stays on GitLab.
- **A clean commit that builds on a private one** cannot apply. The run
  stops, names it, and pushes nothing. The dry run builds the same picks,
  so it fails the same way.

The push goes through the pre-push gate, which scans every commit again.

A commit that mixes public and private hunks cannot be published as it
stands, and `main` on GitLab is never rewritten to split it. Keep the private
part in its own commit when you make it: one concern per commit is what keeps
a commit publishable.

## Identities

- **GitLab clone:** commits carry the work identity, or no commit is made.
  Set it per clone with `git config --local user.name` and `user.email`.
  `bin/push-identity.sh` enforces it from machine-local rules
  (`pushidentity.<url-prefix>.allow`): at commit time it refuses the commit,
  and at push time, the authoritative check, it refuses any new commit under
  another identity. `install.sh` wires both hooks into every matching clone
  under `/workspace`. Push credentials are separate per host, never shared. Repo config beats the tracked
  `.gitconfig` includes, which would otherwise pick the public identity
  because the `github` remote URL names this account.
- **Any other copy:** the tree's `.envrc` decides (`GIT_AUTHOR_*` and
  `GIT_COMMITTER_*`), and it beats any config.
- **Publishing:** a commit whose content is clean but whose identity is not
  public is cherry-picked and re-authored to the identity in
  `.gitconfig.cheshireCode`, never fast-forwarded. Every pick is committed by
  that identity, so a work committer never reaches the public history.
- **The suite:** `leak-guard --authors` scans only the refs of remotes not
  marked private. The pre-push gate still checks every identity a public push
  would carry.
- **Agent markers:** no commit message on any remote carries agent
  attribution or a session link. The pre-push gate runs
  `leak-guard --range-messages` for every remote, private ones included.
