# Decision records and ADR series

Use this when you write or review an architecture decision record (ADR), and
most of all when one ADR builds on earlier accepted ones.

## One ADR at a time

Propose one ADR. The person reads and accepts it before the next one starts.
Build only accepted ADRs. A later ADR that changes an accepted one says so and
names the change; it does not drift from it silently.

## Cite every fact the decision depends on

Each fact cites where it was read: `file:line`, commit, or command output. A
fact with no citation is an assumption; label it as one. Read the fact at the
part that owns it: a deploy manifest, not an earlier ADR's summary of it.
Failure shapes seen: "workers have no container runtime" while the deploy file
had one; two ADRs in one series that said opposite things about one scan;
a test lane allowed on a host that can only emulate the target platform, so it
could only give "undetermined".

Before you choose an access control, trace the real access path in code: who
reads or writes, with which identity and token. Seen: a block on a service
account protected nothing, because sessions read with the user's own token.

## Keep one model per part

For a series, keep in one place (the first ADR or a shared file):

- each part's mental model in 5-8 plain sentences: its duty, its powers, what
  it must not do;
- a short term list. One term, one meaning.

Before you propose a new ADR, check each of its parts against the model of
the part that owns it. Look for:

- a duty put in the wrong part;
- a step that needs a power the part does not have;
- a term used two ways, or renamed without a note;
- an earlier accepted check that the new ADR drops;
- scope outside the accepted question;
- a flow a user would find surprising.

After each ADR is accepted, run a cohesion review while the next one is
written. Use a fresh sub-agent. Give it only the ADR paths, not your
conclusions. It first writes each part's model from the accepted ADRs, then
checks the new ADR against those models. A reviewer given your conclusions
tends to confirm them. For a large set (dozens of ADRs), run one reviewer per
group of parts in parallel, each with only its group's ADR paths.

## Check docs against code

In a drift review, check each claim against the code it names:

- each Owner or code path resolves to a file that exists;
- each status line matches the index;
- each diagram shows the current flow;
- each check a doc names exists and runs.

If docs have a size cap, a fix replaces or moves text; count before and after.

For a review of many gaps, give one row per gap: id, claim, evidence
(`file:line`), owning part, fix. Group the gaps by root cause and write one plan
per group, cheapest option first, each with a trigger to stop or revisit.

## Size the control to the threat

Before you choose a control, name the concrete threat, how often it happens
per year, and what an attacker gains. Prefer prevent (keep the sensitive item
out of the shared place) over detect (an audit of reads). Count the new parts
in each option. The option with zero new parts is the baseline; every other
option must beat it. Write a trigger to revisit the choice, for example
"3 or more cases in 12 months".

## Restate the question

Before you weigh outside input (a model, a council, a peer), restate the
question it answered. Two questions can look alike: "publish verifiable
results" is not "store restricted exploit code". Drop input that answers a
different question.
