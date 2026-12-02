# Plan: replay each pane's bidi mode on attach and reseed (#1374)

Tier: standard. Go module root `picker/`; code under
`picker/remotebridge/daemon`. Paths relative to the repo root.

Evidence contract: `EVIDENCE_REVIEW.md` (behavioral fix → red-then-green
regression through the production entry points `Router.Route` /
`Router.Register` / `enqueueSeedWithReplay`).

## Mechanism

`render.Seed` already replays bidi (`CSI 8 h` BDSM, `CSI ? 2501 h`) from tokens
`8`/`2501` of `#{pane_private_modes}` (#1161). No tmux build lists them: the
noamsto/tmux fork keeps `MODE_BIDI`/`MODE_BIDI_AUTO` in `wp->base.mode` but
`format_cb_pane_private_modes` omits them, and this repo's pinned upstream
tmux has no bidi at all. So every seed emits no bidi byte, and a long-running
program that sent the mode once (an agent CLI) stays LTR in a rebuilt mirror
pane until the program re-sends it.

## Decision (fork vs bridge)

Bridge tracker, merged with the existing tokens (see Scope). The fork format change
(append 8/2501 to `pane_private_modes`) is a separate task in noamsto/tmux,
dispatched by the owner; it is the only way to recover a mode set **before the
daemon first saw the pane's output**. The tracker covers everything after: reseed,
reveal, detach/re-attach (window rebuild, `resetWindow`, reconnect inside one
daemon process) and later toggles. The PR states that the pre-attach case needs
the fork change.

Rejected: change `PaneSeeds`' signature to thread the Router (≈15 callers,
≈80 test call sites) — the seed bytes are written by the sink, which can own
the lookup instead.

## Scope (owner decision, recorded)

The dispatcher approved this split: this PR ships the bridge tracker plus the
existing token seeding; the fork's `pane_private_modes` change is a separate
task in noamsto/tmux. The PR is `Refs #1374` (not `Closes`): the reported
"mirror client created hours after the program started" case is fixed only once
the fork change lands, because the tracker cannot see a mode set before the
daemon's first `%output` for the pane. Every new daemon (`runMirror` builds a
fresh Router; pre-verification output goes to a throwaway one) starts every pane
unknown, so the tracker's job is: reseed, reveal, window rebuild, later toggles,
off replays as off — and the window between control attach and sink registration.

## Fork semantics being modelled (noamsto/tmux, `screen.c`, `screen-write.c`)

Bidi is per screen: entering the alternate screen saves `MODE_BIDI*` and
clears them (`screen_alternate_on`), leaving restores them (`screen_alternate_off`);
`screen_write_reset` (reached by RIS only: the fork has no DECSTR entry) clears them; `respawn-pane`
(`screen_reinit`) clears them with no bytes in `%output` (documented gap).

## Design

1. `bidiTracker` (new `picker/remotebridge/daemon/bidimode.go`), one per remote
   pane id, owned by `Router` (`bidi map[string]*bidiTracker`, under `r.mu`,
   created on first `Route`/`Register`, never deleted: ids are never reused;
   an entry is a word plus a small carry).
   - `feed(p)` leads with `bytes.IndexByte(p, 0x1b)` (ESC-free frames cost
     nothing). It skips OSC/DCS/APC/PM/SOS string bodies (flag, ends at BEL or
     `ESC \`) so a graphics/passthrough payload cannot fake a hit. Parsed:
     CSI `h`/`l` with `;`-separated params: no `?` and param `8` → Direct;
     `?` and `2501` → Auto; `?` and `47`/`1047`/`1049` → alternate screen on/off
     (enter: save current, current := known off; leave: restore saved; both are
     no-ops when already in that screen); `CSI ! p` and `ESC c` → clear both
     (known off). `CSI ? 8 h` (DECARM), queries and other finals ignored. A
     split sequence is carried (cap 32, like `mouseModeTracker.carryTail`).
   - Published state is one `atomic.Uint32` (knownDirect, direct, knownAuto,
     auto: the *effective* value for the pane's current screen). `feed` runs
     under `r.mu`; the sink pump reads lock-free. Initial: unknown.
   - `seedBytes()`: per known mode `CSI 8 h|l`, `CSI ? 2501 h|l`; unknown → nothing.
2. `Router.Route` feeds the tracker for every branch (registered, excluded,
   gone, pending).
3. `Router.Register`: create the tracker if absent, and
   `if s, ok := sink.(*outputSink); ok { s.bidi.Store(t) }` under `r.mu`
   (`Register` takes an `io.Writer`; nil sinks and fakes are unaffected; no
   `newOutputSink` signature change). `outputSink.bidi atomic.Pointer[bidiTracker]`.
4. `outputSink` pump, `FrameSeed` case, first line: append `seedBytes()` to
   `f.payload`, before `s.pred.onSeed`, `s.pred.observe`, `s.mouse.Feed`, so all
   see the same bytes. They go at the END of the seed, after the final CUP and
   `?25`: `render.Seed` opens with `?1049l`/`?1049h`, which in the fork saves and
   restores bidi, so bytes written before them would be undone. Written last they
   set the effective value for whichever screen the local pane ends up on.
   Precedence: when the tracker knows a mode it overrides a token-set one
   (they agree unless the tracker is stale after a respawn); when it does not
   know, the token stands (the fork format covers pre-attach).
5. Consumer map: `predictor.onSeed` / `predictModel.feed` (verify the guard filter
   passes `CSI 8 h` / `CSI ? 2501 h`/`l` untouched; test); `mouseModeTracker.Feed`
   ignores them; `gfx.Replay` is written before the seed (unaffected); the
   renderer writes verbatim; seeds over the frame limit are chunked by
   `wire.WriteStream`, so tests join all `FrameSeed` chunks.
6. Docs: `docs/agents/bridge-daemon.md` bidi paragraph: tracker, per-screen
   model, precedence, off replays as off; gaps (mode set before the daemon first
   saw the pane → needs fork token; `respawn-pane`; toggles during `%pause`, a
   reconnect gap or the pre-bind window replay stale-but-known).

## Steps (each green: `cd picker && go test -race ./remotebridge/...`)

1. Red→green `bidimode_test.go`: set/clear Direct and Auto; `4;8` combined; every
   split offset; `CSI ? 8 h` ignored; RIS clears, DECSTR is dropped; alt enter hides main
   value (effective off) and leave restores; alt toggle while in alt; mode text
   inside OSC/APC bodies ignored; never-seen → `seedBytes()` empty (pins today's
   behaviour for the gap).
2. Red→green `bidiseed_test.go` through production entry points with real
   `outputSink`s (`net.Pipe` drained with `wire.ReadFrame`), `Router.Route`,
   `Register` and `wireRenderer`/the `resetWindow` re-registration:
   - (a) output seen between control attach and sink registration, then the
     attach seed carries `CSI 8 h` (named exactly that, not "initial attach");
   - (b) reseed on the same sink; (c) detach/re-attach: re-register a fresh sink
     via the `resetWindow` path, its seed carries it;
   - off stays off: unseen pane → no bidi byte; set then reset → `l` bytes;
   - toggles followed: on, off, on; alt-screen case seeds effective value;
   - precedence: seed payload with token `CSI 8 h` and tracker known-off → last
     bidi byte is `l`; tracker unknown → token stands;
   - predictor-enabled sink keeps the seed bytes intact.
3. Docs; `nix build .#lint`, `nix flake check`, `nix build .#default`.
4. Code-review gate, `/deslop`, push, PR (`Refs #1374`; fork dependency stated).

## Critic notes applied (revision 1, accepted)

- Screen starts *unknown*: until the first `47`/`1047`/`1049` the tracker does not
  know whether the pane is on main or alt. A transition seen from an unknown
  screen makes the modes unknown (an enter keeps a mode already known off), so a
  daemon that first sees a pane mid-alt never replays a stale value. One test.
- `ESC k` (title) bodies are skipped like OSC/DCS/APC.
- Doc gaps added: while the host pane is in alt only the alt (effective) value
  is seeded, so the local main screen's bidi can differ after the program leaves
  alt; the pump reads the tracker when it handles the seed, so it may include
  output routed after the capture (that output's own frame re-applies it).

## Out of scope

SCP (`CSI Ps SP k`) stays unseeded (no read source). The fork's
`pane_private_modes` change. Evicting tracker entries.
