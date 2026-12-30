#!/usr/bin/env bash
# Reject work identifiers, personal usernames, hardcoded home paths, and
# Drive file IDs.
#
#   --tree     scan tracked files only; untracked files are skipped, by
#              design (the suite gate must not fail on scratch). Scan
#              proposed untracked text with --stdin.
#   --staged   scan staged added lines (commit gate)
#   --authors  scan author/committer headers on the refs of every remote not
#              marked remote.<name>.dotfiles-private (suite gate). The private
#              canonical side commits with a work identity by design.
#   --stdin    scan proposed public text before publishing it
#   --range <rev-list args>  scan each commit's added lines and identities
#              (pre-push gate for a public remote, e.g. `A..B`), refuse any
#              NEW blob over 5MiB (the size class autoland refuses), and
#              scan binary blob content, which `git log -p` never shows
#   --range-content <rev-list args>  the same minus identities (publish-public
#              re-authors a commit whose content is clean), size refusal
#              included: what --range refuses for size must not pass the
#              re-author fallback
#   --range-messages <rev-list args>  only agent attribution and session
#              markers in commit messages (pre-push gate for every remote,
#              private ones included)
#
# Exit 0 clean, 1 findings, 2 usage.
#
# Per-line exemption: `pragma: allowlist owner`. Never exempt a whole file.
# Matcher is Python, not grep: grep -P is unavailable or differs (ugrep, BSD).
# Pattern list lives here only; the hook and the suite both call this script.

set -uo pipefail

MODE="${1:---tree}"
case "$MODE" in
  --tree|--staged|--authors|--stdin) ;;
  --range|--range-content|--range-messages) shift; [ "$#" -gt 0 ] || { echo "leak-guard: --range needs rev-list args" >&2; exit 2; } ;;
  *) echo "usage: leak-guard.sh [--tree|--staged|--authors|--stdin|--range[-content|-messages] <revs>]" >&2; exit 2 ;;
esac
cd "$(git rev-parse --show-toplevel 2>/dev/null || pwd)" || exit 2

INPUT_FILE=""
if [ "$MODE" = "--stdin" ]; then
  INPUT_FILE="$(mktemp "${TMPDIR:-/tmp}/leak-guard.XXXXXX")" || exit 2
  trap 'rm -f "$INPUT_FILE"' EXIT
  cat > "$INPUT_FILE" || exit 2
  if ! grep -q '[^[:space:]]' "$INPUT_FILE"; then
    echo "leak-guard: refusing to scan empty stdin" >&2
    exit 2
  fi
fi

RANGE_ARGS=""
case "$MODE" in --range|--range-content|--range-messages) RANGE_ARGS="$(printf '%s\n' "$@")" ;; esac
MODE="$MODE" INPUT_FILE="$INPUT_FILE" RANGE_ARGS="$RANGE_ARGS" python3 - <<'SCAN'
import os
import re
import subprocess
import sys

# A work REPO name also lives here, not only orgs. It is a weaker signal than
# an org or a hostname -- a usage example naming a repo is not actionable --
# but 53 occurrences across 11 tracked files had accumulated, 48 lines of them,
# and nothing could see them. The bare literal is safe for this one because it
# has no benign English use, unlike the ambiguous entries below.
#
# Owner-shaped literals: each named explicitly, so placeholders (<work-org>,
# other-owner, example-org) are the intended form and never match. A new
# employer goes on this list rather than behind a broad class.
OWNERS = ["ideogram", "textemma", "coderv2",  # pragma: allowlist owner
          "snaptravel", "superinc",  # pragma: allowlist owner
          "midas"]  # pragma: allowlist owner

# Owner names that are ALSO ordinary English or a language keyword. A bare
# substring match on these floods: "super" alone hits 95 lines in this repo,
# almost all superseded/supersedes plus Python and TypeScript super() calls.
# A guard noisy enough to be ignored is worse than no guard, so this is a
# correctness problem, not a tidiness one -- and the answer is to classify,
# not to filter. Each entry matches only a shape that names an ORGANISATION:
# a CLI invocation, a dotfile the org ships, a domain label, or an org path.
# super() and superseded stay legal everywhere, with no carve-out to rot.
#
# Measured 2026-09-17: these shapes were live in tracked files of this public
# repo -- a work CLI invoked in .bashrc, an autocomplete dotfile it ships,
# and two internal Vault hostnames in bin/restore-home-links.sh. The bare
# literal was never added to OWNERS precisely because it would flood, so
# nothing caught them.
AMBIGUOUS_OWNER_RES = [
    re.compile(r"\.super-", re.I),  # a dotfile the org ships  # pragma: allowlist owner
    re.compile(r"\bsuper\s+(extensions|vault|login|exec|run)\b", re.I),  # CLI  # pragma: allowlist owner
    re.compile(r"\bcommand -v super\b", re.I),  # probing for it  # pragma: allowlist owner
    re.compile(r"\bsuper/[a-z0-9_-]+", re.I),  # org path  # pragma: allowlist owner
    re.compile(r"\bsuper\.(com|net|io|dev|ai)\b", re.I),  # domain  # pragma: allowlist owner
    re.compile(r"\bat Super\b"),  # prose, case-sensitive  # pragma: allowlist owner
]

# Home paths: a REAL username is a leak; a placeholder is the correct way to
# write an example. Banning every /home/<x>/ would fail a WSL tutorial's
# /home/user/project, and the usual response to that is to delete the check.
PLACEHOLDERS = {"user", "username", "yourusername", "youruser", "yourname",
                "name", "me", "you", "someone"}
HOME_RE = re.compile(r"/(?:Users|home)/([A-Za-z0-9_.-]+)/")
OWNER_RE = re.compile("|".join(OWNERS), re.I)

# The local login name is a personal identifier the same way a home path is:
# possessive prose, a tilde expansion, a personal filename. It is resolved at
# runtime, never hardcoded, so the guard carries no account literal and a
# fixture composes it from `id -un`. A free-standing word match floods when
# the login is a common word or a ubiquitous service account ("root" hits
# chroot and git root, "runner" is every CI checkout), so the bare word is
# added only for distinctive names.
#
# A GENERIC CI/build username is not personal identity at all: "runner" is
# also every Go test's variable for the thing under test (runner.mu.Lock,
# c.runner.Run), "buildbot" is a project name, "ubuntu" is an OS. The
# filename-shaped pattern below (built for resume-<user>-full.pdf) matches
# those identifier chains, and on a GitHub Actions runner it does so dozens
# of times across the fleet packages -- a check green locally (where the
# developer's login appears in no Go code) and red in CI, the classic
# environment-keyed drift. So when LOCAL_USER is a common login NONE of the
# username-keyed patterns apply: the generic HOME_RE family still catches a
# real /home/<common-login>/... path leak for any user, because a hardcoded
# home path is a leak regardless of whose name is on it. Classification,
# not filtering: the common login is not exempt from the path rule, only from
# the rules that key off the login word itself.
try:
    import getpass
    LOCAL_USER = (getpass.getuser() or "").strip().lower()
except Exception:
    LOCAL_USER = ""
COMMON_LOGINS = {"root", "admin", "administrator", "daemon", "bin", "sys",
                 "sync", "nobody", "www-data", "sshd", "guest", "test",
                 "runner", "buildbot", "jenkins", "vagrant", "docker",
                 "ubuntu", "ec2-user", "circleci", "gitlab-runner", "coder"}
LOCAL_USER_RES = []
if LOCAL_USER and LOCAL_USER not in PLACEHOLDERS and LOCAL_USER not in COMMON_LOGINS:
    _esc = re.escape(LOCAL_USER)
    LOCAL_USER_RES = [
        re.compile(rf"\b{_esc}\b", re.I),  # bare word, distinctive names only
        # /home/<user> without the trailing slash the generic HOME_RE wants:
        # a bare `cd /home/<user>` was invisible before.
        re.compile(rf"/(?:Users|home)/{_esc}(?![\w/-])", re.I),
        re.compile(rf"(?<![\w~])~{_esc}(?![\w-])", re.I),  # ~<user>/...
        re.compile(rf"\b{_esc}['\u2019]s\b", re.I),  # <user>'s box
        # resume-<user>-full.pdf: the name inside a filename-shaped token.
        re.compile(rf"[\w.-]*\b{_esc}\b[\w.-]*\.[A-Za-z0-9]{{1,5}}(?!\w)",
                   re.I),
    ]

# Google Drive file IDs: 33 characters of [A-Za-z0-9_-]. That alphabet and
# length also fit base64 segments and other opaque tokens, so the token alone
# would flood -- the Drive/asset words on the same line are the classifier.
DRIVE_CTX_RE = re.compile(r"drive|file[_ ]?id|asset", re.I)
DRIVE_ID_RE = re.compile(r"(?<![A-Za-z0-9_-])[A-Za-z0-9_-]{33}(?![A-Za-z0-9_-])")

# Commit identities allowed in this history. An ALLOWLIST, deliberately, where
# the content rules above are denylists: any address that is not this project's
# noreply is a leak, so a new employer is caught without being added to a list.
ALLOWED_IDENTITY_RE = re.compile(
    r"^(?:[0-9]+\+)?cheshirecode@users\.noreply\.github\.com$"
    r"|^noreply@github\.com$", re.I)
# Agent attribution and session markers in a commit message. Nothing in this
# history should carry them on any remote: a session link names a private
# transcript, and attribution is switched off. Checked in every --range mode.
AGENT_MARKER_RE = re.compile(
    r"^\s*Co-Authored-By:.*<noreply@anthropic\.com>"
    r"|Generated with \[?Claude Code"
    r"|^\s*Claude-Session:"
    r"|claude\.ai/(?:code/session_|chat/|share/)"
    r"|\bsession_[A-Za-z0-9]{20,}\b", re.I)
SKIP_SUFFIX = (".png", ".jpg", ".jpeg", ".gif", ".pdf", ".ico", ".zip", ".woff",
               ".woff2", ".ttf", ".pyc", ".lock")

def offenders_in(where, line):
    if where != "stdin" and "pragma: allowlist owner" in line:
        return []
    out = []
    m = OWNER_RE.search(line)
    if m:
        out.append(f"{where}: {m.group(0)!r}")
    for rx in AMBIGUOUS_OWNER_RES:
        m = rx.search(line)
        if m:
            out.append(f"{where}: org-shaped {m.group(0)!r}")
            break
    for m in HOME_RE.finditer(line):
        who = m.group(1)
        if (who.lower() not in PLACEHOLDERS and not who.startswith("<")
                and not who.startswith(".")):
            out.append(f"{where}: hardcoded home path {m.group(0)!r}")
    if DRIVE_CTX_RE.search(line):
        m = DRIVE_ID_RE.search(line)
        if m:
            out.append(f"{where}: Drive file ID {m.group(0)!r}")
    for rx in LOCAL_USER_RES:
        m = rx.search(line)
        if m:
            out.append(f"{where}: local username {m.group(0)!r}")
            break
    return list(dict.fromkeys(out))

found = []
MODE = os.environ["MODE"]
if MODE == "--tree":
    files = subprocess.run(["git", "ls-files", "-z"], capture_output=True,
                           text=True, check=True).stdout.split("\0")
    for path in filter(None, files):
        if path.endswith(SKIP_SUFFIX):
            continue
        try:
            with open(path, encoding="utf-8") as handle:
                for n, line in enumerate(handle, 1):
                    found += offenders_in(f"{path}:{n}", line.rstrip("\n"))
        except (OSError, UnicodeDecodeError):
            continue
elif MODE == "--stdin":
    with open(os.environ["INPUT_FILE"], encoding="utf-8") as handle:
        for n, line in enumerate(handle, 1):
            if offenders_in("stdin", line):
                found.append(f"stdin:{n}: private reference")
elif MODE == "--authors":
    # Author and committer headers, across every ref. A --replace-text rewrite
    # scrubs file CONTENT and leaves these untouched, so a scrub verified by
    # grepping files reads clean while the identities ride along in the commit
    # metadata -- and no content gate can see them. Measured 2026-09-17: after
    # exactly such a rewrite, five local refs still carried a prior employer's
    # domain, a personal address and the work address.
    #
    # Only refs bound for a public remote. The canonical private remote (marked
    # remote.<name>.dotfiles-private) commits with the work identity by design,
    # and a local branch reaches a public remote only through the pre-push
    # --range gate, which checks every identity it would publish.
    remotes = subprocess.run(["git", "remote"], capture_output=True,
                             text=True).stdout.split()
    public = [r for r in remotes if subprocess.run(
        ["git", "config", "--bool", f"remote.{r}.dotfiles-private"],
        capture_output=True, text=True).stdout.strip() != "true"]
    if not public:
        sys.stderr.write("leak-guard: --authors: no public remote; no refs to scan\n")
    rows = subprocess.run(
        ["git", "log", *[f"--remotes={r}" for r in public], "--format=%h%x00%ae%x00%ce"],
        capture_output=True, text=True).stdout.splitlines() if public else []
    first = {}
    for row in rows:
        parts = row.split("\0")
        if len(parts) != 3:
            continue
        sha, author, committer = parts
        for addr in (author, committer):
            if addr and not ALLOWED_IDENTITY_RE.match(addr) and addr not in first:
                first[addr] = sha
    for addr, sha in sorted(first.items()):
        found.append(f"{sha}: commit identity {addr!r}")
elif MODE in ("--range", "--range-content", "--range-messages"):
    # Every commit, not the range's net diff: a leak added and then removed
    # inside the range still lands in the public history.
    revs = [a for a in os.environ["RANGE_ARGS"].split("\n") if a]
    log = subprocess.run(
        ["git", "log", "--no-color", "--unified=0", "-p", "--diff-filter=ACMR",
         "--format=%x01%h%x00%ae%x00%ce", *revs], capture_output=True, text=True
    ) if MODE != "--range-messages" else subprocess.run(
        ["git", "rev-list", "--count", *revs], capture_output=True, text=True)
    if log.returncode != 0:
        sys.stderr.write(f"leak-guard: git log failed: {log.stderr.strip()}\n")
        raise SystemExit(2)
    # Size class, before any content scan: a blob too big to publish is
    # refused whatever it holds. The range's rev args (A..B, or
    # sha --not --remotes=<remote>) already encode the remote tip as the
    # exclusion, so rev-list --objects lists exactly the objects this push
    # would ADD -- a blob the remote already holds is never re-refused
    # here. Nothing else in this gate reads blob size, which is how a
    # 13.7MB build artifact once rode a push past every per-line scan.
    sized = subprocess.run(["git", "rev-list", "--objects", *revs],
                           capture_output=True, text=True)
    if sized.returncode != 0:
        sys.stderr.write(f"leak-guard: git rev-list failed: {sized.stderr.strip()}\n")
        raise SystemExit(2)
    obj_paths = {}
    for row in sized.stdout.splitlines():
        osha, _, oname = row.partition(" ")
        if osha:
            obj_paths[osha] = oname
    # The publish path re-authors through --range-content: what --range
    # refused for size must not pass the fallback.
    if MODE in ("--range", "--range-content") and obj_paths:
        checked = subprocess.run(
            ["git", "cat-file", "--batch-check"],
            input="\n".join(obj_paths) + "\n", capture_output=True, text=True)
        if checked.returncode != 0:
            sys.stderr.write(f"leak-guard: git cat-file failed: {checked.stderr.strip()}\n")
            raise SystemExit(2)
        limit = 5 * 1024 * 1024  # the >5MiB class autoland refuses (c189622)
        for row in checked.stdout.splitlines():
            fields = row.split()
            if len(fields) != 3 or fields[1] != "blob":
                continue
            osha, _kind, osize = fields
            if int(osize) > limit:
                found.append(f"blob {obj_paths[osha] or osha}: {osize} bytes"
                             " exceeds the 5MiB push limit")
    # Binary content: git log -p shows a binary file as "Binary files
    # differ" and the per-line scan above never reads a byte of it, so a
    # compiled binary's embedded build paths -- it embeds the build
    # machine's /home/<user>/... -- would publish unscanned. grep -a reads
    # the blob's bytes as text lines and each line goes through the same
    # offenders the text scan uses, placeholder carve-outs included.
    if MODE != "--range-messages" and obj_paths:
        for osha, oname in obj_paths.items():
            blob = subprocess.run(["git", "cat-file", "blob", osha],
                                  capture_output=True)
            if blob.returncode != 0 or b"\0" not in blob.stdout[:8000]:
                continue  # text content is scanned as diff lines above
            as_text = subprocess.run(["grep", "-a", ""],
                                     input=blob.stdout, capture_output=True)
            where = f"binary {oname or osha}"
            for line in as_text.stdout.decode("latin-1").splitlines():
                hits = offenders_in(where, line)
                if hits:
                    found += hits
                    break  # one offender line is enough to refuse the push
    sha, path = "?", "?"
    for line in log.stdout.splitlines() if MODE != "--range-messages" else ():
        if line.startswith("\x01"):
            sha = line[1:].split("\0")[0]
        elif line.startswith("+++ b/"):
            path = line[6:]
        elif line.startswith("+") and not line.startswith("+++"):
            found += offenders_in(f"{sha} {path}", line[1:])
    # Identities from a log of their own: --diff-filter drops a commit with no
    # matching diff, so a merge or an empty commit never reached the loop above
    # and its author and committer went unscanned.
    if MODE == "--range":
        ids = subprocess.run(["git", "log", "--format=%h%x00%ae%x00%ce", *revs],
                             capture_output=True, text=True).stdout
        for line in ids.splitlines():
            sha, author, committer = line.split("\0")
            for addr in (author, committer):
                if addr and not ALLOWED_IDENTITY_RE.match(addr):
                    found.append(f"{sha}: commit identity {addr!r}")
    # Commit messages publish with the commits, and the diff scan above never
    # reads them. No pragma exemption here: a message has no reason to carry
    # one, so it is scanned like --stdin text.
    msgs = subprocess.run(["git", "log", "--format=%x01%h%x00%B", *revs],
                          capture_output=True, text=True).stdout
    for entry in msgs.split("\x01")[1:]:
        sha, _, body = entry.partition("\0")
        for line in body.splitlines():
            if AGENT_MARKER_RE.search(line):
                found.append(f"{sha} commit message: agent attribution or session link")
                break
            if MODE != "--range-messages" and offenders_in("stdin", line):
                found.append(f"{sha} commit message: private reference")
                break
else:
    # Only ADDED lines. Existing content is grandfathered on purpose: this gate
    # stops NEW leakage instead of demanding a tree-wide cleanup before anyone
    # can commit. --tree holds the whole repo to the same bar in the suite.
    diff = subprocess.run(
        ["git", "diff", "--cached", "--unified=0", "--no-color",
         "--diff-filter=ACMR"], capture_output=True, text=True).stdout
    path = "staged"
    for line in diff.splitlines():
        if line.startswith("+++ b/"):
            path = line[6:]
        elif line.startswith("+") and not line.startswith("+++"):
            found += offenders_in(path, line[1:])

if found:
    subject = "commit identities" if MODE == "--authors" else "content"
    sys.stderr.write(f"leak-guard: {subject} that must not reach a public repo:\n")
    for row in found[:20]:
        sys.stderr.write(f"  {row[:140]}\n")
    if len(found) > 20:
        sys.stderr.write(f"  ... and {len(found) - 20} more\n")
    if MODE == "--authors":
        sys.stderr.write(
            "\n  These are commit headers, not file content: a --replace-text\n"
            "  rewrite leaves them untouched. Fix them in a --mailmap pass.\n"
            '  See CLAUDE.md "Repo identity".\n')
        raise SystemExit(1)
    if MODE != "--stdin":
        sys.stderr.write(
            "\n  Real values belong in the per-clone .envrc, never in the repo.\n"
            "  Describe a hazard by its shape; use placeholder owners in fixtures.\n"
            "  Deliberate exception: add 'pragma: allowlist owner' to the line.\n"
            '  See CLAUDE.md "Repo identity". Bypass once: DOTFILES_NO_HOOK=1\n')
    raise SystemExit(1)
SCAN
