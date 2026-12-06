# GitHub cache creations

The two writes with no base to diff are creating an issue (or a comment) and
opening a pull request. Each is made idempotent instead: the intent is recorded
and must land before the write, and a retry finds what a lost answer left on
GitHub rather than creating it twice. Source: `create.go`, `prnew.go`,
`queue.go`, `drift.go` in `plugins/github/internal/ghcache`. They run as step 6
of a round ([ghcache.md](ghcache.md)).

## Creating an issue

An issue is asked for on the register (the critic's role form):

    ours.praxis_new.<id> = the praxis fields of the new issue

written by the issue CLI only. The sync validates and renders it
(`internal/praxis`) and reports on the register's `sync.praxis_new.<id>`.

1. The state `creating` is recorded in the cache's state and must land (one
   round) **before** the issue is created.
2. A create whose answer was lost is found again: the round after, our open and
   closed issues in the repo are listed, newest first, and the one whose body
   carries `<!-- praxis-id: <id> -->` is adopted, never created twice. The
   listing pages `AdoptFirst` (50) at a time for at most `AdoptPages` (10) pages;
   a listing that has not reached issues older than the record by then is
   inconclusive and nothing is created.
3. The issue's entity form is minted holding the praxis keys, and
   `sync.praxis_new.<id> = created {issue, form, at}`. If the minting write did
   not land it is written again; it lands only on a form still without `gh` and
   `praxis`, and only while the issue is ours and tracked.

Every guard runs again right before the POST: the trusted scope and the disclose
list may have changed since the record, and a held form count at the cap would
make the mint refuse the whole reply. A text that passes `disclose` is created; a
refusal is an alarm and nothing is written to GitHub.

A create that finds no form slot waits and its adopt listing waits with it. A
create still waiting at its second round raises `AlarmCreateWaiting` on the
register, one value for as long as it waits; the cap's ended forms already
yielded to it.

Bounds: a body over `MaxBodyBytes` (65536, GitHub's limit) is refused at its
record. The text of creates recorded and not yet done is bounded by
`MaxInFlightBytes` (96 KiB, since the cache's state lives on the register under
its size budget); past it a new ask waits. A `created` record stays
`CreatedTTL` (24 h). Once a created record's form is held, `compactCreated`
drops what only the creation needed (title, url, request hash, repo), so an
issue that was created costs a few bytes in the state for good rather than
hundreds; the issue CLI never withdraws an ask.

## Creating a comment

A comment is asked for on an entity form: `want.comments.new.<key> = {body}`.

- `sync.comment_new.<key> = creating` lands first.
- The comment body starts with the hidden line `<!-- k:<16 hex of
  sha256(form:key:body)> -->` (`CommentMarker`). It hashes the form, the client
  key and the asked body, so no tool name and no form id reaches GitHub, and a
  client key reused with new text is a new comment.
- A retry lists the subject's comments newer than the record (newest first, from a
  cursor) and adopts the one carrying the marker (`findComment`). A listing that
  failed or was inconclusive proves nothing and nothing is created.
- Done asks leave the `want` key; the rest of it is kept as read. The write lands
  only if `want` is still as read (`Expect`): an ask edited meanwhile stays, and
  its new text is judged next round.
- An ask the seat removes is never posted and holds no form slot. Once its ask is
  gone from the form its record is dropped, unless it is still "creating" within
  `CreatedTTL`.

## Opening a pull request

A seat asks for a pull request by its slots, never by its body text:

    ours.pr_new.<id> = {repo, base, head, title, draft?, body: {<slot>: value}}

- The body is rendered from the repo's schema with the changed paths of
  `base...head` (`renderPR`). A refusal is `sync.alarm.<rule>.pr_new-<id>` on the
  register and nothing is opened. If the files cannot be listed, nothing is
  decided and the round retries.
- As for an issue, "creating" is recorded and lands one round before the pull
  request is opened. A create whose answer was lost is found again: our open pull
  request from `head` carrying the request's stamp is adopted, never opened twice.
- The entity form is minted with the slots (`body`). Enrollment is the stamp in
  the body that was opened, never a form flag: removing the stamp unenrolls it.
  From then on the PR's body is the renderer's ([prbody.md](prbody.md)), and its
  first render stamps it with the form's id.
- The PR's other keys come with its first deep read.

## Work entries on a team queue

An issue created from an ask that names a queue (`praxis.queue`, inherited from
its parent by the praxis CLI) gets one **work entry** on that team queue form,
posted so it is claimable with no manual post.

- The plugin cannot dial figaro. It builds the entry the round its issue is created
  (`queueCreated`) from `model.QueueEntryFields`, the texts cut to `QueueTextMax`,
  and returns it in `Forms` as a queue write (`FormWrite.Queue`: `Set` holds exactly
  one `queue.<word>-<word>` entry and nothing else).
- The core judges and lands the write (see [poll.md](poll.md)) and answers in the
  next round's `QueueResults`. `queueStep` follows the entry: `landed` or `exists`
  ends it, a refusal raises `sync.alarm.queue.<praxis id>` on every round the
  record stays, and no answer (the write never reached the core, or the store
  failed) writes it again. The issue is created either way.

## Template drift and the one-shot import

Once a day per schema repo the cache reads the blob sha of the repo's PR template
on its default branch (one REST call) and passes it to `sdk/prbody` as
`MainTemplateSHA`. A new blob refuses every render (the PR's
`write-refused.prbody-template` alarm; nothing is written) and the register
carries one `sync.alarm.template-drift.<repo>` until the schema is cut from the
new template. A read that fails keeps the last sha and is tried again next round.

`ours.prbody_import.<id> = {repo}` reads the body of each tracked open pull
request of ours in `repo` that is not enrolled and has no body slots on its form
into its form (strict, else loose), and lists what the schema still refuses on the
form's `prbody_import` key for its seat. Nothing is enrolled and nothing is
written to GitHub: a seat fills the slots and sets `prbody.enrolled`, and the
renderer takes over. Each request runs once, `MaxImportPerRound` (20) PRs a round
until none is left.
