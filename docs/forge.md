# The forge client

`sdk/forge` is how every ebac plugin reaches GitHub (and GitHub Enterprise). It is built around the
authenticated `gh` CLI plus a short-lived credential, and around one constraint: GraphQL points are charged
per **call** (minimum 1), not per node, and every `gh` caller on the account shares one 5000 points an hour
bucket. So every read is one aliased query for many PRs, and every query asks `rateLimit{cost remaining
resetAt}` so a round can log and settle what it spent.

## Why `gh`

GitHub access goes through the `gh` CLI rather than a token this process holds:

- GHE authentication is already solved by `gh auth login --hostname`, including SSO and token refresh, and
  nothing here has to store a secret.
- The alternative (webhooks) needs repo admin and a reachable receiver.

Every call runs with a token minted for the **current** `Host` (a poller retargets `Host` per critic, so the
credential is chosen per call, not at construction). `NoCred` is the test seam for a fake `gh`. `GH.run` sets
`GH_HOST` and the token in the child's environment wholesale. `CredHost` is the host a PR reference
without one (`owner/repo#N`) resolves to and the only one the credential goes to: the first of
`trusted.forge_hosts` in ebac's `config.json` that is not `github.com` and is not read anonymously. There is no
built-in host. With none configured, a call that needs the credential fails before anything is sent and its error
names the line to add (`ebac config missing` prints the same, with no daemon running); github.com read anonymously, keel and Teams need none.

## Credentials

ebac holds no login of its own. Every `gh` call gets a short-lived access token minted by band-cred, which
keeps the refresh token and audits each mint. The token lives in this process's memory and in the one child it
is handed to; it is never written to a log, put in argv, or put on a form.

- `Cred` is one band-cred credential. `Socket`, when set, is band-cred's principal socket for ebac: the token
  is minted by HTTP over it (`GET /cred/<name>`, a 200 carrying `{"name","token","expires_at"}`, anything else
  `{"error",...}`) and `Bin` is unused. The socket is the identity; band-cred ignores any template there.
  `NewCred` fills it from `EBAC_BAND_CRED_SOCKET`. A 200 body is never echoed (it holds the token); an error
  body is.
- `Reuse` bounds how long one token serves this process. band-cred caches until 10 minutes before expiry, so
  asking again is cheap; ebac runs one round per process, so in practice this is one mint per round.
- **Cross-process cache.** A socket-minted token is kept until `cacheMargin` (5 min) before its expiry in a mode
  0600 file in the runtime dir (tmpfs, uid ebac only, gone at reboot), never on persistent disk. Without it,
  one mint per round kept band-cred's audit stream from ever going quiet.
- `logUse` names, per round, which token a call used. band-cred audits only mints, so a cached use is visible only
  here. A token is identified by a 12-hex SHA-256 fingerprint (never the token) and its expiry. It logs only with
  `EBAC_RPC_AUDIT=1` (ebac's units), so an operator's CLI stays quiet.

## Cost control

- **Aliased reads.** `FetchPRs` reads every PR in `refs`, `PRBatch` (10) or the round's smaller batch to a query,
  then each later page of the PRs that have one in one more aliased query. Reviews and review threads are both
  paginated with their own cursor, and the caller honours each `hasNextPage` or marks the snapshot incomplete: a
  returned `PRState` carries `Complete=false` if any page was left unread, which forbids the differ from inferring
  deletions for it. More than 100 top-level comments also mark the scan partial rather than silently truncate,
  which would make an unread comment look deleted next round. `sts[i]` is nil exactly when `errs[i]` is set.
  `applyPage` folds a page into the state; once the reviews cursor is exhausted, later pages repeat its last empty
  page, harmlessly.
- **Probes.** `ProbePRs` reads the cheap fingerprint of every PR in `refs` (`ProbeBatch` 50 to a query; one point
  for a critic's whole set). `probeSel` is what moves when anything a critic diffs moves: an edited PR comment
  moves its `updatedAt` and an edited review body its `lastEditedAt`. An edited review-**thread** comment moves
  nothing here, so `ReviewCommentEdited` finds those, one REST call per PR at 0 GraphQL points asking for at most
  one row, per PR rather than repository-wide (a busy repository changes hundreds of review comments an hour and
  overflows any page cap). `fingerprint` is a digest of a probe answer's fields with its thread list in a stable
  order.
- **Ls-refs.** `PullHeads` reads `refs/pull/<n>/head` of each PR over git smart HTTP (protocol v2 ls-refs, one
  ref-prefix per PR): head shas at no GraphQL quota. On a `*.ghe.com` host it asks `api.<host>`, the one GHE host
  the egress proxy passes, which serves git-upload-pack too. A PR missing from the answer is absent from the map.
- **Branch tips.** `BranchTips` is the sha each branch points at ("" when gone), in one aliased query per 100
  branches (1 point), not one REST call a branch.
- **Author lists.** `ListAuthoredPRs` lists one author's PRs in a repo by **state**, not by recency: every OPEN PR
  updated since a time, plus every PR closed or merged since `closedSince`. Membership then changes only on a real
  transition; a window of the N most recently updated PRs would drop a quiet open PR whenever N others moved and re-add
  it on its next update. Both searches ride one aliased query (one point), deduplicated by PR, at most
  `AuthorListLimit` (200) each.
- **PR files.** `PRFiles` lists every file a pull request changes, read by explicit page number on the `repos/`
  path, never `gh api --paginate`: on GHE that follows `Link rel=next` to `/repositories/<id>/...` and answers 403,
  so a PR of more than 100 files would fail. A page is tried `prFilesTries` (3) times; a page still unread, or more
  than `prFilesMaxPages` (30) full pages, is an error and no list at all, never a partial one (a path filter judging
  part of a PR's files would judge it wrongly).
- **Process total.** One process can build many `GH` values (one per host or helper), and what it costs the shared
  pool is their sum. Every charge a `GH` books is booked in the process total too (`chargeProcess`: all calls, and
  GraphQL calls and points; remaining below 0 leaves the last answer in place). `Pacer.Wait` spaces this process's
  GraphQL calls against a budget shared with other processes: it blocks until one more call fits, reserves the least
  a call costs (one point), and fails only when its context ends; `Settle` books what the call cost beyond the
  reservation once GitHub has said.
- **Writes.** `WriteGap` spaces content-creating calls, as GitHub asks: serially, a second apart (a burst of thread
  replies once left one of them opening a review that never submitted). `Mutate` runs one GraphQL mutation with
  string variables (`-f name=value`, so a body never needs escaping) and returns its data. Any error GitHub returns
  beside the data is an error naming the first (type and message): a write is all or nothing. A mutation cannot ask
  `rateLimit`, so it counts as one call of one point.

## Batches that shrink

GHE cuts a GraphQL reply at about 10 s (measured 10.4 to 11.4 s: a 200 with a 15 byte body), so batches are sized to
answer well inside it.

- `SlowReply` (5 s) is the reply time past which the next round's batch of that read is halved. `readKind` keeps a full
  read (`FetchPRs`) and a probe (`ProbePRs`) apart, so a slow probe shrinks the probe and a slow full read the full read.
  `SetPRBatch` and `SetProbeBatch` set the sizes a critic carried from its last round (`n <= 0` or past the cap is the
  cap). `NextPRBatch` and `NextProbeBatch` are the sizes the next round should read with: half this round's (at least 1)
  when a reply of that read took longer than `SlowReply`, else one step more, back up to the cap.
- **A failed batch splits.** `batchAt` is `batch` at split depth `d`: a query of more than one PR that fails on GitHub's
  side is asked again as two halves (each may split again, down to one PR), so one heavy batch never fails every PR in it.
  `Splits` counts splits and `SplitDepth` is the deepest (non-zero means batches are timing out). A call that failed
  outright (rate limit, timeout) is the error for every alias.
  - `serverTimedOut`: a whole aliased query failed on GitHub's own side (its "Something went wrong while executing your
    query", or a 502 or 504 from its edge). A smaller query avoids it, so it splits.
  - `ErrTruncated`: a reply GitHub cut short (HTTP 200 whose body is not whole JSON, or `gh`'s "unexpected EOF" reading
    one). It splits like a server timeout (`truncatedRun`, `cutJSON`: a body `gh` printed with exit 0 that stops short,
    not some other answer such as a proxy's HTML page, which splitting would only spend more calls on).
  - **Not split:** a local client timeout (`gh timed out after ...`: GitHub hung, halves would only hang as long again
    each, past the round's deadline), a rate limit, or a client error, where splitting only spends more.
- **Partial answers.** `GraphQLPartial` runs one aliased read and returns its data with the errors GitHub returned beside
  it. An aliased query answers the aliases it could (a missing PR is null data plus a `NOT_FOUND` on its path); only a
  failed call is an error. `gh` exits 1 on a reply that carries GraphQL errors, after printing it, and that reply is the
  answer: `answeredWithErrors` says data that is not null beside the errors that made `gh` exit 1. A refused call (rate
  limit: data null) is not an answer.
- **Selections.** `prSel` is everything one round needs about one PR. `reviews` and `reviewThreads` are both paginated with
  their own cursor. A bare `reviews(last:30)` with no cursor once dropped every review past the newest 30 on a PR with over
  a hundred submissions, a zero that meant the instrument did not look.

## Bots

`isBot` decides authorship class. GraphQL's `__typename` is authoritative for GitHub Apps; the `[bot]` suffix and a name
list catch the rest. A bot's comment is still recorded: it is only demoted below the wake threshold. `IsBotLogin` is
`isBot` by the login alone, for a source that keeps no `__typename` (a GitHub cache entity form): a Bot or
EnterpriseUserAccount whose login matches none of these reads as a person.

## Compare

`Descends` says whether `head` is a **strict** descendant of `base` in a repo: the compare API answers `ahead` with
`behind_by` 0. Behind, diverged, identical, and a compare the forge does not know (404, 422: an unknown sha, no merge base,
or no compare at all) are a definite false, never an error; only a failed call is an error.

## The outbox

`GH.Post` (`forge/outbox.go`) sends one authorized post: a thread reply, a review or comment, a reaction or a resolve. A thread
reply answered in any state but SUBMITTED (PENDING: absorbed into an unsubmitted review) is an `ErrPendingReply`, never a
published reply. Authorization and pacing are in [poll.md](poll.md).

## Test support

- `fakegql` answers the aliased GraphQL reads forge sends, for the fake `gh` of tests: a PR read from one PR's document as
  the old single-PR query returned it, a search from `gh pr list --json` rows. It imports nothing of ebac, so forge's own tests
  and `forgetest` can both use it.
- `forgetest` is the fake `gh` shared by tests outside `internal/forge`: a package's tests call `FakeGH` and declare
  `func TestHelperProcess(t *testing.T) { forgetest.HelperProcess(t) }`, because the fake re-execs that package's own test
  binary (the helper-process trick `os/exec`'s own tests use). A script fake with a `#!/usr/bin/env bash` shebang works on a
  developer machine but not in the Nix build sandbox's check phase, where there is no `/usr/bin/env` or `/bin/bash`, and
  the failure is a confusing ENOENT on the script's own path. Re-execing the already-built test binary needs no interpreter.
  The child is gated on `--` in `os.Args`, not on an environment variable, because `GH.run` overwrites the child's
  environment wholesale; an ordinary `go test` run never has `--` in `os.Args`. `ExecCommandContext` is
  `exec.CommandContext` indirected for the same reason; production never overrides it.
