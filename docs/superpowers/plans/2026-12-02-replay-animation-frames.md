# Plan: replay animation frames, not only image stores (#1367) — notes applied

Tier: standard. Go module root: `picker/` (`picker/go.mod`); code under
`picker/remotebridge/graphics`. Paths relative to the repo root.

Evidence contract: `EVIDENCE_REVIEW.md` (behavioral fix → red-then-green
regression through the production entry point `Proxy.Filter` → `Replay`).
Plan-critic verdict: accept (notes applied below and in the steps).

## Mechanism (one paragraph)

`Proxy.retain` holds one `*retained` per kitty image id: the last localised
store (`a=T`/`a=t`), replayed after a mirror reveal/reseed so a `U=1`
placeholder resolves. `Filter` forwards `a=f` (frames) and `a=a` (control) live
but retains neither, so `Replay` re-emits the static root store only and a
revealed animated image stays still. The fix retains each retained id's `a=f`
frames (arrival order) and its latest `a=a`, and `Replay` emits store → frames →
control. aeye's frames are file-backed (`t=f,o=z,S=`, the shape pinned by
`TestCompressedFileUploadsKeepOAndS`) referencing `animSet.Blob`; their local
cache copies are pruned like stores' (#1304), so `Replay`'s existing
re-localise pass is extended to frame files — otherwise the fix would be a
no-op on the very reveal it targets.

## Budget decision (the ambiguous issue line)

Issue: "frames count against the same retention budget as stores, and an image
whose frames would exceed it replays as a still (as today)."

Decision: one shared count `retainMaxIDs` (`retainCap`, 32), enforced as the
invariant `len(p.order) + p.framesRetained <= p.retainCap` at all times (a
retained store is one id in `order`; a retained frame is one unit).
- Frame admission: a frame is retained only while the invariant would still
  hold after adding it. The first frame that would break it drops that image's
  frames (subtract `len(e.frames)`, clear them, set `framesRefused`) — the image
  replays store-only (a still).
- Store admission: today's id eviction (`len(order) >= retainCap` evicts the
  oldest id) runs unchanged; if admitting the store leaves the invariant broken
  (frames filled the headroom), trim frames from the oldest ids (via a small
  `trimFrames` helper) until it holds again. Frames yield to stores, never the
  reverse — matching the issue's "an image … replays as a still" direction.
- `framesRefused` is sticky until that id's store is replaced/deleted (state it
  deliberately in the `retained` comment: re-admitting a refused id after a
  neighbour's eviction would make replay nondeterministic for no benefit).
- `retainAnim` records the latest `a=a` for a retained id, but `Replay` emits
  frames and control together and only when the id has frames to emit: a
  `framesRefused`/frames-dropped/zero-frame id replays store-only, so an `a=a`
  never lands on an image the terminal has no frames for.

Reality check on shape (aeye `gallery_render.go`/`gallery_anim.go`): a loop is
≤ `animFrameMax = 12` frames. Normally one carousel id animates at a time; a
six-id carousel with one animated id is ~6 stores + 12 frames = 18 ≤ 32. If the
budget is already full, the animated id falls back to a still, which the issue
explicitly accepts.

Rejected: a per-image frame cap (does not bound total memory to one budget);
two separate caps (the issue says the *same* budget).

## Consumer map (shared-contract check)

`Replay()`'s output is consumed by the daemon through `enqueueSeedWithReplay`
(`picker/remotebridge/daemon/daemon.go`, replay bytes written to the renderer
before the seed) — new frames/control are ordinary wrapped APCs on that same
path: **compatible**. `Proxy.Retained()` → `outputSink.hasImages` gates
`reseedRevealed`: still true iff an id is retained; **compatible**.
`Proxy.Deferred()` → `gfxDeferred` gates `reseedOwedReplays`: store retry state
only, unchanged; **compatible**. `relayOnly` mode (`--test-local`, `loc == nil`)
retains nothing and is untouched. No new exported identifier.

## File list

- `picker/remotebridge/graphics/seq.go` — add `isFrame` / `isAnimControl`
  beside `isStore`/`isDelete`.
- `picker/remotebridge/graphics/proxy.go` — retain frames + latest control,
  shared budget invariant + `trimFrames`, frame re-localise in `Replay`, refresh
  the now-false `retainMaxIDs`, `Proxy.retain` and `Replay` comments.
- `picker/remotebridge/graphics/proxy_test.go` — red-then-green tests.
- `picker/remotebridge/graphics/compress_test.go` — shape pins for a
  file-backed (`o=z`) `a=f` frame through `Filter` → `Replay` and for a chunked
  `a=f` head not being retained.
- `docs/agents/bridge-graphics-paste.md` — document the new replay behaviour and
  budget.
- `docs/superpowers/plans/2026-12-02-replay-animation-frames.md` — this plan.
- `docs/diagrams/2026-12-02-feat-1367-mirror-bridge-replay-animation-frames-no-{issue,plan}.d2`
  plus their `.svg` / `-dark.svg` renders (`d2` is on PATH here and rendered
  `issue.d2` to a valid SVG — verified).

## Steps

- [ ] **Step 1: write the failing tests (red).** File
  `picker/remotebridge/graphics/proxy_test.go`. Add `frameSeq(id, payload)`
  (`"\x1b_Gi=<id>,a=f,t=d;<payload>\x1b\\"`) beside `storeSeq` and
  `animSeq(id, keys)` (`"\x1b_Gi=<id>,a=a,<keys>\x1b\\"`).
  - `TestProxyReplayReemitsFramesAndControlInOrder` (RED): store, two frames,
    control; `Replay()` == store-wrapped + frame1 + frame2 + control, built from
    `p.Filter` output / `wrapPass` (compress_test.go:69).
  - `TestProxyReplacingStoreDropsFrames`, `TestProxyDeleteDropsFrames`,
    `TestProxyFramesForUnretainedIDAreIgnored` (may already pass; they pin the
    edges — report them as pins, not red).
  - `TestProxyOverBudgetFramesReplayStoreOnly`: `p.retainCap = 2`, store + two
    frames; `Replay()` == store only. **Passes on current code too** (today
    `Replay` emits only the store) — keep as an anti-over-retention pin; do NOT
    claim it red.
  Run: `cd picker && go test -race ./remotebridge/graphics/ -run 'ReplayReemits|OverBudget'`
  Expected: only `TestProxyReplayReemitsFramesAndControlInOrder` FAILS; paste the
  failure as red evidence.
- [ ] **Step 2: retain frames + latest control (green).** File
  `picker/remotebridge/graphics/proxy.go`.
  - `retained` gains `frames []retainedFrame`, `anim []byte`,
    `framesRefused bool`; new `retainedFrame{remote, local string; seq Seq;
    wrapped []byte}`. `Proxy` gains `framesRetained int`.
  - `Filter`, after `wrapped := q.EncodeWrapped()`: keep `isStore` →
    `retainStore` (first subtract the replaced entry's `len(frames)`); else
    `isFrame(q)`: an `m=1` head drops the id's frames+control (`evictFrames`, the
    frame analogue of the store `m=1` branch, so a chunked frame never leaves a
    stale replayable loop) and is forwarded only; otherwise
    `retainFrame(id, usedRemote, usedLocal, q, wrapped)`; else `isAnimControl(q)`
    → `retainAnim(id, wrapped)`.
  - `retainFrame`: return when the id has no entry or `framesRefused`. If adding
    would break the budget invariant, subtract `len(e.frames)`, clear them, set
    `framesRefused = true`. Else clone `q.Keys`/`Payload` into a `retainedFrame`
    and append; `framesRetained++`. `retainAnim` sets `e.anim` only for a
    retained, non-refused id.
  - `retainStore`: on replacement subtract the old entry's frames; after
    admitting a new id, call `trimFrames()` so the budget invariant holds
    (`trimFrames` drops frames from the oldest `order` entries until
    `len(order)+framesRetained <= retainCap`).
  - `evictFrames(id)`, `evict`, the bulk-delete branch and `Close` subtract
    `len(e.frames)` (bulk delete and Close reset `framesRetained = 0`).
  - `Replay`: for each id in `order`, when not skipped append `e.wrapped`; then,
    only when the id has frames to emit (`!framesRefused`, not frames-dropped and
    `len(e.frames) > 0`), append `e.frames[i].wrapped` in order and then
    `e.anim`. A skipped id emits nothing at all.
  - Refresh the `retainMaxIDs` comment (proxy.go:24-28), the `Proxy.retain`
    field comment ("last localised store per image id") and `Replay`'s doc
    comment — all become false.
  Run: `cd picker && go test -race ./remotebridge/graphics/` → all PASS.
- [ ] **Step 3: re-localise vanished frame files.** File `proxy.go`,
  `relocaliseVanished`. In the missing-file scan, collect frame remotes in a
  separate loop over each retained entry's frames (not behind the store's
  `e.local == ""` continue, so a `t=d` store with `t=f` frames is covered),
  deduped into the same `missing` batch so stores and frames share one
  `localizePaths` round-trip. The frame pass mirrors the store second pass:
  stat each retained frame with `local != ""`; on an outcomes hit rebuild its
  `seq.Payload` with the new local path, set `fr.local`, and recompute
  `fr.wrapped`; on a miss/deferred outcome mark the id `framesSkip` so `Replay`
  omits its frames+control (store-only still). Frames have no background
  waiter/retry (unlike stores): a still this replay is retried on the next
  reveal — state that residual in the code comment.
  Run: `cd picker && go test -race ./remotebridge/graphics/`.
- [ ] **Step 4: shape pins.** File `compress_test.go`, beside
  `TestCompressedFileUploadsKeepOAndS`/`TestCompressedReplay`: a `t=f,o=z`
  `a=f` frame is retained and, after its local file is removed, `Replay`
  re-localises it and emits `o=z`/`S` with the new path; an `a=f` head with
  `m=1` is not retained/replayed and drops the id's previous frames (uses
  `uploadChunks`, compress_test.go:52). In this step order these are green
  (not observed red) — report them plainly as green-only, not as red evidence.
  Run: `cd picker && go test -race ./remotebridge/graphics/`.
- [ ] **Step 5: fast deterministic gate.** From the repo root:
  `cd picker && gofmt -l remotebridge/graphics` (empty),
  `cd picker && go vet ./remotebridge/graphics/`, `nix build .#lint`,
  `nix flake check`. Expected: green.
- [ ] **Step 6: document.** File `docs/agents/bridge-graphics-paste.md`, the
  `Replay` bullet near #1304: a retained id keeps its `a=f` frames and latest
  `a=a`, replayed store → frames → control; the retention budget counts stores
  and frames together (an image whose frames would exceed it replays
  store-only); replacing/deleting drops frames; an `m=1` frame head drops the
  id's frames; a vanished frame file is re-localised like a store, without a
  background retry. Run `nix build .#lint`.
- [ ] **Step 7: review-fix support.** Blocking/high/medium findings from the
  code-review gate on `proxy.go`/`proxy_test.go` are fixed in place and Step 5
  re-run before the targeted re-review. No new files.

## Acceptance checklist

- [ ] `A1` red-then-green `picker/remotebridge/graphics`: store + N `a=f` +
  `a=a` → `Replay` re-emits store, frames, control in order (Step 1 red, Step 2
  green).
- [ ] `A2` deleting/replacing an image drops its frames and control
  (`TestProxyDeleteDropsFrames`, `TestProxyReplacingStoreDropsFrames`).
- [ ] `A3` over-budget frames fall back to store-only
  (`TestProxyOverBudgetFramesReplayStoreOnly`, plus the invariant bound and the
  frame-refusal path).
- [ ] `A4` CI gate passes (`nix build .#lint`, `nix flake check`, module Go
  tests) — Step 5 output; CI green on the PR (actions/runs URL) recorded at ship.
