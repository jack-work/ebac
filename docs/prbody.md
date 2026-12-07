# Pull request bodies

Two layers. `sdk/prbody` is a pure library: it renders a pull request body from a
versioned template schema and parses a body back into slot values. The GitHub
cache's renderer (`plugins/github/internal/ghcache/prbody.go`) decides when to
render and write, from an entity form. Creating a PR from the register is in
[ghcache-creation.md](ghcache-creation.md); the write path guards in
[ghcache-write-path.md](ghcache-write-path.md).

## sdk/prbody: the schema is the template

The schema's text is the template verbatim, with each fill-in point written as a
marker, `{{slot:<key>}}` or `{{box:<key>}}`, and each slot remembering the
template text it replaced (`Slot.Orig`). So:

- the static prose, headings and order of a rendered body equal the template's by
  construction (`Render` only substitutes markers);
- `Load` proves the schema is the template: putting every `Orig` back yields text
  whose git blob sha is `TemplateSHA` (a schema cut from another template, or
  edited outside the markers, does not load). It also checks that every marker has
  a slot of the matching type, every slot has exactly one marker, and every named
  condition and rule exists;
- `Parse` is the inverse of `Render` over the same text.

`Render` never returns a partial body. Every missing or invalid slot is a
`Refusal`, and a body naming an internal term (`sdk/disclose`) is refused.
`MainTemplateSHA` is the template blob at the base branch now ("" means not
checked); a different sha means the template moved and render refuses until the
schema is cut from it.

Conditions are named path globs, computed from the PR's changed paths. They decide
which sections are required, and an N/A box bound to a condition is computed, never
ticked by hand.

Slot fields:

- `Orig`: the template text the marker replaced (a guidance comment, or `[ ]` for
  a box); "" for a slot the template has no text for (an answer appended after a
  question), which renders as nothing when absent.
- `Required`: "" (optional), `always`, `if:<cond>[&&<cond>...]`, `before_merge`
  (required for a merge only: evidence written after the PR opens), or
  `before_merge_unless_none:<slot>` (required for a merge when the slot is not a
  `none - <why>` value).
- `Box`: "" (free), `computed_not:<cond>` (ticked iff the condition is false; a
  supplied contrary value is refused), `tick_if:<cond>` (must be ticked when the
  condition holds), `tick` (must be ticked).
- `Reason` (box only) names a line slot (rule `na_reason`) whose `n/a - <why>`
  answers a `tick_if` box left unticked: the item does not apply, and the reason
  says why.
- Loose parse hints: `Label` finds a line slot (`Risk:`), `Section` scopes a
  bullets slot or box (`## Test plan`), `Match` finds a box's line in its section,
  `Num` finds the Nth numbered answer in its section.
- Layout: `Block` lets a line slot hold a list of parts, `Split "before_after"`
  lays a Risk-like line out as BEFORE/AFTER bullets, `Link "repo_path"` renders a
  repo path as a link.

### Strict and loose parses

`Parse` reports `Strict` when the body follows the schema text exactly outside the
slots (a rendered body). Otherwise the values were found by each slot's label,
section and match (an existing body being enrolled or imported) and slots not found
are absent. A section heading, label, box line or answer number found more than once
is ambiguous and never guessed between (`find`). A numbered answer is the text after
the template's question `N. **...**` (the `Answer:` text or the paragraph after it),
or, after an inline `N. <answer>`, the text up to `N+1.`.

### Closing references

A `refs` slot holds the issues a PR closes, `["#N", ...]`, and renders each as its
own `Fixes #N` line, so GitHub's auto-close, `closingIssuesReferences` and the
praxis "issue done" step keep the PR linked through every render. A strict read
takes the lines back. A loose read takes every closing keyword GitHub reads (fix,
fixes, fixed, close, closes, closed, resolve, resolves, resolved, with an optional
colon, then `#N`) anywhere in the body outside fenced code, so enrolling never drops
one.

### The readable render

The same values laid out for a reader inside the same template; deterministic, and
`Parse` reads it back (a styled body parses strictly to the values rendered):

- a line slot's label ("Risk:") renders bold, and so does a prefix slot's label;
- a `Block` line slot takes one line (rendered after its label) or a list (as `- `
  bullets under it);
- a `Block` slot with `Split "before_after"` whose one line reads
  `<head> BEFORE: <b> AFTER: <a>` renders its head, then BEFORE and AFTER as two
  bullets;
- a bullet that opens with a short label ("Arm tests: ...") renders the label bold;
- a `Link "repo_path"` slot naming a repo path renders it as a link;
- the body ends with a footer: the schema's `style.figaro_version`, and `style.on_behalf_of`, the
  principal the agent wrote for, when set ("Agent-authored on behalf of <on_behalf_of> by figaro");
  unset, the footer names no one ("Agent-authored by figaro"). `on_behalf_of` is one trimmed line
  with no control characters, `<` or `>`, else the schema does not load. `Parse` recognises a footer
  by its shape, whatever principal it names or none, so bodies posted before a principal changed
  still read back.

Only the PRs the schema's `Style` names render it (`Style.All`: every PR); any other
renders as before.

### Stamp

`Stamp` is the enrollment stamp a rendered body carries. It names the form by
`StampToken`, never by its id: a form id is internal and may not reach GitHub.

### Unmapped prose

A body taken into the renderer from outside (read into the form from GitHub, or a
body a seat filled the form from) may carry facts no slot holds, and the renderer
would write them away silently. `Unmapped` names each line whose facts the body
about to be written does not carry, so the render fails closed until a slot holds
them or a seat acks their loss.

A line is judged by its **fact tokens**: code spans, `#refs`, numbers of three or
more digits, hex shas of 7 to 40 characters with a digit, and snake_case
identifiers (each in and out of code spans). A line is lost when one of its tokens
appears nowhere in the rendered body outside HTML comments, as a whole token:
`4410273` is not carried by `44102730`, and `#14` not by `#145`. A line with no fact
token is never named: a reworded or re-laid-out sentence is the seat's to judge, a
dropped fact is the alarm's. Headings, rules, the stamp, the enroll line and the
signature are structure, never named. Matching whole lines instead would name every
re-laid-out line of a recorded body and one ack of that noise would drop a real loss
with it.

## The renderer in the cache

A pull request whose repo has a trusted body schema (`model.GHWrite.PRBodySchemas`)
and that is **enrolled** has its body rendered from its entity form's `body` key
(the schema's slots).

- Enrolled: the form's `prbody.enrolled` when a seat set it, else the body on
  GitHub carries the stamp or the enroll line. Unenrolled: its body is never read
  into the form, rendered or written. Removing the stamp on GitHub unenrolls the PR
  and sets the form's `prbody.enrolled` false, so it stays unenrolled.
- On enrolling, the body on GitHub is parsed into the form (strict, else loose; an
  ambiguous slot is left empty with an alarm) unless the form already carries
  `body` (a create, or a seat who filled it first).
- A seat's edit of `body` waits `PBSettle` (30 s) for the next edit: one render per
  burst, with a timed wake (`Reply.Rewake`, at most `MaxRewake` ahead) asking for
  it. It is then rendered with the PR's changed paths and author and written in
  **one** edit, only while GitHub's body is still the one last agreed. An edit made
  on GitHub meanwhile is a conflict alarm, never overwritten. A refusal names each
  slot.
- An edit made on GitHub while the form is at its base is read back into the form
  (GitHub's stands).
- Generator-only slots (evidence) refuse a seat's write: it is reverted.
- More than `PBLoopMax` (6) writes of one PR in an hour is a render loop: an alarm,
  and no write until a seat acks it.
- A form asks for a body write (`pbPending`) only when the renderer will act on it:
  not for an ENDED entity (its write path is shed) and not for a repo with no
  schema, or such a closed PR would be read deep every round.

**Taking a body in from outside.** A body read into the form, or a foreign body a
seat filled the form from, may carry facts no slot holds. `Intake` holds the prose
lines taken in. A render writes only when its body carries each one's facts
(`Unmapped`); `Intake` is cleared when a render lands or a seat acks the unmapped
alarm. A read into the form is narrowed once to the lines its own values' render
does not carry; the rest are the seat's to edit. `LostAt` is the form (hash) last
refused: the same form is not read from GitHub again. The check is judged on the
final form and the exact body.

**Proof of build.** `proofOf` is the evidence generator's value for the schema's
proof slot (the merge rules' `ProofSlot`, else `proof_of_build`, when that slot is
the generator's): each merge pipeline that finished at the head, as
`<pipeline>: ADO run <id> at <head 12>, <pass|fail>`, joined by `; `. It is "" (keep
what the slot holds) when the repo has no merge rules, the slot is a seat's, or no
pipeline has finished with a run id. It is applied after a pull has landed (the form
as read). A new value renders once, settling like an edit, and the form is set to it
only with a render that lands; a deferred or refused render sets back a seat's
evidence write only.

**Restyle.** `Style` is the `StyleEpoch` the body agreed was rendered at (0: plain).
A PR the schema's style names, agreed below `StyleEpoch`, is rendered once more with
no seat edit and no settle, on its first readable body. Only a body read back
strictly (every slot whole) is restyled: a loose read may have lost parts, and a
restyle writes with no seat edit.

## Merge-gate keys

`merge_ready` and the `merge.main_red.<pipeline>` citation are described in
[ghcache.md](ghcache.md). `proofOf` feeds the same rules.

## prdelta

`sdk/prdelta` diffs two PR snapshots into events: the shared meaning of a PR round,
emitted by the github plugin and tested against by the core's form store and review
queue. `Diff` computes prev to next. Its rules:

- A PR absent from `next` is not a deletion unless the scan was complete.
- A comment whose body digest moved is an edit, and an edit resets any prior
  delivery state upstream (the poller handles that).
- Bot authorship demotes an event to tier 2 but never discards it.
- A newly-criticed PR reports its standing feedback as one event, not one per thread,
  so adding a busy PR does not detonate a first round of a hundred events.
- A push earns a turn only when there is outstanding feedback it might have
  addressed; force-push churn on a PR nobody has commented on is not news.
- When the previous round's detail was lost (form heads only, no detail file), every
  thread, review and comment would read as new, so they are re-baselined as one record
  event like an adoption (`PRState.NoDetail`).
- A thread is attributed to whoever opened it, not whoever replied last: a finding and
  its reply can land in one poll gap, and reporting the last commenter would credit
  the reply as the finding.
- A review's id is stable but its state is not: a PENDING review can later be
  submitted as APPROVED, CHANGES_REQUESTED or COMMENTED under the same id, so reviews
  are keyed on id and state, not on "is the id new". Same state with a different body
  is an event too: some reviewer accounts edit their verdict in place.
- DISMISSED is never a state a review is submitted into. Seeing it on an id never seen
  means the poll gap straddled an approve-then-dismiss cycle; the event says that
  plainly instead of asserting a submission that never happened.
- Top-level conversation comments follow the same new and edited shape as thread
  comments, without a thread id and without resolved-state demotion.
- A status ping from a review bot that posts through a human account cannot be told
  by identity, so its marker is matched by content (`automatonAckMarker`); the marker
  of an actual verdict is distinct and keeps waking.
- `AsReviewer` re-tiers a delta for a seat reviewing someone else's PR: every push and
  every dismissal of our own review earns a turn, because on repos that dismiss stale
  approvals both mean the approval is gone.
