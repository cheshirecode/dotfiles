#!/usr/bin/env bash
# bin/leak-guard.sh and its pre-commit hook: block identifiers and real home
# paths, allow placeholder paths, honour the bypass, and catch via --tree what
# --staged would have. Runs in a disposable repo.

set -uo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/leakguard.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
cd "$TMP" || exit 1

git init -q . && git config user.email t@t.invalid && git config user.name t
# Repo-local user.email is NOT enough to decide the author: GIT_AUTHOR_EMAIL
# and friends override it, and this repo's own .envrc exports them. A shell
# with them set built a scratch history authored by the real identity, which
# is CLEAN, and the --authors assertions below then failed the guard for not
# flagging a dirty author that was never created. The guard was correct and
# the fixture was lying about what it had built.
#
# Unset them for the whole fixture so the author comes from the config above
# in every shell. Unsetting is right rather than exporting t@t.invalid: the
# sections that need a specific identity already pass it with `git -c`, and
# a test that silently depends on the developer's environment is the defect
# being removed here.
unset GIT_AUTHOR_EMAIL GIT_COMMITTER_EMAIL GIT_AUTHOR_NAME GIT_COMMITTER_NAME
mkdir -p bin/git-hooks
cp "$REPO/bin/leak-guard.sh" "$REPO/bin/push-identity.sh" bin/
cp "$REPO/bin/git-hooks/pre-commit" bin/git-hooks/
cp "$REPO/bin/install-hooks.sh" bin/
git add -A
git -c core.hooksPath=/dev/null commit -q -m seed
bash bin/install-hooks.sh --write >/dev/null

fails=0
note() { echo "FAIL: $1"; fails=$((fails + 1)); }
committed() { git log --oneline -1 2>/dev/null | grep -q "$1"; }

# 1. A clean commit must not be blocked.
echo "nothing notable" > ok.md; git add ok.md
git commit -q -m "clean-case" 2>/dev/null
committed clean-case || note "blocked a clean commit"

# 2. A work identifier must block.
echo "see ideogram-ai/ui" > leak.md; git add leak.md   # pragma: allowlist owner
git commit -q -m "leak-case" 2>/dev/null
committed leak-case && note "committed a work identifier"

# 3. A hardcoded home path must block.
git reset -q
echo "PATH=/home/fred/bin" > path.md; git add path.md   # pragma: allowlist owner
git commit -q -m "path-case" 2>/dev/null
committed path-case && note "committed a hardcoded home path"

# 4. A placeholder home path must NOT block.
git reset -q
echo "PATH=/home/user/bin" > ph.md; git add ph.md
git commit -q -m "placeholder-case" 2>/dev/null
committed placeholder-case || note "blocked a placeholder home path"

# 5. The documented bypass must work, or people will delete the hook.
git reset -q
echo "see ideogram-ai/ui" > by.md; git add by.md   # pragma: allowlist owner
DOTFILES_NO_HOOK=1 git commit -q -m "bypass-case" 2>/dev/null
committed bypass-case || note "DOTFILES_NO_HOOK=1 did not bypass"

# 6. Tree mode must find what staged mode would have blocked.
git reset -q
printf 'PATH=/home/fred/bin\n' > tracked.md   # pragma: allowlist owner
git add tracked.md && DOTFILES_NO_HOOK=1 git commit -q -m "tracked" 2>/dev/null
bin/leak-guard.sh --tree >/dev/null 2>&1 && note "tree mode missed a committed leak"

# 7. An ambiguous owner name must block in ORG SHAPE only. The bare literal
#    hits 95 lines of superseded/supersedes/super() in this repo, and a guard
#    that noisy gets ignored -- so each shape is classified, and the English
#    word and the language keyword stay legal.
#
#    The fixtures are COMPOSED from $ORG rather than written out. A test
#    corpus containing the literal IS a match, so a spelled-out fixture makes
#    this file fail the very guard it tests. One pragma'd assignment, per the
#    "parameterise" rule in CLAUDE.md, keeps exactly one literal in the file.
ORG=super   # pragma: allowlist owner
# ${ORG^} is bash 4+; macOS ships bash 3.2, where it is a "bad substitution"
# that empties the array and reports "shapes[@]: unbound variable" instead.
ORG_CAP="$(printf '%s' "$ORG" | awk '{print toupper(substr($0,1,1)) substr($0,2)}')"

shapes=(
  ". ~/.$ORG-autocomplete.bash"
  "$ORG extensions enable datadog"
  "if command -v $ORG >/dev/null; then"
  "# seed the file $ORG/hvac reads"
  "ADDR=https://vault.$ORG.net/v1"
  "# the same for everyone at $ORG_CAP"
)
for shape in "${shapes[@]}"; do
  git reset -q
  printf '%s\n' "$shape" > shape.md; git add shape.md
  git commit -q -m "shape-case" 2>/dev/null
  if committed shape-case; then
    note "committed an org-shaped owner reference: $shape"
    git reset -q --hard HEAD~1 2>/dev/null
  fi
done

# 8. ...and the benign forms must NOT block, in the same run. A guard that
#    blocks everything is as useless as one that blocks nothing.
git reset -q
cat > benign.md <<'BENIGN'
This decision supersedes the previous one, which was superseded in turn.
class E(Exception):
    def __init__(self): super().__init__("x")
A superficial change to a superset of the rows.
BENIGN
git add benign.md
git commit -q -m "benign-case" 2>/dev/null
committed benign-case || note "blocked superseded/super()/superset, which are not owner references"

# 9. An unambiguous owner literal added to OWNERS must block.
git reset -q
echo "vault-staging.private.staging.superinc.net" > host.md   # pragma: allowlist owner
git add host.md
git commit -q -m "host-case" 2>/dev/null
committed host-case && note "committed an internal hostname carrying an owner name"

# 10. A work REPO name must block too. 53 occurrences across 11 tracked files
#     had accumulated with nothing able to see them, because the list held
#     only orgs. Composed from $WREPO for the same reason as $ORG above: a
#     spelled-out fixture would make this file fail its own guard.
WREPO=midas   # pragma: allowlist owner
git reset -q
printf 'repos: [%s, monorepo]\n' "$WREPO" > repo.md; git add repo.md
git commit -q -m "repo-case" 2>/dev/null
committed repo-case && note "committed a work repo name"

# --authors scans only refs of remotes NOT marked dotfiles-private: the
# canonical private side commits with a work identity by design, and a local
# branch reaches a public remote only through the pre-push --range gate.
# publicize <repo>: put its HEAD on an unmarked (public) remote's ref.
publicize() {
  git -C "$1" remote get-url pub >/dev/null 2>&1 || git -C "$1" remote add pub "$TMP/none.git"
  git -C "$1" update-ref refs/remotes/pub/main "$(git -C "$1" rev-parse HEAD)"
}

# 11. --authors must flag a history that is not the project's noreply identity.
#     This scratch repo commits as t@t.invalid, so its whole history qualifies.
publicize "$TMP"
out="$(bash bin/leak-guard.sh --authors 2>&1)"; rc=$?
# Branch on rc explicitly. `[ "$rc" -eq 1 ] || note "accepted ..."` read every
# non-1 status as the guard having approved a dirty history — 127 for
# command-not-found, 2 for a usage error, a crash. A guard that could not run
# at all then reported as a guard that ran and passed, in the one mode whose
# job is catching a dirty identity. Seen for real: a harness that broke $0 so
# leak-guard.sh was not found produced "accepted a history ... (rc=127)" and
# sent someone hunting a defect that did not exist.
case "$rc" in
  1) ;;  # correct: refused
  0) note "--authors accepted a history authored by t@t.invalid" ;;
  *) note "--authors could not run (rc=$rc) — this is not a verdict, the guard did not execute: $(printf '%s' "$out" | head -1)" ;;
esac
printf '%s' "$out" | grep -q 't@t.invalid' || note "--authors did not name the offending address"

# 11b. The same history on a local branch and on a remote marked private is
#      the canonical side, not a leak: --authors must pass it.
git remote rename pub priv && git config remote.priv.dotfiles-private true
out="$(bash bin/leak-guard.sh --authors 2>&1)"; rc=$?
case "$rc" in
  0) ;;
  1) note "--authors flagged refs of a private remote or a local branch: $(printf '%s' "$out" | head -2 | tail -1)" ;;
  *) note "--authors could not run (rc=$rc): $(printf '%s' "$out" | head -1)" ;;
esac
git remote remove priv

# 11c. --range-content scans content and messages but not identities: the
#      publish script re-authors such a commit instead of keeping it back.
git reset -q
echo "plain words" > rc-clean.md && git add rc-clean.md
git -c core.hooksPath=/dev/null commit -q -m "rc clean"
bash bin/leak-guard.sh --range-content HEAD~1..HEAD >/dev/null 2>&1; rc=$?
[ "$rc" = 0 ] || note "--range-content rejected a clean commit for its identity (rc=$rc)"
bash bin/leak-guard.sh --range HEAD~1..HEAD >/dev/null 2>&1; rc=$?
[ "$rc" = 1 ] || note "--range passed the t@t.invalid identity (rc=$rc)"
printf 'repos: [%s]\n' "$WREPO" > rc-dirty.md && git add rc-dirty.md
git -c core.hooksPath=/dev/null commit -q -m "rc dirty"
bash bin/leak-guard.sh --range-content HEAD~1..HEAD >/dev/null 2>&1; rc=$?
[ "$rc" = 1 ] || note "--range-content passed dirty content (rc=$rc)"

# 11d. Agent attribution and session links in a MESSAGE are refused by every
#      --range mode; --range-messages reads messages only, so the dirty
#      content of "rc dirty" above does not trip it.
bash bin/leak-guard.sh --range-messages HEAD~1..HEAD >/dev/null 2>&1; rc=$?
[ "$rc" = 0 ] || note "--range-messages flagged content or identity, not a message (rc=$rc)"
for m in "Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>" \
         "Generated with [Claude Code](https://claude.com/claude-code)" \
         "Claude-Session: https://claude.ai/code/session_ABCDEFGHIJKLMNOPQRSTUV"; do
  git -c core.hooksPath=/dev/null commit -q --allow-empty -m "marker" -m "$m"
  for mode in --range --range-content --range-messages; do
    bash bin/leak-guard.sh "$mode" HEAD~1..HEAD >/dev/null 2>&1; rc=$?
    [ "$rc" = 1 ] || note "$mode passed a message carrying '${m%% *}…' (rc=$rc)"
  done
done
git -c core.hooksPath=/dev/null commit -q --allow-empty -m "prose" -m "Measured on Claude Code 2.1.275 with session_id unset."
bash bin/leak-guard.sh --range-messages HEAD~1..HEAD >/dev/null 2>&1; rc=$?
[ "$rc" = 0 ] || note "--range-messages flagged technical prose mentioning Claude Code (rc=$rc)"

# 12. And it must PASS a history carrying only the project identity. A guard
#     that only ever fails certifies nothing, same as one that only ever passes.
CLEAN="$TMP/clean-authors"
git init -q "$CLEAN"
git -C "$CLEAN" -c user.email=1631630+cheshirecode@users.noreply.github.com \
    -c user.name=cheshireCode -c core.hooksPath=/dev/null \
    commit -q --allow-empty -m clean-authors
publicize "$CLEAN"
( cd "$CLEAN" && bash "$TMP/bin/leak-guard.sh" --authors >/dev/null 2>&1 ) ||
  note "--authors rejected a history authored only by the project noreply identity"

# 13. A clean author with a dirty COMMITTER must still fail. A rewrite that
#     fixes %ae and forgets %ce is the exact shape this mode exists to catch.
git -C "$CLEAN" -c user.email=1631630+cheshirecode@users.noreply.github.com \
    -c user.name=cheshireCode -c committer.email=hidden@work-example.invalid \
    -c committer.name=hidden -c core.hooksPath=/dev/null \
    commit -q --allow-empty -m committer-only
publicize "$CLEAN"
( cd "$CLEAN" && bash "$TMP/bin/leak-guard.sh" --authors >/dev/null 2>&1 ) &&
  note "--authors missed a dirty committer header while the author was clean"

# 14. --range checks the identity of EVERY commit it would publish. A merge has
#     no diff of its own and an empty commit none at all, so a scan that reads
#     identities off `git log -p --diff-filter` never sees either: a merge made
#     by a work identity passed the pre-push gate to the public remote.
PUBID=(-c user.email=1631630+cheshirecode@users.noreply.github.com -c user.name=cheshireCode -c core.hooksPath=/dev/null)
WORKID=(-c user.email=hidden@work-example.invalid -c user.name=hidden -c core.hooksPath=/dev/null)
git -C "$CLEAN" "${PUBID[@]}" commit -q --allow-empty -m base14
git -C "$CLEAN" checkout -q -b side14
printf 'side\n' > "$CLEAN/side14.md"; git -C "$CLEAN" add side14.md
git -C "$CLEAN" "${PUBID[@]}" commit -q -m side14
git -C "$CLEAN" checkout -q -
printf 'main\n' > "$CLEAN/main14.md"; git -C "$CLEAN" add main14.md
git -C "$CLEAN" "${PUBID[@]}" commit -q -m main14
git -C "$CLEAN" "${WORKID[@]}" merge -q --no-ff --no-edit side14
( cd "$CLEAN" && bash "$TMP/bin/leak-guard.sh" --range HEAD~1..HEAD >/dev/null 2>&1 ); rc=$?
[ "$rc" = 1 ] || note "--range passed a merge committed by a work identity (rc=$rc)"
git -C "$CLEAN" "${WORKID[@]}" commit -q --allow-empty -m empty14
( cd "$CLEAN" && bash "$TMP/bin/leak-guard.sh" --range HEAD~1..HEAD >/dev/null 2>&1 ); rc=$?
[ "$rc" = 1 ] || note "--range passed an empty commit by a work identity (rc=$rc)"
git -C "$CLEAN" "${PUBID[@]}" commit -q --allow-empty -m clean14
( cd "$CLEAN" && bash "$TMP/bin/leak-guard.sh" --range HEAD~1..HEAD >/dev/null 2>&1 ); rc=$?
[ "$rc" = 0 ] || note "--range rejected an empty commit by the public identity (rc=$rc)"

# 15. The LOCAL LOGIN NAME must block in leak shapes: the runtime user is a
#     personal identifier the same way a home path is. The guard resolves it
#     itself (getpass), so the fixtures are composed from `id -un` -- a
#     spelled-out literal would leak a real name into this tracked file and
#     make it fail its own guard. If the guard passes the bare login through
#     --stdin, the login is one of its deliberate exclusions (placeholder or
#     common-word login): say SKIP out loud rather than passing silently --
#     but only when the guard actually HAS username rules. A guard without
#     them must fall through and fail the shape cases below (red), not skip.
LUSER="$(id -un)"
LUSER_CAP="$(printf '%s' "$LUSER" | awk '{print toupper(substr($0,1,1)) substr($0,2)}')"
SKIP_USER_SHAPES=0
if printf 'probe %s\n' "$LUSER" | bash bin/leak-guard.sh --stdin >/dev/null 2>&1; then
  if grep -q 'LOCAL_USER' bin/leak-guard.sh; then
    SKIP_USER_SHAPES=1
    echo "SKIP: username-shape cases (guard excludes login '$LUSER' by design)"
  else
    echo "WARN: guard passed the bare login and has no LOCAL_USER rules; the shape cases below must fail (red)"
  fi
fi
if [ "$SKIP_USER_SHAPES" = 0 ]; then
  user_shapes=(
    "cd /home/$LUSER"
    "source ~/$LUSER/.rc"
    "Claude and Codex ran on ${LUSER_CAP}'s box"
    "attach resume-$LUSER-full.pdf"
    "ping $LUSER about the key"
  )
  for shape in "${user_shapes[@]}"; do
    git reset -q
    printf '%s\n' "$shape" > luser.md; git add luser.md
    git commit -q -m "luser-case" 2>/dev/null
    if committed luser-case; then
      note "committed a local-username leak shape: $shape"
      git reset -q --hard HEAD~1 2>/dev/null
    fi
  done

  # ...and the placeholder forms must NOT block, in the same run. A guard
  # that blocks every example is as useless as one that blocks nothing.
  git reset -q
  cat > benign-user.md <<'BENIGN_USER'
the placeholder user, username and yourname stay legal in examples
/home/user and /home/username are the intended way to write an example
BENIGN_USER
  git add benign-user.md
  git commit -q -m "benign-user-case" 2>/dev/null
  committed benign-user-case || note "blocked placeholder usernames, the correct example form"
fi

# 16. A 33-character Google Drive file ID must block in a Drive/asset
#     context, and must NOT block outside one or inside a longer token: the
#     alphabet and length also fit base64 and other opaque tokens, so the
#     Drive words on the line are the classifier, not a carve-out. Fixtures
#     are composed -- a written-out 33-character token would trip the guard
#     on this very file.
DID="$(printf 'X%.0s' $(seq 1 33))"
LONGTOK="$(printf 'X%.0s' $(seq 1 40))"
drive_shapes=(
  "Drive file ID $DID"
  "fetch https://drive.google.com/file/d/$DID/view"
  "gdrive-mcp asset $DID"
)
for shape in "${drive_shapes[@]}"; do
  git reset -q
  printf '%s\n' "$shape" > driveid.md; git add driveid.md
  git commit -q -m "driveid-case" 2>/dev/null
  if committed driveid-case; then
    note "committed a Drive file ID in a Drive/asset context: $shape"
    git reset -q --hard HEAD~1 2>/dev/null
  fi
done
git reset -q
cat > benign-drive.md <<BENIGN_DRIVE
token $DID is just an opaque token in this line
sha $LONGTOK is longer than a file id even in a Drive sentence
BENIGN_DRIVE
git add benign-drive.md
git commit -q -m "benign-drive-case" 2>/dev/null
committed benign-drive-case || note "blocked an opaque 33/40-char token with no file-id shape"

# 17. --tree scans TRACKED files only; untracked files are invisible to it by
#     design (the suite gate must not fail on scratch). The header documents
#     it; this pins the behavior and the --stdin escape hatch, and leaves the
#     fixture tree free of tracked leaks so the --tree pass means something.
git reset -q
git rm -qf --ignore-unmatch by.md tracked.md rc-dirty.md >/dev/null 2>&1
printf 'PATH=/home/someuser/bin\n' > untracked-leak.md   # pragma: allowlist owner
bin/leak-guard.sh --tree >/dev/null 2>&1 || note "--tree flagged or could not run when only an untracked leak exists"
printf 'PATH=/home/someuser/bin\n' | bin/leak-guard.sh --stdin >/dev/null 2>&1 && note "--stdin passed the same leak --tree must skip"   # pragma: allowlist owner

# 18. Environment-keyed username drift: leak-guard resolves LOCAL_USER from
#     the CURRENT machine (getpass.getuser()), so a check green on a
#     developer's box (login appears in no Go code) is red on a GitHub Actions
#     runner whose login is the generic "runner" -- and the fleet Go test files
#     use `runner` as a variable (runner.mu.Lock, c.runner.Run). The
#     filename-shaped LOCAL_USER pattern matches those identifier chains and
#     flooded CI; locally it never fired because the developer login appears
#     in no Go code. The guard must apply NONE of the username-keyed
#     patterns when LOCAL_USER is a common login; the generic HOME_RE family
#     still catches a real /home/<common-login>/ path leak for any user,
#     because a hardcoded home path is a leak regardless of whose name is on
#     it. Simulate the CI runner by overriding the env getpass.getuser()
#     reads; the fixture is hermetic regardless of the real login.
RUNNER=runner
run_as() { local u="$1"; shift; env USER="$u" LOGNAME="$u" USERNAME="$u" HOME="/home/$u" "$@"; }
# (a) Go identifier chains under a common login must NOT be flagged.
for shape in $'\trunner.mu.Lock()' $'\tdefer runner.mu.Unlock()' \
            $'\tc.runner.Run()' $'\trunner.getCalls.Load()'; do
  printf '%s\n' "$shape" | run_as "$RUNNER" bash bin/leak-guard.sh --stdin >/dev/null 2>&1 \
    || note "common-login: flagged Go identifier '$shape' as a username leak"
done
# (b) ...but a real /home/<common-login>/ path IS still a leak (HOME_RE).
for shape in "cd /home/$RUNNER/work/x" "PATH=/home/$RUNNER/bin"; do
  printf '%s\n' "$shape" | run_as "$RUNNER" bash bin/leak-guard.sh --stdin >/dev/null 2>&1 \
    && note "common-login: HOME_RE missed path-shaped leak '$shape'"
done
# (c) A distinctive login (not common, not placeholder) keeps ALL shapes -- the
#     tightening must not weaken real detection.
DIST="mycroft"
for shape in "ping $DIST about the key" "cd /home/$DIST" \
            "source ~/$DIST/.rc" "${DIST}'s box" \
            "attach resume-$DIST-full.pdf"; do
  printf '%s\n' "$shape" | run_as "$DIST" bash bin/leak-guard.sh --stdin >/dev/null 2>&1 \
    && note "distinctive-login: missed leak shape '$shape'"
done


# 19. --range must gate NEW blobs by SIZE. A 13.7MB Go binary reached the
#     public repo because nothing in the gate reads blob size: every scan is
#     per-line and git log -p never showed the binary at all. The fixture
#     blob is zeros -- no leak pattern in it -- so ONLY the size class can
#     flag it. The range base is a sha, not a remote ref, so the assertion
#     is about what the push would add, exactly what the hook passes.
#     Commits use the project identity (see 14) so the identity scan cannot
#     be what trips the guard.
PUBID=(-c user.email=1631630+cheshirecode@users.noreply.github.com -c user.name=cheshireCode -c core.hooksPath=/dev/null)
git init -q --bare "$TMP/pub.git"
git remote add pub "$TMP/pub.git"
git "${PUBID[@]}" commit -q --allow-empty -m pub-base
git -c core.hooksPath=/dev/null push -q pub HEAD
BASE1="$(git rev-parse HEAD)"
head -c 6000000 /dev/zero > big.bin
git add big.bin && git "${PUBID[@]}" commit -q -m big-blob
out="$(bash bin/leak-guard.sh --range "$BASE1"..HEAD 2>&1)"; rc=$?
[ "$rc" = 1 ] || note "--range passed a new 6MiB blob (rc=$rc)"
printf '%s' "$out" | grep -q 'big\.bin' \
  || note "--range refused an oversized blob without naming it"
# (b) once the remote holds the blob it is not NEW: the follow-up push passes.
git -c core.hooksPath=/dev/null push -q pub HEAD
BASE2="$(git rev-parse HEAD)"
git "${PUBID[@]}" commit -q --allow-empty -m after-big
out="$(bash bin/leak-guard.sh --range "$BASE2"..HEAD 2>&1)"; rc=$?
[ "$rc" = 0 ] || note "--range refused work after the big blob was already published (rc=$rc)"


# 20. --range must READ binary blob content. git log -p shows a binary file
#     as "Binary files differ", so the per-line scans never see a byte of
#     the build-machine paths a compiled binary embeds (a Go binary embeds
#     /home/<user>/...). The leak shape is composed from $LUSER (see 15)
#     and the fixture commits as the project identity (see 19), so ONLY the
#     binary scan can trip the guard.
git -c core.hooksPath=/dev/null push -q pub HEAD
BASE3="$(git rev-parse HEAD)"
printf 'go build\x00/home/%s/projects/x\x00' "$LUSER" > app.bin
git add app.bin && git "${PUBID[@]}" commit -q -m bin-leak
out="$(bash bin/leak-guard.sh --range "$BASE3"..HEAD 2>&1)"; rc=$?
[ "$rc" = 1 ] || note "--range passed binary content carrying /home/$LUSER (rc=$rc)"
printf '%s' "$out" | grep -q 'app\.bin' \
  || note "--range flagged binary content without naming the blob"
# (b) ...and a binary whose paths are placeholders stays legal: the classes
#     are the text scan's classes, carve-outs included.
printf 'build\x00/home/user/work\x00' > ok.bin
git add ok.bin && git "${PUBID[@]}" commit -q -m bin-clean
git -C "$TMP" rev-parse -q --verify HEAD >/dev/null
bash bin/leak-guard.sh --range "$(git rev-parse HEAD~1)"..HEAD >/dev/null 2>&1 \
  || note "--range blocked a binary carrying only placeholder paths"



# 21. --range-content, the mode publish-public re-authors a clean-content
#     commit through, must refuse a NEW blob over 5MiB exactly as --range
#     does. publish-public first scans with --range -- which refuses the
#     oversized blob -- then retries --range-content; pre-fix, that retry
#     is the door a big clean-content blob walks through onto the public
#     repo. Same fixture as 19: zeros, public identity, so ONLY the size
#     class can flag it.
git -c core.hooksPath=/dev/null push -q pub HEAD
BASE4="$(git rev-parse HEAD)"
{ printf "huge fixture\n"; head -c 5999987 /dev/zero; } > huge.bin
git add huge.bin && git "${PUBID[@]}" commit -q -m huge-blob
out="$(bash bin/leak-guard.sh --range-content "$BASE4"..HEAD 2>&1)"; rc=$?
[ "$rc" = 1 ] || note "--range-content passed a new 6MiB blob (rc=$rc)"
printf '%s' "$out" | grep -q 'huge\.bin' \
  || note "--range-content refused an oversized blob without naming it"
# (b) once the remote holds the blob it is not NEW: the re-author fallback passes.
git -c core.hooksPath=/dev/null push -q pub HEAD
BASE5="$(git rev-parse HEAD)"
git "${PUBID[@]}" commit -q --allow-empty -m after-huge
out="$(bash bin/leak-guard.sh --range-content "$BASE5"..HEAD 2>&1)"; rc=$?
[ "$rc" = 0 ] || note "--range-content refused work after the big blob was already published (rc=$rc)"


[ "$fails" -eq 0 ] || exit 1
echo "ok: leak guard blocks identifiers, real home paths, local login names, and Drive file IDs in Drive contexts, allows placeholders and English/keyword uses, honours the bypass, and --range and --range-content refuse a NEW blob over 5MiB and read binary blob content"
