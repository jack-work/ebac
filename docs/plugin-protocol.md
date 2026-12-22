# The plugin protocol

`sdk/plugin` is the one protocol between the ebac core and its source plugins:
separate executables (`ebac-gh`, `ebac-keel`, `ebac-bandhub`, `ebac-roster`,
...) that each translate one upstream. The core side is `internal/pluginrun` and
`internal/poll` ([poll.md](poll.md)).

## One exec per operation

The core writes **one** JSON `Request` on the plugin's stdin and reads **one**
JSON `Reply` from its stdout. The plugin's stderr goes to the core's stderr (the
journal). A plugin that exits non-zero, times out, writes more than `MaxReply`
(8 MiB) bytes, or writes anything that is not a `Reply` of this `Version` fails
the round with that error. It never crashes the core.

A plugin keeps no state of its own between execs. Its state rides in the critic's
runtime and comes back in the `Reply`; the `Request` is the only input.

## Division of labour

A plugin reads and writes its upstream and nothing else: it fetches, diffs, and
returns events, inbox items, form keys, gone markers and its own state. The core
owns everything figaro: the role form (one `Commit` per round), the trigger rules,
pending events, delivery, the lease, archival and timers. A plugin cannot dial
figaro; the core reads every form a plugin needs (`Request.Keys`, `Inputs`,
`Board`, `Children`, `Owned`, `Arias`) and performs every form write it asks for
(`Reply.Set`, `Unset`, `Forms`, `Pings`), after validating the whole reply.

## Versions

`Version` is the protocol's major revision (1). A reply of any other major is
refused, naming both. `Minor` (1) is additive: a core runs plugins of its own minor
or lower. A plugin's manifest declares the major, and a plugin of another major is
not discovered.

## Operations

| op | meaning |
|---|---|
| `hello` | Handshake. `Serve` answers it from the plugin's `Info` (name, sources, protocol) without calling the handler. `Info` must match the manifest. |
| `round` | Fetch the upstream once and return what changed. |
| `post` | Take posts the core has already AUTHORIZED, as far as they go upstream, and return them with their receipt fields set. |
| `brief` | Render the wake message for the pending events. |
| `refhead` | (keel) Answer the head of `Request.Ref` (a strict `refs/heads/`, `refs/scratch/` or `refs/dev/` ref) in the critic's repo, read with `Request.Doc`'s threads at it, in `Reply.Rev`. The CLI asks it for `ebac review` and `ebac verdict`, so the core holds no keel client. |
| `commit` | The second phase of a two-phase round, below. |

## Two-phase rounds

A source whose one upstream write must never happen twice (an approval) prepares
it in `round`: it records what it will do under the round's `CommitToken` in its
critic runtime and replies `Commit`. The core lands that reply. Only once the
critic is SAVED does it call the plugin again with `OpCommit` and the same token,
and the plugin acts only on records prepared under that token. A crash or a failed
save between the two leaves a record whose token no later round carries, never
acted on. `CommitToken` is minted per round (random, 16 hex) and sent with both
ops. Only the sources in the core's commit allowlist (`CommitSources`: approve
requests and org approve) may ask `Commit`; a commit reply may not ask again.

## Request

`Request` carries: the protocol versions, the `Op`, the `Critic`, and `Snapshot`
(the previous round's on `round`, the current one on `post` and `brief`); `Seat` and
`Me`; `DryRun`; the core's `--gh` and `--host` as `GH` and `Host`; `CredHost`, the one
host the GitHub credential may go to; and what the core
read:

- `Keys`: the role-form keys the source reads (`model.SourceReads`), its holder-edited
  configuration, read fresh every round.
- `Inputs`: the keys of the critic's inputs form (the scout's merge rule and ledger
  acks).
- `Board`: the board form's owner marks (keys `prs`, `items`), read only.
- `Children`: the critic's child forms, key to `@id`. `Owned`: each child's
  holder-owned keys (`model.ChildOwnerKeys`; the GitHub cache reads
  `model.GHCacheChildReadKeys`) and its target-aria.
- `OwnKeys`: the role-form keys the source's own patterns name (the scout's `pr:*`
  and `issue:*`), as on the form this round: what the plugin wrote and may need to
  remove.
- `Wake`: the child keys whose forms a seat changed since the last round (the GitHub
  cache). A round with `Wake` set is **write-only**: it writes those entities' pending
  changes and reads nothing else; reads keep their cadence.
- `Arias`: the aria store, for the roster plugin only.
- Per op: `Posts` (`post`), `Pending` and `Retry` (`brief`), `Ref` and `Doc` (`refhead`).

`Event` is `model.Event` on the wire. `model.Event` keeps its full text out of every
persisted form (`json:"-"`), but the trigger rules match on that text, so the wire
carries it explicitly (`Wire`, `Unwire`). `Event.Inbox` names the inbox items an
event produced, so the core drops them with the event when a trigger rule says drop.

## Reply

- `Critic`: the critic as the plugin leaves it. The core adopts only the fields a
  source owns (`Adopt`). Identity, mode, grants, delivery, triggers, the outbox
  watermark and archival stay the core's whatever the plugin returns.
- `Snapshot`, `Events`, `Inbox`.
- `Set` and `Unset`: role-form keys the source owns; the core writes a key only when
  its value changed, and refuses a key outside the source's `SourceKeys` before any of
  the reply is applied.
- `Gone`: one resource the plugin has given up on (form key `gone.<Key>`), with the
  resource, since, last error and what to do.
- `Pings`: a one-line message to a role form (scout and keel branches only,
  `ValidatePings`). `Wake`: one-off messages for the alert target.
- `Rewake`: a write-only round of one child at a time (child key to RFC 3339).
  The GitHub cache's PR body renderer asks for one while a seat's edit settles. A time
  unreadable, past or beyond `MaxRewake` (10 min) is dropped; the cadence round still
  comes.
- `Done` ends the round early (effects applied, nothing delivered). `Error` fails the
  round after its effects are applied. `Archive` asks the core's archival check (PR
  sources). `Outbox` says the source carries posts, flushed through `post` after the
  round. `Commit` is above.
- `Telemetry`: one JSON object, at most `MaxTelemetry` bytes, exported over OTLP as a
  log record plus the metrics its `metrics` member names.
- `Spend`: what the round spent on the critic's credential, by limit (`graphql`
  points, `rest` calls). The core settles its budget with it; a plugin that reports
  none settles at nothing spent.
- `Log` lines go to the core's output.

## FormWrite

A write to a form the core keeps for the critic. Exactly one target: `Inputs` (the
critic's inputs form; for the scout's ledger outbox, `Set`'s `ledger_outbox` members
are merged into the form's, a null member removed) or `Key` (a child form, minted by
the core on its first write and kept in `runtime.children` with a `ChildLease`
lifetime). `Set` and `Unset` are top-level keys.

- `Retire` (child only) renames the form `ebac-archived-...` and stops renewing it,
  after this write's `Set` and `Unset`. With `Keep`, the core records the archived
  form in `runtime.archived_children` until its lease ends, so a later `Unarchive`
  can put it back. A retire never kills.
- `Unarchive` (child only, nothing else set) moves `runtime.archived_children[Key]`
  back among the children under its child name with its lease renewed. If its form is
  gone, a new one is minted (empty: the plugin sees its keys lost).
- `Expect` and `ExpectAbsent` (child only) are keys as this round's `Request.Owned`
  carried them. The write lands only if each still holds that value, checked and
  written in one versioned commit. Otherwise nothing of it lands (a seat edited the
  form meanwhile), nor do the writes after it; `forms_landed` says so and the plugin
  redoes them next round against the edit.
- `Queue` (the GitHub cache only) is a team queue form's `@id`. `Set` holds exactly
  one work entry, `queue.<word>-<word>` (the form's contract v0), and nothing else. The
  core writes it only when the form is in the critic's trusted `queue_write`, the entry
  carries a `praxis_id`, kind `work` and state `posted`, and the key is free. An entry
  with the same `praxis_id` is left (`exists`); another is never overwritten
  (`collision`). A refusal never fails the reply: it is recorded in
  `runtime.queue_results`.

## The plugin directory and manifests

`EBAC_PLUGIN_DIR` is one Nix store path the fleet sets in ebac's wrapper. For each
plugin it holds `<name>.plugin.json`: name, exe, the exe's sha256 recorded at build
time by the flake, protocol major and minor, and the sources it serves. `Discover`
accepts a plugin only when its manifest is well formed, its exe resolves into the store
(`StoreRoot`) and hashes to the manifest's sha256, its protocol major is this core's
and no other manifest claims one of its sources. Anything else refuses that plugin (the
reason is kept by name or file) and the others stand. An executable without a manifest
is never found. There is no `PATH` lookup and no next-to-the-core fallback: the Nix
store is written only by a build, so a seat cannot drop a binary in or swap one
between the check and the exec.

## The sandbox

Plugins run as the core's uid, so the boundary is `Sandbox`: each plugin execs under
bubblewrap in its own user, pid and mount namespaces, with the host filesystem visible
except the grants it does not need.

- `BwrapPath` is fixed at build time by `-ldflags -X`, never looked up on `PATH`:
  whoever controls `PATH` would choose the sandbox.
- A `Grant` is one of the core uid's access grants: a socket (or directory) that uid may
  reach and nothing else on the box can stand in for. Each grant a plugin does not need is
  an empty tmpfs in its mount namespace, so for it the socket does not exist. The figaro
  grant is always hidden; the roster endpoint (the whole fleet's roster) is never given to any
  plugin.
- The sandbox keeps no capabilities (bwrap drops them), so it cannot unmount a tmpfs; it
  may not create a nested user namespace (`--disable-userns`), so it cannot win them back;
  its own `/proc` (`--unshare-pid`) hides `/proc/<core pid>/root`, the other way to a hidden
  socket.
- `RuntimeDirs` (`/run/user/<uid>` and `$XDG_RUNTIME_DIR`) are empty tmpfs but for the
  needed grant paths inside them. Everything else there is an endpoint a plugin must not reach:
  the user bus and the systemd user manager (a `systemd-run --user` unit starts outside the
  sandbox, where every hidden grant is in reach), dbus, the vault agent, gcr's ssh agent.
- The home is read-only with only `HomeWritable` dirs bound back, and those are directories
  no home-manager activation manages, where a planted file would fail it. A dir that does not
  exist stays absent.
- On WSL, `DrvfsMounts` (drvfs, the Windows filesystem, mode 777) are covered, because a file
  a plugin writes there (a Startup entry, a profile) would run outside Linux.
- The order matters: the home first, read-only with its writable dirs bound back, then every
  mount below lands on top of it (a later read-only bind of the home would bring back what a
  hide covered).
- `hideDir` covers a grant path's directory (the path itself if it is a directory, else its
  parent); nothing to hide if it does not exist or is a filesystem root.
