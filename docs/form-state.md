# Form state

A critic's role form **is** its state. Config, runtime and the observed pull requests all
live there, and every save is one patch diffed against the live form, so the form's history is
the audit log of each PR as ebac saw it and the seat studying the form reads each round's
change as its diff. Code: `internal/form` (`formstate.go`, `runtime_local.go`, `prs_local.go`,
`critic_merge.go`, `census.go`, `inbox.go`, `itemguard.go`, `store.go`). How a round uses it is
in [poll.md](poll.md).

    kind, critic                 config (seat-visible)
    prs.<pr>                     the PR's heads and counts (prs_local.go); the digest tree
                                 the next round diffs against is on disk
    harness, harness_protocol_N  the standing protocol
    post.<id>                    the outbox
    system.ebac                  runtime, including the outbox watermark (never shown to seats)

The form keeps what the next round compares against, never the text. figaro writes a form's whole
state at the head of every log segment, so state is held under `FormStateBudget`. Bodies reach the
seat through the inbox.

## Budget

`FormStateBudget` caps a form's whole state under figaro's default segment (2 MiB): a form near the
segment size blocks every write on the box. The budget in force is `Budget()`, derived from the
trusted `figaro_segment_size` (`model.FormStateBudget`). `ErrOverBudget` marks a write refused
because it would grow a form's state past it. A critic whose own state write is refused loses that
round's state (its children map included), and the poller fails closed on it
([poll.md](poll.md), "Refused state writes").

## Writing: one patch, top-level keys only

`commit` diffs the top-level keys `build` returns against the live form and writes the difference
as one versioned patch, re-reading on a lost race. Keys `build` does not name are left as the seat
or another writer left them. Writes are top-level only, always: setting a path through a member
that is a leaf rather than an object adds a flat `"a.b"` sibling instead of nesting. Subtrees
(`system`, `post`) are merged in `commit` and written whole.

figaro (from 0.103.2) refuses a dot in a member name under `system` or `runtime`, and a GitHub cache entity not yet
read back is written there whole, its maps keyed by free text (`cache-lost.cache`). Its object keys are escaped, `~`
to `~t` and `.` to `~d`, and the line is marked `key_esc: 1`; only a marked line is unescaped.

The whole runtime is escaped and marked the same way (`EbacState`), because its other maps are keyed by upstream text
too: PR origins, sha ranges, child keys. Whoever reads `system.ebac.runtime` with jq sees `v1~d2` for `v1.2`. The plugin
protocol is not escaped. A patch shape figaro refuses counts as a refused state write (`Refused`), not as an outage, so
the critic turns unhealthy.

An ebac older than the escape drops the marker and writes the escaped keys back unmarked, so `~d` then stays for good,
also after the next upgrade: a child is not found under its key and is minted twice, a comment record is not found and
the comment is posted again. Roll back only while no object key under `system.ebac.runtime` holds a `~`.

Before any write lands, `guardCritic` checks the board the write would **produce**, not what the
caller meant to set: when the form holds a usable `critic` key, the board after the write must hold
one naming the same critic. A corruption below the caller (a form library bug that nulled a deleted
key's successor) is therefore refused too.

`retiredKey`: `delta`, `sync`, `succession` and `succession_state` are keys of deleted features and
are removed on every save, except `sync` on the GitHub cache's register, where it is the cache's
answer key.

`retireKeys` renames an archived critic's form out of enumeration; `kind` stays, for history. It
removes nothing: `target-aria` is protected (only the role's owner may write it), so clearing it
would refuse the whole archive patch. The form's end (its broker kill, or its lease) frees the seat
instead.

## The critic key: a three-way merge

`mergeCritic` is `SaveRound`'s three-way merge of the `critic` key, field by top-level field. `base`
is the critic as this process loaded it, `mine` the critic it is saving, `theirs` the critic on the
form now.

A merge and not a version check, because the role form's version moves on every unrelated write
(inbox, posts, the seat's ack, trigger, studies). Refusing a save on a newer version would refuse
most rounds and lose their runtime. Only the critic key is at stake, and only a field both sides
changed is a real conflict:

- a field the round did not change takes the form's value (a live `figaro set critic.<field>`
  survives);
- a field only the round changed takes the round's value;
- a field both changed to different values keeps the **form's** value and is reported. A source
  recomputes its own fields every round, so a lost round-side change comes back next round, while a
  person's set would be lost for good.

With no base (a critic this process created) or nothing on the form, `mine` is written whole. A form
value that is not a usable critic (`{}`, null, nameless) is an error, never a set of deletions: merged
as one, an empty critic would "remove" every field and write `critic: {}`. `adoptWritten` brings the
caller's config in line with the critic just written, so a value the merge took from the form is not
mistaken for a round change by the next save of the same value; it decodes fresh, so a field the merge
dropped is really gone.

## Authority and trusted configuration

- `TrustedConfig` is ebac's trusted configuration, read once per process. An unreadable file fails
  **closed**: the default host only and no per-critic values, so no form value and no half-read config
  chooses a command or path.
- A critic's authority comes from the trusted config, else from ebac's own creation record
  (`<state>/authority/<form id>.json`, written only by `ebac add-*` and queue promote through
  `RegisterAuthority`). `applyAuthority` overlays it; with neither, the critic is marked `NoAuthority`
  (not run) and its write, approve and approval settings are cleared (fail closed).
- `RegisterAuthority` records a NEW critic's authority only from the explicit creation paths, never
  inferred from a form. It records the **least** authority (`model.CreationAuthority`: no write, no
  approve, no approval settings, never reviewer mode), because every seat can run `ebac add` through the
  sudo endpoint; anything more comes only from the trusted config. It never overwrites a record.
- `trusted.praxis_signature` signs every praxis comment (`praxis-check render`'s claim; the claim,
  status, split and done comments). One line, no control characters, else the config fails the load.
  Unset, comments are signed `figaro builder`, naming no one.
- On a GitHub cache register, a seat-writable `config.maintainer` that differs from the trusted
  maintainer, and any `scope`, `write_fields` or `approve_prs`, never widen what the cache writes or whom
  it wakes; `ebac ls` flags them like any ignored form value (`ghConfigIgnored`).
- A **declared** critic's PRs follow its registration (`critic.prs` in ebac's configuration), the one
  source of truth for declared PRs, decided from the form as read (`applyDeclaredPRs`): every PR on the
  form gets an origin (declared if the configuration names it, else seat); a declared-origin PR the
  configuration no longer names leaves; a declared PR missing from the form is added (again, if an
  earlier add was lost) unless a round recorded it closed (`Runtime.DeclaredClosed`); a seat's PRs stay.
  The round's save writes the critic and the record together.

## Runtime state kept on disk

Large runtime state is the core's to keep, read by nobody but its source, and does not belong on a form
every studier receives whole.

- **PR detail** (`prs_local.go`). A review critic's PR detail (every thread, review and comment, as
  identity and digest) is what the next round diffs against, and is large. The form keeps `prs.<pr>` as a
  head (`prHead`): identity, state, heads and counts, what a studier or the board reads. The digest tree
  (`formPR`) is `<Root>/runtime/<form>.prs.json`, written by `SaveRound` after its commit lands, so it is
  never ahead of the form. A failed write leaves it one round behind, and the next round repeats that
  round's events rather than missing them. `Snapshot` reads the tree from the file, else from the form's
  heads alone with `PRState.NoDetail`, which the differ
  re-baselines instead of reporting every thread as new. `WaitingOn` counts, per person, the unresolved
  threads of an open PR that wait on them: the PR author when someone else spoke last, else the thread's
  opener; empty when the thread holds nothing published.
- **Scout state** (`Runtime.Scout`: the cursor, every tracked PR's and issue's head and entry digest, ledger
  outbox marks) lives at `<Root>/runtime/<form>.scout.json`; **keel branches state** (`Runtime.KeelBranches`:
  every followed branch's head, commits, threads, paths and fact digests) at
  `<Root>/runtime/<form>.keel_branches.json`. `ReadForm` reads the file into `CriticForm.local` and `ebac()`
  overlays the runtime from it, while keys and snapshot stay the form's, so `Commit` still diffs the real
  form. `Commit` strips `system.ebac.runtime.scout` and `.keel_branches` from every write, whoever builds it
  (`stripLocal`), so no path can put the state back on a form. `SaveRound` writes the file after its commit
  lands, and only when the state is non-empty: a critic loaded without its file never wipes it.
  `writeLocal` replaces it atomically under a unique temp name so two writers never share one.
- **Order.** The file is written after the form, so it is never ahead of the entries the form holds. A
  crash in between leaves it behind, and a state that is behind only makes the scout rewrite an entry it
  already wrote. A failed write does not fail the round: the file stays behind or absent, and the worst case
  is one full re-read. An absent or unreadable file is an empty state, which the scout reads as a
  from-nothing pass; an unreadable file is said on `Warn`. A copy of the state still on the form is not
  read, and the next save removes it.
- **Refused state** (`<Root>/runtime/<form>.state-refused`). `SaveRound` leaves it when the critic's own
  state write is refused and removes it when one lands. `StateRefused` fails **closed**: a refusal held in
  this process's memory (its file could not be written), a marker that cannot be read, or one whose
  presence cannot be told (any `Stat` error but "does not exist") all read as refused. `MarkStateRefused`
  holds the record in memory first, so a marker the disk refuses (ENOSPC, read-only) still blocks minting in
  this process; the first refusal's time and the last alarm's survive a re-mark. `NoteAlarmed` records when
  the refusal was last alarmed (also in memory). `Children` is the children map as the refused saves held it
  (every child minted up to the refusal): the next round reuses a recorded id instead of minting it again,
  and the save that ends the refusal carries them all (`adoptRecorded`; an archived child is left where it
  is, and `holdsAll` counts archived children as held). `ClearStateRefused` ends the refusal, called only
  after a state write that carries every child minted since has landed (the poller's post-`landForms` save),
  never by the round's pre-mint save (`SaveRoundBeforeForms`, which never ends a refusal because the
  children it is about to mint are not in what it saved). A marker that cannot be removed keeps the refusal.
  A landed `SaveRound` ends a refusal.

## The inbox

The inbox is how comment text reaches a seat now that the form keeps no bodies: new and edited comments by
others, each cut at `model.InboxItemBytes` (the item names the rest: url, fetch, or the critic's
`inbox_fetch`), the newest `inboxItems` (20) kept and the oldest evicted past `inboxBytes` (8 KiB). It is
evicted, not replaced each round, so a seat that sleeps through a round still finds the item when it wakes.
The whole key reaches every new or catching-up studier, so it is kept small. `mergeInbox` adds fresh items,
cuts every item's text to the cap (held items too: a form written under a larger cut is cut on its first
round), and evicts the oldest; an evicted item leaves nothing behind.

A Teams item is written once and then immutable (to keep form churn down): a later `teams_edited` only
replaces body and cut and stamps `edited_at`, and only when the body changed; a `teams_deleted` removes the
item; a re-sent `teams_new` for an id already held changes nothing. Every unchanged leaf is then left out of
the write by the form diff. `itemEditable` lists the only fields of an existing item a write may change (a
Teams edit: body, its cut flag, `edited_at`); `guardItems` keeps every other field of an item already on the
form exactly as the form has it, in the keys a write sets (a new or removed item passes untouched), because
re-touching an old item's `at`, `url` or `kind` re-sends it to every studier.

## Posts

`prunePosts` drops finished posts whose receipt is older than `postKeep` (15 min), or that finished before
receipts carried `done_at`. A sent post kept for its receipt loses its body: the forge has it, and a reply
burst of full bodies fills the form. A post that ended unsent stays whole for `unsentKeep` (48 h), a held one for
`heldKeep` (30 days); what does not fit into `unsentBytes` (48 KiB), the newest first, loses its text and says so. Unfinished posts stay whole.

## The census

`Census` lists figaro **once** and reads the ebac forms worth reading, so everything a roster needs (critics,
broken critics, their snapshots, the ebacd heartbeat, role forms' holders) comes from one list and at most
one read per form. `Forms` are the ebac forms read, in list order: critic forms and every other ebac form that
is not a critic's child (the heartbeat, the roster, the queue).

A critic's child forms (`ebac-<critic>-<key>`, the GitHub cache's entities: hundreds) are skipped without a
read. The forms are read shortest name first, and a form that a critic already read names in its
`runtime.children` (and whose name extends that critic's form name) is never read. A form whose name extends
another candidate's (`name` plus `-`, `extendsACandidate`) waits until that candidate is read, so a child is
only read when no live critic claims it. `isClaimed` requires both that a read critic names the form in
`runtime.children` under a key **and** that the form carries exactly the name the core gives that child, so a
mistaken children entry cannot hide another critic's form.

A critic that cannot record its children re-mints them every round, leaving many orphan forms of one name
(`orphanOf`: a core-minted child, kind `ebac.child`, of a critic already read, carrying the name the core gives
that critic's children). The census reads the first form of a name, and when it proves to be a read critic's
child its same-name twins are never read; a critic name is unique, so twins are never two live critics. Other
twins (two forms named `ebac-queue`) are read in one batch.

`CriticsOf` are the census's usable critics by name (sorted). A form whose `critic` key is unusable is
`BrokenOf`'s, and a second form claiming a name is reported and skipped. `CensusReadCap`, when positive, is the
most forms one census may read; past it the census refuses before reading the batch that would cross it
(`ErrCensusOverCap`). It is zero (no cap) for ebacd and the operator's verbs, and `ebac queue promote` sets it.

`locate` finds critic `name`'s form as ebacd's roster names it: one endpoint request and one read instead of a
census. It answers nil, nil when there is no locator, the endpoint is down, the roster does not hold the name, or
the form it names no longer carries the critic (or is archived); the caller then lists figaro. The roster never
names a critic two forms claim, so a duplicate falls back to the census, which refuses with both ids. `Locate`
on the store is set by the CLI; ebacd never sets it (it would ask its own endpoint).

## Concurrency

`Store.mu` guards `formOf` and `loaded`: ebacd's scheduler runs several critics' rounds at once on one `Store`,
so they are touched only through helpers. `CommitFn`, when set, stands in for every `Commit` (the critic's state
saves and its child writes), so a test sees which write lands or is refused without a daemon.
