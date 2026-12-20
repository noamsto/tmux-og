# Plan: a mirror viewed back from its source must not resize the source (#1491)

## Root cause (reproduced, two scratch servers over `--test-local`)

Topology: A's `super` holds W. Daemon d1 (on B) mirrors it as M into B's
`super` (`--into`). Daemon d2 (on A) mirrors B's `super` (M included) into
A's dedicated `halo-super`. Nobody is attached to B.

1. d1's `localArea` on B: `clientArea(super)` finds no row. The only client is
   d2's control client, and its row is skipped (only by accident: a control
   client's `#{client_height}` is empty, so `strings.Fields` collapses the row
   and the parse fails). `latestClientArea` likewise finds nothing. So
   `localArea` falls back to `sessionWinSize` → `ownWinSize`, which reads **M's
   own `#{window_width}x#{window_height}`**.
2. That fallback assumes M's dims are d1's own pin (FitWindowCmd →
   `resize-window`, `window-size manual`) and so asserting them is a no-op. It
   is not: tmux's `resize.c clients_calculate_size` `skip:` loop clamps every
   window, `manual` included, by each non-ignored control client's per-window
   cap (`CLIENT_WINDOWSIZECHANGED`). d2's `ConvergeCmd` (`refresh-client -C
   @M:WxH`, at A's terminal area) therefore shrinks M below its pin.
3. d1 reads the clamped M, asserts it to A (`ClientSizeCmd`/`ConvergeCmd`),
   and W shrinks to it. The new W refits M's pin smaller, so `min(pin, cap)`
   can only fall: a one-way ratchet. Any transient small cap (a narrow
   terminal, a fallback client) sticks forever, which is the 13-column
   collapse. Reproduced live: after `resize-window -t M -x 180 -y 50` on B,
   W became exactly d2's control-client width (140 here, 69 in the issue).

## Approach chosen: read the pin, not the clamped size (issue's shape 1)

tmux (3.8+, and the pinned next-3.9) exposes `#{window_manual_width}` /
`#{window_manual_height}`: set by `resize-window` (`cmd-resize-window.c`),
never touched by the clamp, and empty when `window-size` is not `manual`.
The detached fallback reads them in preference to `window_width/height`, so
for a mirror window it returns the true pin, and asserting it is the no-op
the code already intended. A non-manual window (a dedicated session's
placeholder before its first fit) reports empty manual fields and keeps the
current `window_width/height` reading. On an older resident server the
variables expand empty too, and the reading is the current one.

Rejected: **viewer-side loop refusal** (d2 skips per-window caps on remote
`manual`/`@bridge_win` windows). That needs a remote-option read per window
through reconcile/registry, and it still lets any other control client (an
iTerm2 `-CC`, a pre-fix daemon) clamp M and leak through d1's fallback. The
leak is d1 reading a size it does not own, so the fix goes there. Also
rejected: **no opinion** (return 0,0 when nobody is attached). It breaks the
detached-placeholder sizing that many m2 cases and headless opens rely on,
and needs 0x0 guards at the two unguarded `ConvergeCmd` sites.

Hardening, same invariant: `readClients` passes `list-clients -f
'#{!=:#{client_control_mode},1}'`, so a control client (a bridge's, or any
`-CC`) never counts as a local viewer by design, not by the empty-height parse
accident. No behaviour change today.

## Files

- `picker/remotebridge/cmd/daemon/main.go`: `sessionWinSize` (both branches)
  and `ownWinSize`/`parseWinSize` read `#{window_width} #{window_height}
  #{window_manual_width} #{window_manual_height}` and prefer the manual pair
  when both are present. Update the `localArea` comment. `readClients` adds
  the control-mode filter.
- `picker/remotebridge/cmd/daemon/main_test.go`: unit cases: `ownWinSize`
  prefers the manual pin over a clamped size, keeps `window_*` when the manual
  fields are empty; dedicated `sessionWinSize` likewise; `readClients` argv
  carries the filter (extend the existing format test). Adjust existing fakes
  that match the exact format string.
- `tests/remote-m2-integration.bats`: new case "a mirror viewed back from its
  source does not resize the source (#1491)", the regression test (below).
  `tests/remote-m2-weights.json`: add its measured weight.
- `docs/agents/bridge-daemon.md`: a #1491 bullet in "Size ownership across
  controllers": the detached fallback reads the manual pin, and why
  (per-window caps clamp manual windows; the ratchet).
- `docs/superpowers/plans/2026-12-20-bridge-mirror-loop-1491.md`: this plan.

## Regression test (must fail on origin/main)

1. SRC `rem` at 120x40 with a horizontal split (W). `into_host_up` on DST
   (nobody attached to DST). `bridge_up_into d1 rem`, then wait until W's size
   is stable and equals M's (record `w0`).
2. SRC `halo` session (d2's dedicated target); `obs_attach` a real 60x20
   client of SRC to `halo`; start d2 (`--src-socket m2dst --dst-socket m2src
   --session host --local-sess halo`) and wait for its mirror panes.
3. Liveness of the loop: wait until M on DST is clamped below `w0`'s width
   (d2's cap reached M), which shows the leak path is exercised.
4. Assert: every W window stays at `w0` for 6 s (≥ several d1 nudge ticks; old
   code converges within ~1–2 s through the DST `window-resized` nudge hook).
   Also `#{window_manual_width}` of M equals `w0`'s width.

Verified red on the pre-fix binaries before the fix lands, green after.

## Verification

`go test ./remotebridge/...` (picker), the new bats case plus the existing
size cases (`#979`, `#1257`, "DST size != SRC size", "clamps the remote")
locally with go-built binaries; then `nix build .#lint`, `nix flake check
--no-build` (AC1/AC2); CI `build (x86_64-linux)` (AC4).
