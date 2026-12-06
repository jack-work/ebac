# The GitHub cache write path

A seat changes GitHub by editing an entity form. The plugin never takes a
seat's word for what GitHub holds: for each write field it keeps the **base** it
last agreed with GitHub and saw land on the form, and diffs three ways. This is
`sync.go`, with comment edits in `comment_edit.go`, issue body and title edits in
`body_edit.go` and the PR body renderer in [prbody.md](prbody.md). The round
that calls it is described in [ghcache.md](ghcache.md).

## Write fields

A seat edits, on the entity form's `gh`:

- `gh.labels`;
- `gh.draft`;
- `gh.threads.<id>.resolved` (set true to resolve);
- `gh.threads.<id>.replies`: append `{body}` to reply;
- `gh.comments.<id>.body` and `gh.threads.<t>.comments.<id>.body`: edit one of the
  account's own comments in place;
- on an issue, the praxis keys (rendered into the issue's title and body, field
  `issue_body`). Other issue writes (labels, free edits) are not built.

Nothing is written outside the trusted scope (`Pass.Auth`,
`model.AuthorizeGHWrite`); a field outside the trusted `write_fields` is a
write-refused alarm. The register's `config.write_fields` is ignored.

Each round the core hands the plugin every entity form's `gh` and `sync` as it
reads them now (`Request.Owned`). The base lives in ebac's runtime state
(`Entity.Base`), never on the form.

## The three-way diff

Per field, with BASE the last agreed value, FORM what the seat's form holds now
and GITHUB what the round just read:

- FORM equals BASE: pull GitHub's value into the form.
- FORM moved, GITHUB at BASE: push. A re-read right before the write must still
  show GitHub at the value the merge was computed on; otherwise the write is
  refused as stale and retried next round against the new value.
- Both moved:
  - labels merge as a set patch (adds and removes from both sides);
  - a reply is append-only: posted once. A thread gone or resolved upstream is a
    conflict alarm and the reply is kept in `sync.conflicts`;
  - resolve is idempotent;
  - draft is a bool: when both sides moved they agree, so it never conflicts;
  - a comment body edit is a conflict alarm with the form's text in
    `sync.conflicts`.

A push that GitHub refuses, or that is stale or failed `MaxTries` (2) rounds in a
row, is given up with a write-refused alarm. GitHub's value stands and the form's
goes to `sync.conflicts.<field>`. A refusal no retry changes (a GraphQL error
beside the data, or an HTTP 4xx other than 429) gives up at once
(`refusedByGitHub`). While a wish waits (stale, failed, past the cap) the form
keeps its value against the old base. A label added upstream meanwhile is never
promoted: `Pushed.Labels` holds only the labels this round added and removed.

Limits: `MaxWrites` (20) GitHub writes a round; past it, wishes wait on the form.
`MaxSent` (50) reply hashes kept per entity (a posted reply is never posted
again).

A reply that GitHub answers with a state other than SUBMITTED was absorbed into
the operator's pending review: it is on GitHub but not published. It is never
posted again, a write-refused alarm names it, and the maintainer decides.

A missing label is a null label and a missing thread a null node (both
`NOT_FOUND` on their alias), not a failed read; anything else is.

## Agreement and landing

`Agreed` is a round's base and read-only hash, kept **pending** until the write
carrying them lands (`runtime.forms_landed`): a form that never received a write
is never diffed against it. `Pushed` are the write fields this round's own GitHub
writes set. GitHub holds them whether the form write lands or not, so they become
the base either way: a seat that edits the form back before it lands has asked
for a new write, not been pulled over.

To keep the state small, the pending base stores deltas: `CommentsDelta` holds
only the comment hashes that differ from the base's, plus the base's ids the
agreement drops (`Gone`); `SameResolved` means the resolved threads are the
base's, unchanged. Landing applies both. When the write landed while the entity
was cold, the agreement waits in the index (`Landed`) until the cache is next
written; one that did not land (`Kept`) is dropped, its pushed fields kept, once
the entity is read again.

The base is the entity's cache key on its form (see ghcache.md), so a write that
did not land leaves the previous base, and `PrevBase`, `PrevRO` carry it.

## Comment edits

A seat edits the body of one of the account's own comments in place. Same three
ways: form at base, GitHub's stands; form moved and GitHub at base, the edit is
written after a fresh read of that one comment shows GitHub's body still at the
base and `viewerDidAuthor` true (the account wrote it); both moved, a conflict
alarm. Another author's comment, a comment cut to fit the form, a body the
disclosure rules refuse (`sdk/disclose`), or a field outside the trusted
`write_fields` is a write-refused alarm and nothing is written.

A body cut to fit the form is never an edit: the form holds a head of the text,
the base hashes the whole. The alarms such a misreading would raise are cleared.

`MaxBaseOurs` (100) bounds the comment hashes one entity's base keeps (each is
about 38 bytes, and a hash for every comment of every open PR outgrows figaro's
state budget). Only ours are kept, the newest first: ours are the only comments
ever edited, so another author's needs no edit base, and a seat's edit of that
text is reverted to GitHub's without a signal. When more of ours exist than the
bound, the ones past it have no base, an edit of them is not written, and the
over-bound alarm (`AlarmOverBound`) is raised.

## Over-bound episodes

The alarm is raised, and the maintainer woken, once on entering an over-bound
episode for a field (`overEnter`). A seat's ack clears the alarm but not the
episode, so it is not raised again while the entity stays over. The episode ends
after `OverLeaveReads` (2) deep reads in a row within the bound (`overLeave`):
both the alarm clears and the maintainer is pinged once. A long thread read whole
one round and only its newest the next must not end and restart an episode. An
alarm with no episode clears quietly.

## Ended entities

An ended entity (closed, merged, or no longer matching) is a read-only mirror
kept for `ClosedTTL`. Its write path is shed (base, read-only hash, pending
agreement, retry counts and the long threads' cache; alarms, conflicts, reply
hashes and comment creates stay). A seat that edits a write field on its form is
reverted by the write that raises `AlarmEndedEdit`. `endedEdits` raises one alarm
per field a seat moved, judged against the form as last written
(`Entity.Ended`; none known, none judged): labels, draft, a thread's resolved,
every reply asked, and a comment body that differs from GitHub's while GitHub's
`updated_at` is the one the form shows (GitHub did not move it; a cut body is
never an edit). An entity back from its end is read deep for a new base.

## Alarms and wakes

Every failure the sync cannot settle is `sync.alarm.<kind>.<field>` on the entity
form (with `ack` a seat sets true to clear it) and one wake of the trusted
maintainer (`Pass.Maintainer`). More than `MaxAlarmPings` (3) new alarms in one
round are woken as one collect ping, not one each.

## Issue body and title

A praxis change on an issue the cache's login wrote re-renders its body and title
(`praxis.Render`) and writes both in one `updateIssue`, field `issue_body`:

- The write is guarded. GitHub's body must still be the one the cache last
  rendered (or, before any, the one it last read), and GitHub's title likewise.
  A body or title edited on GitHub since is a conflict alarm
  (`sync.alarm.conflict.title` for the title) and no write, until a seat acks it.
  Both guards are judged every time, so a title and a body edited in one read
  window raise both alarms; neither ack alone writes.
- A conflict raised and not acked holds every re-render, whatever the praxis keys
  do. After the ack (`PraxisAcked`: no hash of any praxis keys) the next round
  renders; it never seeds.
- `PraxisBody` and `PraxisTitle` are the hashes of what the cache last rendered
  and GitHub took; `PraxisSeen` is the hash of the praxis keys the body was last
  rendered from (for an issue the cache created, first seen with: its body was
  rendered at create). Another hash is a praxis change.
- The title carries the whole path from the root issue, read from the parent
  chain (`renderPraxisAt`, `ancestor(n)`). A chain the cache cannot walk to its
  root renders no title and GitHub's title is kept rather than a shorter path
  guessed; it is judged again when the praxis keys move.
- Every refusal records the keys as judged: nothing is retried and no deep read is
  forced until the praxis keys move or a seat acks the conflict alarm.

## Futile asks

See ghcache.md: a seat-asked deep read that changes nothing is not repeated until
the form or the entity changes; `AlarmFutile` names it.
