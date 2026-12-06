# ebac docs

Design notes for the parts of ebac whose reasons are not visible from the code. Each file describes how the
system works now. The top-level [README](../README.md) is the user guide and the list of operator verbs.

| file | what it holds |
|---|---|
| [plugin-protocol.md](plugin-protocol.md) | The core and plugin protocol: ops, request and reply, form writes, two-phase commit, manifests, the sandbox. |
| [poll.md](poll.md) | One poll round in the core: locks and backoff, applying a reply, delivery, form writes, the outbox, refused state, queue writes, cost. |
| [form-state.md](form-state.md) | The role form as the critic's state: patches, the three-way critic merge, authority, disk-kept runtime, the inbox, the census. |
| [scheduler.md](scheduler.md) | ebacd's scheduler, the per-credential budget ledger, write-on-change wakes, one-shot call pacing. |
| [forge.md](forge.md) | The `gh` based GitHub client: credentials, cost control, batches that shrink, partial answers, test fakes. |
| [ghcache.md](ghcache.md) | The GitHub cache: forms, tiers, the round, marks and deep reads, the cap, state index, bounds, merge readiness. |
| [ghcache-write-path.md](ghcache-write-path.md) | How a seat's form edits reach GitHub: the three-way diff, comment edits, ended entities, alarms, issue body and title. |
| [ghcache-creation.md](ghcache-creation.md) | Creating issues, comments and pull requests idempotently; work entries on a queue; template drift and import. |
| [prbody.md](prbody.md) | The PR body schema and renderer, the loose parser, unmapped prose, and the PR delta rules. |
| [scout.md](scout.md) | The GitHub scout: the pass, entries and their keys, the base-head watch, the form budget, the ledger outbox. |
| [keel.md](keel.md) | The keel plugin: threads, review state, scope, work branches and their read schedule. |

Not yet documented here: the critic definition keys in `sdk/model/critic.go`, the author, releases, approve,
org-approve and band-hub sources, the roster and fleet code, and `cmd/ebac`.
