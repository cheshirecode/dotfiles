---
name: pr-digest
description: One line per GitHub PR - state, review, CI check counts - and known-failure labels for red CI from a signatures file. Use when a session watches PRs and CI, instead of reading gh output and CI logs.
---

# pr-digest

Run `pr-digest --why <pr> [<pr>...]` instead of chaining `gh pr view`,
`gh pr checks` and `gh run view --log` and reading the logs. The script lives in
`bin/` of this skill: call it by full path
(`~/.claude/skills/pr-digest/bin/pr-digest`) or put that folder on `PATH`.

One line per PR: state, merge state, review decision, and check counts
(pass, pending, cancelled, known, unknown). It keeps only the newest run of each
check, so a superseded CANCELLED run does not read as a failure. With `--why` it
reads each failing job's failed log once and labels it from `ci-signatures.tsv`
(this folder; generic rules) and `~/.config/pr-digest/ci-signatures.tsv`
(repo rules). Exit 0: nothing pending and no unlabelled failure. 1: an
unlabelled failure (read that log yourself). 2: usage or gh error. 3: only
pending checks or labelled failures.

Add a signature when you identify a recurring failure: one TSV line,
`label<TAB>check-name regex<TAB>log regex`. `{0}` in the label is the log
regex's first group.

## Tests

`python3 -I skills/pr-digest/tests/test_prdigest.py` runs in under 1 s with no
network. Its cases are real CI logs; keep them when you change a rule.
