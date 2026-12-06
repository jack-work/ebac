# The GitHub scout

Package `plugins/github/internal/scout`, source `github-scout`, served by `ebac-gh`.
The scout keeps one slim entry per relevant PR and issue of a few authors in one repo,
written as keys `pr:<n>` and `issue:<n>` on the scout's own role form, only when the
entry changes. On merge or close the PR's final entry is also sent as a record in the
inputs form's ledger outbox; the entry stays at least `KeepClosed` (24 h) after it closed and until its
ledger record is acked, and is then removed. The scout never writes GitHub. The board is read only for the owner marks the
merge checklist reads.

A material change on an issue pings the owner role of each open PR whose body links it,
with one line, **recorded** on the form (`quiet_pings`), never delivered. A material change
is the body, the checklist, labels, state, or a human comment; never an edit confined to
the plan sync's `<!-- plan-sync -->` blocks, and never a bot. A seat is woken only by a PR
of its own on main turning CONFLICTING or BLOCKED.

## A pass is a catch-up, never a full pull

1. One GraphQL call: one aliased search per author for PRs and issues updated at or after
   the cursor, facts inline (`prFields`, `issueFields`). A quiet pass is this call and
   nothing else. With claims configured, the searches include `c0` (the claimer's phrase in
   comments) and `c1` (the claim label). With no cursor, open items only.
2. One alias batch re-reading only the tracked open PRs whose band jobs or owner marks
   changed, or that were still settling (checks, mergeability) and whose head moved by the
   git refs (ls-refs, no quota) or that were last read `SettleEvery` ago (CI completion does
   not always bump `updatedAt`).
3. The band hub's jobs (metadata reader) for the tracked heads.

A round that could not read its source is a failure: `last_success`, which the owner's
health timer reads, does not move, and neither does the cursor.

`SearchPage` bounds how many PRs or issues one alias of the search, or one PR re-read batch,
asks at most: each carries files, threads, checks and comments, and a full re-read at 50 a
page hit GitHub's "Resource limits for this query exceeded". A query refused for its weight
is asked again at half the page, down to `MinPage`. An issue's place in the issue tree
(`subFields`: parent, sub-issues) is asked without them from that pass on when the forge
refuses them (`noSubIssues`).

## Base-head watch

A merge into a PR's base branch does not bump the PR's `updatedAt`, so the incremental
search never re-reads it, and the conflict that merge caused would go unseen. Each pass reads
the head of every distinct base ref of the tracked open PRs (one aliased query, refs only).
For the PRs whose base head moved, and those still recomputing from an earlier move
(`basesToAsk`), it reads only `mergeable` and `mergeStateStatus` (aliased, `LightPage` a
query). A PR whose settled mergeability changed joins the full re-read, which rewrites its
entry and pings its owner on a turn into conflict. UNKNOWN (GitHub recomputing) is read again
next pass and is never a conflict. Nothing moved: no mergeability read. A PR in the pass's
full re-read is never also asked.

## Schema version

`SchemaVersion` is the shape of the entries this code writes. A state written under another
one re-reads every tracked PR and issue by number once and rewrites every entry (the old
shape's digest never matches), as a filter change does. Ledger records already sent are not
sent again for the reshape alone. Bump it with any change to `PREntry` or `IssueEntry`, or to
what a value means.

## The form's size

figaro's `FormStateBudget` is 192 KB for the whole form, and the entries and the scout state
share it. Past `FormCapBytes`, `budget` keeps the form under its cap: the oldest merged or
closed entries go first (a PR's only once its ledger record is sent, since the record
outlives the entry). If that is not enough, entries new this pass wait (`Held`, re-read on
later passes), a warning key says so while it lasts, and the warn role is pinged once when
open entries alone pass the cap. `FormOverhead` is the rest of the form (critic, harness,
keys).

## Entries

The entries are read by every studier of the scout's form, and the whole form sits under the
budget, so their keys are short and empty values are left out. Times are unix seconds.

    pr:<n>    a author, t title, s state (OPEN MERGED CLOSED), d draft (1),
              h head8, b base (absent: main), c checks {r rollup, p pass,
              f fail, w pending, x failing names},
              ar architect / ag agent reviewer / au automaton
                  {v verdict, h head8 read (absent: h), at (ar only)},
              th open threads, mg mergeable,
              ms merge_state (merged closed draft unknown ready
                  "waiting: <step>" "blocked: architect RC at <h8>"),
              u updated, m merged, cl closed without merging, cr created,
              rd ready for review (absent and not d: cr),
              ln [additions, deletions], fk files kind (docs tests code),
              bj band jobs at h [[job id, queue, verdict, tests_run?,
                  crates_checked?], ...]
                  (tests_run null when unknown before a known crates_checked)
    issue:<n> a author, t title, s state (OPEN CLOSED), l labels, u updated,
              cl closed, p parent issue, sub sub-issues

Every title is at most `MaxTitle` characters, a cut one ending `~`; failing check names carry no
parenthesised suffix and are at most `MaxCheckName`. `fk` is computed by `KindFiles`: all changed
files when one page held them, else the first page only when it already shows code (the rest
cannot make it docs or tests), else unknown (docs-only PRs skip the check-ni job).

Finished band-hub jobs carry counts: `Tests` (`GET /jobs/<id>/tests`, key `tests_run`; while the hub
does not answer the count is unknown, never a pass) and `Crates` (`crates_checked`). A test
job's PASS with an unknown count is evidence, never a requirement. A check-ni PASS that checked
0 is no verdict; an unknown count reads as a pass.

### Issue digests (material change)

`IssueDigests` are what a material change is measured on: the body without its checklist, the
checklist (both over the body with every plan-sync block stripped), the labels (8-hex digests),
and the count of recent human comments (not a bot). The plan-to-issues sync edits as a seat's own
login, so its edits are told apart by place, not by author: it wraps its part of an issue body
between two marker lines, `<!-- plan-sync -->` and `<!-- /plan-sync -->` (the whole line, trimmed;
a marker inside other text is not a marker). The digests are taken over the body with every such
block stripped, marker lines included; an unclosed block strips to the end.

### Claims

A `ClaimEntry` (key `claim:<issue>`) is a claim: the issue, the PR opened for it, the issue's title,
that PR's changed files by directory, the claim comment's time, and its status: `merged` (its PR
merged), `closed` (the issue or its PR closed without a merge), `pr-open` (a PR is open, or the
label says so), else `claimed`. `claimFields` are what a claim needs of an issue: the claimer's
comments with bodies (to find the claim phrase), labels, state, and the PRs that close it with
their state and files. The architect review's verdict comment and hold marker, and the automaton's
verdict marker (`<!-- automaton:<pr>:<head8> verdict:<v> -->`; its queue acks carry `automaton-ack`
and no verdict), are PR comments: a new one bumps the PR's `updatedAt`, so the incremental search
sees it without polling.

## Merge checklist

The `ms` value follows the merge rule (`mergecheck`, `rule.merge_ready`). The board (`pr.<n>`, its
5-minute snapshot) is the PR state for every PR it carries: a settling PR on it is re-read only when
its board state moved, and any tracked open PR whose settled mergeability the board shows changed is
re-read (the read rewrites its entry and pings a turn into conflict). A PR the board lacks, or a
stale board, takes the GitHub path. The owner-written marks the checklist reads (`marks`) come from
the board read-only: the `prs` row naming the PR, then the item naming it.

## The ledger outbox

On merge or close, the PR's final entry becomes a **record** (`record`): its hash is the sha256 of the
record without the hash, hex; the state keeps 16 hex of it, and an ack matches on that prefix. The
record is a member of `ledger_outbox` on the inputs form.

The ledger committer owns the other half. It commits an outbox member as `prs/<n>.json` and acks it
with the sha256 of the committed bytes. A member matches its ack when `CommittedHash(member)` equals
the ack's hash. `CommittedHash` reproduces the committer's serialisation exactly: Python's
`json.dumps(record, indent=2, sort_keys=True, ensure_ascii=False)` plus a newline. Numbers keep their
text, keys sort, HTML characters stay as they are. An ack newer than the record's send, for that
record, clears its outbox member; a member the scout has replaced since (a newer record) does not
match until the owner commits that one.
