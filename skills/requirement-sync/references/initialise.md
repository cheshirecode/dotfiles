# Initialise: scan, ask, declare

The skill assumes no particular tracker, document store or publishing tool.
Before the first run, work out what exists here — in that order, because a scan
sees structure and cannot see intent.

**Scan.** `scripts/discover_surfaces.py [root ...]` walks read-only, writes
nothing and makes no network call. It reports each kind of surface in one of
four states, never collapsed: `found` with the evidence named, `absent`,
`unknown`, or `n/a`. `--json` emits the same as a declarations skeleton.

**Pass every root, not just the repository.** A project's notes, ledger and
memory store routinely live in another checkout or off-disk entirely, and the
tracker always does. `absent` means *not under the roots you scanned* — it is
never evidence that a surface does not exist, which is why every absent row
still prints the question asking where else to look.

Three things it deliberately will not do:

- **It will not claim `absent` from a partial look.** If inspection stops early
  the state degrades to `unknown`. An absence claim from a sample is not a
  measurement: an earlier version read 4,000 of 109,475 files on a real tree,
  3.7%, and reported two surfaces absent off that.

- **It never reports a tracker as `found`.** A forge is where the code lives,
  not evidence of where work is tracked — plenty of projects keep code in one
  place and issues in another. It names the host and asks.
- **It separates test data and templates from live surfaces without hiding
  them.** A fixture looks exactly like the surface it stands in for; running
  this against the repository that ships it reported its own worklog fixtures
  as live working notes. Those matches are counted and named, not filtered,
  because a filter would also hide a real surface that happens to sit under one
  of those directory names.

**Ask.** Every `unknown` prints the question to put to the operator. Answer
those before declaring anything; a guess here is the one error the rest of the
procedure cannot detect, because every later step trusts the declarations.

**What the scan is and is not.** Discovery is one of six steps and the only
scripted one; the rest is procedure followed by hand. So it gives a surface
inventory and a checklist — it does not detect drift on its own, and `found` is
not a completed inventory. A page published straight from a scratch directory,
or a store that sits outside every plausible root, is visible only if someone
names it. That is what the declarations are for.

**Run it when a fact changes** — a tracked item closes, a change merges, a
decision reverses — and not on a schedule. On a schedule it becomes another
clean-looking pass that measures nothing, and a pass that always looks the same
is one nobody reads.

**Declare.** For each surface: **what it is**, **how to search it**, **how to
read one item**, and **how to write to it**. For a tracker, two more:

- **How to tell a closed item's reason for closing from its state** — see step 3
  for why that is separate.
- **What this credential can actually see.** The tracker and your visibility
  into it are two different facts, and a scan sees neither. One real setup files
  the same incidents across two projects where the account can read one and not
  the other. Declare the scope you can search, because a search that returns
  nothing for lack of permission looks exactly like a search that returns
  nothing because there is nothing there.

Keep the declarations in one file the procedure can read. If a surface cannot
answer one of those questions, record that; a missing capability changes the
procedure rather than invalidating it.

A source feeding a derived view answers the same four questions and three more —
which fields it owns, where its snapshot lives, and how old that snapshot is.
Those go in a manifest beside the declarations, which is also the extension
point: a new source adds an entry and a script and edits neither the skill nor
an existing script. The view itself declares two more things: **its refresh
procedure**, which is what a sync runs, and **its hand-kept fields that age
with traffic** (dated readings, "as of" intros, per-item flags, saved copies of
outside config). No requirement has to change for those to go stale, so no
claim search will find them. See
[derived-views.md](derived-views.md).
