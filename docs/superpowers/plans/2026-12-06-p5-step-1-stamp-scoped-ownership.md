# P5 Step 1: stamp-scoped daemon ownership for host views (#1428)

Step 1 of `2026-11-18-multi-host-projects.md` "P5 (post-v1, opt-in): Host views"; design in `../specs/2026-11-18-multi-host-projects-design.md` "Host views (post-v1)" (B1, B3, D10).

## Spec

Plan of record: `docs/superpowers/plans/2026-11-18-multi-host-projects.md`, "P5 (post-v1, opt-in): Host views", Step 1 only.
Design: `docs/superpowers/specs/2026-11-18-multi-host-projects-design.md`, "Host views (post-v1)" — "What the daemon asks", "Recommended mechanism", "Hardening" B1 and B3, "Notes and risks" (Dedicated mirrors, User-visible change), D10 = C.

### Problem

A placed bridge daemon (`--into '$N'`, `cfg.Placed`) decides *which windows are mine* by the window-scoped `@bridge_sock` stamp, but asks every *liveness/listing* question of the hub session only (`cfg.target()`). So a mirror window moved out of the hub (by hand today; by P5's future "hide a host" later) is:

1. treated as lost by the 1 s window sweep (`windowSweeper.sweep` → `mirrorPaneRows`, `list-panes -s -t <hub>`; and `localWindowGone`/`localWindowSet`, `list-windows -t <hub>`) → `healLostWindows` → `retireMirror` → `kill-window @W` (removes it from every session) → rebuilt in the hub within 1–4 s (measured in the design spike, variant A);
2. leaked at teardown: `killOwnWindows`/`sweepStrayOwnWindows`/`rebuildPlaceholder` list through `ownWindows` → `hostWindows` (`list-windows -t <hub>`), so a window outside the hub is never killed;
3. leaked when the hub itself is killed (B1): the daemon ends via `localSessionGone` (two `has-session -t $N` exit-1 strikes, 5 s tick), sets `localSessionVanished`, and teardown returns before any kill — fine today (the windows died with the hub), but a window in another session survives its daemon forever;
4. not shipped agent status while outside the hub: `localPaneMap` (`cmd/daemon/main.go`) lists `-s -t <hub>`.

Also (B3): nothing on a window says whether its daemon is new enough for hide to be safe, so a later `og project view` cannot refuse a pre-P5 daemon.

### Goal (this step only)

A placed daemon's ownership follows its stamped windows in any session of its server; it stamps a capability on them; hub death with an own window elsewhere leaves nothing behind. No view feature, hook, holding-session machinery, planner or keybinding ships (Steps 2–6).

### Requirements

R1. **Stamp-scoped own-window listing (placed only).** `hostWindows` splits:
   - an own-window listing over `list-windows -a`, used by `ownWindows` and therefore every caller (`killOwnWindows`, `sweepStrayOwnWindows`, `rebuildPlaceholder`, `mirrorOpts.writeOwn`, `notifyHost`'s own-window filter). Rows are filtered by `@bridge_sock == cfg.SockPath` and de-duplicated by window id (`-a` lists a window once per session it is linked into).
   - the hub-scoped `list-windows -t <hub>` listing kept for `unregisterPlacedNudge` (a stale `@bridge_nudge` is the safe error; another daemon's windows in the hub still need it).
R2. **Liveness queries (placed only).** `localWindowSet` becomes `list-windows -a -F '#{session_id}|#{window_id}|#{@bridge_sock}'` keeping only rows stamped with this daemon's sock; `mirrorPaneRows` becomes `list-panes -a` with `#{session_id}` prepended and `@bridge_sock` appended as the last field (a sock may hold `|`; split on the first five `|` only) and keeps only own rows. Still one fork each. **Positive-evidence rule preserved, including the gone hub:** today a listing scoped to a killed hub fails (`ok=false`), so the sweep and `localWindowGone` do nothing until `localSessionGone` ends the run; an `-a` listing would instead succeed and read every hub mirror that died with the hub as lost (retire → `reconcileWindows` → `createMirrorWindow` into a gone `$N`, on every placed daemon whose hub is killed). So both `-a` listings return `ok=false` when no row (own or not) belongs to the hub `cfg.LocalTarget`: a live session always holds a window, so the hub's absence from a complete reply is exactly the old listing-failed case. A failed listing still returns `ok=false`.
R3. **Pane map (placed only).** `localPaneMap` lists `list-panes -a` instead of `-s -t <target>` for a placed daemon; `ownPaneMap`'s sock filter already restricts rows to ours.
R4. **Dedicated mirrors unchanged.** A non-placed daemon keeps `list-windows -t <session>`, `list-panes -s -t <session>` and its `localPaneMap` `-s -t <session>` listing byte-for-byte; a regression test pins the argv of both `localWindowSet` and `mirrorPaneRows` (and `localPaneMap`) for a dedicated config.
R5. **Client and creation queries stay on the hub.** `createMirrorWindow`, `hostCurrentIsOwn`, `localViewing`, `localArea`/`readClients`, `notifyLocal`, `reveal`/`viewident`, `localSessionGone`, `pinLocalSession`/`localPin.check`, `firstMirrorWindow`, and everything in `paste.go`/`pasteprogress.go` are not changed.
R6. **Capability stamp (B3).** `mirrorIdentity` adds `@bridge_scope` = `stamp` (placed only; dedicated still returns nil). It is therefore written wherever the identity is (the atomic `createMirrorWindow` chain, `stampMirrorWindow` on every mirror including a claimed placeholder, `rebuildPlaceholder`'s chain). Only the creating process writes it.
R7. **Hub-killed cleanup, daemon side (B1).** When a placed run ends because the hub vanished (`localSessionVanished`), teardown no longer skips every kill: it kills each window that is (a) in this daemon's registry (`reg.all()` local window ids), (b) stamped with this daemon's `@bridge_sock`, and (c) listed with `#{pid}` equal to the pinned server pid (`cfg.local.serverPID`), read in the same `list-windows -a -F '#{pid}|#{window_id}|#{@bridge_sock}'` listing. One `kill-window` per window. The kill runs in teardown in place of the current `localSessionVanished` early return, after the sinks are unregistered and while `reg.all()` is still populated (teardown never removes registry entries). `#{pid}` is the server pid, the same on every row of one listing. A failed listing, an empty pinned pid, or a pid mismatch kills nothing. Rationale: `ownsLocalSession` exists because a restarted server reuses window ids; a different server pid is a different server (nothing killed); the same pid means window ids are still this server's and are never reused while it lives, and registry membership excludes any window a relaunched daemon with the same sock path created in a new hub. This does not depend on `display-message -t $N`'s gone-target behaviour.
R8. **Documentation.** `docs/agents/bridge-daemon.md` "Placed mirrors": own windows are stamp-scoped in any session (placed only), the split listing, `@bridge_scope`, the user-visible change, the R7 hub-vanished rule replacing "`localSessionVanished` skips every kill" (both places it is stated).

### Tests (red first)

T1. Bats `into: a window moved to another session is still mirrored, not rebuilt` (`tests/remote-m2-integration.bats`, after the existing `into:` cases): remote `rem` with two windows, placed daemon into `host`; `move-window -d` one mirror window `@W` into a second local session; for ≥ 4 s echo a marker on the remote window every 1.2 s; assert `@W` still exists, exactly one window carries the sock outside `host` and the total stamped-window count server-wide equals the remote's window count (no rebuild, no duplicate), and the marker painted in `@W`'s pane while it was away; then SIGTERM: no window carrying the sock in any session; the local window intact.
T2. Bats `into: hub killed while a host is hidden` (B1): as T1, but the second session is named `og-hold-<x>` and holds only `@W` (its initial window killed after the move); `kill-session -t "$host_id"`; within the 40 s ceiling the existing #680 hub-killed case uses (two 5 s ticks plus CI-contention headroom), no window carries the sock in any session and no `og-hold-*` session exists; the daemon exits.
T3. Go unit tests (fake `LocalTmuxOut`, `picker/remotebridge/daemon`): placed `ownWindows` asks `list-windows -a -F hostWindowsFormat`, filters by sock, de-duplicates a doubly-listed id; `unregisterPlacedNudge` still asks `list-windows -t $N`; placed `localWindowSet` asks `-a` and keeps only own rows; placed `mirrorPaneRows` asks `list-panes -a` with the session and sock fields, keeps only own rows (a sock containing `|` stays whole), dead-renderer rule unchanged; for both, a reply with own rows only in another session and no row of the hub returns `ok=false` (so `localWindowGone` answers false and the sweep retires nothing); existing argv assertions (`TestOwnWindows`, `TestPlacedTargetsTheHostSessionByID`, `TestMirrorOptsPlacedSetWritesEveryOwnWindowOnly`) are updated to the new argv.
T4. Go dedicated regression: a non-placed config's `localWindowSet` asks `list-windows -t <session> -F #{window_id}` and `mirrorPaneRows` asks `list-panes -s -t <session> -F mirrorPaneListFormat`, results unchanged.
T5. Go `localPaneMap` (`cmd/daemon`): placed asks `list-panes -a`; dedicated keeps `-s -t <target>` (fake tmux script, as `TestLocalPaneMapAsksForTheSock`).
T6. Go `@bridge_scope`: placed `mirrorIdentity` contains `{"@bridge_scope","stamp"}`, `createMirrorWindow`'s chain sets it, dedicated returns nil.
T7. Go R7: the vanished-hub kill kills exactly registry ∩ own-sock ∩ pid-match ids; a pid mismatch, an empty pin pid or a failed listing kill nothing; a dedicated config is never asked.
Red evidence: Go tests run before the implementation commit (fail); bats T1/T2 run with `DAEMON=` pointing at a daemon built from `origin/main` (setup honours a preset `$DAEMON`) — T1 fails (window replaced), T2 fails (leak); both pass with the branch daemon. Recorded in the PR.

### Non-goals / out of scope

- Steps 2–6: `view.go`, `og project view|bar`, status/host bar, binds, `window-linked`/`session-closed` hooks, holding-session creation and anchor, batch flag, pickers, `persist.md`, the fork-budget measurement and the per-`-a`-lister decision (Step 6 records the cost of the sweep going server-wide in `performance.md`).
- `paste.go` (a paste into a hidden window cannot happen).
- `og-remote-detach.sh` (already lists `-a`).
- Launcher (`picker/remoteopen`) and `og project` code.

### User-visible change (PR body)

A placed mirror the user moves by hand to another local session is now kept and still mirrored (it used to be killed and rebuilt in the hub within seconds); the startup stray-window sweep now reaches every session, so it also kills a window stamped with the daemon's socket left in any session; killing the hub kills the daemon's mirror windows left in other sessions.

### Decision for the owner (B1, flagged in the PR)

Whether the daemon-side kill on hub death may run without the pin (R7). Recommendation: yes, as built (narrower than the design's "server-pid match alone": registry ∩ stamp ∩ pid). Evidence: T2 and T7. Without it T2 cannot pass in Step 1 (the `session-closed` hook is Step 3), and the hook alone is the minimum the design accepts. The implementation narrows but does not change the design text; if the owner rejects it, R7 and T2 are reverted to Step 3's hook.

### Risks

- Sweep cost: each placed daemon's 1 s sweep becomes server-wide (`list-panes -a`, `list-windows -a`); still one fork per pass. Measured in Step 6.
- A window linked into two sessions is listed twice by `-a` (de-duplicated; maps are idempotent).
- Every placed window must carry the sock at creation, or a filtered liveness listing would read it as gone: verified — `createMirrorWindow` stamps in the same command list, `rebuildPlaceholder` stamps its placeholder, and placed startup never claims an unstamped window (`mirrorStartupWindows` takes `cfg.placeholder`, never `firstMirrorWindow`).

## Plan

Spec: the section above. Plan of record: `docs/superpowers/plans/2026-11-18-multi-host-projects.md` P5 Step 1. No consult (one Go package + its cmd, one bats file, one doc). Scope: Step 1 only; nothing from Steps 2–6.

Package paths: `D = picker/remotebridge/daemon`, `C = picker/remotebridge/cmd/daemon`.

### Step 1 — Go tests, red first (implement: sonnet)

Files: `D/placed_test.go`, `D/localpanes_test.go`, `D/reconcilewindows_test.go`, `D/placedteardown_test.go`, `D/mirroropts_test.go`, `C/main_test.go`. Tests only; no production change in this step.

1. `D/placed_test.go`
   - `TestOwnWindows`: placed cfg now expects argv `list-windows -a -F hostWindowsFormat`; add a reply row listing `@2` twice (linked into two sessions) → result `[@2 @4]` once each (order of first appearance).
   - `TestOwnWindowsDedicatedStaysSessionScoped`: non-placed cfg → `list-windows -t <session> -F hostWindowsFormat` (unchanged argv).
   - `TestPlacedTargetsTheHostSessionByID`: the first two expected prefixes become `{"list-windows","-a"}` and `{"list-panes","-a"}`; the `list-clients -t $4` and `new-window … -t $4:{end}` prefixes stay (client/creation queries stay on the hub).
   - `@bridge_scope` (R6/T6): extend the existing identity-pinning tests rather than adding a duplicate — append `@bridge_scope stamp` to the expected identity in `TestCreateMirrorWindowStampsIdentityInTheSameCall` (`D/startupwindows_test.go:417`, the full-chain DeepEqual), `TestRebuildPlaceholder` (`D/placedteardown_test.go:103`, its stamps slice) and `TestStampMirrorWindowStampsIdentityBeforeBridgeWin` (`D/startupwindows_test.go:369`, its expected opts, still before `@bridge_win`). Dedicated `mirrorIdentity` returning nil is already covered where those tests run a dedicated config; if none does, add one line asserting `mirrorIdentity(Config{})` is nil.
2. `D/localpanes_test.go`
   - `TestLocalWindowSetPlacedIsStampScoped`: placed, sock `/s|x` (holds `|`); reply rows `$4|@1|` (local, hub), `$4|@2|/s|x` (own, hub), `$7|@3|/s|x` (own, other session), `$7|@5|/other` → argv `list-windows -a -F #{session_id}|#{window_id}|#{@bridge_sock}`, set `{@2,@3}`, ok.
   - same function, reply with only `$7|@3|/s|x` and `$7|@9|` (no `$4` row) → `ok=false`; and `localWindowGone(cfg,"@3")` is false.
   - `TestLocalWindowSetDedicatedUnchanged`: non-placed → argv `list-windows -t host-sess -F #{window_id}`, result unchanged (every id).
   - failed listing → ok=false (placed).
3. `D/reconcilewindows_test.go`
   - `TestMirrorPaneRowsPlacedIsStampScoped`: format `#{session_id}|#{window_id}|#{pane_id}|#{pane_dead}|#{@bridge_pane}|#{@bridge_sock}`; rows: own live pane in hub, own dead renderer in `$7`, own dead non-renderer float (empty `@bridge_pane`), another daemon's dead renderer, a local hub pane → live = own windows only, deadRenderer = the own `$7` window only; a sock holding `|` stays whole.
   - no hub row → `ok=false`.
   - `TestMirrorPaneRowsDedicatedUnchanged`: argv `list-panes -s -t host-sess -F mirrorPaneListFormat`, existing parse.
4. `D/mirroropts_test.go`: `TestMirrorOptsPlacedSetWritesEveryOwnWindowOnly` read argv → `list-windows -a -F hostWindowsFormat`. In the existing `TestUnregisterResizeNudgePlaced` (`D/nudge_test.go:45`, behaviour already covered) add an argv assertion that the read is `list-windows -t $4 -F hostWindowsFormat` (stays hub-scoped); no new behavioural test.
5. `D/placedteardown_test.go` — `TestKillVanishedHubWindows` (table): cfg placed, `local: localPin{serverPID:"100", id:"$4"}`, sock `/s`, registry holding local windows `@2`, `@3`; reply of `list-windows -a -F #{pid}|#{window_id}|#{@bridge_sock}`:
   - `100|@2|/s`, `100|@3|/s`, `100|@3|/s` (doubly linked), `100|@4|/s` (stamped, not in registry), `100|@5|/other` → kills exactly `@2`, `@3` once each;
   - all rows pid `200` → kills nothing;
   - empty `serverPID` → no listing, kills nothing;
   - listing error → kills nothing;
   - dedicated cfg → no call at all.
   Use the existing registry constructor/helpers in the package (`newRegistry`, and however other tests register a `mirrorWindow` with a `localWin`).
6. `C/main_test.go` — `TestLocalPaneMapPlacedListsEverySession`: fake tmux script answering `list-panes -a -F #{@bridge_pane}|#{pane_id}|#{@bridge_sock}`; `localPaneMap([]string{tmux}, "$4", "/s", true)` → own rows only. Update `TestLocalPaneMapAsksForTheSock` to the new signature with `placed=false` (argv unchanged `-s -t $4`).

Red evidence: a compile failure is not red. So this step also adds **signature-only production stubs** (the one exception to "tests only"): `killVanishedHubWindows(cfg Config, reg *registry)` with an empty body in `D/placedteardown.go`, and the `placed bool` parameter on `localPaneMap` (ignored) with the call site `C/main.go:434` updated to pass `*into != ""`. Then `cd picker && go test ./remotebridge/daemon/ ./remotebridge/cmd/daemon/` must compile and the new/changed assertions fail; save the output to the PR body. Step 3 replaces the stubs with the real code.

### Step 2 — bats cases, red first (implement: sonnet; concurrent with Step 1)

File: `tests/remote-m2-integration.bats`. Existing `into:` cases are not touched.

1. Helper beside `placed_wins` (≈ line 1451): `own_wins_all <sock>` — `$DST list-windows -a -F '#{window_id}|#{@bridge_sock}' 2>/dev/null | awk -F'|' -v s="$1" '$2 == s { print $1 }' | sort -u` (every window, in any session, carrying that sock; a sock path holds no `|` in the harness).
2. After `into: detaching a placed window whose daemon is gone kills its windows` (before the `--into --select` section):
   - `@test "into: a window moved to another session is still mirrored, not rebuilt"`: `rem` with two windows, `select-window -t rem:1`; `into_host_up`; `bridge_up_into mv1 rem`; `moved` = first `placed_wins`; `rpane` = `$DST display-message -p -t "$moved" '#{@bridge_pane}'`; `$DST new-session -d -s away -x 100 -y 30 'sleep 600'`; `$DST move-window -d -s "$moved" -t away:`; four rounds of `$SRC send-keys -t "$rpane" "printf 'MOVED_$$_<i>\\n'" Enter; sleep 1.2` (≥ 4.8 s away); assert `$DST display-message -p -t "$moved" '#{window_id}|#{session_name}'` = `$moved|away`; `own_wins_all` count = 2 and `placed_wins` count in `host` = 1 (no rebuild, no duplicate); the moved window's pane shows `MOVED_$$_4` (poll ≤ 3 s with `capture-pane -p`); `kill -TERM "$daemon_pid"`, `wait_daemon_exit mv1 "$BATS_TEST_TMPDIR/mv1.log"`; `own_wins_all` empty; `local_win_intact`.
   - `@test "into: hub killed while a host is hidden"`: same setup with tag `hk1`; `$DST new-session -d -s keep -x 100 -y 30 'sleep 600'` (keeps the server and makes the `-a` listing succeed without the hub — exercises the hub-presence guard); `$DST new-session -d -s og-hold-t -x 100 -y 30 'sleep 600'`; `anchor` = its window id; `move-window -d -s "$moved" -t og-hold-t:`; `kill-window -t "$anchor"`; `sleep 1.5` then assert `$moved` is in `og-hold-t`; `$DST kill-session -t "$host_id"`; poll up to 40 s (the #680 case's ceiling) for: `own_wins_all` empty, `$DST list-sessions -F '#{session_name}' | grep -c '^og-hold-'` = 0, and `kill -0 "$daemon_pid"` failing; on timeout print the daemon log tail to fd 3; assert all three; `keep` still exists.
3. Red evidence (part 1, origin/main): build a daemon from `origin/main` into a scratch dir (`d=$(mktemp -d)`; `git archive origin/main picker controlmode | tar -x -C "$d"` — `picker/go.mod` replaces `controlmode` with `../controlmode`; `(cd "$d/picker" && go build -o "$d/daemon-main" ./remotebridge/cmd/daemon)`), then `DAEMON="$d/daemon-main" bats -f 'into: (a window moved|hub killed)' tests/remote-m2-integration.bats` → both fail; save TAP to the PR body, noting which assertion failed in each; `rm -rf -- "$d"`. The renderer/ctl stay built from the branch (protocol unchanged). Against origin/main T1 fails at the post-move existence check (window rebuilt) and T2 fails earlier, at its "still in og-hold-t after 1.5 s" check, for the same reason — so part 1 does not show the R7 leak; part 2 (Step 3.8) does.

### Step 3 — implementation (implement: sonnet)

1. `D/placed.go`
   - `mirrorIdentity` appends `{"@bridge_scope", "stamp"}` (doc comment: the capability a P5 `og project view` checks before hiding — only the creating process writes it; a pre-P5 daemon never does).
   - `hostWindows` → `hubWindows(cfg)` (unchanged body: `list-windows -t <hub>`), used only by `unregisterPlacedNudge`.
   - `ownWindows(cfg)`: placed lists `list-windows -a -F hostWindowsFormat`; dedicated keeps `-t cfg.target()`; filter `sock == cfg.SockPath`; de-dup by id preserving first-seen order. Doc comment: own windows are stamp-scoped in any session (a placed window moved out of the hub is still ours).
2. `D/mirroropts.go`: `unregisterPlacedNudge` calls `hubWindows`.
3. `D/localpanes.go` `localWindowSet`: dedicated path unchanged; placed: `list-windows -a -F "#{session_id}|#{window_id}|#{@bridge_sock}"` (constant `ownWindowListFormat`), `SplitN(line,"|",3)`, `hub = hub || f[0]==cfg.LocalTarget`, keep `f[1]` when `f[2]==cfg.SockPath`; `!hub` → `nil,false`. Comment: a gone hub must read as a failed listing (positive-evidence rule), since an `-a` listing still succeeds without it.
4. `D/reconcilewindows.go` `mirrorPaneRows`: dedicated unchanged; placed: constant `placedMirrorPaneListFormat = "#{session_id}|" + mirrorPaneListFormat + "|#{@bridge_sock}"`, `SplitN(…, 6)`, hub flag as above, skip rows whose sock ≠ ours, same `live`/`deadRenderer` rules; `!hub` → `nil,nil,false`. Factor the per-row dead-renderer rule so both paths share it if it stays readable; otherwise duplicate the two lines.
5. `D/placedteardown.go`: `killVanishedHubWindows(cfg Config, reg *registry)` per spec R7 (constant `vanishedHubFormat = "#{pid}|#{window_id}|#{@bridge_sock}"`, `SplitN 3`, one `kill-window` per id, de-dup, log a failed listing to stderr like the siblings). Doc comment: why the pin is not consulted (the hub is gone, so the pin reads `notOwned`), why the pid + registry stand in for it.
6. `D/daemon.go` teardown: replace `if cfg.LocalSess == "" || localSessionVanished { return }` with `if cfg.LocalSess == "" { return }` then `if localSessionVanished { if cfg.Placed { killVanishedHubWindows(cfg, reg) }; return }`; update the adjacent comment on `localSessionVanished` (≈ line 1377) to say a placed run still kills its registry windows left in other sessions.
7. `C/main.go`: `localPaneMap(localTmuxArgv []string, target, ownSock string, placed bool)` — placed lists `list-panes -a`, dedicated `-s -t target`; no hub guard (it only re-keys agent status, never retires — say so in the comment so nobody adds or drops the guard elsewhere by analogy); call site `localPaneMap(localTmuxArgv, target, *sock, *into != "")`.

8. Red evidence (part 2, counterfactual for R7): after Step 3 is green, build a daemon from a scratch copy of the branch (`d=$(mktemp -d)`; `cp -r picker controlmode "$d"/`) with **only** the `killVanishedHubWindows(cfg, reg)` call removed from teardown (R1–R3 kept), run `DAEMON=… bats -f 'into: hub killed' …` → fails on `own_wins_all` non-empty / an `og-hold-*` session still present; append the TAP to the PR body; delete the scratch dir by name.

Run `cd picker && go test -race ./remotebridge/...` → green; `golangci-lint run ./...` and `nilaway` via `nix flake check` later.

### Step 4 — docs (implement: sonnet; any time after Step 3's shape is fixed)

`docs/agents/bridge-daemon.md` "Placed mirrors (`--into`, #985)":
- identity bullet (≈ line 109): add `@bridge_scope` `stamp` (the host-views capability, written by the creating daemon only; a pre-P5 daemon's windows lack it).
- "Own windows" bullet (≈ line 144): own windows are those stamped with the daemon's `@bridge_sock` in **any** session (placed only): `ownWindows`, `localWindowSet`, `mirrorPaneRows` (both `-a`, filtered by sock, with the hub-presence guard), `localPaneMap` (`-a`); `unregisterPlacedNudge` keeps a hub listing; client and creation queries stay on the hub; dedicated daemons keep session-scoped listings. User-visible: a placed mirror moved by hand to another session is kept and still mirrored; the startup stray sweep reaches every session.
- teardown bullet (≈ line 174–197) and the #680 bullet (≈ line 305): replace "`localSessionVanished` skips every kill" with the R7 rule.
- one line: an own window outside the hub with a dead renderer is rebuilt **in place** by `healDeadRenderers` (`resetWindow` → `setupWindow` on the same window id), so it stays where it is and is still capped by `deadRendererStrikes`; only `healLostWindows` (retire → `createMirrorWindow`) lands in the hub, and R2 keeps that from firing on a moved window.
- the `@bridge_host` glossary entry (≈ line 792) listing the window-scoped identity: add `@bridge_scope`.
- No other doc needs a change (`performance.md` sweep cost is Step 6). `C/main.go` `sessionWinSize`'s placed detached fallback still lists `-t <hub>` (returns 0,0 with every own window hidden): out of Step 1 scope per the design; flagged in the PR for Step 2+.

### Step 5 — gate (lead)

- `cd picker && go test -race ./...`
- bats: `bats -f '^into:' tests/remote-m2-integration.bats` (all `into:` cases, existing ones unmodified, plus the two new) and the #680 / #1025 cases, from the devshell.
- `nix build .#default`, `nix flake check`, `nix build .#lint` (offload to a background shell; read results before review).
- This file is committed with the code.

### Ordering

Step 1 ∥ Step 2 → Step 3 → Step 4 → Step 5. Steps 1 and 2 touch disjoint files.

### Not changed (spec R5 / non-goals)

`createMirrorWindow`'s target, `hostCurrentIsOwn`, `localViewing`, `localArea`/`readClients`, `notifyLocal`, `localSessionGone`, `pinLocalSession`, `localPin.check`, `firstMirrorWindow`, `paste.go`, `pasteprogress.go`, `og-remote-detach.sh`, `picker/remoteopen`, `picker/project`, config/tmux.conf.*.
