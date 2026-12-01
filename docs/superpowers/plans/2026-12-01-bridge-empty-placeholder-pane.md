# Plan: bridge daemon placeholder windows use `new-window -E` (#1346)

## Evidence so far
- Probe on pinned tmux (next-3.9), scratch server: `new-window -E -d -P -F ... -a -t s:{end}` creates a pane with empty pid; `respawn-pane -k -t @1 'sleep 500'` then gives it a pid. So respawn-into-empty-pane works (still add a live test).
- Sites: `placedteardown.go:95` (rebuildPlaceholder), `reopen.go:161` resetMirrorSession (called with `sleep 2147483647` from `daemon.go:1482`, and with `sh -c tombstoneScript` from `reopen.go:228`; tombstone is a real program, stays), `daemon.go:297` createMirrorWindow already uses default shell (not a placeholder; untouched).
- All run via `cfg.LocalTmuxOut` on the LOCAL (controller) server, whose resident server may predate the binary (#407). `LocalTmuxOut` error is a bare `*exec.ExitError` (stderr goes to os.Stderr), so "unknown flag" can't be matched by text; and retrying on any error could double-create a window if a `;`-chained set-option failed after new-window succeeded. So: version gate on live `#{version}`.

## Steps
1. `picker/remotebridge/daemon/emptypane.go` (new): `emptyPaneSupported(cfg Config) bool` runs `cfg.LocalTmuxOut("display-message","-p","-F","#{version}")` (live server, never `tmux -V`), parses with a small `tmuxVersionAtLeast(v, 3, 8)` (strip `next-`, parse major.minor leading digits; unparsable/err/empty -> false => sleep fallback). `placeholderTail(cfg) (flag []string, cmd []string)`: supported -> (`-E`, nil); else (nil, `--`,`sleep`,`2147483647`). Unit-test the parser table (3.7a, 3.8, 3.8a, next-3.9, 3.10, 4.0, "", garbage).
2. `placedteardown.go` rebuildPlaceholder: build `new-window [-E] -d -P -F #{window_id} -a -t end [-- sleep 2147483647] ; set-option ...`. Update `placedteardown_test.go` TestRebuildPlaceholder to pin both argvs (stub answers `#{version}`), keep the order test (placeholder before kills).
3. `reopen.go` resetMirrorSession: when `len(argv)==0` use the placeholder tail (new `-E` or sleep fallback); callers: `daemon.go:1482` passes no argv; tombstone keeps argv. Fix the doc comment (drop BSD sleep note, state fallback). Update `reopen_test.go` (3 call sites) incl. argv pin for both versions and the unowned-session test.
4. Live-tmux test (`emptypane_live_test.go`, uses `startIsolatedTmux`, skips when live `#{version}` < 3.8): create an `-E` window via the exact argv builder, assert pane has no pid, `respawn-pane -k` a `sleep` renderer into it, assert the window id, pane id and window count are unchanged and pane now has a pid; kill other windows as resetMirrorSession does.
5. `docs/agents/bridge-daemon.md`: lines ~179-185, ~350: replace "one `sleep 2147483647`" with empty pane + version gate + sleep fallback; note respawn-pane -k proven.
6. Gate: go tests in picker/remotebridge/daemon, `nix build .#default`, `nix flake check`, `nix build .#lint` (all with --accept-flake-config).

## Out of scope
Reply-ordinal/barrier code (another worker); tombstone windows; createMirrorWindow.

## Revisions after plan-critic (verified against tmux 3.7c/3.8 cmd-new-window.c getopt)
- Gate: `-E` only for release >= 3.8 or `next-X.Y` with X.Y >= 3.9; `next-3.8`, `3.8-rc*`, `3.7c`, `""`, `100|$1` (needs `.` after major) -> false. Table rows for each. Probe per call, no cache.
- daemon.go:1482 becomes `resetMirrorSession(cfg)`; reopen_test.go:931 too. Stubs pick the version reply by finding `#{version}` in args.
- Update stale comments (placedteardown.go:79-84, reopen.go:155-164).
- Live test goes through production entry points (resetMirrorSession, rebuildPlaceholder) against startIsolatedTmux, respawn like daemon.go:2750, assert pane_dead=0 on the empty pane.
- Commit this plan to docs/superpowers/plans/2026-12-01-bridge-empty-placeholder-pane.md.
