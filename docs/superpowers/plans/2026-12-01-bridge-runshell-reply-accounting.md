# Verify bridge reply accounting against run-shell's deferred guard (#1347)

## Evidence so far (measured, scratch servers, one control client)

Upstream e2d9d94d gives `run-shell` `CMD_DEFERGUARD`. In `cmdq_fire_command` a
command with that flag, issued by a control client, no longer writes `%begin` on
fire; the guard is `PENDING` and opens on the first `cmdq_print_data`/`cmdq_error`,
or at completion (`cmdq_continue` / `cmdq_close_guard` open-then-close, so an
empty reply is still one `%begin/%end`). Only a command that returns
`CMD_RETURN_WAIT` defers: `run-shell -b` returns `NORMAL` at once and answers
exactly as before.

Probe (`display-message -p A; run-shell "sleep 0.3; echo out"; …`), tmux
`next-3.9` ce276a1 vs the system tmux (pre-e2d9d94d behaviour):

| command written | blocks flagged `1` (both revs) | difference |
| --- | --- | --- |
| `run-shell "sleep 0.3; echo out"` | 1 | old: empty block at fire, `out` as a bare line outside any block later; new: one block containing `out`, emitted at completion |
| `run-shell true`, `run-shell -b …` | 1 each | none |
| `set … ; run-shell … ; display-message …` | 3 | none |
| `run-shell -C "display-message -p E"` | 2 | none |

So block *count per command* and *order* are unchanged; only timing and where the
output lands move. The daemon pairs by count (`stream.claim`, `daemon.go`), with a
`display-message -p og-fanout-<n>` barrier written behind every command
(`stampAll`), so the hypothesis is that nothing is broken. The test below
turns that hypothesis into evidence on both revisions.

## Daemon run-shell sites (to be given a verdict each in the PR body)

Only the **foreground** `run-shell -t` calls take the deferred guard; every other daemon site is `-b` (returns `NORMAL` at once, unchanged). The daemon sends no `run-shell -C` over control mode.

| site | shape | deferred guard? |
| --- | --- | --- |
| `ctl.go` `floatToolCommand` focus + closeSide branches | `set -wF … ; run-shell -t …` inside an `if-shell` branch; runs only when a matching float / tiled side pane already exists | yes |
| `ctl.go` `sideToolCommand` focus branch | same shape | yes |
| `ctl.go` verbs `sidebar` (primary, inside `if-shell -F`), `theme`, `enrich-refresh` | `run-shell -b -t` | no |
| `ctl.go` `carouselLaunchCmd` | `run-shell -b -t` | no |
| `themesync.go` | bare `run-shell -b` via `one(rt, …)` | no |
| `originprobe.go` `originProbeCmd` | `run-shell -b -t` | no |
| `cmd/daemon/main.go:1101` | argv for a *local* `run-shell -b`, not control mode | out of scope |

`picker/whichkey.go` / `remotepick.go` run-shell on the local server, never over the daemon's control stream: out of scope. The synthetic shapes in the test (`run-shell -C`, bare fg `run-shell`) exercise tmux behaviour the daemon does not send today; they guard the "unforeseen verb" property the barrier exists for (#723).

## File list

- `picker/remotebridge/daemon/runshell_reply_live_test.go` (new) — live-tmux test of reply pairing for every run-shell shape, over the production `ctlConn`/`stream`.
- `docs/agents/bridge-daemon.md` — one bullet recording the measured guard behaviour.
- `docs/superpowers/plans/2026-12-01-bridge-runshell-reply-accounting.md` — this plan.
- No production Go file changes unless Step 4 is triggered (`stream.claim`/`stampAll` only; the placeholder-pane lines in `placedteardown.go`/`reopen.go`/`daemon.go` stay untouched).

## Harness rules for the test (and the evidence runs)

- **Unwrapped tmux.** The `.#default` wrapper adds `-f <og tmux.conf>` (tmux accumulates repeated `-f`), which would load og's `-B` monitor hooks and scripts into the "isolated" server. The evidence runs use the bare binary: `mkdir <scratch>/bin-new && ln -s "$(dirname "$(readlink -f <scratch>/new/bin/tmux)")/.tmux-wrapped" <scratch>/bin-new/tmux`, same for `old`; that dir goes first on `PATH`. (This also matches what `pickerChecked` runs in `nix flake check`: bare `mkTmux`.)
- **Nothing reaches a host binary.** The test starts its server with `startIsolatedTmux(t, "PATH="+stubDir+":"+os.Getenv("PATH"), "CLAUDE_STATUS_DIR="+privateDir(t), "XDG_DATA_HOME="+privateDir(t))` — the repo's own pattern (`TestToolVerbDoesNotStackFloats`, `ctl_test.go` ~1327), so `cat`, `sleep`, `sh` resolve in the Nix sandbox as well as on a dev box. `stubDir` (first on PATH) holds no-op `writeStub` stubs for `theme-toggle`, `tmux-pr-enrich`, `tmux-claude-images`, `crew`, `yazi`, `tmux-sidebar`, shadowing any host binary. `tmux` resolves from the inherited PATH, so the evidence runs put the unwrapped build dir first (above); a doc comment on the test says so.
- **One window per subtest.** `floatLookup`/`sideTiledLookup` are window-wide `#{P:…}` loops, so a fixture that outlives its subtest makes the next one expand to two ids (`%3%5`) and fail for a fixture reason. Each subtest runs `new-window -d -t w: -P -F '#{window_id}|#{pane_id}'`, builds the shape with that window's pane/window ids (`cwd` passed pre-quoted as `'#{pane_current_path}'`, as the tool verb does), creates fixtures inside it (`new-pane -t <pane> -P -F '#{pane_id}' 'exec cat'`, then a pane-option write of `@pane_label <tool>` on the fixture), and `t.Cleanup` kills the window. `verbs["sidebar"]` is exercised with views `dash` (reaches a fg run-shell only with a crew-dash float/side fixture), `images` and `toggle`.
- **Fixtures precede the shapes that need them** (a shape that takes the create branch never runs a foreground run-shell and proves nothing): focus = `new-pane` running `exec cat` + `set -p @pane_label <tool>`; closeSide / side focus = tiled `split-window … exec cat` with `@pane_label crew-dash-side` and no crew-dash float. After the shape's reply + sync, assert the branch ran: `@og_float_target_<tool>` / side register equals the fixture pane id and, for toggle, the fixture pane is gone from `list-panes -a`.

## Steps

- [ ] **Step 1: write the live test (red-capable).** New `runshell_reply_live_test.go`: `requireLiveTmux`; `TestRunShellReplyPairing` with one `t.Run` **per shape**, each on its own `ctlConn` (built as `startLiveController` builds it: reuse `ctlProcess`, `liveReplyTimeout`) attached to the shared isolated server, with its own fixture setup. Shapes: (a) real builders with fixtures: `floatToolCommand` focus (tool `yazi`, toggle off and on) and closeSide (`crew-dash` toggle), `sideToolCommand` focus, `verbs["tool"|"sidebar"|"theme"|"enrich-refresh"|"carousel"].build` (spread the returned slice into `rt`; `sidebar` yields two commands), `originProbeCmd`, and the themesync command re-spelled inline as `"run-shell -b "+tmuxQuote("exec /bin/sh -c "+tmuxQuote(themeApplyScript(t)))` (it has no named builder); (b) synthetic: bare `run-shell 'sleep 0.2; echo out'`, `run-shell true`, `set -w @x 1 ; run-shell 'echo inlist' ; display-message -p x`, `run-shell -C 'display-message -p inner'`, `if-shell -F 1 "run-shell 'sleep 0.2'"`. Per subtest: `next := conn.rt(<shape cmds…>, "display-message -p og-after")`; read len(shape)+1 replies; the last must be `End` body `og-after`, none of the shape's replies an unexpected `Error`; then `rt("display-message -p og-final")` whose body must equal `og-final`, and under `st.mu` `seen == sent-1` (the final barrier's block is the only unread one; every command and its barrier took an ordinal). Branch-ran assertions per the fixtures rule. For the bare foreground shape assert exactly one of two outcomes and `t.Logf` which: deferred (End body `out`) or legacy (End body empty, `out` having arrived as a bare line outside any block, which `handleAsideLine` drops as `controlmode.Other`); optional `OG_EXPECT_GUARD=deferred|legacy` makes Steps 1 and 2 assert the expected one. Raw wire evidence of the legacy bare line comes from a transcript of the Step 2 binary (below), not from the test. Command from `picker/`: `PATH=<scratch>/bin-new:$PATH OG_EXPECT_GUARD=deferred go test ./remotebridge/daemon -run TestRunShellReplyPairing -count=1 -v`. Expected: PASS.
- [ ] **Step 2: run it against the pre-e2d9d94d tmux.** Build `nix build .#default --accept-flake-config --override-input tmux-upstream github:tmux/tmux/a94699c3108fe1467446d62b2b0532bffd8bd4ad -o <scratch>/old` (already built), run the same command with `<scratch>/bin-old` first on PATH and `OG_EXPECT_GUARD=legacy`; also capture the raw control-mode transcript of `run-shell "sleep 0.3; echo out"` on the unwrapped old and new binaries (scratch server, own TMUX_TMPDIR/XDG_DATA_HOME/CLAUDE_STATUS_DIR) for the PR — the PR cites these, not the earlier probe, which ran on a configured wrapped tmux. Expected: PASS; keep both `-v` outputs for the PR. If that build had failed it would be recorded as such, not as test evidence.
- [ ] **Step 3: counterfactual (sensitivity).** In an isolated scratch copy of the tree (never the working tree) make `stampAll` drop the whole barrier block — the `Fprintf`, its `s.sent++` and the `s.fans` append (dropping only part makes every shape stall or fail `seen == sent-1` by construction, which proves nothing), re-run Step 1 on both revisions, **one subtest at a time** (`-run 'TestRunShellReplyPairing/<shape>'`), so each failure is attributable. Only a body mismatch on `og-after`/`og-final` counts as sensitivity; `seen == sent-1` is checked after the body checks with `t.Errorf` and is expected to trip under the mutation, so it is listed separately, never cited. Expected split — must fail the body check: the `if-shell` real builders, the `set ; run-shell ; display` list, `run-shell -C`, the synthetic `if-shell`; must pass it: `run-shell true`, the bare fg `run-shell`, every `-b` builder, themesync, originProbe (a non-fan-out shape failing the body check is a harness bug, not a result). The scratch copy is a `git worktree add` of HEAD (picker/go.mod `replace`s `controlmode` to `../controlmode`; a compile failure is not red evidence). The test must fail with a body-mismatch assertion on at least one `if-shell`-to-foreground-`run-shell` real-builder shape and on the `run-shell -C` shape. Record the failing assertion text. A shape that stays green without the barrier is reported as insensitive, not claimed.
- [ ] **Step 4: if Step 1 or 2 is red on the unmodified tree, fix `stream.claim`/`stampAll` so both behaviours pair correctly, re-run Steps 1–2 green.** Not expected (probe: equal block counts); if not triggered nothing in production code changes and the PR says "verified, no change".
- [ ] **Step 5: doc.** Add the bullet to `docs/agents/bridge-daemon.md` beside the barrier bullet (~line 667): foreground `run-shell`'s `%begin` is deferred to first output/completion (e2d9d94d), block count unchanged, `-b` unaffected, pre-e2d9d94d output arrives as a bare line outside any block; the unconditional barrier is why accounting is indifferent. The bullet must contain the literal token `CMD_DEFERGUARD`. Check: `rg -n 'CMD_DEFERGUARD' docs/agents/bridge-daemon.md`.
- [ ] **Step 6: gate.** `nix build .#default --accept-flake-config`; `nix flake check --accept-flake-config`; `nix build .#lint --accept-flake-config`. Expected: all pass.

## Acceptance

- [ ] PR body: the guard change, each daemon run-shell site with verdict, test output on both tmux revs → Steps 1–3 output + the site table above.
- [ ] `nix build .#default --accept-flake-config` → Step 6.
- [ ] `nix flake check --accept-flake-config` → Step 6.
- [ ] `nix build .#lint --accept-flake-config` → Step 6.

## Consumer map (shared-contract: control-mode reply framing)

Producer: tmux `cmdq_guard` / deferred guard. Transformation: `controlmode.Reader` frames `%begin…%end`. Consumers: `stream.claim` via `claimSeq` — main loop (`daemon.go` ~1858), `waitHellos` (~2876), `readReplyRouting`/`newRoundTrip` (ordinal pairing, barrier swallow) — compatible (counts unchanged, barrier by body); `readReplyRouting`/`routeWhile`/`parked` (read by ordinal) — compatible; `newRoundTrip` reply deadline (armed per read; a deferred begin only delays the block, the wait is the same) — compatible; fire-and-forget `send` (no read, ordinals still consumed by `nextLine`) — compatible; reconnect counter reset — unchanged. Verified by the Step 1 test for every shape above, not by code reading alone.
