# Plan: mirror `--side` never floats (#1375)

Two paths in `scripts/tmux-crew-dash.sh` put a LOCAL/remote float over the user's pane for a `--side` request in a mirror window:
A. mirror branch: `bridge_side` fails with `unknown tool` (viewer daemon older than the launcher) → retry with the `crew-dash` float tool.
B. `open_side` (reached when the window is `@bridge_win` but `@bridge_pane`/`@bridge_sock` is unset, so the mirror branch is skipped): notifies "no side dash in a mirror window, opened the crew dash float instead", returns 1, and the script creates a local `new-pane` float on every call.
The daemon's `crew-dash-side` verb already focuses an existing side pane (`sideToolCommand`/`sideTiledLookup`), so once the side tool is accepted a re-dispatch opens nothing new.

Step 0 (evidence): in the bats suite, show each new test fails against the old script (run the new tests against `git stash`-free copy: `git show HEAD:scripts/tmux-crew-dash.sh` via OG script override) before the fix.

Steps
1. Script: path A: drop the retry; on `unknown tool` notify `no remote side panel: the mirror daemon predates crew-dash-side, reopen the bridge; opened nothing` (shown per call, one message, one ctl call); other failures keep `could not open crew dash on the remote host: <err>`. Path B: `open_side` in a `@bridge_win` window notifies once and returns 0 (open nothing locally). Update header comment.
2. Tests: old daemon → `assert_ctl_argv crew-dash-side`, no `new-pane`, pane_count 2, exactly one new message, no `could not open`; old daemon called twice → `assert_ctl_argv crew-dash-side crew-dash-side`, no float; capable daemon twice → two `crew-dash-side` calls, never `crew-dash`, no `new-pane`; `--side` in `@bridge_win` window without bridge options → no `new-pane`, pane_count 2, one message (extend the test at ~788). Remove `oldfail` stub mode and its test.
3. Docs/comments: scripts.md row, bridge-daemon.md tool-binds row (~610), ctl.go comment at `remoteToolSide`, script header. Commit this plan as docs/superpowers/plans/2026-12-02-mirror-side-never-floats.md.
4. Out of scope: daemon `sideToolCommand`'s remote-side float when the remote window is too narrow (mirrors the local documented fallback).

Gate: `nix build .#lint --accept-flake-config`, `nix flake check` (bats check whose scriptsSrc includes tmux-crew-dash.sh; full run, not `--no-build`).
