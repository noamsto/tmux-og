# Spec: retry a revealed image replay after a missed re-localise (#1307)

## Problem (verified on origin/main 5474c8d6)

- `graphics/proxy.go` `Replay` → `relocaliseVanished`: a retained file-backed
  store whose local cache file vanished is refetched under one `fetchTimeout`
  (2s). A transient failure (deadline, ssh 255) keeps the store but leaves it
  out of this replay (`skip[id]`, log "replay deferred").
- Replay runs only in the sink pump, right before a `FrameSeed`
  (`daemon.go` pump `case wire.FrameSeed`). Seeds come only from
  `enqueueSeedWithReplay` callers: reveal (`reseedRevealed`), reattach,
  reshape, drop, `%continue`, session-pin, reconcile, respawn. An idle aeye
  emits nothing, so after a transient miss no seed follows: the image stays
  blank until the next hide/reveal.
- `SSHFetcher.Localize` runs the ssh detached under `bgFetchTimeout` (60s,
  #558) and dedups concurrent callers of the same path (`inflight`), so the
  transfer completes later and warms the cache — but nothing notices.
- Replay must precede the seed (U=1 placeholder resolves only when its cell
  is painted), so a retry has to be a full reseed (replay + seed), not a bare
  store write.

## Invariant

A retained store left out of a replay by a *transient* re-localise miss is
replayed (replay + seed) once its fetch completes, without another
hide/reveal — bounded, and never into a pane that is closed or no longer
shown by a local client.

## Design

### Trigger: fetch completion, not a timer

On a transient miss, the proxy starts one background waiter for the
replay's whole missed batch (every missed remote not already covered by an
outstanding waiter, including an id whose file vanished between the two
passes of `relocaliseVanished` — the `!ok` branch). The waiter runs
`p.localizePaths(bgCtx, batch)` with a context bounded by `bgFetchTimeout`
and cancelled on `Close`. Through `SSHFetcher.LocalizeBatch` that joins any
still-in-flight detached fetch (`inflight`, no second ssh for it) and fetches
paths that never got a semaphore slot before the 2s deadline under that
call's own `maxConcurrentFetches` (8) slots — no unbounded per-path ssh
fan-out, no change to `fetch.go`. The cap is per call, not per fetcher:
the abandoned replay fetches run detached and hold no slot, so peak channels
for one pane can briefly exceed 8 (the same order as two panes revealing at
once today).
Honest limits: a path whose fetch already *finished* failing (ssh 255
deletes `inflight`) is re-fetched once immediately by the waiter; a real
disconnect is covered separately by the reattach reseed.

When the batch returns, every success is recorded in a mutex-guarded ready
map and, if at least one succeeded, the retry hook is called **once** — one
reseed per batch, not per path. Nothing succeeded → no hook; the chain ends.

Rejected: a timer/backoff. It either fires before the transfer completes
(another wasted reseed + 2s miss) or long after it (visible delay), and costs
a reseed per tick even when the fetch is dead. Completion-triggered fires
once, exactly when useful, and a dead fetch costs nothing.

The ready map is keyed by the `*retained` entry the waiter was started for
(used only as a map key off the pump, never dereferenced there). A newer
store for the same remote (`retainStore` builds a fresh entry), an eviction
or a bulk delete therefore can never consume a stale ready file: aeye
rewrites scratch frames at a stable path, so a remote-keyed entry could
replay an older frame. The retry Replay consults the ready map for each
missing entry before fetching; a ready file that exists is used directly (no
round-trip, cannot miss the 2s budget again); one whose file is gone falls
through to the normal fetch.

`Close` sets a closed flag under the ready mutex and cancels the waiter
context; a waiter checks the flag before writing ready or calling the hook,
so a success racing the cancel neither repopulates cleared state nor
notifies.

### Bound

- At most one outstanding waiter per remote path (a waiting set under the
  ready mutex); repeat reveals do not stack waiters or fetches.
- One hook call per waiter batch (above).
- Per-id consecutive transient-miss counter, pump-confined. An id joins a
  waiter batch only while its counter is ≤ `maxReplayRetries` (3). Reset on
  a successful re-localise, a fresh store for the id (`retainStore`), or
  eviction. Past the cap: logged, no waiter; an ordinary later reveal/reseed
  still re-tries the re-localise itself (today's behaviour), it just starts
  no further waiter.
- A store whose cache file reappears at the same path (the fetcher's cache
  names are deterministic for an unchanged remote file) settles its miss
  count, so repeated rescued reveals never exhaust the cap.
- A waiter batch that fully fails notifies nothing, so a fetch that keeps
  failing ends after one waiter.
- No hook set (tests, relay-only, `New` without wiring) → no waiter is ever
  started: today's behaviour byte-for-byte.

### Proxy API (graphics)

- `SetRetryHook(fn func())`: set once by the sink before its pump starts;
  `fn` is called from a waiter goroutine, must be goroutine-safe and
  non-blocking. Requires a goroutine-safe Localizer (SSHFetcher is).
- `Deferred() bool` (pump-confined): whether some retained id was left out
  of a replay and still awaits its retry (cleared by a successful replay of
  it, a fresh store, eviction, bulk delete, Close).
- `Close` cancels outstanding waiters and clears ready/deferred state.

### Daemon wiring

- `outputSink.replayOwed atomic.Bool` and `outputSink.gfxDeferred
  atomic.Bool` (published by the pump after every `gfx.Filter`/`gfx.Replay`,
  beside `hasImages`).
- Sink construction (`newPredictingSink`, both call sites) installs the hook
  when gfx is non-nil and the router carries a wake: hook = set
  `gfxDeferred` and `replayOwed`, then call `router.gfxWake()`. The hook
  stores `gfxDeferred` itself because the waiter starts inside `Replay`,
  before the pump's own publish; a main-loop pass winning that race would
  otherwise drop the retry. `runMirror` sets
  `router.gfxWake = func() { sendCtl(wakeCmd(cfg.RemoteSession)) }` — the
  same output-less `has-session` wake `watchReveal` uses, goroutine-safe via
  `connHolder`. It is assigned right after `sendCtl` exists, before the first
  dial and so before any sink or waiter exists (written once, read only
  after: no race). A wake sent while disconnected is lost but the flag stays;
  the next pass after reconnect picks it up.
- `revealQueue` also publishes the set of local window ids non-control
  clients currently show (updated only on a successful `watchReveal` poll,
  like `prev`). Unknown (no watcher / no successful poll yet) → treated as
  shown, so a daemon without a reveal watcher still retries.
- New main-loop pass `reseedOwedReplays(reg, router, rt, reveals)` beside
  `reseedRevealed`. For each mirror pane whose sink `takeReplayOwed()`
  (owed && open && unpaused && drained; otherwise the flag waits, like
  `takeDirty`):
  - `!gfxDeferred` → drop (a reseed in between — reshape, `%continue`,
    reveal — already replayed it).
  - pane's mirror window not shown → drop (hidden again; the next reveal
    reseeds and its Replay consumes the ready entry).
  - else `PaneSeeds` + `enqueueSeedWithReplay`.
  Closed pane: its sink is closed / unregistered → never reseeded.

## Residuals (to record in the doc)

- The shown set is up to one `resizePollInterval` (1s) stale: a hide just
  before the retry fires can still replay into the now-hidden pane (harmless:
  the next reveal reseeds again).
- A ready entry is only consumed by the entry it was fetched for; a newer
  store for the same path that vanishes while the waiter runs gets no ready
  file and refetches normally at the retry replay.

## Acceptance (from the task)

- Go test: reveal → re-localise misses (fetch blocked past the budget) →
  background fetch later succeeds → the image is replayed (replay + seed)
  without another reveal. Red on origin/main, green after.
- Bounded retry tested (fetch keeps failing → one waiter, no notify; ready
  file vanishing each time → at most `maxReplayRetries` notifies; more than
  8 misses → at most 2 Runs per path (in-flight fetches joined; a path queued
  for a slot after its fetch finished pays one header round trip) and exactly
  one hook call; with ≤ 8 in flight, exactly one Run per path; a stale ready
  file is not used after a fresh store).
- No replay to a hidden or closed pane, tested.
- `nix flake check`, `nix build .#lint`, `nix build .#default` pass.

## Out of scope

`graphics/fetch.go`, the `-gfx-cache` flag in `cmd/daemon/main.go` (#1308).
Non-virtual `a=T` placement after replay (existing limitation).

## Docs

`docs/agents/bridge-graphics-paste.md`: remove the "after a transient miss
nothing re-triggers" residual, describe the retry. `bridge-daemon.md`: add
the new main-loop pass and wake if it lists them.
