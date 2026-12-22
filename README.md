# ebac

Snapshot GitHub pull requests into figaro forms, compute the delta, and wake a
seat only when the delta earns it.

```
GitHub ──poll──▶ snapshot (on disk, full)  ──diff──▶ delta ──▶ role form ──▶ figaro seat
                                                                  ▲
                                      ebacd: one scheduler, one budget per credential
```

## The three decisions everything else follows from

**1. The form is a mailbox, not a database.** Measured 2026-08-26, against
docs that claim otherwise:

- A studied form is **not** re-sent whole on each change. A `study:@x` block
  carries only the keys that moved. (Changing a 28-char key cost +110
  cache-write tokens while an untouched 20 KB key sat in the same form;
  changing that 20 KB key cost +2139.)
- Each value **is** truncated, at **2046 characters**, with a trailing `…`.
  Boundary measured exactly: 2046 visible, 2047 elided.

So bodies stay in `snapshots/<critic>.json` — but because of **data loss**, not
token cost. That is acceptable because it is detectable: a cut string ends in
`…`, and a cut object is unbalanced and unparseable. Every seat's `harness`
contract says to re-read with `figaro form <id> -j` on either sign.

**2. The critic form *is* the role.** One form per critic, carrying both the
state and `target-aria`. Succession is `ebac cast --critic W --aria <new>`;
because `target-aria` resolves late and per call, the next heartbeat lands on
the successor and the timer never learns anything changed.

**3. Silence is the default.** An event must reach tier 1 to cost a turn.
Bots, your own comments, resolutions by others and pushes to PRs with no
outstanding feedback are recorded and never delivered.

## Quick start

```sh
go install ./...
ebac init                                    # ebacd.service (+ reconcile, queue)
systemctl --user enable --now ebacd.service

ebac add --name widget --repo acme/widget --author @me --arm=false \
    --mode develop --mint --outfit sonnet --issue-repo acme/widget

ebac poll --critic widget --dry-run           # reconcile, persist, alert nobody
ebac resume --critic widget                   # ebacd schedules it within a minute
```

Dry-run first, always. It performs the full round and persists observed state
but never invokes figaro, so the **first armed round is quiet instead of an
avalanche**.

## Grouping

A critic holds one PR or many; a role covers exactly one critic. Group PRs that
one seat should reason about together:

```sh
ebac add --name widget-core   --pr .../pull/6622 --pr .../pull/6640 --mint
ebac add --name widget-churn  --repo acme/widget --author @me --mint
```

`--repo` makes the set live: any new matching PR joins on its next round, and
one that leaves the filter is retained until it closes — a PR does not stop
mattering because a label moved.

## The fleet view

`ebac roster --sync` rebuilds a second form, `ebac-roster`, holding every
active critic with its seat, health and counts. Cast an overseer into it and
that aria critics the whole fleet:

```sh
ebac roster --sync --mint
```

The roster is rebuilt wholesale by one writer, never patched per-critic:
concurrent pollers appending rows to a shared form is a lost-update bug waiting
for a busy afternoon.

## Modes

| Mode | The seat's charge |
|---|---|
| `review` | Read the delta, tell the operator only what matters, ack, stay quiet. |
| `develop` | Treat every delta as a claim to be falsified: hunt false positives, **false absences**, and mistiering; make one focused improvement with a test; file harness defects with `ebac issue`. |
| `reviewer` | Review someone else's PR: check out the head, verify before suggesting, post one terse review per head, never block. Every push wakes it. |

Both modes are **read-only on the pull requests by default**. The brief says so in
its own section, because an agent with GitHub credentials and a vague charge will
eventually decide that commenting would be helpful.

## Reviewer

```sh
ebac add --name N --mode reviewer --pr URL --mint \
    [--approve] [--clone ~/src/repo --worktree-root ~/wt] [--notes skill://repo-review]
```

`--approve` lets the seat approve PRs it did not author, unless it verified a
correctness, security or data-loss defect. Request-changes, push, merge and
close stay out of reach. Every review ends with the signature at
`$EBAC_SIGNATURE`, else `$XDG_CONFIG_HOME/ebac/signature`; reviewer mode
refuses to start without one. `--notes` points at repo-specific guidance, so
ebac itself stays repo-agnostic.

## Write

A critic can be granted authority to act on *its own* PRs:

```
ebac add --name N --pr URL --write        # at creation
ebac set-write --critic N --on | --off    # afterwards, takes effect next round
```

This is **per-critic and opt-in**, never a fleet default. A global flip would
authorize every critic on every PR it watches, which is exactly the failure the
read-only brief prevents; granting it one critic at a time keeps the decision
named and reviewable (`ebac ls` renders the mode as `review+w`).

Write covers **reply to threads, comment, and push to the head branch**. It does
not cover **approve, merge or close** — those stay unreachable in both modes,
because they are irreversible and a seat that can merge its own work has no
reviewer. PRs outside the critic remain read-only regardless.

Use it when the seat is the author and is expected to answer its own review
feedback. Leave it off for observation.

A write-enabled brief carries an extra `HOW TO ACT` section: converge rather
than churn, validate every finding at the head before accepting it, reject
tangential asks with a reason, cite individual threads, ask reviewers for a
line budget, keep rationale out of the source, and never claim an unrun test.
A seat with write and a vague charge answers every finding with a commit,
which draws another review; the section exists to stop that loop.

It also carries `SET THE PROTOCOL EARLY`: state a line budget with its reason,
list what is out of scope, number the open questions, freeze the code while
they are open, and keep one linked thread. Reviewers calibrate to what you give
them, so a PR that opens with a wall of rationale gets walls back. When a
reviewer ignores the terms, the brief tells the seat to say so once, warmly,
leading with what the review got right. The goal is the same eyes and fewer
words, never fewer findings.

## Stopping and archival

```
--ttl 7d              wall-clock deadline
--max-rounds 500      hard round cap
--archive-grace 6h    keep polling after the last PR closes
--no-archive          never retire automatically
ebac stop --critic W --reason "..."
```

When every PR is closed or merged and the grace elapses, ebac sends the seat
one closing notice, stops scheduling it, and moves the critic plus its final
snapshot into `archive/<name>-<stamp>/`. **The evidence outlives the critic**: a
reaped monitor that leaves no corpse cannot be audited afterwards.

## Robustness properties, and the incident behind each

**Wake idempotency (system of record).** The critic's figaro role form is the system of record: a round's snapshot, round counter, outbox receipts and pending events commit as ONE version-checked patch (`form.Store.SaveRound` / `Commit`), so a lost or doubled trigger costs latency only (the next round recomputes the same delta). The wake itself does NOT commit with that patch: `figaro send` runs first and a second patch then clears `pending_events`, so a crash between the two re-sends the wake (at-least-once); the seat's ack is a separate mark (`read.<critic>`, `ebac ack`), not the cursor; after 5 failed sends (`maxRetries`) the batch is DROPPED with `last_error`, not kept; and the on-disk side state (`runtime/<form>.scout.json`, the PR detail file) is written after the form patch, not with it, so a crash between costs a re-read and may repeat events.


- **A partial scan never infers a deletion.** One failed page marks the
  snapshot incomplete and the differ suppresses every removal, reporting the
  suppression as a distinct result. "The instrument could not see" and "nothing
  was there" must never render identically.
- **Observation and delivery are separate ledgers.** The snapshot advances even
  when a send fails; the undelivered events accumulate as a debt, deduplicated
  and capped. Conflating them re-reports every event on every failed round.
- **The debt is persisted before figaro is invoked.** A crash mid-alert is
  recoverable; the batch clears only on a confirmed send. Five retries, 30s
  doubling to a 30m cap.
- **`gh` is resolved from `PATH` at run time, never pinned.** The package
  wraps the binary with `gh` and `git` on `PATH`; a pinned store path dies at
  the next garbage collection.
- **The forge host comes from the PR URL.** `--host` / `EBAC_HOST` only apply
  to `owner/repo#N` refs and `--repo` discovery; one critic polls one forge.
- **Edits are caught by body digest, not timestamp.** Some edits do not move
  `updatedAt`.
- **Form keys are top-level and written whole.** `Figaro.SetJSON` refuses a
  dotted key. See below.
- **Adoption does not detonate.** A PR joining a critic with thirty standing
  threads produces one wake event, not thirty.
- **`--all` polls sequentially** and returns the first error while continuing;
  one broken critic does not stop the others.

### The figaro form hazard this tool is built around

Measured on this box, 2026-08-25, and not documented anywhere:

```sh
figaro set --id $F k '{"a":1}'   # k = {"a":1}
figaro set --id $F k.a 2         # → {"k":{"a":1}, "k.a":2}   ← a FLAT decoy
figaro unset --id $F k.a         # reports success, removes the DECOY
```

A dotted path nests correctly only when no prefix of it already holds a value.
Write a subtree as a JSON literal and every later dotted write into it lands as
a flat sibling that shadows nothing; overwrite a dotted-built subtree with a
literal and the old leaves are orphaned into flat garbage the same way.

ebac therefore writes **top-level keys only, always to a complete value**,
and anything a seat writes back is one complete value (`read`, reached
through `ebac ack`).

## Plugins

Each upstream is a separate executable next to `ebac` (one Nix output; never found via PATH,
`EBAC_PLUGIN_DIR` overrides it for tests):

| Plugin | Sources |
|---|---|
| `ebac-gh` | `github-pr` (review, outbox posts), `github-author` |
| `ebac-keel` | `keel-threads` |
| `ebac-tomb` | `teams-chat` |
| `ebac-bandhub` | `band-hub` (the hub mirror, no seat) |
| `ebac-roster` | `aria-roster` (roles, holders, deputies, live fork counts per role from the aria store; no seat) |

Protocol (`sdk/plugin`): one exec per op, one JSON request on stdin, one JSON reply on
stdout, stderr to the journal; 120 s timeout, 8 MiB reply cap; a crash, timeout or bad reply is a
failed round. Ops: `round` (fetch and diff: events, inbox items, source form keys, gone markers,
the critic's source fields and snapshot), `post` (posts the core has already authorized), `brief`
(the wake text). The core owns everything figaro: the role form, trigger rules, pending events,
delivery, lease, archival and the schedule (ebacd).

**Sandbox.** Each plugin execs under bubblewrap (path fixed at build time,
`-X github.com/jack-work/ebac/internal/pluginrun.BwrapPath=...`, never PATH): own user, pid and mount
namespaces, no capabilities, no nested user namespaces, host network. Of the core uid's grants it
sees only what it needs; the others are empty tmpfs dirs. The figaro socket is hidden from all.

| Plugin | Sees |
|---|---|
| `ebac-gh`, `ebac-tomb` | band-cred socket, token cache |
| `ebac-keel` | keel endpoint |
| `ebac-bandhub` | band-hub socket (default or the critic's), band-cred socket, token cache |
| `ebac-roster` | nothing: the core reads the aria store and passes it on stdin |

A build without `BwrapPath` refuses to run plugins unless `EBAC_PLUGIN_SANDBOX=off`.

**Form keys.** A plugin may set or unset only its source's keys (`poll.SourceKeys`: author
`authored`, `filter_error`; keel `threads`, `blind`, `scope_error`; teams `blind`; band-hub `queues`, `nodes`, `dupes`,
`updated` (and unset of the dropped `live`); roster `role:<name>`, `forks` (and unset of the dropped `updated`); PR review none; `*` matches one segment without dots). A reply naming any other key (`target-aria`, `trigger`, ...) is
refused whole and the round fails with the key and plugin named. A source may also READ holder-edited
keys, handed to it as `Request.Keys` (`model.SourceReads`): the author watch's relevance filter `paths`
(globs; `**` spans directories, a glob also matches any directory above a file) and `title_match` (Go
regexp). A PR is tracked when its title matches OR a changed file does (files listed once per head);
neither key tracks all. An untracked PR never wakes and leaves only its number and head in the skip
list; a bad value keeps the last good filter and says why in `filter_error`.

The keel watch reads its **scope** (`ebac add-keel` or `ebac set --critic N` flags `--threads`, `--inbox`,
`--mirror`, stored as these keys; `figaro set` works too): `threads_scope` `all` | `changed` (key `threads`
lists only the threads with news in the latest round that had any), `inbox_scope` `all` | `heads` (a
thread's first comment only) | `last:N` (the N newest of a round's comments per thread), and `mirror`
(`KEY` or `KEY.FIELD` of `threads` and `inbox`; an unnamed key is not written; inbox `kind`, `by`, `at`
stay). Absent keys write everything, as before. A scope cuts only what is written: events, wake tiers and
the seen state come from the full fetch. `changed` and `last:N` trade completeness for size: a seat that
slept through a round sees only the latest round's rows, so its wake brief names the full view (the
threads fetch). A bad value keeps the last good scope and says why in `scope_error`.

The keel watch's **who and where** are `--waiting-on`, `--self` and `--paths` (`ebac add-keel`, and
`ebac set --critic N` on a live critic, replacing what it held). `--waiting-on` and `--self` are keel's
nametags exactly as `/threads` shows them (`admin ⟩ admin`, `Reviewer ⟩ admin`). Every comment not signed
exactly with one of the seat's own nametags wakes it, whatever alias it carries: `--waiting-on` is a label
the wake's delivery line shows, never a filter, and `--self` silences the seat's own. A bare name matches no
comment, so it would never silence the seat's own, and both verbs refuse it; a critic that already holds one
shows it in `ebac show` and in `ebac ls` health. `--paths` are `path.Match` globs
on the file path (`*` is one segment, so `*/*/*/widget-design*.md` takes every revision of a dated
note) and `dir/**` for a subtree; `**` anywhere else matches nothing and is refused. A feed critic
(`--feed`, the default) records the threads once and then reads only feed events, so `ebac show` gives
its cursor and the threads on its form instead of seen counts; a threads critic (`--feed=false`) keeps them.

**Keel posting and reviews.** A keel critic with write on carries an outbox. `ebac set-write` cannot turn it on: four
keys of the critic's trusted authority do (`trusted.critics.<form id>.authority` in ebac's `config.json`): `write`,
`keel_repo` (the one repo it writes), `keel_writers` (the roles that may write through it, `*` for any role the writer
holds) and `keel_paths` (the paths whose threads it may open, answer or resolve; empty: every path). Without `keel_repo` and `keel_writers`
it writes nothing. `ebac post` stamps each post, and the flush refuses one that was written or edited on the form by
hand. The outbox works like a PR critic's: `post.<id>` with `reply_to` (a reply), `path` + `line` (a new thread at the default branch's revision of that
line; `rev` anchors it on a diff instead) and `resolve`. The operator wrapper passes the seat's aria as the first
argument (`--caller=<aria>`, the only place ebac reads it). `ebac post` makes that caller the writer (`by_aria`),
requires `--by-role` to be a role the caller holds (the holder of the one live role form of that name, or a live
fork of it, walking through reaped ancestors; a name carried by two live forms is refused) and records the form (`by_role_form`); the flush re-checks
caller and form right before sending (a figaro read failure only delays). keel's write endpoint stamps each comment
`<account> via Figaro <aria8> (<role>)`. `ebac review --critic N --doc D --ref REF --reviewers R[,R] --author-role A` (only the
author role's side) sets a review of a change: the doc at the head of REF (`refs/heads/<name>`,
`refs/scratch/<name>` or `refs/dev/<name>`); `ebac verdict --critic N --role R --verdict pass|changes|comment --rev <head sha>`
(the reviewer role's holder only, at the ref's current head read from keel, never the author side) records
a verdict bound to the ref and that head. Both are stamped with an HMAC key only ebac's core reads (plugins never see it); every round the core
verifies the review key and each verdict (stamp, repo, ref, doc, the role's current form AND current holder) and the
plugin recomputes `review_state` from that, the ref's head and the doc's threads read that round: pass only when
every named reviewer's verdict counts at the ref's current head and no thread on the doc is open, so a push to the
ref makes every earlier verdict stale. A review with no ref is refused. Anything
unreadable is never pass, and a hand-written `review_state` is overwritten on the next round. A reviewer's own
keel critic follows the review with `--review-of N`, and every keel wake opens with a delivery line naming the
critic, whom it waits on, doc, ref, head, open threads and `review_state`, then the woken side's next step (docs/keel.md).

**Trust limit: `review_state` is ADVISORY, not a gate,** until figaro attests who wrote a form patch. Known
bypasses: (1) the caller is an unattested claim: the wrapper passes FIGARO_ARIA, which each seat sets for itself,
and every seat reaches ebac as the same uid, so a seat can name another aria (the holder) by setting FIGARO_ARIA
or by running ebac outside the wrapper; (2) a seat can `figaro cast` itself into a role
and act as its holder while it holds it (a verdict stops counting once the holder changes); (3) the author side
can re-run `ebac review` and change the reviewers (each review key records who set it); (4) a role can change
hands between the flush's check and the write; (5) between rounds the form shows whatever was last written
(a hand edit lasts until the next round, about a minute); (6) a seat with ebac's uid or root can read the stamp
key, so where seats share ebac's uid the stamp on a keel post stops a stray edit, not a seat that means to forge one; (7) DENIAL, by design: any seat can mint a second live form with a role's name, and that role then resolves to
nothing (ambiguous, refused) for posts, reviews and verdicts until the extra form is gone; ebac fails closed rather
than guess which form is the role; (8) "fork of the holder" follows the listing's `parent`, which is the DRAWN
tree, not fork lineage: a promote or a succession re-draw changes who counts as a fork, so a succeeded
predecessor drawn under its successor still passes the post check for the successor's roles, and a true fork of
the author drawn above it reads as independent. Verdicts are unaffected (they need the exact holder).

## Layout

| Path | What |
|---|---|
| `authority/<form id>.json` | the creation record of a critic's authority (least authority; see docs/form-state.md) |
| `cost/<critic>/<day>.jsonl` | the cost of each round |
| `locks/<name>.lock` | one critic's round lock |
| `runtime/<form>.prs.json` | a review critic's PR detail (threads, reviews, comments as digests): the diff input; the form keeps per-PR heads and counts |
| `archive/<name>-<stamp>/` | retired critic plus its final snapshot |

Root is `$EBAC_STATE`, else `$XDG_STATE_HOME/ebac`.

Design notes per subsystem (the GitHub cache, the poll round, form state, the plugin protocol, and more) are in
[docs/](docs/README.md).

## Prior art

`prangl` (the Windows fleet, documented under `skills/angl/prangl/`) solved
this once already. Its reconciliation lifecycle, its retry policy, its
never-infer-deletions-from-a-partial-scan rule, and its scope discipline
(review comments and thread resolution only — not CI, not merge state, not
staleness) are all reused deliberately.
