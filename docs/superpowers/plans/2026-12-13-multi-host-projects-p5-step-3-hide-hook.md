# P5 Step 3: hide hook, holding-session lifecycle, batch flag — plan (#1504)

Spec: `docs/superpowers/specs/2026-12-13-multi-host-projects-p5-step-3-hide-hook-design.md`
(cited as "spec §N"). Parent: `2026-11-18-multi-host-projects.md` P5 Step 3.

Every step runs inside the devshell (`direnv allow` once in a fresh worktree).
Every hand-rolled tmux repro uses a private server: `unset TMUX`, a fresh
`d=$(mktemp -d)`, `TMUX_TMPDIR=$d CLAUDE_STATUS_DIR=$d/status XDG_DATA_HOME=$d/data tmux -L <name> …`,
`kill-server` on that socket, then `rm -rf -- "$d"`.

## File list

| File | Purpose |
|---|---|
| `picker/project/view.go` | Operation order (spec §2), idempotent `ensureHold` (§1), `sync` (§3), batch flag (§4), all-marked empty write, hub name in the hub format |
| `picker/project/viewlock.go` (new) | Per-server, per-hub `flock` (§1) |
| `picker/project/view_test.go`, `picker/project/viewlock_test.go` (new) | Fake-runner and lock tests |
| `picker/project/usage.go` | `view [toggle|only|all|cycle|sync|<index>]` |
| `picker/project/cmd/project/main.go` | `--reflow` flag; signal-cancelled context for `view` |
| `scripts/og-project.sh` | `@reflow@` placeholder, passes `--reflow` |
| `config/tmux.conf.nix` | `mkProjectScript` substitutes `@reflow@` |
| `picker/main.go`, `picker/main_test.go` | Hold filter on both local listings (§9) |
| `picker/remote.go`, `picker/remote_wins.go`, `picker/remoteopen/probe.go` (+ `remote_test.go`, `remote_wins_test.go`, `probe_test.go`) | Remote formats hide holding sessions (§9) |
| `config/tmux.conf.tmpl`, `config/tmux.conf.reference.nix` | `window-unlinked` gate (§5), `window-linked[70]` (§6), `session-closed[97]` (§7); byte-identical render |
| `generator/render/status.go`, `generator/render/status_test.go`, `config/tmux.conf.reference.nix` | `@og-view-batch-tick` gated monitor hook (§8) |
| `scripts/tmux-update-icons.sh` | `OG_TICK_SWEEP=view-batch` expiry of a stale `@og_view_batch` (§8) |
| `flake.nix` (`tick-floor-conf-assertions`, `tick-floor-disabled-conf-assertions`), `tests/tick-floor.bats`, `tests/tmux-next38-readiness.bats` | Enumerate the sixth monitor hook |
| `picker/remoteopen/testdata/probe/*.txt` (those embedding `probeSessLatest`) | Golden update for the probe class |
| `docs/superpowers/specs/2026-12-13-…-hide-hook-design.md` | §8 revised to the gated monitor |
| `tests/project-view-hooks.bats` (new) | AC2 bats against the real generated config and the real `og-project` |
| `flake.nix` | `project-view-hooks-tests` and `projects-view-conf-assertions` checks |
| `docs/agents/projects.md`, `scripts.md`, `performance.md`, `persist.md` | Spec §10 |
| `CLAUDE.md` | "Who runs what": the sixth `-B` monitor |
| `docs/diagrams/2026-12-13-feat-1504-…-{issue,plan}{.d2,.svg,-dark.svg}` | Diagrams (ship time) |

## Steps

### A. Go: view operations (`picker/project`)

- [ ] **Step 1: failing tests for operation order and desired state.** In
  `view_test.go`, add: (a) `TestViewShowWritesBeforeMove` — a hidden host `h1`
  shown by `index`/`toggle`: the fake runner's log has the `set-option … @og_view_hosts`
  call before the first `move-window`; (b) `TestViewHideOrder` — refusals pass,
  then `has-session`/`new-session` (ensureHold), then `@og_view_hosts`, then
  `move-window` (the batch flag's place is pinned in Step 9); (c) `TestViewAllMarkedWritesEmpty` —
  showing the last hidden host writes `@og_view_hosts ""`; (d)
  `TestViewExhaustKeepsDesired` — the B4a exhaust fixture keeps `h1` unmarked in
  the last write and the error ends with `og project view sync retries`; (e)
  `TestViewOnlyWritesFirst` — `only` writes its final set before its first move.
  Update existing tests whose expected call order changes. Run
  `cd picker && go test ./project/ -run 'TestView' -count=1` → the new tests FAIL.
- [ ] **Step 2: implement order and desired state.** In `view.go`: restructure
  `moveHost` to plan (refusal) → ensureHold when hiding and the plan moves
  something → mark and (when `write`) write `@og_view_hosts` →
  run/reload/re-plan up to three passes; `exhausted` appends
  `; og project view sync retries`. `writeMarked` writes `""` when every host in
  `s.hosts` is marked. `only`, after its refusals: `ensureHold` when its hide
  list moves anything, then writes its final set, then its moves. Run the Step 1 command → PASS, and `go test ./project/ -count=1` → PASS.
- [ ] **Step 3: failing tests for idempotent ensureHold.** The lookup is one
  call, `display-message -p -t =og-hold-<h> '#{session_id}|#{@og_project_hold}'`
  (non-zero exit = no such session); register the handler for that
  `=og-hold-` target in `newViewFix` itself, ahead of the catch-all
  `display-message` handler (`view_test.go:36`), answering "no such session"
  by default, so every existing and later test sees the lookup fail rather than
  the hub line. Add
  `TestEnsureHoldAdoptsByName` (`@og_hold_id` stale; the lookup answers
  `$9|<key>` → no `new-session`; stamps and `@og_hold_id` rewritten), `TestEnsureHoldAdoptAnchorNotMirror`
  (adopted session's windows: first has `@bridge_host`, none has
  `@og_hold_anchor` → a new `hold` window `tail -f /dev/null` is created and
  stamped, the mirror is not), `TestEnsureHoldRefusesOtherKey` (stamped for
  another key → error `belongs to another project`, no move, no
  `@og_view_hosts` write), and assert the lookup uses the `=` exact prefix. Run `go test ./project/ -run 'TestEnsureHold' -count=1` → FAIL.
- [ ] **Step 4: implement idempotent ensureHold.** In `view.go`: when
  `@og_hold_id` is empty or `has-session` fails, look up `=HoldName(key)` with
  `display-message -p -t =<name> '#{session_id}|#{@og_project_hold}'`; adopt or
  refuse per spec §1; pick the anchor as a window with `@og_hold_anchor`, else
  one named `hold` with no `@bridge_host`, else create one
  (`new-window -d -P -F '#{window_id}' -t <id>: -n hold tail -f /dev/null`).
  Run the Step 3 command → PASS; full `go test ./project/ -count=1` → PASS.
- [ ] **Step 5: failing tests for `sync`.** `TestViewSyncHidesStragglers`
  (`@og_view_hosts="local h2"`, an `h1` window in the hub → moved to hold; no
  `@og_view_hosts` write), `TestViewSyncShowsFromHoldOnly` (`h2` marked with one
  window in the hold and one in an unrelated session → only the hold one moves
  to the hub), `TestViewSyncRecreatesHold` (`@og_hold_id` stale, no named
  session → `new-session`, `@og_hold_id` rewritten, then the move). Run
  `go test ./project/ -run 'TestViewSync' -count=1` → FAIL.
- [ ] **Step 6: implement `sync`.** Add `case "sync"` to `View` and
  `(s *viewState) sync`: hide side for every unmarked non-local host with
  `moveHost(true, h, false)`; show side plans only over rows whose `SessionID`
  is the hold; errors from every host are joined and returned. Add `sync` to
  `usage.go`. Run Step 5 command → PASS.
- [ ] **Step 7: failing lock tests.** New `viewlock_test.go`:
  `TestViewLockPath` (`TMUX=/tmp/x/tmux-1000/default,123,4`, hub `$7` →
  `/tmp/x/tmux-1000/og-view-default-7.lock`; empty `TMUX` → no lock),
  `TestViewLockExclusive` (second `lockView` on the same path with a 200 ms
  bound fails with `view busy` while the first is held, succeeds after release).
  Run `go test ./project/ -run 'TestViewLock' -count=1` → FAIL (undefined).
- [ ] **Step 8: implement the lock** (implement: escalated). `viewlock.go`:
  `viewLockPath(getenv, hub string) string` (spec §1 path, `""` without
  `$TMUX`) and `lockView(ctx, getenv, hub, wait)` that calls the existing
  `AcquireLock(ctx, path, wait, 50*time.Millisecond)` (`picker/project/lock.go`:
  O_NOFOLLOW, owner check, ctx cancel) and maps `ErrLockTimeout` to
  `og project: view busy`; production wait 5 s; no path → no-op unlock. In `View` and
  `EnsureHostVisible`: resolve the hub id first (`display-message -t $TMUX_PANE`;
  when that pane's session carries `@og_project_hold` — a `sync` whose window a
  previous `sync` already moved — the hub is its `@og_hold_hub`), take the lock,
  then `loadView` **by that hub id** (`display-message -t <hub id>`, never the
  pane again), so state is read after the lock and a moved pane cannot make the
  run fail with "view runs inside a project hub". `--help` and usage errors take
  no lock. Add `TestViewSyncPaneMovedToHold` (the pane's session is the hold →
  sync loads the hub via `@og_hold_hub`, finds nothing to move, exits 0). Run
  Step 7 command and `go test -race ./project/ -count=1` → PASS.
- [ ] **Step 9: failing batch-flag tests.** `TestViewBatchSetAndCleared`
  (a hide that moves: `set-option -t $hub @og_view_batch <digits>` after the
  `@og_view_hosts` write and before the first `move-window`; at return `set-option -u -t $hub @og_view_batch` then the
  reflow argv `[<reflow> --force <hub name>]`, in that order),
  `TestViewBatchNotSetWhenNothingMoves`, `TestViewBatchClearedOnError` (fake
  runner fails every `move-window` → flag still cleared, reflow still run),
  `TestViewBatchClearedOnCancel` (context cancelled before the first move's run
  returns; the cleanup calls still happen with a live context), and
  `TestViewHubNameWithPipe` (session name `a|b` parsed intact). Run
  `go test ./project/ -run 'TestViewBatch|TestViewHubName' -count=1` → FAIL.
- [ ] **Step 10: implement the batch flag.** `viewHubFormat` gains
  `|#{session_name}` last (fields 5+ rejoined with `|`); `viewState` gains
  `hubName`, `reflow`, `batched`; `beginBatch` (called in `moveHost` right
  before the first `move-window` run) sets the flag once with
  `strconv.FormatInt(time.Now().Unix(),10)`; `endBatch` (deferred in `View`,
  `EnsureHostVisible`) runs on `context.WithoutCancel(ctx)`: unset the flag,
  then the reflow argv when `reflow != ""`. `View` and `EnsureHostVisible` gain
  a `reflow string` parameter after `getenv`; update every direct call in
  `view_test.go`; `main.go` passes `""` until Step 11. Run Step 9 command → PASS; full package → PASS.
- [ ] **Step 11: CLI wiring.** `cmd/project/main.go`: parse `--reflow <path>`
  after `--remote-open` (either order, both optional) into `options`; when empty,
  `exec.LookPath("tmux-reflow-windows")`, absent → `""`. `view()` uses
  `signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)`
  and passes the reflow path; `view()` and `hostVisible()` gain an `options`
  parameter (call sites `main.go` `run`, and :161/:192 for `hostVisible`). `scripts/og-project.sh`:
  `reflow="@reflow@"; [[ $reflow == @* ]] && reflow=""` and
  `exec "$bin" --remote-open "$remote_open" --reflow "$reflow" -- "$@"`.
  `config/tmux.conf.nix` `mkProjectScript`: add `"@reflow@"` →
  `"${script.tmux-reflow-windows}/bin/tmux-reflow-windows"`. Add a `main_test.go`
  case (or extend an existing one) for `--reflow` parsing. Run
  `cd picker && go test ./project/... -count=1` → PASS and
  `nix build .#checks.x86_64-linux.og-project-tests` → PASS.

### B. Pickers (§9)

- [ ] **Step 12: failing picker tests.** `picker/main_test.go`: update
  `TestCollectorArgvCarriesNotModalFilter` to expect the new row filter on
  `panesSnapshotArgv` and `windowsArgv`; add a live-tmux test (model:
  `remote_test.go:1604`) that a session stamped `@og_project_hold` yields no row
  from either argv. `remote_test.go`/`remote_wins_test.go`: extend the hub/leaf
  hide tests with a session stamped `@og_project_hold`. `remoteopen/probe_test.go`:
  with an ordinary session and a holding session (holding listed first), the
  probe picks the ordinary one (a holding session is never preferred over an
  `s` session; the awk `END` fallback may still pick it when nothing else
  exists, as it does for hubs). Run
  `cd picker && go test ./ ./remoteopen/ -run 'Collector|Hold|ProjectSessions|Probe' -count=1` → FAIL.
- [ ] **Step 13: implement the filters.** `picker/main.go`: new
  `const rowFilter = "#{&&:#{!:#{pane_modal_flag}},#{!:#{@og_project_hold}}}"`
  used by `panesSnapshotArgv` and `windowsArgv` (`session_card.go` keeps
  `notModalFilter`). `remote.go`/`remote_wins.go`: prefix the format with
  `#{?#{@og_project_hold},M|,` and close the extra brace. `probe.go`
  `probeSessLatest`: `#{?#{@og_project_hold},p,…}` outermost, and update the
  golden files that embed that line by hand:
  `picker/remoteopen/testdata/probe/{default,nosess-win,tmpdir}.txt` (grep
  `testdata/probe/` for every file containing `@og_project_leaf},p` and update
  all of them). Run the Step 12 command → PASS, then `cd picker && go test -race ./... -count=1` → PASS.

### C. Conf hooks and sweep (§5–§8)

- [ ] **Step 14: failing bats harness and cases.** New `tests/project-view-hooks.bats`
  (model: `tests/pin-dispatcher.bats` setup for env isolation and
  `tests/grid-refit.bats` `start_logged_server`/`refit_jobs` for job counting).
  `TMUX_BIN` = the wrapped test tmux; `OG_PROJECT` = the test config's
  `og-project`; a `tmux` shim for the test shell runs
  `TMUX_TMPDIR=<private> "$TMUX_BIN" -L pvh "$@"`; the server is started under
  `-v` from a log dir. Helper `mk_mirror <session> <host>` runs, in one
  invocation, `new-window -d -P -F '#{window_id}' -a -t <session>:{end} ;
  set-option -w -t <session>:{end} @bridge_host <host> ; … @bridge_scope stamp`
  (the daemon's shape). `run_view <args>` runs `"$OG_PROJECT" view <args>` with
  `TMUX` set to the server's socket (`#{socket_path},<pid>,0`) and
  `TMUX_PANE` a hub pane. The substituted shim always exports the test config's
  own registry (`og-project.sh`), which is empty with no remote hosts in
  `testConfArgs`, so `HostOrder` is `local` then the bridge hosts on rows
  (`index 1` is `h1`); the file relies on that. Setup copies
  `pin-dispatcher.bats`' isolation exports verbatim (`CLAUDE_STATUS_DIR`,
  `OG_ENRICH_CACHE_DIR`, `OG_ENRICH_LOCK_DIR`, `XDG_DATA_HOME`, …), which
  `wrapped-tmux-suite-isolation-assertions` requires of any suite using
  `TMUX_BIN`. Cases:
  1. `zero forks without @og_project`: on plain sessions run a fixed sequence
     (`mk_mirror plain h1`, `move-window` it to a second plain session,
     `kill-window` one window, `kill-session` the second session) and record the
     deltas of `job_run` lines matching `view sync` and `OG_TICK_SWEEP=view-batch`
     (must be 0) and matching `tmux-reflow-windows` (call it A). Then re-set the
     pre-change ungated hook on the same server
     (`set-hook -g window-unlinked 'run-shell -b "<reflow path from show-hooks> #{qs:session_name} #{q:client_width}"'`)
     and run the same sequence on fresh plain sessions: its reflow delta must
     equal A (like for like; after-new-window and session-window-changed reflows
     appear in both).
  2. `new window of a hidden host goes to the hold`: hub stamped `@og_project`,
     a local window plus two `h1` mirrors; `run_view toggle` with
     `@og_active_host h1` → hold exists; `mk_mirror hub h1` → immediately after
     it returns, the new window's `#{session_id}` is the hold's.
  3. `show is not undone; a shown host's new window stays`: after case 2's hide,
     `run_view index 1` (shows `h1`) → all `h1` windows in the hub; then
     `mk_mirror hub h1` → still in the hub.
  4. `deleted hold is recreated`: hide, `kill-session` the hold (its windows die),
     `mk_mirror hub h1` three times back to back → within 5 s exactly one
     `og-hold-*` session exists, all three windows are in it, the hub's
     `@og_hold_id` names it; and a fresh `run_view toggle` cycle after another
     manual delete recreates it again.
  5. `hub killed while hidden`: with a sentinel session kept alive (so the
     server does not exit), hide, `kill-session -t` the hub → within 3 s no
     window in any session has `@bridge_host` and `list-sessions` shows no
     `og-hold-*`.
  6. `toggle killed mid-batch`: a second shim directory first on the test PATH
     only for `run_view`, whose `tmux`, on the first `move-window` argv, writes
     `$PPID` (og-project-bin: the og-project shim execs it) and its own `$$`
     into `$parked`, then `exec sleep 60` (so the recorded `$$` is the sleeper
     itself and teardown's kill leaves no orphan); start `run_view toggle` in the
     background with `3>&-`, wait for `$parked`, `kill -KILL` the recorded
     og-project-bin pid (the runner starts children with Setsid, so the parked
     shim survives: teardown kills its recorded pid); assert the hub's
     `@og_view_batch` is set;
     record the reflow job count, `kill-window` a hub window that is **not** the
     current one (killing the current one fires `session-window-changed`, whose
     own synchronous reflow would count) → count unchanged (suppressed); then
     poll ≤ 16 s (10 s + one 5 s tick + 1 s slack) for the flag to be unset; then
     `kill-window` another non-current hub window → the reflow count grows.
  7. `SIGTERM mid-batch clears at once`: as 6 with `kill -TERM` to the recorded
     og-project-bin pid; the flag is unset within 2 s.
  Add the check to `flake.nix` (`project-view-hooks-tests`: bash, bats,
  coreutils, gnugrep, procps; `TMUX_BIN = "${testTmuxConfig.tmux-wrapped}/bin/tmux"`,
  `OG_PROJECT = "${testTmuxConfig.script.og-project}/bin/og-project"`,
  `UPDATE_ICONS = "${testTmuxConfig.script.tmux-update-icons}/bin/tmux-update-icons"`;
  copies only `testsSrc ["project-view-hooks.bats"]`). Run
  `nix build .#checks.x86_64-linux.project-view-hooks-tests` → FAIL (hooks absent).
- [ ] **Step 15: conf hooks.** `config/tmux.conf.tmpl` and, byte-identically in
  its render, `config/tmux.conf.reference.nix`: replace the index-0
  `window-unlinked` setter with the spec §5 brace form (comment: the context is
  the fallback session, so the gate reads `hook_session`); add
  `window-linked[70]` (spec §6, the fallback's `og-project` path
  `{{index .Paths.Scripts "og-project"}}` / `${script.og-project}/bin/og-project`,
  message text without `;`) beside the `[60]` hook; add `session-closed[97]`
  (spec §7) above the `scratch-` `[98]` line. Verify on a scratch server with the
  built conf (`nix build .#default`, then `./result/bin/tmux -L p3 …`) that
  `show-hooks -g window-linked` lists `[70]` and that `mk_mirror` into a hidden
  hub lands in the hold. Run `nix build .#default` and
  `nix build .#checks.x86_64-linux.tmux-conf-extraction-assertions` → PASS.
- [ ] **Step 16: failing sweep test.** In `tests/project-view-hooks.bats`, a
  direct case: `source "$UPDATE_ICONS"` (main is guarded by `BASH_SOURCE`) in a
  subshell with the test `tmux` shim on PATH, `CLAUDE_NOW=<T>` and
  `REFLOW_BIN=<logging stub>`, then call `expire_view_batch` directly, against
  the scratch server where session A carries `@og_view_batch=<T-11>`, B carries
  `<T-5>`, C carries `abc` (non-numeric) → A's and C's flags are unset and the
  stub logged `<A name> --force` and `<C name> --force`; B's flag is kept; with no
  flag on any session, the function's tmux calls are exactly one `list-sessions`
  (counted by a logging shim). Run the check → FAIL.
- [ ] **Step 17: implement the sweep expiry** (spec §8 as revised: the gate is
  in a monitor format, not in the hook command). `scripts/tmux-update-icons.sh`:
  `expire_view_batch` lists `tmux list-sessions -f '#{@og_view_batch}' -F
  '#{session_id}|#{@og_view_batch}|#{session_name}'` once; for each row whose
  value is not all digits or is older than 10 s against `CLAUDE_NOW`, one
  compare-and-clear exec (`tmux if -F -t "$id" "#{==:#{@og_view_batch},$val}"
  "set-option -u -t $id @og_view_batch"`, the value passed only when it is
  digits, else an unconditional unset), then `"$REFLOW_BIN" "$name" --force`
  when `$REFLOW_BIN` is substituted. `main`'s `OG_TICK_SWEEP` branch: value
  `view-batch` → `expire_view_batch; return 0`; any other value → the existing
  `arm_agent_detect force`. `generator/render/status.go`: a sixth monitor hook
  `@og-view-batch-tick` (added to `tickHookNames` for the clear, after
  `@og-sweep-tick`) whose monitor format is
  `@og-view-batch-tick::#{?#{S:#{?@og_view_batch,x,}},#{e|/|:#{T:@og_tick},5},}`
  (measured: empty and silent while no session has the flag, so zero cost; fires
  every 5 s while one does) and whose command is
  `run-shell -b "OG_TICK_SWEEP=view-batch <tmux-update-icons>"` — no `#{` in
  the command, so the tick-floor "no `#{` in a hook command" invariant and the
  conf-shell-quoting scan hold unchanged. Mirror it in
  `config/tmux.conf.reference.nix`. Update every guard that enumerates the
  monitor hooks: `generator/render/status_test.go` (expected strings),
  `flake.nix` `tick-floor-conf-assertions` and `tick-floor-disabled-conf-assertions`
  (new setter literal and clear literals, the hook-command count 5 → 6 and its
  comment; in the disabled check the literal is built from
  `disabledTmuxConfig.script.tmux-update-icons` — its store path differs with
  enrich off, see the comment at ~L2296 — and joins the unconditional-setter
  loop (~L2351) and the clears loop (~L2341); the setter's monitor spec legitimately carries `#{`, like the
  others), `tests/tick-floor.bats:111` and `tests/tmux-next38-readiness.bats:520`
  name loops, and the `tmux.conf.tmpl` comment above `{{.TickHookIfShell}}` if it
  counts hooks. Spec §8 is updated to this mechanism in the same commit. Run
  `cd generator && go test ./... -count=1`,
  `nix build .#checks.x86_64-linux.tick-floor-conf-assertions .#checks.x86_64-linux.tick-floor-disabled-conf-assertions .#checks.x86_64-linux.conf-shell-quoting-tests .#checks.x86_64-linux.tmux-conf-extraction-assertions`,
  Step 16's and Step 14's check → PASS; `shellcheck scripts/tmux-update-icons.sh`
  clean.
- [ ] **Step 18: conf assertions.** `flake.nix`: `projects-view-conf-assertions`
  (model: `float-conf-assertions`; `CONF = tmuxConfig.tmuxConf`, gnugrep,
  gnused, coreutils): join continued lines; grep the `window-linked[70]` line
  and assert it contains `@og_project`, `@bridge_host`, `@og_omni`,
  `@bridge_scope`, `stamp`, `@og_view_hosts`, `@og_hold_hub`, `move-window` and
  `view sync`; the `session-closed[97]` line contains `@og_hold_hub` and
  `kill-session`; the index-0 `window-unlinked` setter contains `if -F`,
  `hook_session`, `@og_view_batch`, `@og_project_hold`; the
  `@og-view-batch-tick` setter's monitor spec contains `@og_view_batch` and its
  command `OG_TICK_SWEEP=view-batch`; `$OG_PROJECT` (the built shim) matches
  `^reflow="/nix/store/[^"]+/bin/tmux-reflow-windows"$` (the
  `flake.nix:950-952` pattern); the `set-hook -gu window-linked` /
  `window-unlinked` clears' line numbers precede the setters'. Run
  `nix build .#checks.x86_64-linux.projects-view-conf-assertions` → PASS, and
  break one term locally to see it FAIL, then restore.

### D. Docs, gate, measurement

- [ ] **Step 19: docs.** `docs/agents/projects.md` (replace the "later steps,
  not shipped" line: hook, holding-session lifecycle incl. adopt, `view sync`,
  batch flag, exhaustion semantics, arrival-hidden hosts, last-window-closes-hub),
  `docs/agents/scripts.md` (`tmux-update-icons` row: the `@og-view-batch-tick`
  monitor, gated on `@og_view_batch` in its monitor format, runs
  `OG_TICK_SWEEP=view-batch tmux-update-icons`, which calls `expire_view_batch`;
  any other `OG_TICK_SWEEP` value keeps `arm_agent_detect force`; `og-project`
  row: `--reflow`, `view sync`),
  `docs/agents/performance.md` (the three new zero-fork gates; the toggle budget
  including the view-batch tick's runs on set, on clear and per 5 s boundary
  crossed; the per-moved-window hooks; update the monitor counts at ~L576 "4
  jobs per 5 s" and the tick table at ~L846), `docs/agents/persist.md` (holding
  session saved by remux; restore/adopt caveat; owner decision), `CLAUDE.md`
  ("Who runs what": add `@og-view-batch-tick` to the `-B` monitor list), and the
  `flake.nix` comments that say "five" monitors (~L2131, ~L2249). `nix build .#lint` → PASS.
- [ ] **Step 20: full gate.** `nix build .#default`, `nix flake check`,
  `nix build .#lint` → all PASS.
- [ ] **Step 21: AC4 measurement (lead, manual).** On a scratch server of the
  built wrapper with a pty client attached (`script -qfc "tmux -L forkp attach"`
  in the background) and `strace -f -e trace=execve -o <log> -p <server pid>`,
  per `performance.md`'s method: a hub with a local window and 4 `h1` mirrors
  (`mk_mirror` shape), the current window not among them; run `og project view
  toggle` (hide) and again (show), 3 runs each; count execs per operation by
  program (`tmux-reflow-windows`, `og-project-bin`, `tmux`, `tmux-update-icons`
  from the view-batch tick, other hook scripts) and record the table plus
  conditions in the PR body.

## Acceptance

| Task item | Settled by |
|---|---|
| AC1 `nix build .#default` | Step 20 |
| AC2 `nix flake check`, incl. bats: killed mid-batch ≤ 10 s + tick | Step 14 case 6 (+ case 7), Steps 16–17 |
| AC2: no `@og_project` → zero extra forks | Step 14 case 1 |
| AC2: show not undone; shown host's new window stays | Step 14 case 3, Step 1 (a) |
| AC2: hidden host's new window never stays past one hook run | Step 14 case 2 |
| AC2: hand-deleted hold recreated by next hide | Step 14 case 4, Steps 3–6 |
| AC2: hub killed while hidden → no stamped window, no hold | Step 14 case 5 |
| Conf-assertions for the new hooks | Step 18 |
| Pickers hide `@og_project_hold`; persist confirmed | Steps 12–13; Step 19 (`persist.md`, owner decision in PR) |
| AC3 `nix build .#lint` | Steps 19–20 |
| AC4 fork measurement in PR body | Step 21 |

## Execution notes (from the final plan review)

- Step 8: the pane-to-hub call is
  `display-message -p -t <TMUX_PANE> '#{session_id}|#{@og_project_hold}|#{@og_hold_hub}'`;
  `newViewFix` registers a handler for it ahead of the catch-all
  `display-message` handler (default answer: the pane is in the hub, `$7||`),
  next to the `=og-hold-` handler; `TestViewSyncPaneMovedToHold` overrides it.
- Step 17: the gated `@og-view-batch-tick` monitor spec is not the
  `#{e|/|:#{T:@og_tick},N}` shape, so it gets its own setter literal in
  `status.go` (not `setHook`) and in `tmux.conf.reference.nix`.
- Steps 17/19: grep `@og-project-tick` across `docs/`, `tests/` and `generator/`
  for every enumeration of the monitors (e.g. `tests/tick-floor.bats:105` test
  name "all five", the pre-3.8 fallback message in `tickHookIfShell`,
  `tmux-gotchas.md`, `agent-state.md`, `enrichment.md`) and update each.
- Step 14 case 2: if "immediately after it returns" proves flaky, a bounded
  poll of a few hundred ms is acceptable.
- Step 11 `main_test.go` cases: both orders of `--remote-open`/`--reflow`,
  `--reflow` with no value (exit 2), and an empty value (PATH lookup).
