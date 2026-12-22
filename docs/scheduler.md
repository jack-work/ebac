# The scheduler, budget and write-on-change wakes

`ebacd` is one long-running process that runs every live critic's round at its interval (it replaces one systemd timer
per critic). The pieces: `internal/sched` (the schedule), `internal/budget` (what is spent on a shared credential),
`internal/wake` (write-on-change follows), `internal/callpace` (one-shot verbs). The round itself is in [poll.md](poll.md).

## Schedule

- Each round first **reserves** its estimated spend on the critic's credential from the budget ledger. A short bucket defers
  the round to the bucket's refill time. A bounded pool (`DefaultPool`, 4) runs the rounds, a critic never runs twice at once, and a round past
  its deadline (`DefaultRoundTimeout`, 10 min) gives its pool slot back: the critic is marked hung and stays out of the schedule until the round returns. The critic set is re-read every `DefaultListEvery` (1 min), so a new critic
  starts within that and a removed one stops.
- `Credential` is the one place that knows which upstream credential a critic spends. The budget is per credential because the
  upstream's quota is per account; "" is unmetered.
- `sync` makes the entries the live critic set: new critics are due within the start spread, removed, stopped or archived
  ones leave, and a changed interval or class takes effect at the next round.
- `firstDue` is when a critic newly seen (at start, or newly added) runs first: one interval after its last round if that is
  still ahead, so a restart keeps its cadence. An **overdue** critic (never polled, or its interval passed while ebacd was
  down) runs at a jittered moment within one interval, at most `MaxOverdueSpread` (5 min), so the overdue rounds spread out
  and an hourly critic does not lose another hour to a restart. A critic whose last round failed (its last success is older than
  its last poll) is overdue at start; one whose plugin never records a success is not judged. The budget still defers a round
  whose bucket is short.
- A full round that fails is due again after `ErrorRetry` (5 min), doubling with each failure in a row up to the interval, and
  back to the interval on a success. So a stop that counts failures in a row comes sooner for a critic with an interval over
  5 min: a keel critic is stopped after three "gone" answers, about 15 min for an hourly one, not two hours.
- `ebac show` prints a critic's next due from ebacd's live schedule, over its roster endpoint.
- `ends` enforces every critic's end before it is scheduled: a critic whose end is reached is ended (and leaves the schedule),
  one ended earlier whose forms are not all gone has its kills retried, and an expiry inside the warning window is announced
  once. A critic whose round is running is left for the next listing. `End` ends a critic for a reason, or retries the kills of
  one already ended (reason ""); `Warn` sends the advance warning of an expiry; nil means ends are not enforced.
- `Follow` is a with-role critic's role now (`fleet.FollowRole`): followed along `moved-to` when absorbed, retired when gone; an
  error means unknown, and nothing ends. `Repoint` moves every address of an absorbed role on that critic to the absorbing role.
- `Watch` is told every critic listing (`wake.Watcher.Sync`) and must not block: the follows run off the tick. nil means no
  write-on-change.

## Write-on-change wakes

A seat changing an entity form of a GitHub-cache critic gets its write within seconds, with reads keeping their cadence.

- `wake.Watcher` keeps one follow per entity form of every github-cache critic (figaro follow on the form's hub: every committed
  patch arrives as a delta push). A delta touching a write field (`model.GHCacheWakes`) is reported to `Wake`. The watcher keeps
  **no deadlines**: the scheduler alone decides when a reported entity is written. `Moved` reports that the cache's own read keys
  (`gh`, `parsed`) of an entity key changed, which is how ebacd wakes the critics driven by this cache.
- `Sync` makes the follows match the critics' entity forms: a new child is followed, a retired one or a stopped critic's dropped
  (its connection closed), a dropped follow followed again. It never blocks on a dial: follows are dialled in the background, at
  most `Parallel` at once, and a refused one is retried at the next listing. It is called on every critic listing. `Paths` are the
  dot paths a form patch changes, in order, down to the deepest object level named.
- `Scheduler.Wake` reports that a seat changed a critic's entity key now. Its write is due `WakeDelay` (1 s) later, and never
  sooner than `WakeGap` (5 s) after a round last took the key, so one burst rides one write and one entity is written at most once
  per 5 s. A key already pending keeps its deadline (the change rides that write, which reads the form when it runs). A key taken by
  a running round is pending again, since the round may have read the form before this change. A critic unknown to the schedule is
  ignored.
- `take` removes the keys a round starting now takes. A due **cadence** round is a full round and writes every pending change too, so
  it takes every pending key; otherwise only the wake is due, a write-only round taking only the due keys, and the cadence (`Next`)
  does not move for it. Each taken key's last write is now.
- `wakeEst` is a write-only round's reservation: one unit per limit (a fresh read before the write and the write itself), never the
  cadence round's estimate.

## Budget

`internal/budget` meters what ebac spends on a shared credential (GitHub's GraphQL points and REST calls are per **account**, not per
critic). There is one token bucket per (credential, limit). A round reserves its estimate before it runs and settles what it actually
spent afterwards. When the account-wide remaining count reported by the upstream falls below `Floor`, every reservation on that
credential waits for the reset, inside its share or not (0: no floor).

The limits are `budget.credentials` in ebacd's configuration, keyed `github:<host>`. The built-in ones (GraphQL 40 an hour,
burst 10, floor 1000; REST 600 an hour, burst 60) apply to the configured forge host only when that file does not exist, so a
file written to name the forge host sets its `budget` too, or its rounds are unmetered. The error for a missing forge host prints
such a file, limits included, when there is none.

- Classes decide who waits when a bucket is short: `WakeCritical`, `Scan`, `Backfill`. `WakeShare` (default `DefaultWakeShare`, 0.2) is
  the fraction of each limit (rate and burst) set aside as the wake pool: only wake-critical rounds draw on it, so no scan or backfill
  debt can defer them. `Keep` is the fraction of the shared pool's burst a class may not spend into (default: wake 0, scan 0.2,
  backfill 0.5).
- `Reserve` asks for an estimate (by limit name) on a credential for a round of a class. It returns a `Grant`, or the time to ask again.
  An unmetered credential, or a limit the credential does not meter, is always granted. A wake-critical round that fits the wake pool
  draws on it first, otherwise on the shared pool down to zero, and waits only for whichever pool fills first. Scan and backfill draw
  only on the shared pool and leave their keep share of it. An estimate above the shared pool's burst asks only for that burst, so a
  large round is not starved forever.
- `Settle` charges a granted round what it really spent: the difference from its estimate goes back to (or comes out of) the bucket,
  which may go below zero (a debt the refill pays before anything else is granted). The upstream's remaining and reset are recorded for
  the floor.
- The ledger persists to one JSON file, written atomically (temp file and rename), so a restart resumes from the levels it left. `Open`
  of a missing file starts every bucket full; an **unreadable** one starts every bucket empty, because a torn ledger must not hand out a
  burst it may already have spent. A failed save is not fatal: the next one retries, and a restart from an older ledger only errs toward
  more tokens by the unsaved spend of the last few rounds.

## One-shot verbs

`internal/callpace` paces the GraphQL calls of one-shot ebac verbs run by seats (the operator wrapper's `--caller` calls) against one budget
shared by every such process: at most `Limit` (30) points in any `Window` (5 min). A call over budget **waits** for the window to free; it
never fails. The budget is a small JSON file under ebac's state root, read and written under flock, so concurrent verbs share it.
