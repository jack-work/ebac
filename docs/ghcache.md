# The GitHub cache

Package `plugins/github/internal/ghcache`, source `github-cache`, served by
`ebac-gh`. The cache mirrors tracked pull requests and issues into figaro
forms and is the only part of ebac that reads GitHub on behalf of other
critics. This file describes one round. The write path (what a seat changes
on GitHub by editing a form) is in [ghcache-write-path.md](ghcache-write-path.md),
creations in [ghcache-creation.md](ghcache-creation.md), the PR body renderer
in [prbody.md](prbody.md).

## Forms

- The **register** is the critic's own role form. The holder edits `config`
  (`{repos, rules, max, ttl}`); the plugin derives `track` (the index of tracked
  entities) and writes alarms and answers under `sync.*`.
- Each tracked entity is one **child form** `ebac-<critic>-<repo>-pr-<n>` (or
  `-issue-<n>`). It holds `gh` (GitHub's state as read), `parsed` (what the
  parsers derive from `gh`) and `sync` (version, cost, errors, alarms,
  conflicts). Seats edit the write fields of `gh` and the praxis, `want` and
  `prbody` keys.
- Maintainer, scope, write fields and approve settings in `config` are accepted
  and never used. The cache writes and wakes only by ebac's trusted config,
  and `ebac ls` flags the ignored values.

`GitHub` is the interface a round reads through: aliased GraphQL answered alias
by alias (a missing PR is a `NOT_FOUND` on its path, never a failed call) and
pull heads over ls-refs. `forge.GH` is the real one.

## Rules and tiers

A `Rule` tracks a PR when any selector matches: an author, a label, a title tag
or an explicit number; an issue is tracked by explicit number. `repo` scopes a
rule to one of `config.repos`, and explicit numbers need it. At most `MaxRules`
(10) rules, since each is at least one search alias.

A rule's `tier` sets how often a tracked entity's mark is read:

| tier | cadence |
|---|---|
| front | `FrontEvery`, 2 min: our own open PRs, every tick |
| hot (default) | `HotEvery`, 5 min |
| warm | `WarmEvery`, 30 min |
| cold | `ColdEvery`, 6 h |

An issue of ours that no rule names (one the cache created, or found by its
author) is asked its mark at the warm cadence, never hot: fifty issues hot would
cost fifty marks every tick. A new comment on such an issue is seen within 30
minutes. An idle issue of ours is asked at most once per `IdleIssueEvery`.
An issue a rule names keeps the rule's tier.

## A round

`Run` is one round over the previous `State` and a `Pass`. Steps, in order:

0. **Landing.** The last reply's writes past `runtime.forms_landed` did not
   land. An entity written but absent from the core's children was never minted.
   Both are read and written again. A child the core holds that the cache no
   longer tracks (a retire that did not land) is retired again. Each entity
   carries a reason it is read deep this round (`why`, reported in telemetry);
   the first reason set wins. A base agreed last round counts once the form
   shows it; an unlanded base is dropped, because a diff against the new one
   would read GitHub's pulled change as a seat's edit and push it back.
1. **Heads over ls-refs**, every round, no GraphQL quota. A moved head is read
   deep now, whatever its tier. Issues have no ls-refs head.
2. **One marks read.** The searches when the fastest rule is due, plus the due
   tracked PRs the searches do not answer (warm, cold, explicit, ended, no longer
   matching). The read is cut into calls of at most `MarksBatchRefs` (40) refs
   and `MarksBatchBytes` (12000) bytes. The first call carries the searches and
   fails the round if it fails. A later call that fails is split in two and each
   half asked once; a half that still fails is left unread this round (no mark,
   so nothing it holds is untracked or forgotten, and the round is incomplete).
   A single ref is never cut.
3. **Lifetimes.** A PR that does not resolve (deleted, or an issue number) is
   dropped. An entity GitHub has answered before is dropped only after
   `NotFoundAfter` (3) reads in a row answer `NOT_FOUND`; one never answered is
   dropped at once. An ended (closed, merged) or no longer matching entity keeps
   its form for `ClosedTTL`, then retires (renamed; its lease lapses).
4. **The cap**: one ranked admission, see below.
4b. **The entity forms as the core read them.** Acked alarms clear. A form that
   asks for a write, was edited outside its write fields, or is unparseable is
   read deep this round, so the three-way diff runs on a fresh GitHub read. An
   entity with no base yet (a form written before the write path, or back from
   its end) is read deep so a base is agreed within one round.
5. **Deep reads.** New entities, moved FORM fields of the mark, moved heads and
   redos (a pending write among them), each batch `DeepBatch` entities per
   call.
6. **Creations** asked on the register ([ghcache-creation.md](ghcache-creation.md)).
   The round's whole child set stays within the cap: creations take the slots the
   held forms and this round's entity mints leave, less their retires.

A round whose `Request.Wake` is non-empty is **write-only**: no ls-refs, no
searches, no marks. Only the woken entities, and only if their form asks for a
write, are read fresh and written. Every other entity is left as it was. The
reasons that count as a seat's ask in a write-only round are the `seatAsked`
set; a stale redo or a missing base waits for the cadence round.

The register is written last: its state-headroom alarm reads the round's
completed state.

## Marks and deep reads

A mark is a PR's change marker: head, `updatedAt` (moves on body, title, label,
comment and review edits), state, draft, mergeability and the checks (rollup and
a digest of check runs and status contexts by state). A deep read is paid for
only when it can change the form:

- **FORM fields** (head, updatedAt, state, draft, and the like): a move reads
  the entity deep.
- **CHECK fields** (the checks digest and the rollup) move every few minutes
  while CI runs. A CHECK-only move is read deep once CI settles, or at most
  every `ChecksStuckEvery` (1 h) while it never does; never during the churn.
  The trigger is the rollup or the digest moving, or `merge_state` turning
  BLOCKED or UNSTABLE from another computed value. The digest counts by state,
  not by name, so a required check failing while an optional one passes moves
  only `merge_state`. A stuck check is named in the log.
- **`mergeable` and `merge_state`** are neither. GitHub resets both to UNKNOWN
  on every open PR when the base branch moves and recomputes them lazily, so at
  a 5 min cadence they flip on nearly every PR between looks. They never cost a
  deep read. A move to a computed value is written into `gh` straight from the
  mark (guarded by `Expect` on the `gh` the core read, so a seat's edit is never
  overwritten), and UNKNOWN is never news: it keeps the last known value and
  writes nothing. A PR GitHub keeps at UNKNOWN is read deep at most every
  `UnknownEvery` (1 h). When a PR's CI goes from settled to unsettled with no
  FORM field moved, `merge_ready` is taken down from the marks alone (below).

An entity read deep at a lower **epoch** than the current one is read deep once
more:

- `DeepEpoch` (2) numbers what a deep read carries into a form. Raise it when the
  deep read gains a field a form needs (1: review decision and latest opinionated
  reviews; 2: review threads past the first 50, paged).
- `RenderEpoch` (5) numbers what the praxis renderer writes to an issue. Raise it
  when the render of unchanged praxis keys changes. An issue judged at a lower
  epoch is read deep once and judged again; GitHub already holding the output
  settles it, another output is written under an `Expect` guard.
- `EpochPerRound` bounds the epoch re-reads of one round (one deep batch), so a
  raised epoch spreads its catch-up over rounds.

`DeepBatch` (10) is the number of entities one deep read asks. It is halved after
a deep read slower than `forge.SlowReply` and grows one step each round without
one (see [forge.md](forge.md)). A reply GitHub cuts short is split in halves; one
entity cut short is named and read again next round while the rest are written.

Searches page: a search past `SearchFirst` (100) is read on, page by page, up to
`SearchPages` (3, 300 PRs, above the cap of 160 forms). It counts as complete
only when its last page was read and it answered every PR it counts. Cursors are
offsets, so a search that moves between two of its pages can skip a PR or answer
one twice; a search therefore counts its distinct PRs, and every page must give
the first page's `issueCount`. An incomplete search untracks nothing.

## The cap

At most `Config.Max` forms are held (default `DefaultMax` 80, at most `MaxMax`,
which is `model.MaxChildren` 160; the core counts a reply's children after its
retires). Admission is one ranking over the held forms, the new entities and the
creates waiting for a slot (`admit.go`). Tiers, highest first:

1. `TierOursPR`: an open non-draft PR of ours (found by an author search for the
   trusted login). Never cut. When they alone exceed the cap, the ones left out
   raise `sync.alarm.cap-ours.<key>` on the register.
2. `TierExplicit`: an entity an explicit rule names.
3. `TierDemand`: a create waiting for a slot, an issue of ours just created, an
   issue of ours with work open.
4. `TierOursDraft`: a draft PR of ours (a waiting create outranks our drafts).
5. `TierOther`: every other tracked PR; one an author rule holds before one a
   label or title tag holds, then newest activity first.
6. `TierIdle`: an issue of ours with nothing open, most recently active first.
7. `TierEnded`: a form ended or no longer matched, kept for `ClosedTTL`; the
   longest ended goes first.

A held form with work open never leaves: a pending write, a redo, an alarm, an
over-bound episode or conflict, a comment create, a form edit. When the forms
that may not leave (PRs of ours, explicit numbers, forms with work open)
outnumber the cap, none is cut and `sync.alarm.cap-over.forms` is raised on the
register. A cut is never silent.

What a cut does:

- A held PR is parked in `State.Idle`. It stays out while its `updatedAt` and
  head are those it was retired at, and returns as a new PR when either moves
  (`idleBack`). Only an author search holds an idle PR, and a search that no
  longer finds it forgets it.
- A held issue of ours is archived whole (`Keep`: its praxis and cache stay on
  the form, listed in `runtime.archived_children` until its lease ends) and its
  index line stays in `State.IdleIssues` with the mark it was archived at. At most
  `MaxIdleIssues` (50) are idle; past it the most recently active stay. It is
  asked its mark at most once per `IdleIssueEvery`; when its `updatedAt` or
  comment count moves it is ours again and its form is unarchived once the cap
  admits it. An archived form the core no longer keeps (its lease ended) is a
  loss, alarmed, and the issue is tracked again with a new form. `IdleLeaseWarn`
  (12 h) before the lease ends an idle issue of ours alarms, because its praxis
  goes with the form.
- A held ended form retires. It may not leave while a write to GitHub is in
  flight on it: a redo, a form not read this round, the round it ends while its
  write path is not yet shed, or a comment ask not yet settled (a "creating"
  record within `CreatedTTL` of its record). From its second ended round the
  ended mirror reverts label, draft and resolved edits, so only a comment ask can
  hold it, and every ended form retires at `ClosedTTL` whatever it holds.
- A new entity is not admitted; a waiting create waits.

When PR tracking falls under `MinTrackedPRs` (30) with the slots held by our
issues, the register carries the issues-crowding alarm. A create still takes an
idle PR's slot, but the sprawl of open issues of ours is seen.

`DefaultClosedTTL` is one day (`config.ttl.closed`, a Go duration): every kept
form counts against `MaxChildren`, and one author can close hundreds of PRs a
week.

## State and the entity cache

The shared state (`State`, in the critic's runtime, with `track`) is an index. Per
entity it holds only what moves without a deep read: identity, rule and tier,
when it was found, seen and marked, the write path's pending agreement, and its
create and reply records. Everything else (its full mark, the base the sync
agreed, the PR body renderer's state, the long threads' ours, alarms,
over-bound episodes) is the **entity's cache**, a key on its own form. The cache
is written in the round it changes and read back next round from `Request.Owned`.

The index holds a 48-bit hash of what was written, over a canonical encoding
(the core reads a form back re-encoded, keys sorted, so `canonJSON` hashes the
re-encoded text). The hash is an integrity check, not authentication. A cache
that is not the hashed one (a write that did not land, a seat's edit, a form
minted again) is a loss, never an input: the entity starts over from a deep read,
with an alarm. An entity whose form the core holds but did not read this round
is **cold**: neither read deep nor written until its form reads again.

`cacheWrites` puts the round's cache writes into the reply: in the entity's own
write when it has one, else in a write of its own ahead of every other write of
the reply (no `Expect`). A first cache is kept whole in the state too until its
form is seen to hold it, so a write that does not land loses none of it. A folded
write kept back leaves the cache before it: the index keeps the base agreed
before the writes (`PrevBase`, `PrevRO`, `PrevPB`). A cache moved only by an
agreement that landed on it is not written; the agreement waits in the index and
makes the same base next round.

`MaxState` (128 KiB) bounds the plugin's part of the critic form
(`runtime.gh_cache` plus `track`); figaro refuses a form state past 196,608
bytes and the critic form carries more than this plugin's keys. Past it the round
says so, and the register's state-headroom alarm reads the same size (raised while
less than `IdleIssueMargin` is left, or when an issue retire was refused for it).

## What a form holds

An entity form is bounded by `MaxForm` (16 KiB). To fit, texts go first, ours
last: other authors' thread comment bodies, other authors' conversation comment
bodies, the body's text, then ours, each cut to `SectionHead` (300) bytes and
marked cut (an edit of a cut text is refused). Review threads follow: paths
first, then the RESOLVED threads (counted; readers add them back to the kept),
and only then the open ones (named, so readers fail closed). A form still over
the cap after every trim says so in `sync.errors` (at most `MaxErrors`).

Reviews: `ReviewList` holds every review the deep read saw (the newest 30,
COMMENTED included), by node id; `Opinions` hold each reviewer's newest decisive
review however old, and `ReviewDecision` is GitHub's own verdict over them. A
`SeenReview` keeps login (lower case), state, time, the commit, the first
`ReviewHead` (120) bytes of its body and a digest of the whole body.

Threads: the deep read carries each thread's newest `ThreadLast` (3) comments,
plus every comment of ours. `oursThreads` reads whole, once per comment count, the
threads longer than `ThreadLast` (at most `MaxFullThreads` 20 in a round) and
merges our comments into the `gh` the items write; a failed read keeps the last
known ones. Later pages of review threads (`ThreadPage` 50 per page) are read
depth first: the round's budget of `MaxPageAliasesPerRound` (8) page queries goes
to the truncated PR waiting longest, page after page until it is whole, then the
next, so a newly truncated PR never starves an older one. A PR needing more
pages than a whole round's budget, or stopped by `MaxThreadBytes` (1 MiB, a guard
against a runaway), is named and not paged; its `threads_total` stays above what
was read while threads remain unread, and a PR left waiting is read deep again
next round.

`ChecksOf` groups check runs by pipeline (name without a ` (job)` suffix): the
pipeline-level run's state, else fail when a job failed, else pending. A status
context is its own pipeline.

## merge_ready

One computed key on every PR entity form of a repo with a body schema, the thing
the board and the seats read to know a PR may merge:

    merge_ready = {ready, head, missing: [...]}

`ready` when nothing is missing at the head read:

- ENROLLED PRs only: the body slots pass the schema's merge rules (a code owner's
  risk confirmation when the risk is not none, the generator's proof of build),
  over the PR's changed paths.
- Every merge pipeline that ran is green at the head. A red one a seat cites as
  main-side red (`merge.main_red.<pipeline> = {head, run}`) is named, not missing;
  a citation for another head counts for nothing. If none ran, the body must say
  no pipeline queues its paths (unenrolled: missing).
- Every required check (the code-owner gate) is green.
- `Approvals` human approvals (not the author, not a listed bot) on the head
  commit.
- No reviewer's newest decisive review is CHANGES_REQUESTED.

Unenrolled PRs get the CI, approval and review parts only.

## Parsers

`parse.go` holds the Go ports of the board snapshot and PR body evidence
scripts (architect and praxis gate, reviewer rulings, human hold) plus the title,
link, evidence and bot-marker readers. Each reads `gh`'s raw inputs only. A parse
failure keeps the raw text in `gh` and names itself in `Parsed.Errors`
(`sync.errors`); it never drops the PR. A reviewer comment's ruling is the
header's word first, else BLOCKING only for a BLOCKING that is not "not blocking"
or "non-blocking", else approved or commented.

## Futile asks

A seat-asked deep read that changes nothing, while the form asks the same again,
would cost a deep read every round for ever. `judgeFutile` ends each round: a
seat-asked deep read that moved none of the write state records its ask
(`Entity.Futile`), the same ask is not read deep again until the form or the
entity changes, and `AlarmFutile` is raised with the ask's reason as its field.
The write state is the hash of an entity's write-side bookkeeping (a base, an
agreement that pushes or moves the base, the renderer's state, a comment create,
a conflict, a retry, an alarm) and the PR's mark; read times, an agreement that
only restates the base and the form write's digest are left out. An entity not
read deep this round, and one whose write waits for the next round by design
(`held`: the round's write cap, the node id not read, in-flight bytes, an
inconclusive read), is not judged.

## Telemetry

The plugin returns one record per round in `Reply.Telemetry`: what was read and
why, what was written, what it cost. The core appends it to
`<state>/telemetry/<critic>.jsonl`, so it outlives the journal. A deep read's
reason is one of: `first` (never read deep), `head` (a head moved over ls-refs),
`mark` (the mark moved; `Moved` names the fields), `unknown-backoff` (the hourly
re-read of UNKNOWN mergeability), `checks-settled`, `checks-unsettled` (the hourly
guard), `epoch` (last read by an older deep read), or a redo reason (`retry`,
`unlanded`, `unminted`, `ack`, `unparseable`, `no-base`, `pending-write`,
`form-edit`).

## GraphQL cost

GraphQL points are charged per call (minimum 1), so the marks read is one aliased
call for every search and every due PR, and the deep read batches `DeepBatch`
PRs per call. The selections are in `query.go`: `markSel` (the change marker),
`deepSel`, `issueMarkSel`, and `eitherIssueSel` (an issue mark inside
`issueOrPullRequest`, with its state aliased `istate` because a PR's and an
issue's state types may not share a response name). A number a rule lists
explicitly is asked as `issueOrPullRequest`, so a PR listed among a rule's issues
(or the other way round) resolves as what it is. Searches are one per
(repo, rule, author) (GitHub search ANDs author qualifiers), one per (repo, rule)
for labels (`label:a,b` is an OR) and one for title tags; explicit numbers need
no search.
