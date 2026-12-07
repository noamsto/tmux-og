# Bridge: Graphics and Image Paste

## Bridge Graphics

Kitty graphics crossing the remote bridge are localised by
`picker/remotebridge/graphics`, in each pane's output-sink pump. Active
whenever both the remote bridge (`programs.tmux-og.remote.hosts`) and the
agent-carousel toggle (the `aeye` flake input) are wired in — no separate
option.

- **What the remote emits splits into two independently-driven halves
  (#574).** The **relay capability** (the sixel drop gate plus
  `OG_RELAY_GRAPHICS`) is fully local and continuous — see below. The
  **advertised termname** — what aeye's `chooseRelayBackend` reads off the
  remote's own `client_termname` to pick kitty placements vs block art — only
  ever changes by dialling a whole new control client, and only on the
  `prefix + I` carousel gesture, never on a poll. Before #574 the daemon
  advertised whichever terminal *launched* the bridge, frozen for its life;
  viewing that same mirror from a different terminal got kitty placeholders
  (`U+10EEEE` tofu) or a dropped sixel it could actually paint.
- **A control client's `client_termname` is exactly its `TERM` at dial time,
  and tmux has no runtime setter for it** — measured on the pinned 3.7c:
  `refresh-client`'s own usage string carries no termname flag among
  `[-cDlLRSU] [-A pane:state] [-B name:what:format] ...`. So the only way to
  change what the remote sees is a new control client, dialled with a fresh
  `TERM` — there is no seam that patches the live one.
- **Replacement rides the carousel gesture rather than a poll because aeye
  picks its backend once per viewer *launch*, not continuously.** A poller
  that replaced the control client on every terminal switch would race
  `prefix + I`: a replacement still in flight when the keypress lands leaves
  the freshly-launched viewer reading the *stale* termname and painting tofu
  — the exact symptom this exists to fix. Tying the replacement to the
  gesture instead makes it deterministic (nothing happens until a viewer is
  about to launch) and bounds its cost to at most one dial per human
  keypress.
- **The multi-client rule is capability intersection, never last-writer-wins
  or `list-clients` order.** Every non-control client attached to the mirror
  session votes on two ANDs: `kitty` iff every one of them carries an
  `xterm-kitty`/`xterm-ghostty`-prefixed termname, `sixel` iff every one's own
  `#{I/f:sixel}` — tmux's own per-client capability interrogation — reads `1`.
  `client_termfeatures` is still read alongside it, only for the raw
  diagnostic — the kitty-prefix check reads `client_termname` alone; the sixel
  bool itself is never re-derived from matching tokens in `client_termfeatures`.
  Control-mode clients are excluded
  outright — their `client_termfeatures` (and `#{I/f:sixel}`) is always
  empty, so counting one would force sixel false and could hand it the
  termname pick for a "client" that paints nothing. The advertised termname
  is the lexicographically **smallest** termname among the clients that
  witness the AND'd kitty capability, so the identity is a pure function of
  who is attached rather than of attach order. No client attached at all
  keeps whatever was last advertised — a mirror nobody is looking at is not
  evidence to degrade it to block art.
- **The discovering `prefix + I` is nacked with a "press again" message,
  never queued across goroutines.** The ctl handler resolves, compares
  against what the live client actually advertises, and raises the
  replacement *before* `cst.submit` and *outside* `ctlState.mu` — it cannot
  block waiting on main-loop progress while holding that lock, because
  `repair()` → `reconcileWindows` → `cst.forgetWindow` takes the same mutex,
  and a blocked handler would deadlock against the very repair its own raise
  depends on. A differing termname therefore returns `"re-dialling for
  <term> — press again"` instead of running the carousel; the press after
  the swap lands submits normally, and same-terminal viewing is never nacked
  at all because the resolved termname never changed.
- **The ssh `ControlPath` is per-dial, owned by the transport `child` that
  dialled it**, reached everywhere through one accessor: "the path of the
  most recently started child that is still open." During a replacement's
  overlap that is the new, still-unverified master; once an aborted
  replacement's new child closes, the accessor falls back to the surviving
  old path; once a successful swap closes the old child, it reports the new
  one. Getting this wrong is not cosmetic — the graphics fetcher and the
  paste upload both read the path through this same accessor, and a consumer
  stuck on a dead child's path hands ssh a `-S` that no longer exists, which
  makes `ControlMaster=auto` *silently* stop multiplexing and re-authenticate
  per fetch with no tty, on exactly the path a failed replacement is supposed
  to leave untouched.
- **Two honest limits, not bugs.** An already-open carousel viewer never
  re-picks its backend — aeye chooses once at process launch, so the
  guarantee is "the *next* `prefix + I` paints correctly," never "an open one
  repaints." And a real client attached **directly** to the remote session
  (not through this bridge) defeats the whole mechanism: aeye's reader
  requires every client of that session to be control-mode, so one real
  client there makes it fall back to an untargeted `display-message` this
  daemon does not control. Detecting that state would cost a remote
  round-trip per carousel press to change nothing steerable, so it is a
  documented limitation, not a guarded path.
- **Placements need nothing.** Kitty unicode placeholders are ordinary grid
  text, so they cross the bridge (and survive `capture-pane` reseeds) on the
  normal text path. Only the store's `t=f`/`t=t` payload — a path on the
  remote filesystem — is host-bound.
- **`allow-passthrough all` is asserted on both ends.** The global stays `on`,
  and `on` releases a DCS passthrough only for a pane a client can see — which a
  *control* client never is. `markRendererPane` stamps the local mirror pane
  (#464); `PassthroughAllCmd`, sent from `setupWindow` beside
  `AggressiveResizeOffCmd`, stamps the remote window (#529).
  **The option does not gate whether a store reaches `%output`.** Measured on a
  scratch server with a control client attached: a pane emitting an `\ePtmux;`-wrapped
  kitty APC produces a byte-for-byte identical `%output` line under
  `allow-passthrough off` and `all`. `%output` is built from the raw pty buffer
  (`control_append_data` → `window_pane_get_new_data`) before `input.c` parses
  anything, and the option is consulted only in `input_dcs_dispatch`, which
  decides what reaches the *screen* and its tty clients. So the remote stamp
  cannot be what lets a store cross the bridge, and the real mechanism is
  unidentified — most likely sender-side, the image tool declining to emit at
  all when its pane's passthrough is off. Worth settling before anyone relies on
  it: a regression here will not look like the option being unset.
  The remote half is `-w`, not `-p`: pane options inherit from the window's, so
  one command covers panes the remote splits later — which the carousel always
  is.
- **The proxy's kitty path** scans kitty APCs out of the stream (bare and
  `\ePtmux;`-wrapped), rewrites `t=f`/`t=t` payloads to a locally-fetched copy,
  drops `t=s` and any fetch it cannot satisfy (a stale path renders the
  *wrong* image; a blank one self-heals), and re-wraps exactly once for the
  local tmux. `t=t` ("transmit, then delete") is downgraded to `t=f` on
  localisation — the payload now names our local cache copy, and honouring
  the sender's delete-after-read would have the local terminal unlink what
  the fetcher just wrote.
- **`o=z` (zlib) uploads cross intact because nothing inspects them.**
  `rewrite` swaps only the base64 *path* payload of `t=f`/`t=t`; `o`, `S`, `s`,
  `v`, `f` and `m` are copied as-is, and the fetcher copies file bytes
  opaquely. Pinned by `compress_test.go`. That test found two chunked-upload
  bugs, since fixed: `Coalesce` dropped a superseded `a=T` head but not its `m=`
  continuations (which carry no `a=`/`i=`), orphaning them; and `Replay`
  retained only a chunked upload's `m=1` head, so the terminal's chain stayed
  open and swallowed the next store. A store whose head has `m=1` is now never
  superseded, never retained, and evicts the id's earlier entry.
- **A complete bare sixel is relayed byte-for-byte, never re-wrapped in a
  passthrough.** tmux itself parses sixel — `tty_cmd_sixelimage` clamps it to
  the pane and positions it at the pane's cursor — while the passthrough sink
  `tty_cmd_rawstring` does neither, so a wrapped sixel would land wherever
  tmux last left the real cursor, unclipped, and be destroyed by the next
  redraw. Relaying means forwarding unchanged; a `\ePtmux;`-wrapped sixel
  keeps today's drop for exactly that reason.
- **The gate is the AND of every non-control client's own `sixel`
  terminal-feature currently attached to the mirror session** — not, since
  #574, a single sample of whichever client launched the bridge.
  `#{I/f:sixel}` is interrogated continuously off `list-clients` (the
  daemon's `watchLocalClient` watcher, nudged through `@bridge_nudge` — touched
  by the config's `client-session-changed` reflow and its gated
  `client-detached` hook, never by a session-scoped hook, #820) rather than
  once via a launch-time
  `display-message`, and every `Proxy.Filter` plus the `OG_RELAY_GRAPHICS`
  publish site load the *same* `graphics.RelaySource` cell, so the local drop
  and the published value can never disagree. Still deliberately tmux's own
  render condition underneath: anything narrower relays images tmux only
  draws as a `SIXEL IMAGE (WxH)` placeholder (#319's symptom). tmux enables
  `sixel` for no terminal by default, so `programs.tmux-og.sixelTerminals`
  (a list of TERM strings, each getting a `*` suffix) is what emits `set -as
  terminal-features '<term>*:sixel'`.
- **The capability is published to the remote** as `OG_RELAY_GRAPHICS`
  (`sixel` or empty; its only reader is the `aeye` input's carousel) in the bridged remote **session**'s environment via
  control-mode `set-environment` — the same cell that gates the local drop,
  now **re-resolved continuously as the viewing client set changes** (#574)
  rather than computed once at launch, so the remote can never emit what
  we'd drop nor withhold what we'd relay. A capability change re-publishes
  immediately with no re-dial and no attach; `repair()` also re-sends it
  on every reconnect, changed or not (still owner-guarded), since the outage window is the one
  stretch in which a capability change had no live connection to publish on.
  **With two or more controllers on one session the slot holds the size
  owner's values** (`@og_bridge_owner`, #979; design:
  `docs/superpowers/specs/2026-11-02-relay-env-follows-owner-design.md`,
  #1035), not whichever daemon wrote last. Every publish (startup,
  `repair()`, `watchLocalClient`, claim; the carousel press, below, is the one
  deliberate unguarded write) is one
  `if-shell -F -t '$N'` guarded by
  `#{?#{@og_bridge_owner},#{m:<token>|*,#{@og_bridge_owner}},1}` (record unset
  or ours), evaluated remote-side so racing claims cannot leave a stale write
  (`relayOwnedCond`). A claim publishes in the same batch as its record write
  (`claimWith`); a survivor's release of a departed owner's record carries
  the releaser's own values inside the same `if-shell` branch
  (`ownerReleaseCmd`); only the survivor whose release cleared the record
  writes, and the release-branch writes need no guard (the branch's own unset
  just cleared the record). A claim or release whose view moved while it was in
  flight republishes once it is sent (`catchUp`), since the change watcher's
  guarded write was skipped while the record was foreign.
  Teardown (`owner.envTeardown`, `relayEnvTeardownCmd`) reads the session's
  clients and unsets, guarded by the `session_attached` it read, only when no
  other control client is attached; a tty client does not block it. With other
  controllers attached, a departing owner instead sets relay empty and unsets
  the cell, guarded on its own token (`relayEnvRelinquishCmd`), so a survivor
  never inherits a capability its terminal lacks. Unpinned
  (identity read failed, size ownership off) keeps the old unguarded writes
  and the unconditional unset. The unset still lands only on a clean exit:
  the dominant teardown path is SIGTERM, where the transport is already gone
  and nothing is sent, so a stale value is then corrected only by the next
  bridge's write, and a direct attach to that remote session in the gap can
  read it. **Mixed capability:** a carousel launched while the user is on
  the sixel controller relays sixel, and the non-sixel controller's own
  `Proxy.Filter` drops it; one launched from the non-sixel controller takes
  the kitty/carousel path, whether or not its activity claim has landed yet
  (the press publishes, below); an already-running `aeye` keeps its
  launch-time env. **The carousel press carries its own controller's values**
  (#1071): the `carousel` verb (`publishesEnv`) sends, in the same ordered
  control-mode batch and before the `run-shell`, unguarded `set-environment`
  writes of the pressing daemon's own relay (always; empty means no
  capability) and cell (only when `<w>x<h>` is canonical and <= 512; unknown
  writes nothing, so the launch inherits the slot), via `pressEnvCmds`
  (`relayenv.go`), and queues an owner claim (`sizeOwner.requestClaim`, one
  flag per press, nothing per keystroke). Unguarded because the owner guard
  is the lag being fixed: the record still names the previous controller
  until this daemon's claim lands (<= 1s reveal tick). Written to the session
  slot, not onto the launched command's env, because aeye's toggle
  (`tmux-claude-images`) opens the viewer with `new-pane`/`split-window -e
  AEYE_BRIDGED -e AEYE_CELL_PX` and never forwards `OG_RELAY_GRAPHICS`, so the
  viewer pane reads the session slot. Pinned by
  `TestCarouselPressCarriesPressingControllerEnv` (`relayenv_live_test.go`).
  Residual edges: an already-running `aeye` keeps its launch-time env; a
  controller with an unknown cell size inherits the previous owner's cell
  until its claim lands; a late publish from the previous owner (view change,
  `repair()`, or an activity claim queued just before the switch) can
  overwrite the slot between the press's write and the launch; and if the
  queued claim's read or send then fails, the slot keeps the pressing
  controller's values while the record still names the previous owner, until
  the pressing controller's next activity claim (the press keystroke queues
  one itself, so this needs a failure in that window and no further typing).
  The record write is not folded into the press batch: an unconditional
  `ownerClaimCmd` there would bypass the claim's enforce/flag steps (#979).
- **The local cell size is published beside it as `AEYE_CELL_PX=<w>x<h>`**
  (`CellEnvVar`; cross-repo contract with aeye's `cellsize.go`, which cuts
  carousel crops to the preview box's shape). A control-mode client has no
  pixel size, so the remote tmux answers CSI 16 t with a default and only the
  bridge knows the real one. The value is the mirror session's non-control
  clients' `#{client_cell_width}x#{client_cell_height}`, and **every such
  client must agree** (same rule as the sixel AND): a disagreement, or any
  client reporting empty, zero, non-canonical or >512, leaves it **unset**,
  never a guess. Same publish sites as `OG_RELAY_GRAPHICS` (startup, `repair()`,
  `watchLocalClient` on change, claim, release; teardown under the rule above), via `CellEnvSyncCmd`, so an
  unknown size also clears a value an earlier bridge left. It follows the
  same owner guard, claim and release batching and teardown rule as
  `OG_RELAY_GRAPHICS` above (`relayEnv`). Until a client is
  attached the launcher's `--cell-w`/`--cell-h` (`OG_BRIDGE_CELL_W/H`, read from
  the launching client) seed it. The carousel launch inherits the session
  slot through the remote `run-shell`, after the press's own writes above.
- **OSC 1337's inline-image verb (`\x1b]1337;File=`) is recognised and
  dropped, whole or partial — never relayed.** Structurally impossible: tmux
  has no inline-image handling, so the only route out is a passthrough, and
  `tty_cmd_rawstring` positions and clips nothing, the same failure mode as a
  wrapped sixel. No capability is lost — foot, WezTerm and iTerm2 all speak
  sixel, so the sixel path already covers the named set. Only the
  inline-image verb is scoped in: the rest of the OSC 1337 namespace
  (`CurrentDir=`, `SetUserVar=`, `RemoteHost=`), which a remote shell emits
  routinely, still forwards verbatim.
- **A truncated sequence is dropped unconditionally, regardless of relay
  policy** — policy governs complete sequences only, the #319 invariant.
  Overflow now enters a discard-to-next-ESC state rather than emitting the
  tail as text: a sixel body contains no ESC, so the discard ends exactly at
  the corrupt image and cannot latch onto later output.
- **A sixel does not survive a bridge reseed.** `capture-pane` returns text,
  so a reseed loses the image as it loses any non-text cell content; the
  kitty path's `retain`/`Replay` doesn't apply here — a kitty `U=1` virtual
  placement is position-independent, while a sixel is painted at the cursor the sender
  left, so replaying one after a reseed would paint it in the wrong place.
  The image returns on the viewer's next repaint.
- **A local attach, switch-client or window switch re-seeds the revealed
  panes that hold kitty stores (#731).** Measured on a scratch server: a
  passthrough store written to a pane of session `mirror` while the only
  client viewed a different session never reached that client after
  `switch-client` onto `mirror`; one written after did — tmux drops the store
  for a pane no client displays, while the placeholder's `U+10EEEE` cells are
  grid text and redraw anyway, so attach leaves blank boxes. aeye's own
  recovery (re-store on the hidden→visible edge / focus-in) runs on the
  *remote*, where the daemon's control client never changes and local window
  selection isn't mirrored, so it never fires. `watchReveal`
  (`daemon/reveal.go`) covers it locally: polls this session's `list-clients`
  (view keyed by client name + `client_created`, so a same-tty re-attach still
  counts) every poll tick. It is deliberately not nudge-gated: a window switch
  inside the session raises only `session-window-changed`, and a session-scoped
  hook on it would shadow every global `session-window-changed` hook (reflow,
  `mark-seen`, the carousel's `--reconcile`) in every mirror session — measured,
  indexed or not, the same trap `pane-died` hit (#647, `bridge-daemon.md`). It
  queues revealed mirror windows; the main loop's `reseedRevealed` re-seeds only
  panes whose sink still `Retained()` a store, woken by an output-less
  `has-session`. The pump
  now writes the replay *before* the seed — a `U=1` placeholder resolves its
  image only when the cell is painted, so seed-then-replay left a revealed
  pane blank. A non-virtual `a=T` put is not fixed by this: it still lands at
  whatever cursor preceded the replay — a known limitation, as it was after
  the seed. `retainMaxIDs` rose 8 → 32: a wide carousel uses one id for the
  preview plus one per filmstrip thumbnail, and the old LRU evicted the
  preview first. Residual: a B→A→B flip inside one poll interval (1s)
  produces no edge; relay-only mode (`--test-local`) retains nothing, so
  reveal is a no-op.
- **`Replay` re-localises a vanished cache copy (#1304).** It stats each
  retained file-backed store's local copy and refetches a missing one from its
  remote path, all in one batch under a single `fetchTimeout`. Files vanish
  because the cache is pruned by every pane's fetcher, oldest *write* first (a
  cache hit never refreshes mtime), and by OS tmp cleaners. A definitive failure
  (remote exit 1/3, bad header, a reply over the cap) evicts the store; a
  transient one (deadline, ssh 255) keeps it, skips this replay and starts one
  background waiter per missed batch (#1307). Through `LocalizeBatch` it joins
  still-in-flight detached fetches (no second ssh for an in-flight path; its
  8-slot cap is per call, so a path queued for a slot after its fetch finished
  pays one more header round trip). A landed fetch is recorded for the entry
  it was started for (a newer store for the same path never uses it) and
  calls the sink's retry hook once per batch. The hook marks the sink
  `replayOwed` and wakes the main loop with the output-less `has-session`
  wake (`wakeCmd`); `reseedOwedReplays` (beside `reseedRevealed`) re-seeds the
  pane only when it is open, unpaused, drained, still deferred (`gfxDeferred`)
  and shown by a local client (`revealQueue.shows`, from the reveal poll). The
  retry `Replay` uses the fetched file with no round trip. At most
  `maxReplayRetries` (3) consecutive misses per id start a waiter; a waiter
  whose batch all fails notifies nothing. Residuals: the shown set is up to
  one poll (1s) stale, so a hide just before the retry can still replay into
  the hidden pane; a finished ssh 255 is re-fetched once by the waiter; a
  proxy built without the hook (`newOutputSink`, tests) retries nothing, as
  before. Pinned by `TestRevealRetriesADeferredReplayWhenTheFetchLands`,
  `TestReseedOwedReplays*`, `TestWatchRevealPublishesShownWindows`,
  `TestProxyReplayRetry*`, `TestProxyStaleReadyFileIsNotReplayedAfterAFreshStore`,
  `TestProxyCloseStopsWaiters`, `TestProxyNoHookStartsNoWaiter`. The sink
  refreshes `hasImages` after the replay too.
- **`Replay` restores an animated image, not just its root store (#1367).** A
  retained id keeps its `a=f` animation frames in arrival order and its latest
  `a=a` control, and `Replay` emits store → frames → control, so a revealed or
  reseeded aeye carousel resumes its loop instead of freezing on the static
  root. Frames count against the same `retainMaxIDs` budget as stores (the
  invariant `len(order)+framesRetained <= retainCap`); the first frame that
  would exceed it drops that id's frames, which then replays store-only as a
  still (a store admitted onto a full budget trims the oldest ids' frames the
  same way — frames yield to stores, never the reverse). Replacing or
  deleting the image drops its frames and control, an `a=f` head with `m=1`
  drops them too (its continuation chunks are gone), and
  a frame for an id with no retained store is ignored. A frame's vanished
  local file is re-localised in the same fetch batch as a store's, but frames
  have no background retry: a frame that cannot be restored this replay leaves
  the id a still until the next reveal, and a frame the remote cannot serve at
  all is not evicted (unlike a store), so its fetch repeats on every replay
  until its frames are dropped — the store replaced, the id deleted, or a
  budget trim or `m=1` head drops them. Pinned by
  `TestProxyReplayReemitsFramesAndControlInOrder`,
  `TestProxyOverBudgetFramesReplayStoreOnly`,
  `TestProxyReplacingStoreDropsFrames`, `TestProxyDeleteDropsFrames`,
  `TestCompressedFrameReplayRelocalisesVanishedFile` and
  `TestCompressedChunkedFrameHeadDropsRetainedFrames`.
- **Sixel over the bridge is megabytes per repaint**, not the short path
  kitty's `t=f` sends — a real cost, not parity with kitty. A sink frame
  dropped under that burst truncates the sequence, which the
  discard-to-next-ESC and `reseedDropped` paths repair.
- The once-per-pane "client has no sixel terminal-feature" diagnostic lands
  on `${sock}.log`, the daemon's stderr file the launcher redirects to — named
  here because a user cannot be expected to know it exists.
- **Fetches** ride the daemon's own ssh `ControlMaster` socket, so they never
  share the control stream with live terminal output. Cache key is
  `(path, mtime, size)` — mtime matters, since viewers rewrite scratch frames
  at a stable path while panning. Each caller waits at most the 2s
  `fetchTimeout`, so a hung socket or a stalled remote `stat`/`cat` drops that
  store instead of freezing the pane's stream; the ssh itself runs detached
  under `bgFetchTimeout` (60s, #558), so a timed-out transfer still warms the
  cache and a hung ssh dies at 60s. A header-only reply
  for a key whose local copy is gone refetches in the same call (#1304); an
  empty-key empty reply — a zero-byte file — errors transiently, no retry.
  The cache defaults to `$XDG_RUNTIME_DIR/og-gfx`, else `os.TempDir()/og-gfx-<uid>`
  (`-gfx-cache` / `OG_BRIDGE_GFX_CACHE` override it). The daemon refuses a dir
  that is a symlink, not a directory, foreign-owned or group/other-accessible,
  overrides included: fetching is disabled and every proxy runs relay-only.
  Cache files are written via temp file + rename, so a planted symlink is
  replaced, not followed. A reply over `-gfx-max-bytes` kills the ssh and is a
  definitive failure; ssh stderr is discarded.
- **Coalescing** drops a store a later one in the same batch supersedes — a
  batch is whatever one `Scanner.Feed` call returns, which in the daemon's
  wiring is one pump-drain's worth (every queued `FrameOutput` handed to the
  proxy in one call). Never coalesced across an `a=d` delete for the same id.
- **`prefix + I`** runs `tmux-sidebar images` (#1305; see `scripts.md`), which
  owns the mirror branch: inside a mirror window it asks the remote (ctl verb
  `sidebar`, `carousel` on a daemon without it), so the carousel is a remote
  split mirrored back like any other structural change. Locally the viewer is
  the window's sidebar slot, shared with the crew dash: launched with
  `AEYE_SPLIT=side AEYE_FLOAT=never` so it is always a side split, never a
  float. aeye's toggle is session-wide, keyed on `@claude_img_src`, so any
  viewer for the owner is killed first and the new one found by key and
  stamped (`@og_sidebar images`, `@pane_pref_width 40,20,0,40` on a fresh open; a switch
  carries the previous view's `@pane_pref_width`) before tmux-sidebar's own
  resize. Switching dash -> images always kills and relaunches the viewer on a
  visible pane, so its kitty stores are re-sent rather than painted into a
  hidden one. aeye has no start-position flag, hence no way to ask for a
  particular image on open. A kitty (non-tmux-pane) host falls back to the
  plain launcher and leaves the slot untouched.
- **A press that opens nothing still reports itself, as a local status
  message** (#593). Nothing the remote can say reaches the user: its only
  client is the daemon's control client, which renders no status line, so a
  `display-message` there evaporates — which is why the empty-manifest and
  missing-binary paths used to open a 90%x90% float on the remote and mirror
  it home to say one sentence. The remote script now stamps its outcome
  (`ok` / `noimages` / `nobin`, plus `nocrew` / `nosidebar` / `noslot` / `nopane` from `tmux-sidebar`, see `bridge-daemon.md`) on the ctl pane as `@og_carousel` (the
  `dwindle-toggle` verb's daemon-sent `if-shell` stamps `dwindle-on` / `dwindle-off` /
  `dwindle-grid` on the same option) and
  `daemon/carouselprobe.go` reads it back: a session-lifetime seam like
  `viewReplacer` (its two sides are closures over `Run`'s locals), armed by
  the ctl handler *after* the submit, with a timer `runConn` selects on —
  a press with no images changes nothing the mirror can see, so its own reply
  block is the last thing that would wake the loop. The read happens on the
  main loop, the only place a round-trip may run. Verdicts are a **closed
  set**, since the option is remote-derived; an unrecognised one says nothing
  but still stops the probe. An **empty read is not an answer** — the stamp
  rides a `run-shell -b`, so it lands a few forks after the press — hence
  bounded retries (250ms x 8), past which the press is treated as launched.
  `ok` is stamped before the `exec` so the common case stops the probe
  instead of burning that budget.
- Remote host needs `tmux-claude-images` and `resvg` on PATH.
- **A squeezed carousel is restored by `tmux-pane-pref-width`** (#1056, #1221;
  see `scripts.md`): a tiled carousel pane outside its band (`40,20,0,40` on a fresh open) grows
  back to a usable width. A mirror window skips it, because its geometry is the
  remote's, so the remote host must run a tmux-og build with the guard and have
  reloaded its conf.

## Bridge Image Paste

`ctrl+v` with an image on the *local* clipboard works inside a mirror pane
(#361), even though the agent reading it runs on the remote host. The
mechanism is in `picker/remotebridge/daemon/paste.go`; the design spec
(`docs/superpowers/specs/2026-09-03-clipboard-image-paste-mirror-design.md`)
carries the measured evidence.

- **A paste is one byte, however many images.** `ctrl+v` delivers `0x16` on stdin and the agent
  then reads the *system clipboard itself* — so in a mirror the byte reaches
  the remote and the remote clipboard (headless: absent) is read. The daemon
  intercepts the byte in `pumpInput`, the only component that is both local
  (can read the local clipboard) and holding the ssh `ControlMaster` (can
  ship the bytes). The one byte can carry several images (see "Several
  images" below); the agent never sees more than the paths typed into its
  prompt.
- **Gated and conservative, not a security boundary.** Interception fires
  only when the remote pane's `@bridge_proc` resolves (`manifest.ForCommand`,
  so `.x-wrapped` and `agent-host-*` names too) to an agent manifest whose
  `image_paste` field names a delivery mode the daemon implements AND the local
  clipboard actually holds an image. The set is data: a new agent is one
  `image_paste = "path"` line in `picker/agentdetect/manifest/manifests/*.toml`
  (`pasteModes` in `paste.go` is the implemented set;
  `TestManifestPasteModesImplemented` pins the two together). The only mode is
  `path` (the remote path plus a trailing space typed into the prompt); a mode
  is added only when an agent is measured to need one. Measured live (#1406,
  scratch tmux pane, real PNG, clipboard unavailable, path typed then a prompt
  asking the colour): **claude**, **pi** (earlier, #361), **agy** 1.5.25 and
  **cursor-agent/grok** 2.0.9 all read a typed path with a tool and answered
  correctly, so all four are `path`. **codex** was not installed on the
  measuring host: unmeasured, no `image_paste`, so it stays pass-through and a
  ctrl+v with an image on the clipboard notifies `<agent> has no image paste`
  (a text clipboard stays silent). Everything else forwards the byte
  unchanged. A `0x16` inside a bracketed paste is content, not the gesture,
  and is kept. The process-name gate is a usability heuristic like every
  other `@bridge_*` field: it's daemon-sanitized but remote-derived, and a
  hostile remote that stamped it falsely would already need code execution
  in the foreground of the pane the user is mirroring — a stronger foothold
  than the exfil buys.
- **A wrapper script does not hide the agent.** The gate reads `@bridge_proc`,
  and since #956 that value resolves an agent running anywhere in the pane's
  process tree: a launcher that keeps bash foreground and runs claude as its
  child used to report `bash`, so the gate read a plain shell, forwarded the
  byte silently and the remote agent answered "no image in clipboard". The
  remote's resource poller stamps the tree agent on `@og_pane_agent`
  (`bridge-shipped-state.md`, "Remote Agent Status") and the daemon resolves
  `@bridge_proc` to it when the foreground command is not itself an agent, so
  the same value fixes the mirror's process icon. Because the tree agent rides
  the poller's ~5s cadence, the gate can lag: an agent that exits may still read
  as present for up to one poll (and the option persists if the poller stops,
  accepted).
- **Every pass-through on a possible agent pane says why.** **Silent**
  forwards: a non-agent `@bridge_proc` (shell quoted-insert), and an agent
  pane whose clipboard listing succeeded with no `image/*` type (on macOS, no
  PNG/TIFF/JPEG/GIF class) — text, the
  agent's own answer is accurate. **Notified** forwards (ONE `tmux-og:
  ctrl+v forwarded to the remote: <reason>` per gesture, however many drops
  the frame carries): the `@bridge_proc` gate lookup failed (local
  `list-panes` error/timeout, pane row missing, `@bridge_proc` not yet
  stamped); on an agent pane, the clipboard probe can't tell (no
  `xclip`/`wl-paste`/`osascript` on PATH, or every listing failed/timed out —
  the reason is the tool's own stderr line, e.g. `wl-paste: Nothing is
  copied`, so an empty clipboard notifies too under wl-paste; on macOS
  `clipboard info` succeeds on an empty one, so that forward is silent); or the clipboard offers only an `image/*`
  type outside `imageTarget`'s table, e.g. `image/tiff` (named in the
  message). These forward because no image target was picked, and forwarding
  keeps a remote-side clipboard paste working; swallowing is reserved for
  "picked an image target, failed to deliver it" — which is why BMP (in the
  table) is swallowed and reported, see "Failures are visible". These
  notifies run async so a wedged local tmux — the likely cause of a gate
  timeout, and what `notifyLocal` forks — can't freeze the pane's input.
  **macOS controller:** none of the Linux tools exist, so `osascript` (always on
  PATH) lists `clipboard info`; a PNG class or a `TIFF picture`/`JPEG picture`/`GIF picture` (how osascript
  prints those types) counts as an image,
  extracted with `the clipboard as «class PNGf»` — a hex `«data PNGf…»`
  literal decoded in Go (read bounded at 2×`pasteMaxBytes`+overhead), so TIFF
  screenshots paste as `.png` with no temp file and no `pngpaste`.
- **Several images (#1461).** One `ctrl+v` pastes every image the clipboard
  holds: N paths, one space each, in clipboard order, in ONE insert. N=1 is the
  old path byte for byte (`pasteInsert` is unchanged; the single image is the
  N=1 case of the same code).
  - *Sources and precedence.* **macOS:** when `clipboard info` lists
    `«class furl»`, a JXA call (`osascript -l JavaScript`, `NSPasteboard` read
    as `[NSURL]`, file URLs only) prints one POSIX path per line; image files
    become items. Files go first because Finder can attach the file's icon as
    TIFF, which the old probe would have pasted instead. A JXA *failure*
    (error, timeout) never falls through to the image-class probe: the byte
    is forwarded with `copied file list unreadable: …`, and `«class furl»`
    listed but an empty read forwards `copied file list is empty`. A JXA
    *success* with no image file never falls through either: the byte is forwarded with `no image among
    N copied file(s)` (a copied PDF never pastes its icon). With no
    `«class furl»` and an image class, several photos copied from
    Preview/Photos are `pasteboardItems`: the probe returns today's one-item
    probe plus an `expand` that runs in the paste goroutine (a JXA call counts
    items carrying `public.png`/`public.tiff`/`public.jpeg`; with two or more,
    item i is extracted as base64 PNG). A count of 1, or a JXA failure, pastes
    the lone image as before. A text paste makes one `osascript` call; a lone
    screenshot adds one JXA count call run beside its extract (three forks,
    latency is the max, not the sum). **Linux** (`xclip`, `wl-paste`): an
    `image/*` target wins over `text/uri-list`, as before; else a
    `text/uri-list` target is read (`xclip -t text/uri-list -o`, `wl-paste
    --type text/uri-list`) and its `file://` entries become items (percent
    decoded; CRLF/LF; `#` comments dropped). A uri-list with `file://` entries
    but no image file notifies `no image among N copied file(s)`; one with no
    `file://` entry (a copied link) is text: silent forward, as is an empty
    uri-list. A uri-list read *failure* forwards `copied file list
    unreadable: …`.
  - *Files.* Extension (`png`/`jpg`/`jpeg`/`gif`/`webp`, case-insensitive) is
    the gate before a file is touched; other entries are skipped and counted,
    and only `file://` entries count on Linux. The read (async goroutine) needs
    a regular file within `pasteMaxBytes`, and the bytes decide the type
    (`http.DetectContentType`): a JPEG named `x.png` ships as `jpg`; bmp/tiff/
    heic *bytes* behind an allowed extension are a per-image failure, while a
    `.heic`/`.bmp` *name* is skipped and never read. The open is
    `O_NONBLOCK` and the regular-file check runs on the descriptor, and the
    whole open+read is raced against `clipTimeout` (a FIFO swapped in, a
    stalled sshfs/NFS): a timeout is the per-image failure `NAME: read timed
    out after 2s`. The `«class furl»` JXA and the uri-list read
    run in the synchronous probe on the pump, each bounded by `clipTimeout`
    with bounded stdout (list: `pasteListLimit` 64 KiB).
  - *Caps.* `pasteMaxImages = 10`; `pasteMaxBytes` = 8 MiB per image
    (over it: that image fails, the rest go on); `pasteMaxTotalBytes` = 32 MiB
    across the images read. More than 10 images, or a running total past 32
    MiB, refuses the whole paste before any path is inserted, naming the cap.
  - *Flow.* Reads are sequential in clipboard order (a failed or oversize image
    is dropped and its reason collected); if none is left the reasons are shown
    and nothing is inserted. Else one path per survivor, `ready{paths}`, ONE
    insert (10 × ~57 bytes fits a single `send-keys` chunk), then sequential
    uploads, each under its own `pasteTimeout` child of one cancelable parent. A
    refused insert cancels them all. Worst case the hold lasts
    N × (`clipTimeout` + `pasteTimeout`), about 70 s at 10 images; nothing
    parallel, no per-image progress bar.
  - *Partial failure.* The final names each failure
    (`tmux-og: 3 of 4 images pasted; image 2 upload failed: …`, or `no images
    pasted; …` when all fail) and appends `; skipped K unsupported file(s)`
    for skipped entries. `settle` erases the whole insert (`0x7f` ×
    `insertLen`) and, when some images landed, reinserts just those paths, on
    the pump before the held-input replay, when nothing passed since the
    insert. If something passed, the insert stays and the message ends `(failed
    paths left in the prompt)` (some landed) or `(paths left in the prompt)`
    (none, more than one path inserted); a lone failed image keeps `(path
    left in the prompt)`. When some images landed, a refused erase shows the
    dropped-input message with the failures and `(paths left in the prompt)`
    (`path` when one was inserted); a refused reinsert shows it with the
    failures plus `(prompt cleared; paste again)`. When none landed, a
    refused erase keeps the failure message with the left-in-prompt suffix. Full success shows `image
    pasted` / `N images pasted`, plus `, skipped K unsupported file(s)` (shown
    as a failure-length message so it stays readable).
  - *Back-to-back pastes* need no mechanism: a second `ctrl+v` during a paste is
    held (`submitHold`, and the reading phase) and re-intercepted when the final
    replays through `handle`, so the next paste starts after the first's insert
    (pinned for two multi-image pastes).
  - *Labels:* `reading clipboard image` / `reading N clipboard images`;
    `uploading image (SIZE)` / `uploading image i/N (SIZE)`.
  - *Unmeasured / platform notes.* The macOS JXA (file URLs, pasteboard items)
    has not been run: this was built on a Linux host. The parse and fallback
    logic is unit-tested with stubs; the JXA itself awaits a manual check on a
    Mac. First use may raise a macOS TCC prompt (Files/Documents access) when a
    copied file lives in a protected folder; a denied read is a per-image
    failure. A Linux controller now needs the clipboard tool to offer
    `text/uri-list` (xclip and wl-paste do; `wl-paste --list-types` /
    `xclip -t TARGETS` show it) for copied files to paste; image data on the
    clipboard needs nothing new.
- **The paste scan survives frame splits.** `splitPasteDrops` matches
  `ESC[200~`/`ESC[201~` even when a marker straddles input frames: a partial
  match is carried in the handler's state, while the bytes themselves are
  never held back or delayed. `pumpInput` carries an incomplete trailing
  escape to the next frame but flushes it alone once `escCarryGrace` (50ms)
  expires, and that timer can beat the next frame when `send` is
  backpressured during a large paste (20 of 40 trials in a scratch probe).
  Before #938 a split `ESC[201~` left the scan stuck "inside a paste" and
  silently forwarded every later `ctrl+v` on that pane until the next text
  paste.
- **Only the clipboard probe runs on the input pump:** the TARGETS listing
  plus, when offered, the copied-file list read (`«class furl»` JXA /
  `text/uri-list`), each a fork bounded by `clipTimeout` (so a Linux host
  with both tools can block the pump up to 4 × `clipTimeout` on a wedged
  owner; known, deferred). It has to — it decides forward-vs-swallow.
  Everything after a swallow (extracting the bytes, capping at 8 MiB,
  uploading over the daemon's ControlMaster with a 5s timeout) runs async in a
  goroutine, so a slow transfer or a wedged clipboard owner never freezes the
  pane. The exceptions are the path send and a failure's
  erase: they stay on the pump (`settle`) so they keep their order with typed
  input, each one bounded `send-keys`.
- **The remote half is a path the daemon chooses.** The paste goroutine picks
  `/tmp/og-paste-<32 hex from crypto/rand>/img.<ext>` itself (`newPastePath`;
  `pastePathRe` still validates it locally) and the image rides the daemon's
  ControlMaster as ONE ssh exec whose stdin is `<path> <byte count>` on its first
  line, then the bytes. The remote script re-checks the path (no `..`, no nested
  directory), `mkdir`s its directory (no `-p`: atomic, fails on an existing dir
  or symlink, so nothing can be pre-created; 0700 by umask), writes the bytes
  to `.part` and `mv`s them to the path only when the byte count matches (a
  killed ssh makes `cat` see a clean EOF, which would otherwise leave a
  truncated image at the path already in the prompt), then prints the path. A
  failed write removes the partial file but keeps the directory, so its name
  stays reserved until the janitor sweeps it and no other account can
  re-create it behind a path a failed paste left in the prompt. The path is on
  stdin, not argv, so other local accounts cannot read it from `ps`.
  The daemon hex-`send-keys` the path plus a trailing space into the pane.
  Claude Code resolves an existing image path in the prompt into an attachment
  at *submit* (verified live), so the file may land after the path is typed;
  pi — whose own `ctrl+v` also just writes the clipboard image to a temp file
  and inserts that path — reads an injected path back with its `read` tool,
  which sends the image as an attachment (verified live). Either way the
  agent receives the image exactly as if the paste were local. The trailing
  space keeps the user's next keystrokes from merging into the path token,
  which would silently break that resolution.
- **The path goes in as soon as the bytes are read; only submission waits for
  the upload (#1158).** The paste goroutine never holds an input lock, and the
  hold has two phases, both on the pane's pump goroutine:
  - *Reading* (swallow until every image is read and the client lookup has
    returned, the lookup run beside the reads; each clipboard read is bounded
    by `clipTimeout`, and so is a copied file read; a few ms in practice): plain
    text (printable ASCII and UTF-8) is forwarded at once, and the first byte
    that is not plain text and everything after it is held. This keeps the
    insertion point where the user pressed `ctrl+v`.
  - *Uploading* (the path is already in the prompt): `submitHold`
    (`pastekeys.go`) is an allowlist. Plain text, backspace/DEL, Tab,
    ^A ^B ^E ^F ^K ^U ^W, cursor and edit sequences (CSI `A–F`/`H`/`Z`/`I`/`O`,
    `n~` except 27/200/201, SS3 arrows/home/end) and `ESC b/f/d/DEL` pass
    through; everything else and everything after it is held, in order: CR/LF,
    `ESC CR`, every CSI-u (kitty Enter and friends), `CSI 27;…~`, keypad Enter,
    bracketed-paste markers, every mouse report (a click can confirm an agent
    dialog), lone or incomplete escapes, another `ctrl+v` and every other
    control byte. Unknown means held, so an agent's rebound submit key waits
    too. `holdAll` (a trigger frame that ended inside a bracketed paste or a
    partial marker) still holds everything.
  The invariants: (a) *no splice* — the path is inserted at the pump's point in
  the input stream, before any pass-through key, so later cursor/edit keys act
  on a buffer that already holds it, exactly like a local paste (the rejected
  alternative, inserting after the upload while letting arrows through, splices
  `ab`, `ctrl+v`, Left into `a<path>b`); (b) *no submit before the file exists*
  — every submit-capable or unclassified byte waits for the final result, which
  is posted only after the upload returns; (c) *failure releases everything
  visibly* — the failure message is shown off the pump (held keys never wait on
  its tmux fork) and the held keys are replayed at once, and the inserted path is erased with `0x7f` × (len+1), synchronously on the pump
  before the replay so a held Enter cannot overtake it, when nothing passed
  through since insertion; otherwise it stays and the message ends
  `(path left in the prompt)`. A refused path send (bridge reconnecting)
  cancels the upload and shows the dropped-input message instead of
  `image pasted`.
  Mechanics: the goroutine posts `pasteResult{ready}` (path chosen, bytes read)
  and later the final result on `done` (buffer 2); `pumpInput` calls `settle` for
  each, which sends the path, replays held frames through the uploading
  classifier at ready, and at the final does the erase, the message and the
  replay through `handle`, so a held `ctrl+v` is intercepted like any other.
  Passed frames skip `splitPasteDrops`: that is sound because paste markers,
  lone ESC, incomplete escapes and `ctrl+v` are always held and every passed
  sequence leaves the scan at rest (`TestPassedInputLeavesPasteScanAtRest`).
  A conn close during a paste drains ready and final before `pumpInput`
  returns (up to N × (`clipTimeout` + `pasteTimeout`) for N images). Nothing is held past the
  upload's own bounds.
- **A paste shows progress (#1007).** From the swallow until the upload ends, the
  paste goroutine paints `<spinner> reading clipboard image · 0.5s`, then
  `<spinner> uploading image (1.2 MiB) · 1.5s` (for several images `reading N
  clipboard images`, `uploading image 2/3 (1.2 MiB)`), as a local `display-message -c`
  refreshed every 250ms (`pasteTick`; one fork per tick, only while a paste
  runs). Each frame carries a ttl of four ticks, never `-d 0` (which persists
  until a keypress), so a dead daemon or a goroutine that never reports leaves a
  message that expires on its own. The ticker is joined before the terminal
  message, so no frame paints over it: success shows `image pasted` (`N images pasted`) for 1.5s,
  every failure its usual message. Bytes sent are not shown: the upload is one
  `ssh` exec with no progress hook.
  **Client targeting:** the daemon cannot tell which client sent the byte, so
  `activeClient` takes the mirror session's highest `#{client_activity}` (first
  listed on a tie) at the start of `paste()` — one `list-clients` fork off
  the input pump, run concurrently with the clipboard extract. Every message of that paste, failures included, goes to that
  same client, so another client of the session never sees it. With no client
  attached, or the chosen client detaches mid-upload, messages fall back to the
  session-wide `notifyLocal`. The `list-clients` lookup and the ticker's join are
  bounded by `clipTimeout`. Covered by
  `paste_progress_test.go`, whose scratch-server test attaches two clients as
  panes of an outer server and reads each one's screen with `capture-pane`.
- **Cleanup is a janitor, not a delete.** The path is read at *submit*, which
  can be minutes after the paste, so the store script sweeps sibling
  directories older than 60 minutes instead of deleting on inject. The sweep
  runs after the file is written and the path printed, as a detached
  background job with all three fds redirected, so the ssh reply never waits
  for it (it scales with the remote `/tmp` entry count: ~20 ms inline with
  15k entries).
- **Where the time goes (#1158).** Measured on loopback against a private
  `sshd` with a fish login shell, real `xclip` on `Xvfb`, median of 6, 20 KiB /
  1 MiB. Before: ctrl+v → path in the prompt ~120 / ~114 ms (the path landed
  after the upload); gate 3.7, TARGETS 1.9, client lookup 3.5, extract 1.5 /
  3.9, the single ssh exec ~105 / ~98 of which ~78 is the remote login shell
  starting (a no-op `sh -c true` exec costs about the same), ~20 the inline sweep.
  After: path in the prompt ~10 ms after the swallow; upload ~75 / ~82; full
  gesture to a submittable prompt ~84 / ~92 ms. One ssh exec per paste
  before and after; sequential tool listing and ticker forks contending with
  the upload were measured and ruled out. The ~78 ms remote login-shell
  startup is the remaining floor: only a resident remote helper would remove
  it, at the cost of a remote process lifecycle (reconnect, orphan cleanup),
  so it is left as a follow-up. Shipping the bytes through the control-mode
  stream was rejected: it head-of-line blocks live pane output.
- **Failures are visible.** After the byte is swallowed, any failure (BMP —
  which the agent's path regex excludes — oversize, timeout, unwritable
  remote dir, malformed reply, a dropped send while the bridge reconnects) is
  a local `display-message`, never a silent no-op and never a frozen pane.
  With several images one bad image never sinks the others (see "Several
  images" for the partial-failure wording); only a cap refuses the whole paste.
  Pass-through on a pane that might be an agent is visible too (see "Every
  pass-through on a possible agent pane says why"). Disabled entirely when the daemon
  has no ssh transport (`--test-local`), where `Config.PasteUpload` is nil.

