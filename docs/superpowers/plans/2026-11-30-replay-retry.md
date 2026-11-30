# Plan: retry a revealed image replay after a missed re-localise (#1307)

Spec: `docs/superpowers/specs/2026-11-30-replay-retry-design.md`. Go module root:
`picker/` (`picker/go.mod`); code under `picker/remotebridge`. All paths below are relative to the repo root.
Two packages, one seam (the retry hook), no shared interface changes beyond
additive Proxy methods.

## File list

- `picker/remotebridge/graphics/proxy.go` — retry state (`retryState`), waiter
  batch, ready map, miss counter, `SetRetryHook`, `Deferred`, Close cancel.
- `picker/remotebridge/graphics/proxy_test.go` — unit tests for retry, bound,
  concurrency cap, stale-ready, Close, no-hook.
- `picker/remotebridge/daemon/daemon.go` — `outputSink.replayOwed`,
  `outputSink.gfxDeferred`, pump publishes `gfxDeferred`, `newPredictingSink`
  gains a `wake func()` param and installs the hook, `runMirror` sets
  `router.gfxWake`, main loop calls `reseedOwedReplays`.
- `picker/remotebridge/daemon/router.go` — `gfxWake func()` field on Router.
- `picker/remotebridge/daemon/reconcile.go` — pass `router.gfxWake` at the
  `newPredictingSink` call (line ~773).
- `picker/remotebridge/daemon/reveal.go` — `revealQueue` shown-set
  (`setShown`, `shows`), `watchReveal` publishes it on each successful poll,
  `takeReplayOwed`, `reseedOwedReplays`.
- `picker/remotebridge/daemon/reveal_test.go` — end-to-end acceptance test and
  hidden/closed/already-replayed/paused tests; `watchReveal` shown-set test.
- Every other `newPredictingSink(` caller found by
  `rg -n 'newPredictingSink\(' picker/remotebridge` (tests included) — add the
  new argument (`nil` unless the test needs the hook).
- `docs/agents/bridge-graphics-paste.md` — replace the residual with the
  retry description and the spec's residuals.
- `docs/agents/bridge-daemon.md` — one line for the new main-loop pass, only if
  the doc enumerates the reseed passes
  (`rg -n 'reseedRevealed|reseedDropped' docs/agents/bridge-daemon.md`).
- `docs/superpowers/specs/2026-11-30-replay-retry-design.md`,
  `docs/superpowers/plans/2026-11-30-replay-retry.md` — commit spec and plan
  (CLAUDE.md "Plans and Specs").

## Design details pinned for execution

graphics (new identifiers unexported unless stated):

```go
const maxReplayRetries = 3

type retryState struct {
	mu      sync.Mutex
	hook    func()
	ctx     context.Context
	cancel  context.CancelFunc
	closed  bool
	waiting map[string]bool      // remote paths an outstanding waiter covers
	ready   map[*retained]string // entry -> local file a waiter fetched for it
}
```

Proxy gains `retry retryState`, `misses map[string]int` (id → consecutive
transient misses, pump-confined) and `deferred map[string]bool` (ids left out
of a replay and awaiting a retry, pump-confined). Both maps made in `New`.

- `func (p *Proxy) SetRetryHook(fn func())` (exported): under `retry.mu`,
  sets hook, creates `ctx, cancel` from `context.Background()`, and makes
  the `waiting` and `ready` maps (a proxy without a hook never touches them). Doc: call
  before the pump starts; fn runs on a waiter goroutine, must be
  goroutine-safe and non-blocking; requires a goroutine-safe Localizer.
- `func (p *Proxy) Deferred() bool` (exported): `len(p.deferred) > 0`.
  Pump-confined.
- `relocaliseVanished` rewrite:
  1. Under `retry.mu`: drop every `ready` key that is not the current
     `p.retain[id]` pointer of some retained id (prune stale), and snapshot
     `waiting`.
  2. First pass, for each retained file-backed id whose local is missing:
     if `ready[e]` exists and `os.Stat` succeeds → apply it as a success now
     (same update as the `oc.err == nil` branch; delete the ready key,
     `misses[id]`, `deferred[id]`); else if `waiting[e.remote]` → `skip` it,
     keep `deferred[id] = true` (the outstanding waiter's hook will reseed;
     no fetch, no miss count); else collect `e.remote` into `missing`
     (deduped) as today.
  3. Fetch `missing` under `p.timeout` (unchanged).
  4. Outcome pass: success → today's update plus delete `misses[id]`,
     `deferred[id]` and (under `retry.mu`) `ready[e]`; unfetchable → evict (clears both). Transient and the
     `!ok` branch → `skip[id] = true`, `misses[id]++`; if
     `misses[id] <= maxReplayRetries` append `{e.remote, e}` to the waiter
     batch and set `deferred[id] = true`; else delete `deferred[id]` and log
     `graphics: replay retries exhausted i=%s`.
  5. Non-empty batch → `p.startWaiter(batch)`.
- `startWaiter(batch []waitItem)`, `waitItem{remote string; e *retained}`:
  under `retry.mu`: return if `hook == nil || closed`; drop items whose remote
  is already `waiting`; mark the rest waiting; capture `ctx`. Then a goroutine:
  `wctx, cancel := context.WithTimeout(ctx, bgFetchTimeout)`;
  `outcomes := p.localizePaths(wctx, distinctRemotes)`; under `retry.mu`:
  unmark those remotes; if `closed` return; for each item whose outcome has
  `err == nil` set `ready[item.e] = local` and count it; read hook. Unlock,
  then call hook once if the count > 0. (`localizePaths` reads only `p.loc`,
  never pump state; `*retained` is only a map key off the pump.)
- `retainStore`: delete `misses[id]`, `deferred[id]` (the old entry's ready
  key is pruned at the next Replay).
- `evict`: same two deletes. Bulk delete (`d=A/a`) and `Close`: reset both
  maps. `Close` also, under `retry.mu`: `closed = true`, `cancel()` if set,
  `ready = nil`, `waiting = nil`.

daemon:

- `Router` gets `gfxWake func()`; doc: written once in `runMirror` before any
  sink exists, read by sink construction.
- `runMirror`: right after `sendCtl := hold.send`, add
  `router.gfxWake = func() { sendCtl(wakeCmd(cfg.RemoteSession)) }`.
- `newPredictingSink(conn, gfx, shared, wake func())`; `newOutputSink` passes
  `nil`. After building `s`, before `s.start(conn)`: if `gfx != nil &&
  wake != nil` → `gfx.SetRetryHook(func() { s.gfxDeferred.Store(true);
  s.replayOwed.Store(true); wake() })`. The hook stores `gfxDeferred` itself
  because the waiter starts inside `Replay`, before the pump's own publish:
  a main-loop pass winning that race would otherwise drop the retry (worst
  case now: one extra, harmless reseed).
  `wireRenderer` and `reconcile.go` pass `router.gfxWake`.
- `outputSink`: `replayOwed atomic.Bool` (set by the hook, taken by the main
  loop); `gfxDeferred atomic.Bool`, published by the pump beside every
  `s.hasImages.Store(gfx.Retained())` as `s.gfxDeferred.Store(gfx.Deferred())`.
- `reveal.go`:
  - `revealQueue` gains `shown map[string]struct{}` and `shownKnown bool`;
    `setShown(views map[string]string)` stores the set of view window ids and
    marks it known; `shows(win) bool` is `true` when not known, else
    membership. `watchReveal` calls `q.setShown(cur)` after each successful
    query (a failed query keeps the last set).
  - `func (s *outputSink) takeReplayOwed() bool`: under `s.mu`, return false
    without clearing when `closed || paused || len(s.ch) > 0`; else
    `return s.replayOwed.Swap(false)`.
  - `reseedOwedReplays(reg, router, rt, q)`: for each `mw` in `reg.all()`, each
    pane in `mw.allRemotePanes()`: `s := router.sink(pane)`; skip nil; skip
    unless `s.takeReplayOwed()`; skip if `!s.gfxDeferred.Load()` or
    `!q.shows(mw.localWin)`; else collect. `PaneSeeds` + `enqueueSeedWithReplay`,
    stderr `daemon: re-seed for deferred replay for %s: %v` on error.
  - Main loop (`daemon.go`, right after `reseedRevealed(...)`):
    `reseedOwedReplays(reg, router, rt, reveals)`.

## Steps

- [x] **Step 1: failing graphics unit tests** — `graphics/proxy_test.go`. Add a
  goroutine-safe `gateLocalizer` (mutex-guarded call counter; `Localize(ctx,
  remote)` delegates to `fn(ctx, remote, call int) (string, error)`). Tests:
  - `TestProxyReplayRetriesWhenTheBackgroundFetchLands`: `p.timeout = 20ms`,
    hook signals a buffered chan. Call 1 (Filter) returns a touched file;
    remove it. Calls ≥ 2 block until `release` closes (or ctx done), then
    return a new touched file. `Replay()` → empty, `Deferred()` true. Close
    `release`; hook fires within 2s. `Replay()` names the new file,
    `Deferred()` false, and the call count is 3 (Filter, replay, waiter: the
    retry replay used the ready file, no fetch).
  - `TestProxyReplayRetryEndsWhenTheFetchKeepsFailing`: calls ≥ 2 return
    `context.DeadlineExceeded` immediately. One `Replay()`; after 200ms the
    hook never fired and the call count is 3.
  - `TestProxyReplayRetryIsCapped`: the localizer tells replay-time calls
    from waiter calls by the context deadline (replay ctx deadline ≤ 1s away
    → return `context.DeadlineExceeded`; waiter ctx, deadline ~60s away →
    return a freshly touched path). The hook removes that file, then signals. `p.timeout = 20ms`, as in its siblings. Loop `Replay()` + wait for hook
    (200ms timeout) up to 10 times; the hook fires exactly `maxReplayRetries`
    times; afterwards `Deferred()` is false.
  - `TestProxyReplayRetryJoinsInflightFetches`: an `SSHFetcher` with injected
    `Run` (temp `CacheDir`) counting Runs per remote path; 8 stores filtered in,
    counts reset, cache dir cleared, then Run blocks on `release`; `Replay()`
    (empty); a 200ms settle (so the waiter joins every in-flight fetch), then
    close `release`; every path saw exactly one Run (the waiter joined the in-flight fetches instead of starting a second
    ssh).
  - `TestProxyReplayRetryBatchNotifiesOnce`: the same fixture with 12 stores;
    the hook fires exactly once (and still once after 300ms more); every path
    saw at most 2 Runs, because `LocalizeBatch`'s 8-slot cap is per call, so a
    path queued for a slot after its fetch finished pays one more header round
    trip; the next `Replay()` names 12 existing files. No peak-concurrency
    assertion: the detached replay fetches hold no slot, so a fetcher-wide cap
    does not exist without `fetch.go`.
  - `TestProxyReplayRetrySettlesWhenTheFetchReusesTheCachePath`: an
    `SSHFetcher` with an unchanged remote file (identical cache path each
    time); `maxReplayRetries+2` prune → miss → land cycles; the hook fires
    every cycle and `Deferred()` is false after each retry replay.
  - `TestProxyStaleReadyFileIsNotReplayedAfterAFreshStore`: waiter succeeds
    with file `old` (hook fires); before the next Replay, Filter a fresh store
    for the same id/path (localizer returns touched `new`), then remove `new`;
    the next Replay must not name `old` (localizer returns touched `new2`,
    which Replay names).
  - `TestProxyCloseStopsWaiters`: waiter blocks until ctx done; `Close()`; the
    waiter's Localize observes cancellation within 1s; the hook never fires.
  - `TestProxyNoHookStartsNoWaiter`: no `SetRetryHook`; transient miss; call
    count stays 2 after 100ms (today's behaviour).
  Command: `cd picker && go test ./remotebridge/graphics/ -race -run 'Retry|StaleReady|CloseStops|NoHook'`
  → compile failure (no `SetRetryHook`/`Deferred`): expected red.
- [x] **Step 2: implement the proxy retry** —
  `graphics/proxy.go` per "Design details". Command:
  `cd picker && go test ./remotebridge/graphics/ -race -count=3` → all pass.
- [x] **Step 3: failing daemon tests** — `daemon/reveal_test.go`:
  - `TestRevealRetriesADeferredReplayWhenTheFetchLands` (acceptance): sink from
    `newPredictingSink(local, p, nil, wake)`, `p = graphics.New(f, nil)`, `f` an
    `SSHFetcher` whose `Run` serves the first fetch (the store) and blocks on
    `release` for later ones; `wake` signals a chan. Write the store, read its
    frame, clear the cache dir. `reseedRevealed` with a scripted rt (one seed)
    → the first frame read is the seed, with no replay before it (the
    re-localise missed its 2s budget; `p.timeout` is unexported, so this test
    pays the real 2s `fetchTimeout` once). The blocked `Run` replies header +
    bytes once released (the cache file is gone). Close `release`; `wake` fires within
    5s; `reseedOwedReplays` with a second scripted seed →
    `replayThenSeedFrames` gives a replay naming an existing file holding the
    fetched bytes, then the seed.
  - `TestReseedOwedReplaysSkipsAHiddenPane`: `replayOwed` and `gfxDeferred`
    set on a sink, `reveals.setShown` with a view showing another window; rt
    `t.Fatal`s on any round-trip; afterwards `replayOwed` is false and nothing
    was written to the peer.
  - `TestReseedOwedReplaysSkipsAClosedPane`: same flags, sink `Close()`d; rt
    fatal.
  - `TestReseedOwedReplaysSkipsWhenAnotherSeedAlreadyReplayed`: owed set,
    `gfxDeferred` false; rt fatal; flag cleared.
  - `TestReseedOwedReplaysWaitsForAPausedPane`: owed set, sink paused; rt
    fatal; flag still set.
  - `TestWatchRevealPublishesShownWindows`: existing reveal harness; before
    any poll `shows("@7")` is true; after a poll showing `@7`, `shows("@7")`
    true and `shows("@8")` false; a failed poll keeps the set.
  Command: `cd picker && go test ./remotebridge/daemon/ -race -run 'Owed|DeferredReplay|PublishesShown'`
  → compile failure (new symbols): expected red.
- [x] **Step 4: implement the daemon wiring** — `daemon/daemon.go`,
  `daemon/router.go`, `daemon/reconcile.go`, `daemon/reveal.go` per "Design
  details"; update every `newPredictingSink(` call (tests too). Command:
  `cd picker && go build ./... && go test ./remotebridge/daemon/ ./remotebridge/graphics/ -race`
  → all pass.
- [x] **Step 5: red evidence** — commit Steps 1–4 first (a local commit, no
  push). Export into a fresh scratch dir with the module's replace target:
  `git archive HEAD picker controlmode | tar -x -C <scratch>` (module root is
  `picker/go.mod`, `replace … => ../controlmode`). Remove the `SetRetryHook`
  call in that copy's `newPredictingSink`, then
  `cd <scratch>/picker && go test ./remotebridge/daemon/ -run TestRevealRetriesADeferredReplayWhenTheFetchLands`
  → fails at the wake wait (an assertion, not a compile error); the live tree
  stays green. Record commands
  and the assertion text in the PR description; delete the scratch dir by name.
- [x] **Step 6: docs** — `docs/agents/bridge-graphics-paste.md`: in the reveal
  bullet drop "after a transient miss (below) nothing re-triggers…"; in the
  #1304 bullet replace "keeps it and skips this replay" with the retry: one
  background waiter per missed batch joins the in-flight fetches through
  `LocalizeBatch` (no second ssh for an in-flight path; its 8-slot cap is per
  call, not per fetcher), records the fetched file for the entry it was
  started for, and calls the sink's hook once; the sink sets `replayOwed`,
  wakes the main loop with the `has-session` wake, and `reseedOwedReplays`
  reseeds the pane only if still open, unpaused, drained, still deferred and
  shown by a local client; at most `maxReplayRetries` (3) consecutive misses
  per id start a waiter. Residuals: shown set up to 1s stale; a newer store
  for the same path refetches normally; a finished ssh 255 is re-fetched once
  by the waiter. `bridge-daemon.md` only if it lists the reseed passes. Copy
  spec and plan to `docs/superpowers/{specs,plans}/` under the names above.
- [x] **Step 7: fast deterministic gate** — repo root, inside the devshell:
  `nix build .#default`, `nix flake check`,
  `nix build .#lint --accept-flake-config` → all succeed.

## Acceptance mapping

- [x] Reveal → miss → bg fetch → replay without hide/reveal, red before /
  green after → Step 3 `TestRevealRetriesADeferredReplayWhenTheFetchLands` +
  Step 5 red run.
- [x] Retry bounded, tested → Step 1 `…KeepsFailing`, `…IsCapped`,
  `…JoinsInflightFetches`, `…BatchNotifiesOnce`.
- [x] No replay to a pane hidden/closed again → Step 3 `…HiddenPane`,
  `…ClosedPane` (+ `…AlreadyReplayed`, `…PausedPane`).
- [x] `go test -race ./...` covers it via `nix flake check` → Step 7
  (`picker-go-tests`).
- [x] `nix build .#lint --accept-flake-config` → Step 7.
- [x] `nix flake check` → Step 7.
- [x] `nix build .#default` → Step 7.
