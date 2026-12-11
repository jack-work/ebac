# Keel

Package tree `plugins/keel`, plugin `ebac-keel`, which speaks `sdk/plugin` on stdin and stdout
([plugin-protocol.md](plugin-protocol.md)). It serves two sources for one keel repo: comment
threads (`keel-threads`, `keel/`) and work branches (`keel-branches`, `keelbranch/`). Scope
parsing is `sdk/cfg/keel`.

## Threads: `keel-threads`

`Source` translates one keel repo's comment threads into a critic's inbox and wakes the seat when
anyone but the seat comments. It reads through the read endpoint; the outbox
(`post.<id>`: replies, new threads on a file line, resolves) goes through the write endpoint.

- **Diff.** `keelDiff` compares a fetch with what was seen. The first round only records. A new
  comment, or an edit in an open thread, wakes the seat whoever signed it, unless it is exactly one of the
  seat's own nametags (`--self` and the seat's Figaro names). An edit in a resolved thread, a resolve and
  a reopen are recorded. The seat's own comments are never announced. `--waiting-on` filters nothing: it
  is a label the delivery line shows. `Seen` is rebuilt from the fetch, so it never outgrows it.
- **Fetch.** `Threads` returns every thread of the repo, path by path as keel places them (at the
  default branch's head). A body without the `paths` member is an error, never "no threads". `ThreadsAt` is the same at a
  revision (a branch head sha), **unplaced** (`place=0`: the threads as stored, anchors and resolved state
  as written, no blame, no loc): keel branches only count and resolve, and placing blames every threaded
  file at that sha, which is cold and slower than the client timeout. A keel that does not know `place=0`
  ignores it and places at the revision.
- **Writes.** `DefaultWriteSocket` is keel's write endpoint for ebac: POST a thread or a comment, PATCH a
  thread's resolved state, nothing else. Every write carries the writing seat's aria and role, which the
  endpoint stamps onto the comment. `sendPosts` takes the authorized posts as far as they go this round. The
  threads are read once, and a post whose marker is already on keel (a write that landed but was never
  acknowledged) is recovered, never sent twice.

### Scope

A scope trades completeness for size: rows (which threads, which inbox items) and columns (which keys
and fields) of a round reach the form. It is applied **after** the diff, so wake tiers, events and the seen
state are those of the full fetch whatever the scope drops. `resolveScope` is the scope in force and the error
to show on the form ("" when the keys are absent or valid). A valid scope becomes the last good one; a broken
one leaves the last good one in force (else everything is written).

### Reviews

A reviewer pool posts findings (new threads on the doc), the author answers (replies, resolves), and each
reviewer records a verdict on the critic's role form. The critic derives `review_state`.

    review              {"doc", "ref", "head", "reviewers", ...}        written by `ebac review` only (stamped)
    verdict.<role>      {"verdict", "ref", "rev", "at", "by_aria", "stamp"} written by `ebac verdict` only (stamped)
    review_state        written by the critic

A review is of a change: the doc at the head of the review's ref, `refs/heads/<name>`, `refs/scratch/<name>` or
`refs/dev/<name>`, at most 200 bytes, each segment a plain name (no `..`, `.lock`, `@{`, `~`, `^`, `:`, encoding or
trailing slash). The doc is a clean repo path with no comma, exactly as keel keys it (keel splits `path` on commas and
cleans each). Both are refused before any keel read. `ebac review --ref` stamps the ref and its head then; a verdict is stamped with the ref and the head it was
given at, and `ebac verdict` refuses a `--rev` that is not the ref's current head. A review key with no ref (older
state) is refused: `review_error` says to re-run `ebac review --ref`, and `review_state` is removed.

`review_state` is:

- `pass` only when the ref's current head is known, every required reviewer's verdict is pass at that head on that
  ref, and no thread on the doc is open;
- `changes` when any required reviewer says changes at the current head;
- else `waiting`, naming what is missing.

Required reviewers are `review.reviewers`, which must be named: no reviewers never passes.

`reviewRound` computes `review_state` from this round's facts only: the ref's head and the doc's threads read now
(a failed read gives `waiting` and `rev_checked` false; a push since a verdict makes it `stale`), and the core's verification of the review key and the
verdicts (`review_check`). Nothing is carried from earlier rounds, and the value is rewritten whenever the form's
differs: a hand-written `review_state` does not survive a round. `CheckKey` carries, from the core to the plugin,
the core's verification of the review key and of each named reviewer's verdict (a request key, never on the form):
the plugin never sees the stamp key, and the core's check fails closed (no key, or a figaro read error, gives a
check where nothing is valid). `RefHead` reads keel's threads at the ref for the doc (`threads?path=<doc>&place=0&rev=<ref>`, through the threads
route the keel endpoint already forwards): keel answers the ref's head as `rev` (a full lower-case 40 or 64 hex sha, else refused) and the
doc's threads; an unknown ref is keel's 404. It does not check that the doc exists at the head.

**Two sides, one review.** The review key lives on the author side's critic (`ebac review --critic N`), whose
seat or alert role is the author. A reviewer's critic names it with `--review-of N` (`ebac add-keel`, `ebac
set`): each round the core hands that critic N's review and verdict keys, checked against N, so the reviewer's
form carries the same `review_state`. The named critic must be a keel critic on the same repo, not itself, and not
itself reviewer-side, and once it holds a review, the reviewer critic's seat must hold one of that review's reviewer
roles (the holder, as `ebac verdict` requires; a fork does not count); otherwise the round reads no review and the
core logs why. `--review-of` refuses the same, and refuses a critic that holds no review yet.

**The delivery line.** Every keel wake opens with one line: the critic, the repo, whom it waits on (`--waiting-on`), the doc, the ref and its head read
that round (or "head unknown", and then the doc's open threads are unknown too), the open threads on the doc and on the watched paths (ids when five or fewer), and
`review_state` with what keeps it from pass. A line follows the events with the woken side's next step: the author
answers every thread with `kc reply` as the critic's own alias; a reviewer verifies FIXED, resolves, and records
`ebac verdict --critic N --role R --rev <the head read>`, R being a reviewer role its seat holds (the core hands
them as `review_check.seat_holds`). A seat that holds none, or a reviewer critic whose `--review-of` is not followed
(`review_check.link` says why), is told so and to re-lease a reviewer seat or answer the author by message; no role
is named. The facts ride in the critic's runtime
(`runtime.keel.open`, `runtime.keel.review`), since the brief is a separate plugin exec.

## Branches: `keel-branches`

`keelbranch` is one keel repo's `work/<owner>/<topic>` branches, **one child form per branch**, holding the
branch's facts: head, base, merge base, diff stat, changed files, commits, review threads (open and resolved,
`path+line@sha`) and each reviewer's last verdict with the head it read.

- The branch's builder holds its form (`target-aria`) and owns `code_ready` and `ready` on it. Keel CI owns
  `pr_url` and `pr_number`. The plugin never writes those (the core refuses them) and reads `code_ready` through
  the core.
- A pass reads the refs and the repo's threads (two calls when nothing moved), plus span and log for each branch
  whose head moved. It wakes a branch form's holder on a new comment in the branch's threads, and pings the
  reviewer when `code_ready` turns true and on each new head once it is set.
- On its own role form it keeps the registry (key `branches`: branch to child form) and the branches it could not
  follow (key `overflow`).
- The branch reads (refs, span, log) go through ebac's endpoint with keel-lanes' allowlist, or over HTTPS with a read
  token.

### Which branches' threads to read

Reads must not stack past the plugin's timeout.

- **Due:** a branch a feed event touches (a thread of its own, or a path it changes), a branch whose head moved, and
  new branches. Due branches are read first, longest due first. `MaxThreadReads` bounds a pass's `threads?rev` reads of
  due branches (the default of the critic's `keel_branches.max_thread_reads`); branches due beyond it wait, oldest first,
  for later passes.
- **Sweep:** a backstop for a missed event. It never makes a branch due: it only fills the reads left over, oldest read
  first, with a branch last read at least `SweepEvery` passes ago, so it cannot grow a backlog the cap never drains.
  `SweepReads` bounds the sweep's reads in the slots the due ones leave (`keel_branches.sweep_reads`).

## Where the state lives

A keel-branches critic's state (`Runtime.KeelBranches`) is kept on disk, not on the form
([form-state.md](form-state.md)). The core reads each child's holder-owned keys and holder for the plugin
(`poll`'s `readOwned`), and the round writes child forms through `Reply.Forms` ([poll.md](poll.md)).
