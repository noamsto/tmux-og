# Bridge: a revealed kitty store whose cache file vanished replays blank (#1304)

## Problem

An aeye carousel left open in a remote-bridge mirror window shows its chrome
but no images after the controller spent a long time on other sessions and
then switched back. Reopening the carousel fixes it.

The reveal path (#731) exists for exactly this: tmux drops a passthrough store
for a pane no client displays, so `watchReveal` (`daemon/reveal.go`) queues the
revealed mirror window, `reseedRevealed` picks panes whose sink `hasImages`,
and the sink pump writes `Proxy.Replay()` before the fresh seed
(`daemon/daemon.go`, `FrameSeed` branch). `Replay()` writes the retained,
already-localised stores verbatim: `t=f` with a payload naming a file in the
local fetch cache.

## Root cause

The violated invariant: **every `t=f` store `Replay()` emits names a local file
that exists when the replay is written.** Nothing maintains it. The proxy
retains the localised bytes, and the file they name lives in a shared cache
that other code deletes:

- `graphics/fetch.go` `prune()` runs at every fetcher's construction and every
  `pruneInterval` (64) fetches of that fetcher. It deletes the oldest files by
  mtime until `/tmp/og-gfx` is under `cacheCap` (256 MiB). The directory is
  shared by every pane of every bridge daemon on the controller (one
  `SSHFetcher` per pane, `cmd/daemon/main.go` `newGraphics`, all on the same
  `-gfx-cache` dir). A cache hit (the remote's header-only reply) never
  refreshes the file's mtime, so prune order is first-written, not
  least-recently-used: the files behind the longest-lived images are the first
  to go.
- `os.TempDir()` is also swept by OS cleaners (systemd-tmpfiles age rules,
  macOS `$TMPDIR` aging).

Evidence level: the mechanism is shown from code and reproduced in tests. It
was not observed on the controller. This host is halo, the remote, and its
`/tmp/og-gfx` is empty as expected. The cache fills fast enough to make it
likely: aeye emits `f=32` raw `t=f` stores and `a=f` animation frames, and
every zoom or pan writes a new cache entry, because the key includes mtime.

The longer the carousel sits hidden while other panes fetch, the more likely
its files are gone. The reveal then replays stores naming missing files; kitty
fails each read and the placeholders resolve to nothing.

Reopening works because a new aeye process stores again, the proxy fetches
afresh, and a new file is written.

A second defect compounds it. When the remote replies "unchanged" for a key
whose local copy is gone, `fetch` deletes the key and returns an error
("cached copy is gone, refetching next time"). The proxy drops that store, so
the first re-store after a prune is lost too. Only the one after it recovers.

### Hypotheses ruled out

- **Retain set rotated while hidden (H2).** aeye (pinned `99089e1`) emits
  nothing while idle and unchanged. Its 1.5s tick polls `display-message` and
  stores only on a manifest, theme or visibility change, or on focus-in
  (`gallery.go` `galleryTickCmd`, `stale`, the hidden→visible branch). Its
  visibility comes from the *remote* `#{window_active} #{session_attached}`,
  which the daemon's control client keeps constant, so no edge fires while the
  mirror is hidden. Deletes are only `a=d,d=I,i=<id>` after a real change or at
  teardown. The retained set is unchanged across the hidden period.
- **Reveal edge missed (H3).** `revealedWindows` keys views by client name +
  `client_created`. A `switch-client` changes the view's window id and queues
  the window (`TestWatchRevealQueuesMirrorWindowsAndWakes`). Reattach keeps
  every sink, resumes it and reseeds through `enqueueSeedWithReplay`
  (`repair` in `daemon.go`), so retain and `hasImages` survive a reconnect.
  `hasImages` resets only when a sink is replaced (renderer rebind, a rebuild),
  and nothing ties those to a long hidden period.

## Requirements

R1. A replay never emits a `t=f` store naming a local file that no longer
exists. Retain keeps, per id, the remote path the store was first fetched
from and the localised `Seq`, beside the wrapped bytes. Before writing the
replay, each retained file-backed store whose local file is missing is
localised again from that remote path. A success writes the new local path
and re-wrapped bytes back into the entry, so later reseeds stat a file that
exists and fetch nothing. Re-localisation fetches the remote file's
*current* content (aeye rewrites its zoom scratch at a stable path, so this
is newest-wins per id, the same rule live stores follow). No attempt is made
to pin the original bytes.

R2. Re-localisation shares the `Filter` budget: all missing paths go in one
batch (`BatchLocalizer` when available) under one `fetchTimeout` deadline. The
pump is held at most one fetch round-trip, bounded by 2s. When nothing is
missing, `Replay` does no fetch at all: one `os.Stat` per retained
file-backed id.

R3. A re-localisation failure is split by kind:
- **Transient** (the shared deadline passed, ssh could not connect, any
  failure not listed below): the store is left out of *this* replay but kept
  in retain with its remote path. `fetch` outlives its caller (#558), so the
  background transfer warms the cache and the next reseed or reveal hits it.
  Evicting here would be permanent, because aeye never repaints through the
  bridge (no remote visibility edge), and `hasImages` going false would make
  `reseedRevealed` skip the pane on every later reveal.
- **Definitive** (the remote file no longer exists, `remoteFetch` exit 1;
  over `MaxBytes`, exit 3; a malformed reply header): the id is evicted and
  not replayed (rule D7: blank, never dangling). `SSHFetcher` marks these
  with a package sentinel the proxy tests with `errors.Is`.

The sink's `hasImages` is refreshed after the replay as well as after
`Filter`.

R4. `SSHFetcher.fetch`: a header-only reply for a key whose local copy is gone
refetches in the same call (one retry with an empty key) instead of failing.
This is a precondition for R1, since a re-localisation would otherwise hit the
gone branch and fail, and it also stops the first live re-store after a prune
being dropped.

R5. Retained stores that are not file-backed (`t=d`) replay unchanged and are
never stat'd. Relay-only mode retains nothing and is unchanged.

R6. `docs/agents/bridge-graphics-paste.md` drops the residual "a replayed store
whose cache file was pruned stays blank" and records the replay invariant
(R1–R3) and the fetcher's same-call refetch (R4).

## Non-goals

- Changing the prune policy (LRU, pinning retained files across processes).
  Re-localising on replay covers every cause of a vanished file (prune, OS
  cleaner, manual removal) and needs no cross-daemon coordination. The cache
  dir is shared by separate daemon processes, so an in-memory pin set cannot
  protect it.
- A daemon restart or sink replacement losing retain: a separate mechanism with
  no evidence it is involved here.
- The other residuals: a B→A→B flip within one poll, and relay-only reveal.

## Acceptance

- A regression test through the daemon's reveal path (`reseedRevealed` → sink
  pump → peer) using a real `SSHFetcher` with a fake `Run`: it stores, the
  cache file is deleted, the window is revealed, and the replayed store's
  payload must name an existing file holding the image bytes. It is red on
  `main` and green with the fix.
- Graphics-level tests cover R1–R5: the re-localised path written back,
  eviction on a definitive failure, a transient timeout on one replay
  recovering on the next, no fetch when every file is present, `t=d` untouched, and the
  fetcher's same-call refetch.
- `nix build .#default`, `nix flake check`, `nix build .#lint`.
