# Performance: keystroke latency and the tmux server thread

tmux runs every command, hook, format expansion and `run-shell` spawn on one
server thread. While that thread is busy, keystrokes to every pane wait. This
doc covers how the lag is measured, what it measured (#793), and the
regression guards.

## The probe and the harness

- **`picker/latencyprobe`** is a control-mode client. It writes
  `send-keys -t <pane> -l q<seq>z` and times how long that marker takes to
  come back in the pane's `%output`. The target pane runs `cat`. This is the
  bridge daemon's own path: it types through `send-keys` on a control client
  and reads echoes back as `%output`. It prints
  `label n= timeouts= p50= p95= p99= max=`, and with `-slow` it logs each
  slow sample's send time to stderr, so a stall can be matched against a
  `tmux -v` server log.
- **`tests/perf/keystroke-latency.sh [scenario…]`** builds a loopback bridge:
  1. **Remote** server `rem`, shaped like halo:
     - session `work`: a `cat` pane, 7 synthetic agent windows (1.5 KB of
       output plus an OSC title change every 50 ms), 3 three-pane
       `@crew_grid` windows and a window with a stamped float;
     - session `work2`: 4 more agent windows.
  2. **Bridge daemons**, one per remote session, run with `--test-local` and
     the raw tmux on their PATH, as `og-remote-open` gives them.
  3. **Local** server `loc`, holding the mirrors, with a real status-drawing
     client attached from a third server.

  The probe types into the local mirror of remote `%0`.

  Scenarios:

  | Scenario | What runs during the probe |
  | --- | --- |
  | `quiet` | No agent load |
  | `busy` | The full load, steady state |
  | `churn` | The full load, plus a remote window added and killed every 0.6 s |
  | `attach` | The probe starts as the first mirrored pane appears. Also prints the time until the whole mirror exists |
  | `reattach` | The full load, plus a second 180x45 client attaching to the existing mirror for 2 s and detaching, three times |

  Environment:

  | Variable | Effect |
  | --- | --- |
  | `TMUX_BIN` | Wrapped `tmux` under test (default `./result/bin/tmux`). Run once per build to compare |
  | `SAMPLES` | Probe sample count (default 400) |
  | `VLOG=1` | Starts `rem` under `tmux -v` and reports forked refit jobs after `busy` and `reattach` |

  The harness is timing-dependent and loads the machine, so it is not part
  of `nix flake check`. Run it by hand:

  ```bash
  nix build .#default
  TMUX_BIN=./result/bin/tmux tests/perf/keystroke-latency.sh
  ```

- To locate a stall, probe the local mirror pane, the remote pane directly
  and a plain local `cat` pane **at the same time**:
  - only the mirror slow → the daemon;
  - the remote pane slow too → the remote server thread;
  - the plain local pane slow → the local server thread.

  Then start the suspect server with `-v` and look at its log around the
  slow sample's timestamp. Count `job_run` lines (two per job) and
  `hooks_insert_event: hook=` lines to see what forked and which hooks
  fired.
- **`tests/perf/update-icons-cost.sh [windows [panes [agents]]]`** (env
  `UPDATE_ICONS_BIN`, `K`, `REPS`) prices one `tmux-update-icons` tick and sweep
  on a scratch server: execs, wall, client CPU and server CPU per call (#1112).
  `keystroke-latency.sh` takes `LOCAL_WINS=N` and `NO_ICONS=1` for the icons
  job's A/B.
- **`tests/perf/project-tick-cost.sh`** (env `OG_PROJECT_BIN` (required),
  `TMUX_BIN`, `K`, `REPS`) prices one `@og-project-tick` run on a scratch
  server with a fake `ssh`: execs, wall, ssh probes and `ssh -G` resolves per
  call, for an unconfigured, a hub-only and a declared two-host case (#1333).
- **`tests/perf/agent-detect-forks.sh <agent-detect binary>`** (env `TMUX_BIN`,
  `PANES`, `IDLE`, `RESIZES`, `DRAG`) counts the command-client connections a
  client-less scratch server accepts from idle `agent-detect` watchers, across
  a resize series and a drag, from its `-v` log (#1000). It also reports the
  waiter clients' memory. Run it once per build's `agent-detect` binary.

## What dominated: the resize-hook fork storm (#793)

Every `window-resized` event ran `run-shell -b tmux-float-refit` and
`run-shell -b tmux-grid-refit`, and every `window-layout-changed` event ran
`tmux-grid-refit`. That is three forked bash scripts per window per event,
and each script calls back into tmux.

tmux-next's `refresh-client -C @N:WxH` recalculates every window on the
server, and fires both hooks even for windows whose size did not change. The
verbose log shows it: `recalculate_size: @1 is 200x49 … new size 200x49`,
then `resize_window`. The bridge daemon sends one per-window cap for each
mirrored window whenever the mirror's size changes.

So one size change costs (windows in the mirror) × (windows on the server)
events, times three forks. With 12 windows that is 432 forks. In a 20 s busy
run on the remote, the refit hooks forked ~1 170 jobs, against ~130 for
everything else combined.

The mirror's size changes on:
- attach;
- a terminal of a different size attaching to an existing mirror;
- any window add or remove that changes how many status rows the local bar
  needs.

These are the moments the lag was reported.

The fix gates the three hooks in `config/tmux.conf.tmpl` with `if -F`,
evaluated in-process with no fork:

- **Float gate.** Runs only when some floating pane carries `@float_geom`
  and its pane-scoped `@float_refit_size` differs from the window's current
  `WxH`.
- **Grid gate.** Runs only when `@crew_grid=1`, the window is not zoomed
  (zoom is user state, mirroring the script's own zoom exit), and the
  window's decision signature — every input the layout decision reads, not
  just geometry — differs from `@grid_refit_layout`.

- **Pending marker (#810).** Both gates also skip while the window's
  `@float_refit_pending` / `@grid_refit_pending` equals the live `WxH` /
  signature. The hook writes the marker right before it forks; the script
  clears it in its first tmux call (below).

`prefix + M-arrows` is gated the same way at the bind: a tiled pane runs the
stock `resize-pane` in-process, and only `#{pane_floating_flag}` takes its
`if -F` branch into `tmux-float-nudge` (#864) — the shape of the mirror
branch's own per-press `run-shell`, but backgrounded (`-b`), so ordinary
typing and every tiled resize still fork nothing.

Each script stamps the state it last verified. Crew grids needed their own
gate because they are the busy windows: every dispatched worker window is
one. `scripts.md` has the stamp rules. The signature is not
`#{window_layout}`, because tmux-next renders that per client.

**Why a stale stamp cannot hide a real change:**
- A change's hook item runs on the global queue, or right after the command
  that caused it. `server_loop` drains the global queue on every pass.
- A script needs at least one tmux round-trip between reading a state and
  writing its stamp.
- So every change is gated against the stamp as it stood before that
  change.

### Before / after

Measured with the harness: two rounds per build, 400 samples each.
"Before" is `main` 2fb6833, which carries #760's `window-layout-changed`
grid hook, so three forks per window per event. "After" is this change as shipped. Halo's live config predates
#760 and runs two. Ranges cover both rounds; times are ms.

| Scenario | Before p50 | Before p95 | Before p99 | Before max | After p50 | After p95 | After p99 | After max |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| quiet | 0.7 | 1.5–1.6 | 3.7–4.9 | 4.2–7.1 | 0.5–0.9 | 1.2–1.4 | 3.2–3.4 | 4.2–5.0 |
| busy | 0.4–0.5 | 5.8–6.0 | 12.4–12.7 | **871–978** | 0.4–0.5 | 5.5–5.9 | 10.5–12.5 | 167–207 |
| churn (window add/remove) | — | — | — | aborted | 0.7–1.0 | 12.9–14.3 | 40.5–41.5 | 68–170 |
| attach (fresh mirror) | 0.4 | 10.1–14.3 | 56–72 | 285–316 | 0.4 | 6.4–6.6 | 32.9–40.0 | 94–105 |
| reattach (terminal onto existing mirror) | 0.5 | 16.7–19.7 | **1243–1345** | **1448–1534** | 0.4 | 11.9–14.2 | 116–164 | 214–237 |

**Churn before the fix.** In both rounds the probe aborted after three
consecutive 5 s timeouts, having recorded stalls of 1.0–1.2 s. The daemon
lost the mirror pane under the storm and logged `%0: dropped 1 output
frame(s) (pane is gone)`, so echoes stopped arriving at all. After the fix
neither round aborted.

**Attach.** The whole 12-window mirror fills in 1.6 s before the fix and
1.0–1.1 s after.

**Forked refit jobs** (`VLOG=1`, one run, whole chain lifetime including
setup):

| Scenario | Before | After |
| --- | --- | --- |
| busy | 2 071 | 188 |
| reattach | 6 427 | 429 |

**What the "after" residual was.** A *real* resize, such as a client of
another size attaching, still refits every grid and stamped float, as it
should. The daemon's per-window caps then fire a burst of redundant events
for those windows. Events that arrived before the first forked run had
written its stamp saw the old stamp and forked too. #810 coalesces that
burst (below). Plain windows fork nothing.

### Coalescing a resize burst (#810)

Each gated hook writes a window-scoped pending marker right before its
`run-shell -b`: `@float_refit_pending` = `WxH`, `@grid_refit_pending` = the
grid signature. The gate also skips while the live state equals the marker.
So the rest of the burst skips while the first run is on its way.

The script clears the marker **in its first tmux call**, in the same client
command list as its state read (`tmux-grid-refit`'s snapshot
`display-message`, which also carries the `@crew_grid` and zoom reads;
`tmux-float-refit`'s `list-panes`). Commands in one command list run
back-to-back on the server thread, so no gate is evaluated in between.

**Why a marker cannot hide a needed refit:**
- An event is skipped only while the marker is set, and it is set only
  between a hook's fork and that run's first tmux call.
- So every event the marker suppresses predates everything that run reads.
  The run acts on a state at least as new as the event.
- Events after the clear are gated by the stamp exactly as above (the gap
  before the stamp is under "What still forks").
- Early exits (zoomed, not a grid, no lead, lock loser) all come after the
  clear. A zoomed run leaves nothing behind, so the unzoom's own
  `window-layout-changed` forks normally.
- A lock loser still drops its work, as before #810. Coalescing removes the
  redundant burst forks that sometimes retried once the holder released, so
  a loser that read a new state is likelier to stay unrefit until the next
  event.

**Keyed on the state**, not a flag: a marker left behind — only possible
when the run is killed before its first tmux call, or `run-shell -b` fails
to fork — blocks events for that exact state only. Any other state forks,
and its run clears it.

What still forks: events that land after a run's read and before its stamp.
On the grid's fast path (#816) the lead lookup and the three `read_opt`s
(`@crew_grid_main_pct`, `@grid_refit_min_role_cols`, `@grid_refit_aspect`)
are folded into the one snapshot `display-message` — the lead's pane id via
a `#{P:#{?cond,#{pane_id} ,}}` iterator reusing the same lead-boolean the
list-panes filter used, the three option values via `#{s/[|]/ /:@opt}`
(`|`-safe, matching `tmux-update-icons.sh`'s same idiom; an unset option
still renders empty, so the existing default-fallback checks need no
change). So the grid path's only remaining gap is the stamp `set-option`
itself, which cannot be folded into the read it depends on. The float
path's per-pane stamp is unchanged.

An event in that gap forks one more run, which is harmless: a grid run takes
the fast path or exits at the lock, a float run skips the stamped pane (or
re-applies the same size if it read before the stamp). A
burst that reaches the server in one read never lands in the gap; one split
across reads (a sender descheduled between writes) forks again once per gap
it spans (#1451).

A `set-option` of a user option fires neither `window-resized` nor
`window-layout-changed` on tmux-next (probed), so the marker writes and the
clear do not re-trigger the gates.

**Measured** (`VLOG=1`, `busy` + `reattach`, two rounds per build,
alternating, same session; "before" is `main` a9e2ceb with #807, "after" is
#810). The host was noisier than during #807's run, so compare the columns
with each other, not with #807's table. Times are ms.

| Scenario | Before p50 | Before p99 | Before max | After p50 | After p99 | After max |
| --- | --- | --- | --- | --- | --- | --- |
| busy | 1.8–2.6 | 13.9–19.9 | 23.8–311 | 1.9–3.6 | 17.1–39.0 | 241–259 |
| reattach | 7.7–7.9 | 370–388 | 478–484 | 4.3–6.0 | 237–255 | 292–510 |

| Forked refit jobs | Before | After |
| --- | --- | --- |
| busy | 25–234 | 24–29 |
| reattach | 600–666 | 56–65 |

Re-attach forks about 10× fewer refit jobs, and its p99 drops by about a
third. Max stays noisy in both builds: one "after" round hit 510 ms. The
busy forks vary widely before (one round hit a burst: 234 jobs) and stay
flat after; its latency spread is noise.

**Measured (#816)** — folding the grid path's lead lookup and three
`read_opt`s into the snapshot, narrowing the gap above. `VLOG=1
tests/perf/keystroke-latency.sh reattach`, two rounds per build, alternating
in one session, under a `systemd-run --user --scope -p CPUQuota=400%` cap
(other workers were on the shared host); "before" is `main` e78655a (#815),
"after" is this branch.

| Forked refit jobs | Before | After |
| --- | --- | --- |
| reattach | 68–70 | 61–66 |

A modest reduction, as expected for a race-window narrowing rather than a
closure: the grid path's only remaining gap is the final stamp
`set-option`, which cannot be folded into the read it depends on, so a
residual (now narrower) window remains alongside genuine resize-driven
refits.

## Newborn-agent birth stamp and repaint nudge (#883)

The three creation-time `@og_birth_size`
stamps (`set -pF` on `after-new-window[30]`, `after-split-window[30]`,
`after-new-session[30]`) run in-process with no fork, once per pane creation.
The sweep adds two format fields per row (`@og_birth_size`, `@og_birth_seen`)
and one tmux call (the claim) per
newborn agent pane in its life. The nudge forks no refit: its zoom is skipped
by the grid gate and unzoom restores the exact signature, and the single-pane
`resize-window` pair hits no gated refit fork (no `@crew_grid`, no floats).
The sweep also spends one `set -p` per sweep on each stamped non-agent pane
for at most ~60 s (the `@og_birth_seen` grace counter that drops the stamp),
so a shell pane costs at most 12 small tmux calls in its life.

## Daemon window reconcile (#808)

After #793, churn's remaining tail was the Go daemon. A mirrored window add
or remove stalled keystroke echo ~40–65 ms end to end while both tmux
servers stayed clean.

**Where it went.** Temporary tracing (not shipped) stamped each `%output`
line as the pump read it and again as `Router.Route` delivered it, and timed
every main-loop phase and local exec. On the baseline, waits for `%0` reached
95 ms: 21 samples over 10 ms and 14 over 15 ms in one churn run. Every long
one sits inside `addWindow`'s two local exec runs:
- `new-window` (23–51 ms), then five `set-option` and a `rename-window`;
- the shaping execs `resize-window`/`select-layout`, `list-panes`, the zoom
  `if`, `respawn-pane` and two `set-option`.

Round-trips and the hello wait never stalled: they route as they read. An
exec blocks the stream's only reader.

**Fix.** Window-set operations now run their execs through `routeWhile`,
which keeps reading the stream while the exec runs. Mechanism and scope are
in `bridge-daemon.md`.

**Before / after — pre-fix build.** This table was taken on B at c07468a,
before review added the `%layout-change` hold (4fb55d3) and settle's
in-place drain (893adae). Those only hold output while a `%layout-change`
is read but undispatched (`routedexec_test.go`), so they can only shorten
the routing window, never lengthen a stall. Post-fix pair numbers are
still owed. The host stayed too loaded, and the post-fix pairs kept
aborting on the `%0` race under Residuals.

`churn`, 400 samples, run interleaved A/B under
`systemd-run --scope -p CPUQuota=400%` on a shared 32-core host. The
comparison is only valid within this table: the uncapped #793
figures above are a different setup. A is `main` a9e2ceb, B is this change.
Both use the same tmux. Times are ms; load is the 1-minute average at start.

| Pair | Load A / B | A p50 | A p95 | A p99 | A max | B p50 | B p95 | B p99 | B max |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | 5.2 / 7.6 | 1.3 | 16.3 | 53.5 | 67.9 | 0.9 | 6.9 | **17.1** | **19.5** |
| 2 | 7.8 / 5.9 | 1.1 | 19.3 | 58.7 | 116.1 | 0.8 | 7.7 | **14.6** | **20.5** |
| 4 | 8.2 / 7.1 | 1.0 | 15.8 | 74.5 | 109.0 | aborted | | | |
| 5 | 6.9 / 8.4 | 0.9 | 16.8 | 58.9 | 157.5 | 1.0 | 10.7 | **15.2** | **23.2** |
| 6 | 7.5 / 9.5 | 0.9 | 15.6 | 67.4 | 175.9 | 0.8 | 9.8 | **15.6** | 211.3 |
| 7 | 7.6 / 7.6 | 0.8 | 13.7 | 49.9 | 69.8 | 0.9 | 13.1 | 57.0 | 226.4 |

Pair 3 aborted on both builds, and pair 4's B aborted. Every abort is the
`%0` rebuild listed under Residuals, which `main` shares.

B's p99 fell in 4 of the 5 pairs where both runs completed. Pair 7, where
B's p99 was higher, and B's two 200 ms maxes are not the daemon. Two
traced B runs had these probe results:
- p99 18.2 and 18.7 ms, max 29.5 and 40.3 ms;
- no `%0` wait over 15 ms at all (baseline: 14);
- a worst wait of 11.7 ms, every one of them over 10 ms inside a
  labels/agents/res flush's `set-option`.

The rest of the probe's tail is spent outside the daemon's routing, in the
tmux servers or the host.

**Post-fix, partial.** After the fix and the rebase onto 4b7bb0a, one B
run completed:
- setup: `taskset -c 0-3`, because the user systemd bus had gone;
  1-minute load 4.4;
- B: p99 25.7 ms, max 43.2 ms;
- A, run the same hour: p99 48.4–52.6 ms, max 88 ms.

These are not interleaved pairs.

## Picker open latency (#874)

`prefix + s` / `w` used to take 35 ms (session) and 58–60 ms (window) from
launch to the first painted list frame on the fixture below. Most of it was
waiting, not work.

**Method.** `tests/perf/picker-open-latency.sh [session|window|forks]` builds a
scratch server (own `TMUX_TMPDIR`, `CLAUDE_STATUS_DIR`, `ZOXIDE_DATA_DIR` and
`HOME`) and opens the picker 30+ times per mode:
- 8 sessions and 24 windows;
- 6 git repos (no `@branch` stamp, so the picker must find the branch), 4 plain
  directories;
- 3 agent panes and 12 zoxide entries.

The picker is launched in a pane of that server with `OG_PICKER_TRACE=<file>`
(`picker/trace.go`) and a launcher stamp `OG_PICKER_T0=$(date +%s%N)` taken in
the pane's shell, so the numbers include the `date` fork (~1.5 ms) that a real
popup does not pay. The trace has one line per milestone: `start` (Go runtime up,
`initialModel` entered), `tmux` (chained read returned), `agent_panes`, `items`,
`model`, `run` (before `p.Run`), `init`, `window_size`, `first_frame` (first
`View()` with the list) and `paint`. `paint` is the first write to the tty after
`first_frame`: the renderer flushes on a ticker, so `View()` returning is not a
painted screen. The keypress-to-`display-popup` leg is tmux's and is not
measured. `forks` counts `execve`s before `paint` with `strace -f`. Record
`uptime` with every run: the host was at load 5–14 during these, and absolute
numbers only compare within one reading. Use the raw `tmux-next` binary for the
server, as a popup does: nixpkgs' `tmux` has no `show -F`, and the wrapper costs
~2.8 ms a call.

**Where 35 ms went (session mode, before).**

| Segment | ms | What |
| --- | --- | --- |
| launch → `start` | 7.1 | `date` stamp (~1.5), exec, and lipgloss' package-init `tmux info` fork |
| `start` → `tmux` | 7.5 | `tmux show -g`, then `tmux list-panes -a`: two forks, two server round-trips |
| `run` → `init` | 5 | bubbletea's own `colorprofile.Detect`: a second `tmux info` fork before it starts the renderer |
| `init` → `first_frame` | 3 | `WindowSizeMsg`, `Update`, `View()` |
| `first_frame` → `paint` | 14 | waiting for the 60 fps flush tick (16.7 ms period) |

Window mode added `list-sessions` and one `tmux list-panes` more, plus one
`git branch --show-current` per window with no `@branch` (25 forks on the fixture),
all before the first frame.

**Fixes.**
- **One chained read** (`picker/startup.go`). `show -g`, the pane snapshot and, in
  window mode, the window rows and session activity go out as one tmux command
  list, split on a `display-message -p` separator line. A failed list falls back to
  the separate reads, which degrade one call at a time as before.
- **Branches from `HEAD`, not `git`** (`picker/gitbranch.go`). `headBranch` walks up
  from the pane's cwd like git's discovery and reads `HEAD`, following a linked
  worktree's `gitdir:` file. It declines, and `git` is forked exactly as before, for
  anything it is not sure git would answer identically: a discovery variable
  (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_CEILING_DIRECTORIES`,
  `GIT_DISCOVERY_ACROSS_FILESYSTEM`) set, a bare-shaped directory, a repo owned by
  another user (git's `safe.directory` refuses it; the work tree and the gitdir are both
  checked), a symlinked directory (git discovers from the physical path), a gitdir without
  `objects`/`refs` (or a worktree's `commondir`), a symlinked `HEAD`, or `HEAD` naming a
  ref outside `refs/heads` or unrecognisable (reftable's placeholder included).
  `TestHeadBranchAgreesWithGit` compares it with real git over worktrees, a
  detached `HEAD` and subdirectories. The window picker's 1 s refresh calls the same
  code, so it stops forking git per window every second too.
- **`tea.WithFPS(120)`**. The first list frame paints at the next flush tick after it
  is drawn; 120 is bubbletea's cap and halves the wait.
- **`tea.WithColorProfile(lipgloss.Writer.Profile)`**. `lipgloss.Writer` already ran
  `colorprofile.Detect(os.Stdout, os.Environ())` at package init; bubbletea repeats it
  from `Run` with the same inputs, and both fork `tmux info` inside tmux. Passing the
  first result drops the second fork, and the ticker starts that much sooner.

**Result** (`OPENS=40`, two alternating rounds, ms; raw `tmux-next` 3.9; load
average at start 5.3 / 6.5 / 6.2 / 5.7 for base / new / base / new):

| | Before median | Before p95 | After median | After p95 |
| --- | --- | --- | --- | --- |
| session, first list frame drawn | 20.3–20.4 | 24.8–25.5 | 15.5–20.4 | 19.5–77.2 |
| session, painted | 35.2 | 39.1–39.4 | 21.3–25.4 | 24.9–91.7 |
| window, first list frame drawn | 41.1–42.9 | 47.5–50.5 | 16.8–26.6 | 22.6–49.2 |
| window, painted | 58.1–60.1 | 65.5–68.2 | 23.1–31.5 | 28.1–52.5 |

The "after" spread is round 2, which caught another worker's load spike (the
`p95` of 77–92 ms is a few slow opens, `min` was 19.0 and 22.6). Round 1 is the
cleaner pair: session 35.2 → 21.3 median, window 58.1 → 23.1.

| Execs before the first paint (`strace -f`) | Before | After |
| --- | --- | --- |
| session mode | 6 (5 tmux) | 4 (3 tmux) |
| window mode | 34 (8 tmux, 25 git) | 3 (2 tmux, 0 git) |

The three remaining tmux execs in session mode are lipgloss' package-init `tmux
info`, the chained read and the `list-panes` of the immediate refresh `Init` starts
(window mode's `Init` starts no tmux read before its first frame).

`--dump-first-frame` output is byte-identical before and after for both modes on the
fixture (`OG_PICKER_DUMP_SIZE=140x40`), i.e. the same rows in the same order.

### Remote windows in the window picker (#902)

The window picker now paints a Remote section (`picker.md`, "Remote windows in the
window picker") from `@remote_bridge_hosts` and the per-host window cache, and starts
the ssh window probe from `Init`, so its `Init` now does start a tmux read
(`collectBridgeSessions`) and the ssh probes, both off the first-frame path.
`REMOTE_HOSTS=<n>` makes the fixture configure `n` unresolvable hosts, each with a
seeded cache of 3 sessions × 4 windows, under the script's own `XDG_CACHE_HOME`.
A `--dump-first-frame --windows` against it shows the cached rows under the Remote
header, so the first paint really reads the caches.

Window mode, `OPENS=40`, two alternating rounds, ms; base = `main` @36272d3, same raw
`tmux-next` 3.9; load average 9.0–9.6 throughout. Base ignores the hosts in window mode,
so its `REMOTE_HOSTS=2` column is the no-remote baseline under the same fixture:

| | base, 0 hosts | base, 2 hosts | new, 0 hosts | new, 2 hosts (24 cached rows) |
| --- | --- | --- | --- | --- |
| first list frame drawn, median | 9.1 / 8.7 | 9.3 / 8.7 | 9.2 / 9.1 | 8.9 / 9.0 |
| painted, median | 17.0 / 16.6 | 17.2 / 16.6 | 17.1 / 17.1 | 17.0 / 17.3 |
| painted, p95 | 17.8 / 18.2 | 19.3 / 17.8 | 18.9 / 20.1 | 18.4 / 18.9 |

Within noise. `forks` with `REMOTE_HOSTS=2` (`OPENS=5`, strace-inflated) counts 5 execs
before the first paint for base (4 tmux) and 7 for new (6 tmux), and no `ssh` in either.
The two extra tmux execs come from `Init`'s Cmds, `remoteCmd`'s `collectBridgeSessions`
among them. They run in their own goroutines, and the timed medians above show they do
not delay the frame. The ssh probes start after the paint.

### Key latency (keypress → repaint)

`picker/keyprobe` is a control-mode client like `latencyprobe`: it sends `send-keys`
into the picker's pane and times the first `%output` (`first`, the repaint the key
caused) and the last one before 80 ms of silence (`settled`, which also covers a
preview landing later). Samples start after a random 0–20 ms delay so they do not lock
phase with the renderer's frame ticker. `tests/perf/picker-open-latency.sh keys` runs
100 samples per scenario per mode, with 40-line previews in the fixture panes:
`Down`/`Up` moves, typing and erasing a filter, and one toggle (`C-a` agent-only in
session mode, `C-g` regroup in window mode). Two alternating rounds, ms, load average
5–7:

| Scenario (first paint of the key) | Before p50 | Before p95 | After p50 | After p95 |
| --- | --- | --- | --- | --- |
| session, move | 14.1–14.9 | 19.6–19.7 | 7.6–8.7 | 11.2–15.8 |
| session, type a filter | 13.7–15.1 | 20.8–21.4 | 7.0–8.2 | 12.0–12.6 |
| session, toggle | 14.7–16.7 | 19.6–37.7 | 7.2–7.6 | 11.1–11.5 |
| window, move | 13.5–14.0 | 19.7–19.9 | 7.3–7.9 | 10.7 |
| window, type a filter | 13.5–15.4 | 19.7–19.8 | 7.0–7.3 | 11.0–11.2 |
| window, toggle (`settled`, it refetches) | 29.7–30.8 | 35.9–37.6 | 11.2–12.0 | 16.3–17.1 |

A held key (16 moves at 30 Hz) is dominated by the 528 ms of key sends in both
builds; the pane goes quiet ~10 ms after the last key before and after.

**Where a key's time went.** `Update` for a move or a typed character is 1–3 µs
(`BenchmarkUpdateDown`, `BenchmarkUpdateTypeAndErase`) and the 1 s refresh message
3–16 µs; the preview capture is already an async `tea.Cmd`, never on the key loop. The
cost was `View()`: 2.0 ms per frame, 75% of it lipgloss re-measuring every line of the
frame (`BenchmarkView`), then the flush tick (up to 16.7 ms at 60 fps).

| | Before | After |
| --- | --- | --- |
| `BenchmarkView` session / window | 1.98 / 2.10 ms, 12.8k / 14.2k allocs | 0.47 / 0.48 ms, 2.3k / 2.6k allocs |
| flush tick | 60 fps | 120 fps |
| window refresh (1 s tick, `ctrl+g`) | 3 tmux forks + one git per windowless-branch window | 1 tmux fork |
| `capture-pane` forks in a 16-key burst | 19–20 | 16–17 |

The throttle on preview captures (`previewThrottle`) saves little at a 30 Hz repeat
(33 ms between keys against a 40 ms gap); it matters when keys arrive faster than a
capture completes.

**Tried and dropped.** Delaying `Init`'s commands (preview capture, refresh, zoxide,
remote probe) by 20 ms until after the first paint moved the median by ~0.5 ms, inside
the noise, so they still start at `Init`.

**What is left, for a follow-up.**
- lipgloss' package-init `tmux info` (~4 ms) runs before `main` and cannot be skipped
  from inside the binary: it happens in a dependency's variable initialiser whenever
  `TMUX` is set and stdout is a tty. Options: a `replace`d `colorprofile` that
  answers from the already-chained read, or a launcher that hides `TMUX` from the
  process until `main` and feeds the profile in from `tmux info` inside the chain.
- The launcher's own `bash` start and `tmux display` (two forks, before the popup)
  are outside this measurement.
- Floor: `paint` cannot beat one 8.3 ms tick after the renderer starts.

### Automated Go-level patches (gotorque)

`picker --dump-first-frame [--windows]` is a hidden headless mode: the same data
collection and model build as `--tui`, then the first list frame as plain text, no
`tea.Cmd`. It is byte-identical before and after the changes above. It is the
entrypoint for [gotorque](https://github.com/asaf-shitrit/gotorque) (MIT), whose
acceptance rule wants deterministic stdout and a CLI it can A/B by wall time.
`tests/perf/gotorque/picker-manifest.json` is the target manifest (`gotorque manifest
validate` passes) and
`tests/perf/gotorque-picker.sh [stub|live|print]` exports the picker module into a scratch
git repo (this repo's root has no `go.mod`, and gotorque runs `go test ./...` there),
starts the fixture with no agent panes (their staleness would change the frame
mid-campaign) and runs `gotorque optimize`. gotorque is not vendored.

**Campaign (#881).** Built from source, run with `--adk` (default role models, paid
OpenRouter slugs), key injected only via `op run`. 4 candidates: 1 accepted, 2
inconclusive, 1 rejected before build (malformed diff). The accepted patch
(`render_frame.go`: build body lines per block instead of join-then-split, and take
`len(line)` instead of `lipgloss.Width` for ASCII, ESC-free lines) measured
`session-first-frame` wall -5.65% (supported), `window-first-frame` -0.79% (not
supported), no memory/CPU guardrail regression, binary +0.06%. gotorque's own reviewer
and informational PGO lane did not corroborate it (session +1.7% under PGO), so treat
the win as small. It is applied; behaviour is unchanged (`TestComposeFrameMatchesLipgloss`
and the full suite pass). After applying it, open `paint` medians (`OPENS=40`, load ~4)
were session 20.2 ms (p95 22.4) and window 21.8 ms (p95 23.7), key latency unchanged
(window move 7.4 / 11.0 ms): within the noise of the #874 "after" numbers, which were
taken at higher load.

To rerun:

```bash
git clone https://github.com/asaf-shitrit/gotorque && (cd gotorque && go build -o /tmp/gotorque ./cmd/gotorque)
GOTORQUE=/tmp/gotorque tests/perf/gotorque-picker.sh stub   # pipeline check, no model
OPENROUTER_API_KEY=... GOTORQUE=/tmp/gotorque tests/perf/gotorque-picker.sh live
```

The key-replay mode the user suggested as a second target was not added.

## What did not matter (measured)

| Suspect | Measured |
| --- | --- |
| Busy pane output and title churn alone | Remote-direct p99 0.6 ms |
| `-B` monitor ticks | 4 jobs per 5 s (the 60 s `@og-project-tick` is priced in "Project tick cost (#1333)"); the gated `@og-view-batch-tick` adds none while no session carries `@og_view_batch` (its monitor format is empty), see "View toggle cost (P5 step 3)" |
| `tmux-reflow-windows` | Cache hit (`@reflow_key` unchanged; the key is `win_count:WIDTH:HEIGHT`, plus `:off` when the marker is `off`, or `:<side>:<0|1>` when the effective side is `left`/`right` (`:1` sidebar drawn, `:0` requested but no client wide enough → grid), #1353/#1361): 1 `display-message` (+1 `list-clients` while a client is attached), ~7 ms. A full pass writes the per-window options in chunks of ~8 windows per tmux exec (#1118), so it still grows with window count, slowly: see "Reflow full-pass cost (#1110)" |
| Local `#()` status jobs | Plain local pane p99 3–10 ms with a status client attached |
| `#()` jobs on a bridge-only host such as halo | Never run: control clients draw no status line |
| `tmux-update-icons` job | Removing it entirely moves keystroke p95 by less than the harness's own run-to-run spread (see "`tmux-update-icons` cost (#1112)"). Its cost is client-side CPU, not server-thread time |

`session-window-changed` runs reflow and `mark-seen` in the foreground. That
adds ~6 ms to a `select-window` on the same client. It was left alone: the
foreground run is deliberate ordering.

## Reflow full-pass cost (#1110)

Measured on a scratch server (`-L probe`, private `TMUX_TMPDIR`, 200x50, detached), the wrapped tmux, 8-run mean of `tmux-reflow-windows --force <session> 200`. Execs counted with `strace -f -e trace=execve` behind a `tmux` shim. "Stubbed" replaces the per-window `set -w` exec with a no-op, leaving the bash layout compute plus the fixed calls.

| Windows | Cache hit | Full pass | Full pass, per-window sets stubbed | tmux execs per full pass |
| --- | --- | --- | --- | --- |
| 5 | 7 ms | 53 ms | 38 ms | 10 |
| 20 | 7 ms | 177 ms | 109 ms | 31 |
| 60 | 7 ms | 411 ms | 214 ms | 71 |
| 120 | 7 ms | 853 ms | 392 ms | ~130 |

A full pass is about N+5 execs on a single-line bar and N+11 on a multi-line grid (a `show` of `status-format[0]` plus five `status-format` sets, lines 779-797): the per-window loop (`scripts/tmux-reflow-windows.sh:594-621`) ran (before #1118) one argv-form `tmux set -w … ';' …` per window, plus fixed calls. It costs ~7 ms per window: roughly 3.5 ms bash layout compute and 3.5 ms exec. The stubbed pass (compute plus the fixed calls) is the larger share at realistic counts (5 windows: 38 of 53 ms), so pure layout compute is somewhat less than that; the per-window execs only dominate at large counts.

Full passes are mostly backgrounded (`after-new-window`, `window-unlinked`, `client-resized` and `client-detached` use `run-shell -b`, the last two with `--debounce`). `session-window-changed`, `after-new-session` and `client-session-changed` run in the foreground; the last can miss the cache when the session was last stamped at another width, and enrich `--force` runs (always detached) are full passes too, but off the hook path.

**Batched per-window writes (#1118).** The per-window loop now builds each window's argv (addressed by `@N` id, not `${SESSION}:${idx}`) and packs several into one argv-form exec, `';'`-joined, in chunks of at most 12 KiB and 800 arguments. tmux rejects a longer command with "command too long": the argv travels to the server in one 16 KiB imsg, and on 3.9 about 1000 arguments is a second ceiling that a 13-set window (~90 arguments) reaches first. A bigger batch fails and falls back to per-window execs, which measured slower than before. tmux stops a sequence at its first failing command, so a chunk that fails (a window died mid-pass) is replayed one window per exec; the sets are idempotent, and a vanished window drops only its own writes (`tests/reflow-fanout.bats`, #1118). Same method as above, before/after on the same scratch server, 8-run mean:

| Windows | Full pass before | Full pass after |
| --- | --- | --- |
| 5 | 92 ms | 73 ms |
| 20 | 179 ms | 93 ms |
| 60 | 431 ms | 189 ms |
| 120 | 856 ms | 344 ms |

(Absolute times drift ~15% between runs on a shared host; the before column here is the old script run in the same session, not the table above.)

**Decision: not ported to Go.** The ~1,100 lines would have to keep `tests/reflow*.bats` unchanged, and the exec half of the cost is a batching shape, not a language problem. Follow-up (1), batching, shipped in #1118 (above); (2) revisit a Go port of `reflow_fit_columns`/`reflow_clip_rests`/host sort only if bash compute still dominates, as a testability and speed win.

## `tmux-update-icons` cost (#1112)

`scripts/tmux-update-icons.sh` is the `#()` job in `status-format[0]` (once a second per status-drawing client) and the `@og-sweep-tick` hook (every 5 s, `OG_TICK_SWEEP=1`, no client needed); `OG_TICK_SWEEP=view-batch` (the gated `@og-view-batch-tick`) runs only `expire_view_batch`. #1112 measured it and prototyped its steady-state path in Go.

**Method.** `tests/perf/update-icons-cost.sh [windows [panes [agents]]]` builds a scratch server (`-L probe`, private `TMUX_TMPDIR`/`CLAUDE_STATUS_DIR`/`XDG_DATA_HOME`) with N windows x 2 panes, live `claude` agent windows with state files (the third argument: 1, 4, 12, 24 for the 5/20/60/120-window rows), every window in a stamped git repo so steady state forks only the one invoking-window `git` poll. It runs the built store binary exactly as production does (all six args for the tick; `OG_TICK_SWEEP=1`, no args, for the sweep), over K=60 consecutive `CLAUDE_NOW` values so one tick in five takes the `arm_agent_detect` `list-panes`. Server CPU is the tmux server's `/proc/<pid>/stat` utime+stime delta (10 ms clock ticks, hence the large K). Manual, timing-dependent, not in `nix flake check`.

**Go prototype.** Throwaway, not committed: the same two tmux reads (the `list-panes -a` format copied byte for byte), the 31-field row parse, process icons, claude state from the pane files (priority via `picker/agentstate`), the dispatcher overlay, the change gates, one batched `source -` only on change, the direct-argv writes, and the same `timeout 2 git` poll. On three scenarios (cold tick, steady tick, sweep, reap) its logged tmux writes matched the shell's exactly. It skips the processing-pane interrupt reclassifier (`claude_progress_emit`) and simplifies `claude_prune_stale_state`/`claude_reap_dead_panes`, so it is a lower bound on a full port's cost.

**Per call, mean of 3 reps, ms** (shell and Go on the same scratch server per rep; total = client + server CPU):

| Windows | driver | shell wall | shell total CPU | Go wall | Go total CPU | total CPU change | server CPU, shell / Go |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 5 | tick | 19.8 | 20.5 | 7.6 | 8.2 | -60% | 1.4 / 1.0 |
| 20 | tick | 22.6 | 22.9 | 7.9 | 8.4 | -63% | 1.8 / 1.8 |
| 60 | tick | 36.7 | 36.4 | 9.6 | 9.5 | -74% | 3.8 / 3.3 |
| 120 | tick | 64.3 | 63.1 | 13.9 | 13.1 | -79% | 7.3 / 6.4 |
| 5 | sweep | 8.9 | 9.0 | 3.1 | 3.4 | -62% | 0.6 / 0.4 |
| 20 | sweep | 9.2 | 9.1 | 3.2 | 3.5 | -62% | 0.7 / 0.7 |
| 60 | sweep | 13.6 | 13.2 | 3.8 | 3.8 | -71% | 1.4 / 1.3 |
| 120 | sweep | 21.3 | 20.7 | 5.4 | 5.2 | -75% | 2.6 / 2.4 |

Run-to-run spread is about 2 ms at 5 and 60 windows and up to 8 ms at 20 (shell tick wall 19.7-28.2). Execs per tick are 5 in both implementations (the binary, `list-sessions`, `list-panes`, `timeout`, `git`): the shell already batches its tmux reads, so the exec floor is the same. A Go tick's remaining ~7 ms is that floor; its client CPU stays flat (6-7 ms) while the shell's grows with window count (bash per-window work). `tests/perf/update-icons-cost.sh` reproduces the shell rows within about 20% (16.0 ms wall at 6 windows against 19.8 at 5, 71.4 at 121 against 64.3 at 120, with 5.2 and 6.1 execs because its mean includes the 1-in-5 arm `list-panes`): compare harness runs with each other, not with this table.

**Task-runner panes add one exec (#1136).** When any pane's command is `just`/`make`, the tick also runs one `ps -wwAo pid=,ppid=,args=` (~23 ms) and parses it in bash (~20 ms from a buffered here-string; piping it straight into `read` costs ~50 ms), so a long-lived runner pane roughly doubles that tick. A tick with no runner pane runs no `ps` (`tests/runner-child.bats`).

**Keystroke latency.** `LOCAL_WINS=N` adds N plain windows on the local server (its mirror windows are `@bridge_win` and skipped by the job, so it would otherwise have nothing to do); `NO_ICONS=1` disables the job and its sweep hook. Removing the job entirely is the ceiling for any port. `busy`, 400 samples, three runs per cell, p95 ms (median, min-max):

| LOCAL_WINS | icons job on | icons job off |
| --- | --- | --- |
| 0 | 8.0 (7.9-8.2) | 7.8 (7.5-8.0) |
| 20 | 10.6 (7.5-15.8) | 10.6 (8.6-22.9) |
| 60 | 11.6 (7.8-23.8) | 10.8 (8.9-33.3) |

The on/off difference is far inside the spread within each arm, on a host shared with other workers. The 33.7 ms keystroke p95 recorded on main when #1119 was reviewed sits inside that same spread. The server thread does the same two list reads and the same sets either way, which is why the server-CPU column barely moves.

**Threshold (fixed before the Go numbers were taken).** Port if the prototype (T1) improves keystroke p95 by more than the harness's run-to-run spread, or (T2) cuts total CPU per tick by more than 30% at the realistic size (20 windows), *and* the port can keep `tests/icons.bats` and every `tests/update-icons-*.bats` unchanged.

- T1: not met. Removing the job altogether does not move p95 beyond noise.
- T2: met, by a wide margin (-63% at 20 windows, -79% at 120). In absolute terms the shell job costs ~23 ms of CPU per second (about 2% of a core) per status-drawing client at 20 windows and ~63 ms at 120; a port would save ~14.5 and ~50 ms of that, almost all of it client CPU off the server thread. A bridge-only host never runs the `#()` job.
- Feasibility: not met. Every `update-icons-*.bats` suite `sed`-substitutes `scripts/tmux-update-icons.sh` and runs it, and `tests/update-icons-resume-guard.bats` extracts the `list-panes -F` string from the shell source. The suites pin the shell body, so keeping them unchanged means keeping the shell implementation beside a Go one, which is a second implementation, not a port.

**Decision: not ported.** The only gain is client-side CPU, and realizing it means either rewriting six bats suites against a Go binary or carrying two implementations. Revisit if that CPU matters (many status-drawing clients on a large session set) by porting together with a migration of the suites to drive the Go binary; the prototype shows what to expect (~7 ms client CPU per tick, flat in window count; wall 8-14 ms as server CPU grows). The exec count is already at the floor, so there is no cheaper shell-side step: the remaining cost is bash per-window compute.

**Label-memo reflows (#1157).** The per-tick pass compares `@window_label_seen` (`n:<window_name>` for a manual window, else `p:<active pane path>`, what reflow labels from, so a `prefix + o` between panes in different directories costs one reflow) against the batched `list-panes -a` row it already reads: a steady window costs no extra fork (the two added row fields are `window_name` and the memo). A change costs one `set-option` plus one forced reflow for the session, so a `cd` is one reflow, not one per tick, and a typed rename is one. The first tick after an upgrade, or on a fresh server, finds no memo on any window and fires one extra reflow per session (every window is stamped in that pass). No steady-state cost was measured beyond that argument.

## Project tick cost (#1333)

`@og-project-tick` (`og-project refresh --tick`, every 60 s, client-independent like the other `-B` ticks) probes the local host, every declared host and every still-configured cached host with a checkout (`projects.md`, "Host set"), so the session picker's `Hosts` column reads a warm cache. `og project status` stays live: it probes on each call and does not read the cache.

**Method.** `tests/perf/project-tick-cost.sh` runs the repo's `scripts/og-project.sh` shim (unsubstituted: `OG_PROJECT_BIN` names the binary, `TMUX_OG_PROJECTS` the registry) as `sh -c 'bash "$SHIM" refresh --tick'`, the way the hook does (the store shim's shebang is a direct bash, so there is no extra interpreter hop), K=20 calls per timing run, on a scratch server (`-L probe`, private `TMUX_TMPDIR`/`CLAUDE_STATUS_DIR`/`XDG_DATA_HOME`/`XDG_CACHE_HOME`; the scratch `XDG_DATA_HOME` also keeps zoxide's database empty). A fake `ssh` on PATH logs one marker line per call (`PROBE` or `G` for `ssh -G`), so probes and `ssh -G` are counted exactly and nothing touches a network; no `tailscale` runs. Execs are `strace -ff -e trace=execve` successes for one tick (one trace file per pid: with a single `-o` file, overlapping execves of the concurrent local and ssh probes split into `<unfinished ...>`/`<... resumed>` lines and a `= 0$` match undercounts), minus the one traced harness `bash -c`; they include the local probe's own `sh -c` children and the fake ssh's. The harness fails on a non-zero tick exit, on a probe count other than the case's expected one, and when the last case's cache holds a different number of repo rows than N. In the hub-only case the cached host `box1` is a configured host (a `bridgeHosts` registry entry), because a tick probes a cached host only while it is still configured. Manual, timing-dependent, not in `nix flake check`.

Usage: `OG_PROJECT_BIN=<og-project-bin> tests/perf/project-tick-cost.sh` (also `TMUX_BIN`, `K`, `REPS`, `N_REPOS`); run inside the devshell with `strace`.

**Per tick, 3 reps** (linux x86_64 dev host, 2026-11-30, `nix build .#default` plus a `go build` of `og-project-bin` on this branch; execs and probe counts were identical across reps, wall is a mean over K=20):

| Case | execs | ssh probes | `ssh -G` | wall ms (reps) |
| --- | --- | --- | --- | --- |
| Unconfigured (no registry, no hub session) | 4 | 0 | 0 | 5.6 (5.5-5.7) |
| Hub only (`@og_project` session, one configured cached host) | 15 | 1 | 0 | 19.3 (18.5-20.2) |
| Declared project, two hosts | 15 | 2 | 0 | 17.6 (17.0-18.2) |
| Local probe, hub session, 0 candidate repos | 14 | 0 | 0 | 18.0 (17.6-18.8) |
| Local probe, hub session, 10 candidate repos | 84 | 0 | 0 | 89.0 (87.8-89.8) |

The unconfigured, **unbridged** floor is four execs: `sh -c`, the bash shim, `og-project-bin` and the real `tmux` (`list-sessions ; list-clients` for hub sessions and control-mode clients). An unconfigured **bridged** host (control-mode client attached) also runs the local probe plus `tmux set-option -g @og_project_snap`, with 0 `ssh` calls. A non-empty registry (`len(Projects) > 0`, `--host` empty) skips `list-sessions` and adds `+1 tmux list-clients` exec; a configured tick then pays the local probe plus one `ssh` per declared or cached host without a fresh shipped snapshot (`0` probe `ssh` calls and `0` `ssh -G` calls for hosts with a fresh shipped snapshot; see `projects.md`, "Bridge-shipped snapshots (P4)" for freshness criteria). `ssh -G` otherwise runs only when Tailscale peer matching is enabled (`projects.tailscale.enable`).

**Candidates dominate.** The first three cases probe a host with no (or one canned) repo. The last two give the local probe real work: the scratch server holds N windows whose `@git_root` names N small real repos, each with an `origin` remote, so each yields a row. With 0 candidates the local probe costs about 10 execs; each candidate adds (84 - 14) / 10 = 7 execs and about 7 ms of wall. Estimate, not measured: the probe examines up to 150 candidates (`projects.md`, "Candidate roots"), so a host with a full candidate set costs about 14 + 7 x 150 = 1060 execs and about 1.1 s of wall per tick, locally and again on every probed remote (the remote side runs the same script over ssh, not measured here). The harness repos are tiny and local; large repos and slow disks cost more.

**Budget (proposed, needs human sign-off).** Unconfigured, **unbridged**: at most the four execs (`sh -c`, bash shim, `og-project-bin`, `tmux list-sessions ; list-clients`) and no `ssh`/`git`. Unconfigured, **bridged** (control-mode client attached): the local probe plus `set-option -g @og_project_snap` and 0 `ssh`. Configured (`len(Projects) > 0`, `--host` empty): `+1 tmux list-clients` exec, the local probe, and one probe `ssh` per declared or still-configured cached host without a fresh shipped snapshot (`0` probe `ssh` and `0` `ssh -G` calls for hosts with a fresh shipped snapshot per `projects.md`, "Bridge-shipped snapshots (P4)"), about 7 execs per candidate repo per probed host (up to 150 candidates, so roughly 1000 execs and 1 s per host per minute at the ceiling), zero `ssh` heads (`ls-remote`) calls on a tick (those belong to manual `refresh` and `status`), and `ssh -G` only with Tailscale enabled on unshipped hosts. A change that adds an exec to the unconfigured unbridged path, a second `ssh` per host or an exec per candidate should update this table.

**Worktree picker and `new` (P2b).** The worktree picker adds no `-B` hook. Each popup open runs one extra tick-equivalent refresh (`Refresh(Tick: true)`) in-process, over the same host set and at the same cost as the table's rows, after its first paint and never on the paint path (the first paint reads the cache only, after the two tmux execs `wtModelFromEnv` runs first: `tmux show -g` and `show-options -qv -t $N @og_project`; unlike the session picker's single `collectTmux` call these are two separate execs). Not measured separately. `og project new` now runs two scripts (prep, create) instead of one: one extra `sh -s` (local) or `ssh` (remote) per create.

**Bridge-shipped snapshots (P4, #1560).** With a live bridge up and a fresh shipped snapshot (see `projects.md`, "Bridge-shipped snapshots (P4)"), the local `@og-project-tick` makes **0 `ssh` calls** (and 0 `ssh -G` calls when Tailscale is enabled) for that host. Unconfigured, unbridged hosts stay at the 4-exec floor (`list-sessions` and `list-clients` share one `tmux` invocation); configured ticks (`len(Projects) > 0`, `--host` empty) add `+1` local `tmux list-clients` exec to detect attached control-mode clients. A bridged remote host with a control-mode client attached runs one local probe per 60 s tick (reused when already configured/hubbed) plus one `tmux set-option -g @og_project_snap`, adding 0 `ssh` calls (0 total when neither configured nor hubbed).

## View toggle cost (P5 step 3)

The three step-3 conf gates are zero-fork (`if -F` / `#{S:}` loops over session options, no `run-shell` unless they pass): the index-0 `window-unlinked` reflow gate (true only for a live hook session without `@og_view_batch` or `@og_project_hold`; a destroyed session no longer forks the reflow), `window-linked[70]` (the hide hook; its fast path is a native `move-window`, its fork fallback runs only when the holding session is missing) and `session-closed[97]` (kills the holding session of a closed hub). `@og-view-batch-tick` costs nothing while no session carries `@og_view_batch`: the gate lives in the monitor format, which stays empty, so the monitor never fires.

Toggle budget (`og project view toggle`, one hub, N mirrors of the host): one `move-window` invocation for the whole chain and one forced `tmux-reflow-windows` at the end (`og-project` passes `--reflow`), plus the view-batch tick's runs: one when the flag is set, one per 5 s boundary crossed while it stays set, and one when it clears (the monitor value changes to empty; a run that finds nothing). The per-window `window-unlinked` reflows are suppressed for the hub and the holding session. Per-moved-window hooks that still fire: `after-new-window` for a window the daemon creates, `window-linked[60]` (float stamp; its `if -F` gate runs an in-server `run-shell -C` (no fork) only for an unstamped float or a still-stamped tile) and the remux `[99]` save hooks.

Measured (tmux 3.8, `strace -f -e execve`, one hub with 6 mirror windows over two hosts, 4 moved per toggle, one attached client): a hide forks 25 processes in the toggle's own tree (18 `tmux`, 1 reflow; 31 on the first hide, which creates the holding session), a show 24 (17 `tmux`). The server forked no view-batch tick, no `view sync` and no hub reflow during the toggles: the flag set and cleared inside one monitor poll, so the tick never saw it. The per-run table and its conditions are in the PR that closed #1504.

## Residuals (follow-ups)

- **Labels/agents/res flushes.** Their `set-option` execs still hold
  `%output`, up to ~12 ms per pass (traced below). They stay on the plain
  `Config` on purpose: they run after the pass's `settle`, and a
  notification a routed exec queued there would wait for the next stream
  line (`docs/agents/bridge-daemon.md`).
- **Churn aborts: a window that dies mid-add steals `%0`'s sink.** Each
  aborted run happens on both `main` and #808. This is the sequence:
  1. `addWindow` confirms a churned window with `list-windows`.
  2. The window is killed before `setupWindow`'s `readLayout`.
  3. `readLayout` targets `'work':@N` with `display-message`. Its target is
     `CMD_FIND_CANFAIL`, so from the daemon's control client a dead window
     falls back to the client's current pane. That is `@0 %0`, verified on
     a scratch server.
  4. The new mirror window is built from window 0's layout, and
     `wireRenderer` registers a second sink for `%0`.
  5. The churned window's `%window-close` then `closeWindow`s it, and
     `Unregister("%0")` leaves the real mirror of `%0` dead. The log shows
     `%0: dropped 1 output frame(s) (pane is gone)`, and the probe times
     out.

  Traced by a stack at `Unregister("%0")`: `closeWindow` ← dispatch
  `%window-close` ← `asyncQueue.drain`.
- **Fixed (#809): the Nix `tmux` wrapper's `--prefix PATH` now names one
  merged bin dir** (`wrapperBinDir` in `config/tmux.conf.nix`, a `symlinkJoin`
  of the same packages) instead of 66 separate packages. `make-wrapper.sh`'s
  `addValue` runs one PATH dedupe-and-prepend block per colon-separated
  segment of the `--prefix` value, so 66 packages cost 66 blocks of runtime
  bash; one merged dir costs one. Measured 32.5 ms → 2.8 ms per invocation
  (raw binary: 1.1 ms), on halo via
  `hyperfine -N 'result/bin/tmux -L x display -p x'`. `symlinkJoin`'s `paths`
  order preserves precedence (first path wins a name collision via `lndir`),
  so `tmuxPkg` stays first, same as the old `--prefix` order. Scripts the
  server runs resolve the raw binary first on PATH, and so does the bridge
  daemon, so hot paths never paid this either way — only external callers
  did: shells in panes, Claude Code hooks, third-party tools. That is
  client-side CPU, never the server thread.
  `checks.wrapper-bin-merge-assertions` (`nix flake check`) guards that every
  binary reachable on the old per-package PATH still resolves to the same
  target through the merged dir, and that `tmux` resolves to `tmuxPkg`'s
  pristine binary first.
- **Upstream fan-out.** `refresh-client -C @N` recalculates every window on
  the server. With our forks gone this measured cheap, so it is documented
  here, not filed upstream.

## Status auto-fold gate (#1191)

`window-layout-changed[40]` and `session-window-changed[40]` fork `tmux-status-autofold` through one `if -F` gate (`status-bar.md`, "Auto-fold under a covering float"). Before this change neither hook did this work (0 forks); "after" is the stub-counted forks per event in `tests/status-autofold.bats` (the real gate lines, extracted from `config/tmux.conf.tmpl`, with the script replaced by a marker-file stub):

| Event | Forks before | Forks after |
| --- | --- | --- |
| Layout change in a float-free window (tile split, `kill-pane`) | 0 | 0 |
| Switch between two float-free windows | 0 | 0 |
| Covering float opens | 0 | 1 (the fold: one forced reflow follows) |
| Any later event with the same float geometry (tile split) | 0 | 0 |
| Covering float closes while auto-folded (marker `1`) | 0 | 1 (the unfold) |
| Covering float closes after a manual Z (marker `0`) | 0 | 1 (clears the marker, no reflow) |
| Event with the same signature after a manual unfold (marker `0`) | 0 | 0 |
| Float closes when the marker is empty | 0 | 0 |
| Small float opens (signature changed, no fold) | 0 | 1 (the script finds no cover and exits) |
| Modal float (picker) opens, or an event in an inactive or mirror window | 0 | 0 |

The fold changes the window height, so the signature (which carries `WxH`) changes once more and one no-op fork follows a fold; measured on a scratch server with an attached 60x45 pty client, 12 windows (5-line bar) and a stamped 90% float, the sequence is 2 forks in total and the bar then holds steady for 7 s (`status` 5 to `on`, `folded=1`). Before coverage was judged against the unfolded height the same setup flipped fold/unfold about twice a second. The script itself runs one `display-message`, one `list-panes` and, only on a state change, one conditional `if -F` write and one forced reflow.

## Side-status row expansion cost (#1453)

The sidebar row's time is its count of format expansions (~0.5-1 us each), not its bytes once pieces sit behind `#{E:}`; the primitive costs, the rules and the 200 KB / 1050 budget are in `status-bar.md`, "Side status window list".

## Dwindle cache gate (#1026)

Every `window-layout-changed` in a window with dwindle on evaluates one
in-process `if -F` that compares a client-independent signature (tiled pane
count, zoom, window size, tiled pane geometry) against `@dwindle_cache`. The
signature deliberately omits `#{window_layout}`, which renders per client.

- An unchanged signature writes nothing, so the #793 `refresh-client -C`
  re-fire is free.
- A real change writes one option. Every option write runs `recalculate_sizes()`
  plus a redraw of every client (`options_push_changes`), which is why the write
  is skipped on no-op events. A border drag writes once per motion step.
- The only fork is `tmux-dwindle`, and only on a tiled-count drop.
- With the mode off (window toggle or global), the first layout change runs one
  `set -wu` to drop an existing cache; later events read it empty and do
  nothing. A re-enabled window re-seeds from a live layout, so a toggle can
  never leave a stale cache to diff against.

## Float border stamp gate (#1218)

`window-layout-changed[60]` and `window-linked[60]` (same body; `break-pane` is caught only by the latter: the source window's layout hook no longer sees the moved pane) each evaluate one zero-fork `if -F` (a float unstamped or a tile still stamped), then an in-process `run-shell -C`. Never forks; writes pane options only on a float<->tile transition.

## Side-pane width guard gate (#1056, #1221)

`window-layout-changed[30]` and `window-resized[30]` each evaluate one in-process
`if -F`. It forks `tmux-pane-pref-width` only when a tiled side pane (a pane
carrying `@pane_pref_width`) is outside its `[min, max]` band in a window wider
than `min + keep`, or a side pane (`crew-dash-side` label or `@claude_img_src`)
carries no option yet, in a window that is not a mirror, not a grid and not
zoomed, whose `@pane_pref_hold` is not held (the stamp differs from the current key; see below),
and whose tiled geometry differs from `@pane_pref_sig`. Every other event is a
format evaluation and nothing else.

- The per-pane regex parse of `@pane_pref_width` (`#{s/.../:@pane_pref_width}`)
  runs only inside `#{?@pane_pref_width,...}`, so a pane without the option
  costs one empty test.
- The marker is written before the fork, so a burst of layout events forks once
  and a window tmux cannot grow (or one the script declines) stops forking at
  that geometry instead of looping on its own resize.
- The script clears it on a successful restore (the pane reached its band,
  checked in the same command list as the `resize-pane`), or when the window is
  (or became) zoomed; a mirror or grid window is never written. A marker
  cleared by a restore means "fixed", so an identical re-squeeze later is
  restored again; a lingering one would suppress it.
- A restore that crushed another protected pane (a plain pane that was at least
  20 columns, or another pref pane that was at least its own `min`, now under it) is rolled back to the
  script's `#{window_layout}` snapshot in the same command list, and the marker
  is re-stamped with the restored geometry (the script's `SIG_FMT`,
  byte-identical to the gate's), so the rollback's own layout change forks
  nothing.
- The apply list is guarded by the window signature the script read
  (`#{==:<SIG_FMT>,<sig as read>}`, as `tmux-dwindle`'s stale-view guard): a
  window that changed between read and apply is left untouched, and the gate
  forks again at the new geometry. Only panes protected in the snapshot are
  checked by the rollback, so a pre-existing narrow plain pane (a 15-column
  sidebar) never blocks a restore.
- The hold: `after-resize-pane[10]` is a format-only gate (no fork) that writes
  `@pane_pref_hold` as `<w>x<h>_<tiled count>` (it skips while the stamp
  equals the current key). The stamp is the key `<w>x<h>_<tiled count>`, and the
  `[30]` step ratchets it to the new key when the size is unchanged and the
  count grew, so a split keeps the hold and any pane close ends it. Side widths are not the key: a
  border drag runs `resize-pane -M` once, at drag start, and its motions fire no
  hook, so a width stamp would carry the pre-drag widths. The one run per drag
  costs one write per drag, not one per mouse event.
- The `[30]` hooks act on a stale hold only when a hold exists and its stamp
  differs from the current key: an equality test after the `[30]` step, then one
  `set -wF` ratchet (size unchanged, count grew: once per split while held) or
  one `set -wu` (size changed or the count did not grow); a window without a
  hold, or with an equal stamp, does no write. The script unsets the hold right after its own resize.
- This is an option write on an event path, which the #793 findings warn
  about (every write runs `recalculate_sizes()` plus a redraw of every client).
  It is acceptable here because it happens only on the rare trip path, once per
  distinct out-of-band geometry, once per hold key and once per stale hold; the
  concern is a write on every event.
- `tests/pane-pref-width.bats` (`pane-pref-width-tests`, part of `nix flake check`)
  pins the fork counts, the rollback's quiet settle, and that the gate's
  literals and signature format match the script.

## Fingers state prune (#1066)

`tmux-fingers-prune` is one background fork (`run-shell -b`) per server start, rate-limited to one sweep per 10 minutes; the first sweep over a large `tmux-<pid>` backlog is a one-off cost.

## Polling vs events (#1000)

#1000 surveyed every polling site (a `-B` tick, a `#()` job, a daemon ticker, a
sleep loop) for work a tmux event could remove. Two sites changed: the
agent-detect geometry poll and the `tmux-agent-repaint` readiness wait. Every
other site was kept; the full table, with the pinned tmux's event surface, is
in `docs/superpowers/specs/2026-11-02-event-hooks-design.md`. The kept sites:

| Site | Why it stays |
| --- | --- |
| `-B` ticks (`@og-sweep-tick`, `-pr-`, `-backfill-`, `-res-`; `@og-view-batch-tick` is format-gated on `@og_view_batch`) | The client-independent floor a control-only bridge host needs (#603). Their "anything to do?" tests read disk state a monitor format cannot see. |
| `status-format[0]` `#()` jobs | Their cadence is the redraw. Pushing the same text from hooks costs an option write per event, and each write runs `recalculate_sizes()` plus a redraw of every client (#1026). |
| Bridge resize watcher | Already event-driven (hook-touched `@bridge_nudge`); steady state is a `stat`. |
| Bridge reveal watcher | Also samples `#{client_activity}` each tick for controller ownership, which no event reports. |
| agent-detect 30 s liveness probe | Backstop for a lost EOF (dead server, pipe that never closed); no event reports "server gone". |
| Bounded waits (reflow debounce, lock spins, restore retry, socket waits) | One-shot and capped at seconds, not periodic. |

### agent-detect geometry: pane-resized wait

- Each watcher runs one command list per round:
  `display -p … ; wait-for -E -F '#{==:#{pane},%N}' pane-resized`. The read and
  the wait run back to back on the server thread, so no resize lands between
  them.
- After each wake the goroutine waits 1 s (settle) before the next round, so a
  drag's per-step events coalesce; the next read sees the size the steps left.
  A changed size re-seeds the emulator as the poll did.
- Three consecutive rounds that fail without printing a geometry switch the
  watcher to the old 5 s `display` poll for its life. A parse rejection is the
  version gate: a resident server predating `wait-for -E` rejects the list, so
  the live server's own parser is probed, never `tmux -V` (#407).
- In event mode the 5 s ticker still runs the `stillOwner` file check and, every
  12th tick (60 s), the old `display` comparison. It covers a waiter that blocks
  but never matches, which the parse rejection cannot detect.
- No hook is installed, so nothing shadows a global hook (#647), and it works
  with no client attached. The waiter is a command client; the tmux-side
  behaviour (kill removes its sink, the leaking builds) is in
  `tmux-gotchas.md`'s `wait-for -E` bullet.
- On exit the watcher stops its waiter and waits for it to exit before the
  process does. Residual: a SIGKILLed watcher's waiter stays blocked until that
  pane next resizes or the server exits.

`tests/perf/agent-detect-forks.sh`: 8 panes running a manifest agent, no client,
no config; two rounds per build, alternating; host load 6-12 (shared). Counts
are tmux command-client connections in the server's `-v` log. Before is `main`
at 390dc11b, after is this branch.

| | Before | After |
| --- | --- | --- |
| idle 60 s, tmux calls | 112 / 112 (1.87/s) | 24 / 24 (0.40/s) |
| 10 resizes, 1 s apart | 48 / 48 | 240 / 240 |
| 3 s drag at 10 Hz (+2 s settle) | 8 / 24 | 96 / 32 |
| waiter clients | 0 | 8 |

- Idle before is 96 geometry polls plus 16 liveness probes. After is 16
  liveness plus 8 backstop comparisons: geometry forks per idle agent pane drop
  from 12/min to 1/min.
- Resize and drag cost more. Every real resize is now followed within about 1 s
  by a round (1 call) and a re-seed (`display` plus `capture-pane`, 2 calls):
  3 calls per pane per resize. The 5 s poll saw only the size standing at its
  tick and missed the rest, so the old desync window of up to 5 s is now about
  1 s. A burst costs only what the settle allows: at most one round per second
  per pane. Drag numbers are noisy; they depend on where the 1 s settle falls.
- Waiter memory: each blocked tmux client is RSS 5.3-5.8 MB but PSS about
  0.74 MB (about 0.62 MB private dirty), from `/proc/<pid>/smaps_rollup`. 12
  agent panes cost about 9 MB PSS.

### tmux-agent-repaint readiness: pane_last_output_time

- Each readiness check is one `display` returning `#{pane_last_output_time}`
  with the nudge's info fields. The pane is quiet once `EPOCHSECONDS >= stamp + 2`;
  the stamp has one-second resolution, so that is at least one quiet second.
- An empty stamp counts as quiet: a resident server predating the format, or a
  pane that never produced output.
- tmux calls before the nudge on a quiet pane: 3 reads before (two
  `pane_output_generation` samples a second apart plus the info read), 1 after.
  The minimum time to ready is 4 s after the claim before, 3 s after; the
  readiness bar is 1-2 s of quiet instead of exactly 1 s.

### Keystroke latency

`SAMPLES=400 tests/perf/keystroke-latency.sh quiet busy`, two rounds per build,
alternating; load 4.3-5.7. Before is `main` at 390dc11b. Times are ms.

| Scenario | Before p50 | Before p95 | Before p99 | Before max | After p50 | After p95 | After p99 | After max |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| quiet | 0.5 | 1.0-1.1 | 2.6-2.8 | 3.2-5.0 | 0.5-0.6 | 1.1-2.2 | 3.5-6.0 | 4.0-15.2 |
| busy | 0.5-0.7 | 7.5-11.8 | 19.1-32.7 | 56.4-112.3 | 0.5-0.6 | 7.3-8.8 | 16.3-18.6 | 40.7-78.8 |

Within noise, as expected: the harness's synthetic agents run as
`exec -a claude bash`, so their `pane_current_command` is `bash` and the sweep
never arms agent-detect there. The fork table above is the measurement of the
change; this one shows it costs the keystroke path nothing.

## Regression guards

- `TestGeometryWaitFiresWithoutClients` (`picker/agentdetect`, in
  `picker-go-tests`) runs a client-less scratch server: a resize reaches the
  watcher within 2 s, the waiter is not an attached client, and its sink is
  gone after cancel. Fatal, not skipped, under `OG_REQUIRE_TMUX`.
- `tests/agent-repaint-ready.bats` (`agent-repaint-ready-tests`) is client-less:
  exactly one readiness read before the nudge, and a busy pane waits for
  quiet. It sits alongside the end-to-end `agent-repaint-integration-tests`.
- `tests/grid-refit.bats` (`grid-refit-tests`, part of `nix flake check`)
  sources the production refit hook lines into a `tmux -v` server. It drives
  a same-size storm (per-window `refresh-client -C` from a control client)
  and counts forked refit jobs by script basename. The count must be zero
  for:
  - plain windows;
  - an already laid-out grid, including after a settle interval;
  - a stamped float.

  Real resizes, the stale-stamp float sequence and the #760 layout-change
  cases must still refit.
- The #810 tests in the same file pin the pending marker: a burst on an
  unverified grid or a stale float forks exactly one job (a `tmux` wrapper
  parks the first job at its first tmux call until the storm has ended, so
  the count does not depend on sender timing, #1451); a lock loser, a
  zoomed run never block a later refit, and a left-behind marker never blocks
  a different state (it still blocks its own exact state, above).
- A #827 test forces the apply branch's own peer-read race deterministically:
  a `tmux` wrapper placed on the server's `PATH` before it starts delays only
  a `set-option` call carrying `@grid_refit_sig`, which the pre-#827 apply
  path issued as a separate command. `make_grid 1` makes
  `select-layout` the apply's only layout-mutating command, so its hook
  forks a peer while that delayed write is still pending. Red on the
  pre-#827 separate-calls apply (the peer reads the stale sig,
  lands on the apply branch too, and — since only the fast path stamps
  `@grid_refit_layout` — leaves it unset with nothing left to trigger a
  later confirming run); green on the branch, where the wrapper's pattern
  never matches because the sig write is bundled into the same command list
  as `select-layout`, so no delay is ever injected.
- A new `window-*` hook that forks per event multiplies under this fan-out
  the same way. Gate it in-process, or measure it with the harness.
- **#808's `%output` routing during window-set execs**:
  - `tests/remote-m2-integration.bats`, "window add keeps live output flowing
    while the local new-window is slow": a `tmux` wrapper stalls the
    daemon's local `new-window` by 4s, and the mirror must still paint live
    output within 2s;
  - `routedexec_test.go` pins `routeWhile`'s ordering (park-and-stop, ordinal
    accounting, EOF).

### Dispatcher pin gates (#1470)

`after-new-window[50]`, `window-linked[50]`, `window-unlinked[50]`, and `after-swap-window[50]` (swap fires none of the link hooks; move-window fires `window-linked`/`window-unlinked`) each evaluate one zero-fork `if -F` over `#{W:...}`: non-empty only when a window carrying `@window_dispatcher_role` is not at `base-index`. Only then do they fork `tmux-pin-dispatcher` (`run-shell -b`). A settled session forks nothing; the move the script makes re-fires the hooks, which find the dispatcher first and exit at the gate. Set below the `set-hook -gu` clear block (which gains a bare clear for `after-swap-window`); [0]/[10]/[30]/[60] are never replaced.

The `window-unlinked[50]` gate (#1486) is `#{||:<pin gate>,#{&&:#{@og_disp_session},#{!:#{W:#{?@window_dispatcher_role,x,}}}}}`: still zero forks, it additionally fires `tmux-pin-dispatcher` when the session stamp outlives its dispatcher window, so the stamp is cleared. The whole gate sits in `#{S:#{?#{==:#{session_id},#{hook_session}},<gate>,}}` and the script gets `#{q:hook_session}` (#1510, `tmux-gotchas.md`, Session Targeting). `tmux-group-windows` costs one `list-windows` per session holding a stamped dispatcher window every 5s (from the `tmux-update-icons` sweep, background, no swap on a grouped session), and nothing in sessions without one. The label fragment adds no forks: it is pure format expansion. It does add side-status row expansion work (the `idx` piece is expanded per `#{E:}` use), so `sideRowExpansionBudget`/`sideRowExpansionCalls` in `generator/render/sidebar_test.go` went from 430 KB/4800 to 440 KB/4900 (measured 434 KB/4858 against 427 KB/4733).

## Output batching `e644e74b` (#1226)

`e644e74b` flushes pane output at once when no 5 ms batch timer is pending and
batches only the writes that follow. Measured with `keystroke-latency.sh busy`
(400 samples, the pane streaming under the full agent load), alternating builds
on a shared host; "before" is upstream `17c01675` (the merge before `f8afa001`)
without the three tmux-og patches, "after" is the pin `9c427b7d`:

| Build | p50 | p95 | p99 | max |
| --- | --- | --- | --- | --- |
| before (2 rounds) | 0.7–0.8 | 10.6–13.2 | 13.3–19.9 | 18.6–41.4 |
| after (5 rounds) | 0.5–0.7 | 11.3–14.5 | 15.2–23.1 | 17.5–46.3 |

The p95 ranges overlap, so there is no regression a 5 ms tick would show (it
would shift p50 or the whole distribution by about 5 ms). `quiet` on the pin:
p50 1.0, p95 2.4, p99 4.6, max 9.1.
