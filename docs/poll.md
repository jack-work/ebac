# The poll round

`internal/poll` runs one reconciliation round for one critic. It is safe to call at any
cadence, from any number of overlapping invocations (systemd guarantees one per instance),
and exits 0 on "nothing to do". The source plugin does the upstream half of the round
(`plugin.OpRound`, see [plugin-protocol.md](plugin-protocol.md)); everything else here is the
core's: trigger rules, pending events, the one form patch, the outbox, delivery and archival.
The critic's state is its role form ([form-state.md](form-state.md)).

## Before a round

- **Round lock.** `lockRound` takes `dir/locks/<name>.lock` (flock): ebacd and a hand
  `ebac poll` never run one critic's round at once. If another process holds it the caller
  skips its round. The lock dies with its process.
- **Figaro bounce.** While `PauseFile` (`/run/figaro-bounce/pause`) exists, every round is skipped
  with one line and nothing touches the socket.
- **Figaro unreachable.** A round that cannot reach the daemon backs off per critic: 5 s, 10 s,
  20 s, ... capped at 2 min, minus up to a fifth at random so critics that failed together do not
  retry together, and never an immediate retry. The state is a file beside the store, not the form,
  because the form is exactly what is unreachable. A round that reaches the daemon clears it.
- **Retry policy for delivery.** Five attempts, 30 s doubling to a 30 min cap. Because this runs as a
  timer, a retry fires on the first round past its deadline, not the instant it comes due.
- **Directory.** `Directory` reads what identity needs once per round or command, from one listing:
  every live form by name with its target-aria, every listed aria's parent (reaped ones too, so a
  chain walks through them), and which arias are reaped. The roster form is never read. A failed
  read fails the whole read: no check runs on a partial directory.
- **A critic whose form is unusable.** `surfaceBroken` turns "no critic named N" into the truth when
  N's form still exists but its `critic` key is unusable: the form gets `critic_error`, its holder
  is woken once (when `critic_error` changes), and the round fails naming the form. A critic never
  silently disappears.

## The round

1. The core reads the keys the source reads (`Keys`), the inputs and board forms, the children and
   their holder-owned keys (`readOwned`: for the GitHub cache `model.GHCacheChildReadKeys`, the keys
   seats edit; keel branches `code_ready` and `ready` and the holder), and builds the `Request`.
   A goal beat reads its seat's goal list (one key of the seat's own role form, read only) and the `gh`
   key of each listed PR's form on the GitHub cache it names: local forms only, never the forge. An
   unreadable child is skipped (its keys are not news this round); the figaro daemon not answering fails
   the round, never a silent empty diff.
2. The plugin runs under the sandbox and returns a `Reply`.
3. `ValidateForms` and `ValidatePings` refuse a reply whose form writes or pings reach outside what the
   source may write. `SourceKeys` list, per source, the only role-form keys its plugin may set or unset
   (derived from every `SetKey` and `Unset` in the plugins). Every other key on the form (target-aria,
   trigger, succession, post, inbox, prs, ...) is the core's or the seat's, and a plugin that names one is
   refused before any of its reply is applied.
4. `apply` lands the reply. The observed state, the debt, the receipts and the inbox land **before**
   delivery, so a crash mid-send leaves the debt on the form and the seat's wake finds the round's change
   already in its study diff.
5. Delivery wakes the alert target with the pending events, rendered by the source's plugin
   (`plugin.OpBrief`). One wake per route: a trigger rule's `to` sends its events to that role, the rest go
   to the critic's alert target. A route with nothing wake-worthy is forgiven like a quiet round. A route
   whose role has no holder, or whose send fails, keeps its events for the next round, and the routes
   delivered are not sent again. A failed send backs off and gives up after `maxRetries`. A collect-mode
   critic keeps its wake-worthy events while the last ping was less than `PingEvery` ago: collection does
   not wait, only the ping does.
6. Archival: `MaybeArchive` keeps a PR critic's `AllClosedSince`, set when every PR is closed or merged and
   cleared when one reopens. It archives nothing itself: ebacd ends every critic through one path (`End`),
   and the all-closed end is one of its reasons.
7. `End` ends a critic for a reason: one closing line to its seat or alert role and to `EndNotify`, the
   archive on disk, the critic marked archived, then its forms killed through the lifetime broker, children
   first and the role form last. Called again for an ended critic (`EndedAt` set) it only retries the
   kills that failed; an archived critic is never polled.
8. `endRound` raises the refused-state alarm (below).

## Trigger rules

`Classify` is the core's decision for every source: the critic's trigger rules set each event's tier or drop
it. A broken rule set never silences or fails a round. The last good set stays in force (else the source's
default set) and the parse error is written to the form key `trigger_error`, which the first good set removes.
"operator" in a rule is `trusted.operator_sender`, the owner's Teams sender id, from ebac's `config.json`. Without it a Teams critic
whose rules name him fails its rounds before the chat is read, and `ebac config missing` prints the line to add.
Only the core knows the operator: it applies the rules, and a plugin is not told who he is.

## Two-phase rounds

For a source whose one upstream write must never happen twice. The source prepares the write in `OpRound` and
replies `Commit`. The core lands that reply (`twoPhase`) and, only when the critic was **saved** (the durable
write), calls the plugin again with `OpCommit`, the same request and token, checks that reply and lands it too.
No save, a dry run, or a refused commit reply: no commit, and what was prepared is never acted on. The round's
error joins both.

## Writing other forms

Plugins cannot dial figaro, so the core does every form read and write a plugin needs, after checking the whole
reply, and only through `form.Commit`.

- **Which sources write what.** The scout writes the ledger outbox on its inputs form and reads two outside forms
  through the core (the inputs form: merge rule, ledger acks; the board's owner marks, read only). Keel branches
  and the GitHub cache write child forms only (`writesChildren`, one rule set: child key, top-level keys,
  `ChildWriteRefused`, `MaxChildren`). approve-requests writes one thing: the results of its requests on its
  inputs form (key `requests` only, each member exactly `{"result": ...}`, never a child, an unset or a retire).
  org-approve writes asks on its inputs form, an elicitation board: key `q`, members `q.oa-<pr>-<head7>` only,
  asker fields only; the owner's `answer` and `elaborate` are never written.
- **Compare-and-set.** `commitForm` writes set and unset on a form through `form.Commit`, only the keys whose value
  changed, and only while every `Expect` key still holds the value it was read with (an absent key holds no value; an
  expected-absent key must be absent). The check and the write are one versioned commit, else nothing and `errMoved`.
- **Members are merged, not replaced.** `commitOutbox`, `commitResults` and `commitAsks` read, merge member by member
  and write whole in one versioned commit, because a dotted key written through a leaf would be a flat decoy rather
  than a nested member. A member whose value is null is removed; a request already decided is never decided again;
  other askers' fields are kept as they are.
- **Children.** `writeChild` lands one child write. A child is minted on its first write (name `ebac-<critic>-<key>`,
  `system.ttl` of `ChildLease`) and kept in `runtime.children`; one whose form is gone (lapsed or removed) is minted
  again. `landForms` applies a validated reply's form writes in order, renews the children's leases, then sends its
  pings. It stops at the first failed write: what landed stays recorded in `runtime.children`, so nothing is orphaned.
  Its error fails the round after the critic is saved.
- **Retire and archive.** A retire renames the child `ebac-archived-<critic>-<key>`, records it among the archived
  children (`noteRetired`) and stops renewing it, so its lease runs out: never a kill. A write for a key with no live
  child brings the same form back (`reuseArchived`) so an eviction and a re-admission never leave a copy. `unarchiveChild`
  puts an archived child back (renamed, lease renewed, every key as it was); a form gone meanwhile is minted again,
  empty. `noteRetired` records every retired child whether kept or not: a kept one was renewed now, so its lease ends at
  now plus `ChildLease`. `pruneArchived` drops lapsed ones; `boundArchived` drops entries while more than `maxArchived`
  (200) are recorded, the not-kept (evicted) first, then the kept, each ending first (a kept idle issue carries praxis
  state an eviction does not).
- **Timed wakes.** `rewake` hands the plugin's `Reply.Rewake` to the scheduler; a time unreadable, past or further than
  `MaxRewake` (10 min) is dropped.
- **Pings.** `ValidatePings` refuses a reply whose pings are not one short line to a role form, or more than `MaxPings`
  (10), or from a source other than the scout and keel branches.

## Goal beats and cache-driven critics

`deliverGoalBeat` sends a goal beat's ping and settles its state. A delivered ping drops the deltas it carried; one that
did not reach the seat (no holder, a failed send) keeps them and clears `pinged_at`, and a round is due again after the
coalesce window. A dry run sends nothing. `roundWake` is the round's wake keys: only the GitHub cache has write-only rounds,
a cache-driven critic its per-PR rounds and a goal beat its woken rounds; any other critic's round is ordinary. A view's PRs
(and each woken PR, which joins the critic that round) are read from the entity forms on the GitHub cache the critic names
(`viewOwned`); a cache that is not a GitHub cache fails the round. A PR the cache does not hold is absent (the plugin reports
it).

The `cacheWaker` in `cmd/ebac` turns a moved GitHub-cache entity into wakes: ebacd already follows every entity form, and when
the cache's own read keys change each cache-driven critic that takes the PR is woken for it and its round reads only that PR.
It is the one place a cache-driven critic learns of a change between its slow cadence rounds (it has no discovery of its own).
A child of a cache that a listing shows for the first time (a new PR, or every child at ebacd's start) counts as moved: its birth
write landed before any follow of it could see it, and a quiet PR may never move again.

## The outbox

A seat writes `post.<id>` on its critic's form (`ebac post`, or by hand). Every round `FlushOutbox` takes each unfinished post on it as
far as it goes and returns the receipts for the round's one patch. A post is judged because it is unfinished, never because its form
changed: the same error twice changes nothing on the form. Posts without an error go first, so failing ones do not take the round's
writes from new ones. On any read failure it moves nothing.

**Only a young post is sent by itself** (`outboxAge`, `PostLife`: 24 hours). An unfinished post may have stood on a form for days, while
ebacd was off or under an ebac that never tried it again.

- A known age decides: the post's `at`, which `ebac post` writes, else the time in the id it gives by default. Over a day old: held. A
  time in the future counts as not known.
- A post with no known age goes when a seat wrote it since the last look at the outbox (`outbox_watermark`: one of its own fields
  changed, not a receipt) and that look (`outbox_at`) is itself less than a day old. The time of the look becomes its `at`, so it can be
  tried again. Otherwise it is held: after a day or more without ebacd, when figaro no longer has the changes, and in the first round
  after an update from an ebac that wrote no `outbox_at`.
  A write of the whole post key does not show which post is new, so a post without a known age in it is held too.
- **Held is not refused.** `held` says why and gives the one command that sends the post after all; `held_at` says since when. It does
  not change from round to round, and a held post takes none of the round's writes. The command sets the post's `at` to now: the same
  post, young again, goes in the next round under the same marker, so running it twice sends once. A held post without a known age also
  goes once its text or target is changed by hand.
- A post whose marker is on its pull request did go out: it is told as sent, not held.

The core authorizes every post (`Authorize`); only
authorized posts reach the plugin (`plugin.OpPost`), which takes them as far as they go upstream and returns their receipt fields.
A plugin failure is every post's error for this round and each is retried next round.

- **Approval gate.** `approveGate` applies the blocker rule (`model.ApproveBlockers`) to an APPROVE `Authorize` allowed, on this
  round's snapshot (bodies read fresh). It says why the approval may not go out: the alarm for the post's receipt
  (`post.<id>.alarm`) and one wake of the trusted maintainer. Fail closed: no automated marker, no approval. `pluginBlocked` turns
  each approval the plugin's fresh read blocked at send time into the same receipt alarm and wake.
- **Pacing.** `MaxForgeWritesPerRound` (10) caps the forge writes one critic sends in a round: a reply or comment, a reaction and a
  resolve are each one write, one GraphQL point each on the account's shared hourly bucket. A seat that queues a batch drains it over
  the next rounds. `paceWrites` keeps in `todo`, in order, the posts that fit and returns the ids it held back. A held post stays
  queued (never refused, never terminal) with the receipt `post.<id>.paced`, and the next round judges it again. A keel critic writes to keel, never the forge: not paced.
- **Keel posts.** `authorizeKeel`: a reply (`reply_to`), a new thread on a file line (`path` and `line`, optional `rev`) and resolve
  (`reply_to`). Keel has no reviews, events or reactions, and the writing seat must be named: keel's endpoint stamps every comment with
  it. Keel is internal, so a keel thread may name internal tools, roles and nodes: the internal-term scrub guards only text bound for
  the github plugin's forges, and is skipped only when the post really goes to keel (source `keel-threads`). A critic whose mode says
  keel but whose source is a forge stays scrubbed. `recheckKeelRoles` re-checks, right before sending, that each keel post's writer
  still holds the role form recorded when the post was written. A read failure holds the post for the next round (never sent
  unchecked); a role no longer held, or resolving to another form, refuses it.
- **Receipts.** `postReceipt` is the receipt fields of one judged post: what the forge did, its alarm, its error (also clearing a past
  one), the pacing note and, once terminal, `done_at`. `prunePosts` drops finished posts whose receipt is older than `postKeep` (15 min)
  and strips a sent post's body, because the forge has it. A post that ended unsent (refused, or given up after its attempts) keeps its
  text for `unsentKeep` (48 h): the form has the only copy. A form keeps `unsentBytes` (48 KiB) of such texts, the newest first; one that does not fit is dropped,
  and its receipt says so for `droppedKeep` (30 days). A held post keeps its text for `heldKeep` (30 days), under the
  same limit, and is then gone.

## Refused state writes

A critic whose own state write was refused (over `Budget()`, or the critic guard) lost that round's state, its children map included:
a child it minted is no longer recorded, so the next round would mint it again. Therefore:

- `SaveRound` leaves `<Root>/runtime/<form>.state-refused` when its commit is refused and removes it when one lands.
- While it is there the poller mints no child for the critic (fail closed, `writeChild`) and raises the alarm: one `ALARM` line every
  round while the refusal stands, and the critic's alert target woken at most once per `AlarmEvery` (6 h), deduplicated on the refusal
  record. `ebac ls` shows it unhealthy. Known children are still written.
- `endRound` raises the alarm keyed on the critic's own state refusal, never on the round's error: a refused child or keys write is that
  write's error and no state refusal, and a refused save on a path that drops its error still alarms.
- The save that ends the refusal carries every child minted since, and only that save, after `landForms`, clears it
  ([form-state.md](form-state.md)).

## Queue writes

The GitHub cache posts one work entry on a team queue form for each issue it creates under a parent that names the queue
([ghcache-creation.md](ghcache-creation.md)). The core is the only check between the plugin process and another seat's form:

- `queueCheck` allows a write only when the critic's trusted `queue_write` lists its form, it targets nothing else, and its one entry
  is a posted work entry of known fields and types, within the size bound, under the key its praxis id derives.
- The core stores the entry **re-encoded** from the exact-case whitelisted fields alone (`model.QueueEntryFields`, each of its type),
  never the plugin's bytes: at most `QueueEntryMax` (1024) bytes each, `QueueMaxPerReply` (20) entries per reply.
- `queuePatch` commits one entry as the whole queue object with the entry added, set-if-absent: it writes nothing when the form is not a
  v0 queue form (its `queue-contract`), the key is taken (`exists`: the same praxis id; `collision`: another) or the form's queue is not
  an object.
- At most `QueueMaxPerDay` (10) entries land on a form per UTC day; past it a NEW entry is skipped and named to the grant's alert once that
  day. An entry already there, or refused on the form, is judged as before: the cap counts posts only.
- A refusal or a store failure never fails the round. The result is recorded by praxis id in `runtime.queue_results` and the plugin acts on
  it next round (an alarm, or the write again).

## Cost records

Each round that called its plugin appends one JSON line to `<state>/cost/<critic>/<UTC day>.jsonl` and keeps it as the critic's
`runtime.cost_last`, riding the next round's own save (no extra figaro write). The first line of a new day rolls the critic's previous
day up into `<state>/cost/daily.jsonl` (once per day file, marked by its `.rolled` sibling); day files older than `costKeepDays` (14) are
removed. `countWrite` counts one figaro form write of the running round: a child or board write that changed the form, a role-form key
commit, and the critic form's own round and runtime saves. `endCost` writes the record only when the round called its plugin; a failure
to write is said, never fails the round.

## Sources that report gone

`MarkGone` writes the gone marker for one resource of a critic (what is gone, since when, the last error, and what to do). Every source's
plugin reports it the same way, so a seat reads the same shape whatever went away.
