# P1b implementation plan (#1332)

> **As built** (this file is the as-run copy; where it differs from the code at HEAD, the code and `docs/agents/projects.md` "Routing (P1b)" win):
> - The no-session latest pick is one `list-sessions -F '#{?#{@og_project_leaf},p,#{?#{@og_project},p,s}}|#{session_name}'` through one awk, not two calls.
> - The remote script helper `t()` adds `</dev/null`; every remote script is bounded by an 8 s timeout (`remoteScriptTimeout`).
> - `ResolveHost(snaps, branch, currentHost, leaf, unreachable)`.
> - `localscan.go` reads 8 fixed-shape fields with the raw `@bridge_session` last, and `@bridge_dir` from a separate `#{pane_id}|#{@bridge_dir}` listing in the same tmux call, merged by pane id.
> - `--expect-root` applies, with the mirror check, whenever it is passed and the session id resolves, hub or not.
> - `ensureHostVisible` is the `OpenOptions.HostVisible` field.
> - Review hardening: the lock is opened `O_NOFOLLOW` and refused unless a regular file owned by the caller; detach with no hub prints `no hub for <key>`, exits 0 and scans nothing, and refuses any `@bridge_sock` that is not an absolute `og-into-<digits>.sock` path without signalling; a leaf is admitted only by a placed `--into … --project <key>` equal to its stamp; one filtered `--window @N` daemon per native window besides the unfiltered leaf daemon.

Spec of record: `docs/superpowers/specs/2026-11-30-multi-host-projects-p1b-routing-design.md` (accepted by spec-critic). Parent design/plan:
`docs/superpowers/specs/2026-11-18-multi-host-projects-design.md`,
`docs/superpowers/plans/2026-11-18-multi-host-projects.md` § P1b. Every step runs inside the
worktree with the devShell loaded (direnv), Go steps from `picker/`. "Go check" below means
`cd picker && go test -race ./remoteopen/... ./project/... . && go vet ./...` unless the step says
otherwise; expected result: `ok` for every package, no vet output.

## File list

Create:
- `picker/remoteopen/leafguard.go` — `leafGuard(o Opts, pr probeResult) error`, the spec §1 table.
- `picker/remoteopen/leafguard_test.go` — the table, incl. fail-open and `=`-prefix regression.
- `picker/remoteopen/testdata/probe/placed-select-id.txt`, `placed-project.txt` — new goldens.
- `picker/project/runscript.go` — `ScriptRunner` interface + `ExecRunner.RunScript` (stdin).
- `picker/project/runscript_test.go`
- `picker/project/localscan.go` (+ `_test.go`) — `list-panes -a` scan and filters.
- `picker/project/route.go` (+ `_test.go`) — `Route`, `ResolveHost`, `ErrAmbiguous`, `ErrNoBranch`.
- `picker/project/lock.go` (+ `_test.go`) — per-key `flock` lock.
- `picker/project/leaf.go` (+ `_test.go`) — remote `sh -s` script builders and parsers (leaf
  inspect/create, new window, list window panes).
- `picker/project/hub.go` (+ `_test.go`) — find/ensure the local hub.
- `picker/project/open.go` (+ `_test.go`) — `Open` orchestration, `ensureHostVisible` seam, focus.
- `picker/project/attach.go` (+ `_test.go`) — `Attach`, `Detach`.
- `picker/project/faketmux_test.go` — the shared fake `ScriptRunner` for open/attach/detach tests.
- `tests/og-project-open.bats` — scratch local + remote servers, fake ssh, fake daemon/ctl.

Modify:
- `picker/remoteopen/args.go`, `args_test.go` — `--project`, `--expect-root` trailing pairs.
- `picker/remoteopen/probe.go`, `probe_test.go`, existing `testdata/probe/*.txt` goldens — stamp read.
- `picker/remoteopen/launcher.go`, `launcher_test.go` — call `leafGuard` in `probeAndPrepare`.
- `picker/remote.go`, `picker/remote_wins.go`, `picker/remote_test.go`, `picker/remote_wins_test.go`
  — hidden project rows.
- `picker/project/cmd/project/main.go` (switch cases only), `main_test.go`.
- `picker/project/usage.go` — three verbs in `Usage`.
- `flake.nix` — `og-project-open-tests` check.
- `docs/agents/projects.md` (new "Routing (P1b)" subsection), `docs/agents/bridge-daemon.md`
  ("Project leaves and hubs" pointer under "Placed mirrors"), `docs/agents/scripts.md`
  (`og-remote-open` row, `og-project` row if present), `docs/agents/picker.md` ("Remote windows").
- `docs/superpowers/plans/2026-11-18-multi-host-projects.md` — P1b "as built" note.

Copied into the repo at ship time (lead, not a step): `docs/superpowers/specs/2026-11-30-multi-host-projects-p1b-routing-design.md`
(this run's spec) and `docs/superpowers/plans/2026-11-30-multi-host-projects-p1b-routing.md`
(this plan), per CLAUDE.md "Plans and Specs".

## Steps

### A. Launcher guard (`picker/remoteopen`)

- [ ] **Step 1: args — failing tests.** In `args_test.go` add a table test
  `TestParseArgsInternalPairs`: `h leaf --into hub --project github.com/o/r` → `Placed`,
  `IntoName=hub`, `Project=github.com/o/r`, `Selector=""`; `h s --into L --window @3 --expect-root
  /srv/w` → `Selector=@3`, `ExpectRoot=/srv/w`; refusals with exact messages:
  `--project` with `--window` (argv `h s --into L --window @3 --project K`: the pair is stripped,
  then `--project takes no --window`), `--project` without `--into` (exact argv `h s w x --project
  K`, length 6 so the strip fires: `--project needs --into`), bad key `a b` (`--project needs a project key, got: …` via
  `bashQuote`), `--expect-root` with an option selector or no selector (`--expect-root needs
  --window @<id>`), relative or unsafe root (`--expect-root needs an absolute path, got: …`). Also
  assert every existing case in the file still yields its old error (run the existing tests
  unchanged). Command: `cd picker && go test ./remoteopen/ -run 'TestParseArgs'` → FAIL
  (undefined fields).
- [ ] **Step 2: args — implement.** Add `Project, ExpectRoot string` to `Opts`. At the top of
  `ParseArgs`, if `len(args) >= 6` and `args[len-2]` is `--project` or `--expect-root`, record the
  pair and drop it from `args` before the existing logic (only one pair is recognised; a second
  is left in place and falls to the existing `intoUsage`). After the existing placed parse, apply
  the refusals above (`--project` key regex `^[A-Za-z0-9._/@+:-]{1,255}$`; `--expect-root` must
  start with `/`, satisfy `validRemotePath`, and match the same charset). A pair on a non-placed
  argv returns `--project needs --into` / `--expect-root needs --window @<id>`. Command: Step 1's
  test → PASS; `go test ./remoteopen/` → ok.
- [ ] **Step 3: probe stamp read — failing tests.** In `probe_test.go`: add golden cases
  `placed-select-id` (`h work --into dispatch --window @7`) and `placed-project`
  (`h leaf --into hub --project github.com/o/r`); add `TestProbeScriptNeverEqualsShowOptions`
  asserting, for every golden case's script, that no line contains `show-options` together with
  `"=` or `'=` (the #474 regression), and that the stamp `printf` appears before the existing
  final `printf 'os=`; extend `TestParseProbe` with `sid=$3`, `leaf=k`, `hub=`, `wbridge=`,
  `wroot=/p` lines and a case where a later `tmux=` line still wins over a hostile
  `leaf=x\ntmux=/evil` printed earlier (stamp lines print first, so the real fields win). Write
  the two new golden files by hand from Step 4's fragment. Command: `go test ./remoteopen/ -run
  'TestProbeScript|TestParseProbe'` → FAIL.
- [ ] **Step 4: probe stamp read — implement.** In `probe.go` add `probeStamps` (bash, rides stdin
  like the rest of the probe):
  ```
  sid=""; leaf=""; hub=""
  if [ -n "$sess" ]; then
  	sid=$(env TMUX_TMPDIR="$tmpdir" "$tmux_bin" display-message -p -t "=$sess:" '#{session_id}' 2>/dev/null)
  	case "$sid" in
  	'$'[0-9]*)
  		leaf=$(env TMUX_TMPDIR="$tmpdir" "$tmux_bin" show-options -qv -t "$sid" @og_project_leaf 2>/dev/null)
  		hub=$(env TMUX_TMPDIR="$tmpdir" "$tmux_bin" show-options -qv -t "$sid" @og_project 2>/dev/null) ;;
  	*) sid="" ;;
  	esac
  fi
  printf 'sid=%s\nleaf=%s\nhub=%s\n' "$sid" "$leaf" "$hub"
  ```
  Also change `probeSessLatest` so a dedicated open with no session never lands on a project
  session: `sess=$(env TMUX_TMPDIR="$tmpdir" "$tmux_bin" list-sessions -F
  '#{?#{@og_project_leaf},,#{?#{@og_project},,#{session_name}}}' | grep -v '^$' | head -1)`
  followed by the unfiltered fallback `[ -n "$sess" ] || sess=<the original unfiltered
  list-sessions -F '#{session_name}' pick, head -1>` (an unset option expands empty, so an
  unstamped server picks exactly the session it picked before; without the filter,
  `og-remote-open <host>` would be refused whenever a leaf or hub sorts first; without the
  fallback, a live server holding only project sessions would read as "no session", skip the
  guard and cold-start — restarting `tmux-startup.service` on a live host and then mirroring the
  leaf unguarded through `firstRemoteSession`). Add `real probe` Go tests (skip without tmux)
  running the `default` script against a scratch server: a leaf-stamped `aaa` and a plain `bbb` →
  `sess=bbb`; only a leaf-stamped `aaa` → `sess=aaa`, and `leafGuard` on that parsed output
  (dedicated `Opts`) refuses with the leaf message.
  And, only when `o.Selector` matches `selectIDRe`, `probeWinStamps` with the id embedded
  literally (it is validated digits): `wbridge=$(… show-options -wqv -t @N @bridge_win …)`,
  `wroot=$(… show-options -wqv -t @N @git_root …)`, `printf 'wbridge=%s\nwroot=%s\n' …`. Insert
  both after the mode switch and before `probePrintf`, in every mode. Add `SID, Leaf, Hub,
  WinBridge, WinRoot` to `probeResult` and their `sid=`/`leaf=`/`hub=`/`wbridge=`/`wroot=` cases to
  `parseProbe`. Regenerate the existing goldens: for each `testdata/probe/<case>.txt` write
  `buildProbeScript(o)+"\n"` (a throwaway `-update` flag is not added; write them with a one-off
  `go test` helper you delete, or by hand) and diff each regenerated file against git: the only
  changes must be the inserted stamp block and, in the goldens without a session argument
  (`default`, `tmpdir`, `nosess-win`), the `probeSessLatest` filter + fallback. Command: `go test ./remoteopen/` → ok;
  `git diff --stat picker/remoteopen/testdata` shows only the 12 existing goldens modified and the
  2 new files.
- [ ] **Step 5: leafGuard — failing tests.** (implement: escalated) `leafguard_test.go`:
  table over `(Opts, probeResult)` → error text or nil, covering every row of spec §1: no `$N`
  (empty, `garbage`, `$`, `$x`) with a leaf stamp present → nil (fail open, so an unresolvable id
  never silently reads as "no stamp" AND never refuses); unstamped → nil for dedicated, plain,
  option and id selector; leaf + dedicated / plain `--into` / `--window @3` / `--project other` →
  `og-remote-open: lab/og-r-1 is a project leaf — use og project open`; leaf + `--project` equal →
  nil; hub + dedicated / plain / `@crew_branch=x` → hub message; hub + `@N` with `WinBridge=1` →
  mirror message; hub + `@N`, `ExpectRoot=/a`, `WinRoot=/b` → root message; hub + `@N`,
  `ExpectRoot` empty, `WinBridge` empty → nil; hub + `@N`, roots equal → nil; both stamps + plain
  → leaf message. Messages exactly as spec §1 with `<host>`/`<sess>`/`@N`/`R` filled. Command:
  `go test ./remoteopen/ -run TestLeafGuard` → FAIL.
- [ ] **Step 6: leafGuard — implement and wire.** (implement: escalated) `leafguard.go` returns
  `*UsageError` values (so `l.check` prints via `safeText` and exits 1). In `launcher.go`
  `probeAndPrepare`, call `l.check(leafGuard(o, pr))` immediately after `pr = parseProbe(out)`
  (before session-name checks, cold start, restore, create). Add to `launcher_test.go` (using the
  existing fake runner pattern of `TestLauncherPlacedHappyPath` / `TestLauncherRefusals`): a probe
  reply carrying `sid=$1\nleaf=github.com/o/r\n` on a dedicated open → exit 1, stderr has the leaf
  message, the fake runner saw exactly one ssh call and no daemon launch; the same reply on a
  placed open with `--project github.com/o/r` → happy path (daemon launched). Command:
  `go test -race ./remoteopen/` → ok.

### B. Hidden rows (`picker`)

- [ ] **Step 7: hidden project rows.** In `remote.go` set `remoteSessionRowsFormat` to
  `#{?#{@og_project_leaf},M|,#{?#{@og_project},M|,<current value>}}` and in `remote_wins.go`
  `remoteWindowRowsFormat` likewise around its current value; update both doc comments (why:
  project leaves/hubs are hidden like a host's own mirrors; the launcher guard is the enforcement).
  Tests: extend the real-tmux format tests in `remote_test.go` (near line 1361) and
  `remote_wins_test.go` (near line 134) — they already run on a scratch server; reuse their setup —
  with one session stamped `@og_project_leaf`, one stamped `@og_project` (session-scoped,
  `set-option -t '$N'`), and one plain: the plain one still yields its `S|…`/`W|…` rows byte for
  byte as before, the two stamped yield `M|`. Keep the existing contract assertions passing.
  Command: `cd picker && go test -race . -run 'Remote'` → ok.

### C. `og project` verbs (`picker/project`)

- [ ] **Step 8: script runner seam.** `runscript.go`: `type ScriptRunner interface { Runner;
  RunScript(ctx context.Context, argv []string, script string) (stdout, stderr string, err error) }`;
  `func (ExecRunner) RunScript(...)` = `Run` with `cmd.Stdin = strings.NewReader(script)`
  (refactor `Run` into a shared helper taking an `io.Reader`, keep `Run`'s behaviour identical).
  `remoteScriptArgv(host string) []string` = `append([]string{"ssh"}, probekit.SSHArgv(host, "sh
  -s")...)`. Test (`runscript_test.go`): `RunScript(ctx, []string{"sh","-s"}, "echo hi\n")`
  returns `hi\n`; `remoteScriptArgv("lab")` equals
  `ssh -o BatchMode=yes -o ConnectTimeout=2 -T lab -- sh -s`. Command: `go test -race
  ./project/ -run 'RunScript|RemoteScriptArgv'` → ok.
- [ ] **Step 9: localscan.** `localscan.go`: `const localScanFormat =
  "#{session_id}|#{window_id}|#{pane_id}|#{@bridge_host}|#{@bridge_session}|#{@bridge_placed}|#{@bridge_pane}|#{@bridge_sock}|#{@bridge_dir}"`
  (`@bridge_dir` last: the only free-form field besides the sock; split with `SplitN(…, 9)`; a
  sock holding `|` is a documented residual: socks are launcher-derived `og-into-<n>.sock`),
  `type ScanRow struct{ SessionID, WindowID, PaneID, Host, Session, Pane, Sock, Dir string;
  Placed bool }`, `ParseScan(out string) []ScanRow` (skip malformed), `ScanLocal(ctx, r Runner)
  ([]ScanRow, error)` running `tmux list-panes -a -F localScanFormat`, and filters
  `MirrorsOf(rows, host, sess) []ScanRow` (Host and Session match, Host non-empty),
  `PaneMirror(rows, host, sess, remotePanes ...string) (ScanRow, bool)`, `DirMirror(rows, host,
  sess, dir) (ScanRow, bool)`, `HostMirrorsIn(rows, sessionID, host) []ScanRow` (placed rows of
  that host in that session). Tests: a fake reply with a stamped mirror pane in a non-hub session
  is returned by `MirrorsOf` and `PaneMirror` (design "What P1b must expose" item 3); rows with
  empty host are never mirrors; a 9-field row with `|` in the dir keeps the whole dir; the format
  constant contains no tab or newline and starts with `#{session_id}|`. Command: `go test -race
  ./project/ -run Scan` → ok.
- [ ] **Step 9a: routing probe.** New file `probehosts.go` (not `status.go`, which P2a edits):
  `probeHosts(ctx, c Config, r Runner, hosts []string) (folded []HostProbe, unreachable []string)`
  probes `hosts` in parallel with `ProbeHost(ctx, r, h, c.PathsFor(h))` (no Tailscale: routing
  never runs it), then folds same-machine aliases with the existing `hostStates(probes, nil)` and
  returns its probes (so two aliases of one machine never produce a spurious `ErrAmbiguous`), plus
  the hosts whose probe `Err` is set, and `routeHosts(c Config, host string) []string` = `[host]`
  when `--host` is given, else `LocalHost` + `c.RemoteHosts()`. Test with a fake `Runner`: two
  aliases answering the same `I` row fold to one; `--host lab` probes only `lab`; an erroring host
  lands in `unreachable`. Command: `go test -race ./project/ -run ProbeHosts` → ok.
- [ ] **Step 10: route — failing tests then implement.** `route_test.go` first (FAIL), then
  `route.go`: `type Route struct{ Host, Path string; Native *Window }`; `var ErrAmbiguous,
  ErrNoBranch = errors.New(...)`; `ResolveHost(snaps []Snapshot, branch, currentHost, leaf string,
  unreachable []string) (Route, error)`: collect `(host, worktree)` where `Worktree.Branch ==
  branch` over snapshots with `Err == nil`; one host → it; several → `currentHost` if present,
  else `fmt.Errorf("%w: %s is checked out on %s — pass --host", ErrAmbiguous, branch,
  joinNames(hosts))`; none → `fmt.Errorf("%w: no worktree of %s on any reachable host%s",
  ErrNoBranch, branch, unreachableNote)`; `Native` = first window whose `Session != leaf` (nil when
  every window is in the leaf or none exists). Cases: one host; two hosts with current among them;
  two hosts, current elsewhere → ambiguous naming both; none → ErrNoBranch naming unreachable
  hosts; native window outside the leaf → `Native` set; window only in the leaf → nil; a snapshot
  with `Err` set is ignored. Command: `go test -race ./project/ -run Route` → ok.
- [ ] **Step 11: lock.** `lock.go`: `type Lock struct{ f *os.File }`; `LockPath(key string,
  getenv func(string) string) string` (first non-empty of `TMUX_TMPDIR`, `XDG_RUNTIME_DIR`, else
  `/tmp`, + `/og-project-<hex(sha256(key))[:16]>.lock`); `AcquireLock(ctx, path string, wait
  time.Duration, poll time.Duration) (*Lock, error)` opening `O_CREATE|O_RDWR|O_CLOEXEC` mode
  0600 and polling `syscall.Flock(fd, LOCK_EX|LOCK_NB)` (`EWOULDBLOCK` → sleep poll, else error),
  returning `ErrLockTimeout` after `wait`; `(*Lock).Release()` unlocks and closes. Constants
  `lockWait = 90 * time.Second`, `lockPoll = 100 * time.Millisecond`. Tests (temp dir): a second
  acquire of a held lock times out with `ErrLockTimeout` (short wait); after `Release` it
  succeeds; `LockPath` honours the env order and two keys give two paths. Command: `go test -race
  ./project/ -run Lock` → ok.
- [ ] **Step 12: leaf scripts.** `leaf.go`, pure builders + parsers, each script a POSIX `sh`
  script fed on stdin by `remoteScriptArgv`; every argument embedded is pre-validated
  (`SafePath`, key charset, `isWindowID`, `LeafName` output) and still single-quoted with a local
  `shQuote`. Shared preamble `remotePreamble(tmpdir string)`: `tmux_bin=$(command -v tmux
  2>/dev/null || echo /etc/profiles/per-user/$(id -un)/bin/tmux)`; tmpdir = the given literal when
  non-empty (caller passes `os.Getenv("OG_REMOTE_TMPDIR")` after `SafePath`), else `case "$(uname
  -s)" in Darwin) tmpdir=/tmp ;; *) tmpdir=/run/user/$(id -u) ;; esac`; `t() { env
  TMUX_TMPDIR="$tmpdir" "$tmux_bin" "$@"; }`. Builders:
  - `leafScript(tmpdir, leaf, key, path string, create bool) string`: `sid=$(t display-message -p
    -t "=$leaf:" '#{session_id}' 2>/dev/null)`; not `$N` → if `create`: `out=$(t new-session -d -P
    -F '#{window_id}|#{pane_id}' -s "$leaf" -c "$path" \; set-option -t "$leaf:" @og_project_leaf
    "$key") || exit 3`, then `w=${out%%|*}`, `t set-option -w -t "$w" @git_root "$path" || echo
    stampfail`, `echo "created|$out"`; else `echo absent`. `$N` → `stamp=$(t show-options -qv -t
    "$sid" @og_project_leaf)`; `[ "$stamp" = "$key" ] || { echo foreign; exit 0; }`; `echo
    present`; `t list-panes -s -t "$sid" -F 'W|#{window_id}|#{pane_id}|#{pane_index}|#{@git_root}|#{pane_current_path}'`.
    (No `start-server` is needed: `new-session` starts a server.)
  - `newWindowScript(tmpdir, leaf, path string)`: `out=$(t new-window -d -P -F
    '#{window_id}|#{pane_id}' -t "=$leaf:" -c "$path") || exit 3`; stamp `@git_root` as above
    (`stampfail` on failure); `echo "created|$out"`.
  - `windowPanesScript(tmpdir, win string)`: `t list-panes -t "$win" -F 'P|#{pane_id}'`.
  Parsers: `parseLeaf(out) (LeafState, error)` with `LeafState{Kind: absent|foreign|present|created;
  Window, Pane string; StampFailed bool; Windows []LeafWindow{ID, FirstPane, GitRoot, Cwd}}`
  (first pane = lowest `pane_index` per window; unknown lines ignored; `created|@W|%P` validated
  with `isWindowID`/pane-id check); `parseCreated`, `parsePanes`. `(LeafState).WindowFor(path)`:
  a window whose `GitRoot == path`, else whose `GitRoot == ""` and `Cwd == path`. Tests: script
  text contains no `=` in any `show-options -t`, quotes every embedded value, contains no `-n`
  flag on `new-window`/`new-session`; parse cases for each kind incl. `stampfail`, hostile
  `pane_current_path` with `|` (cwd is last field, `SplitN`), `WindowFor` by root and by cwd
  fallback and the "root set but different, cwd equal" non-match. Additionally run each script
  for real against a scratch tmux server in a test guarded by `exec.LookPath("tmux")` (skip when
  absent), with `TMUX_TMPDIR` set to a `t.TempDir()`-based short dir passed as the `tmpdir`
  literal, `sh -s` via `RunScript` locally (no ssh): create → `created`, re-run → `present` with the
  window listed and `@git_root` set; a session of that name stamped with another key → `foreign`;
  then `kill-server` on that dir's socket in `t.Cleanup`. Command: `go test -race ./project/ -run
  Leaf` → ok.
- [ ] **Step 13: hub.** `hub.go`: `FindHub(ctx, r Runner, key string) (Hub, bool, error)` (one
  `list-sessions -F '#{session_id}|#{session_name}'`, then per row `show-options -qv -t <id>
  @og_project` until equal; returns `Hub{ID, Name}` and the full name list), `EnsureHub(ctx, r,
  key, startDir string) (Hub, error)`: found → it; else `name := Slug(key, taken)` over the names
  from the same list, `new-session -d -P -F '#{session_id}' -s <name> -c <startDir>`, validate
  `$N`, then `set-option -t <id> @og_project <key>`; on set failure `kill-session -t <id>` and
  return the error. `HubName(ctx, r, id)` reads the current name (`display-message -p -t <id>
  '#{session_name}'`). `startDir` is chosen by the caller: the local snapshot's `RepoPath` if any,
  else `$HOME`. Tests with the fake runner (Step 14's fake; write it here if Step 14 has not run):
  found by stamp even when the name differs from the slug; not found → created with slug, set by
  id; slug taken by an unrelated session → `owner-repo`; a window option never consulted (only
  `show-options -qv -t $N`, never `-w`). Command: `go test -race ./project/ -run Hub` → ok.
- [ ] **Step 14: fake runner for orchestration tests.** `faketmux_test.go`: `type fakeRunner
  struct{ calls []call; handlers []handler }` implementing `ScriptRunner`, matching argv by
  prefix (e.g. `tmux list-panes -a`, `ssh … lab -- sh -s`, the remote-open path) and scripts by a
  substring; records every call in order; unmatched calls fail the test. Helpers to assert
  "no call before X", "call count of prefix P". Command: `go vet ./project/` → clean.
- [ ] **Step 15: open — failing tests.** (implement: escalated) `open_test.go` with the fake
  runner, `OpenOptions{Project Config/Project, Branch, Host string; RemoteOpen string; Getenv
  func(string) string; Wait, Poll time.Duration; Probe func(...)}` (the routing probe is injected
  so tests pass snapshots directly). Cases (spec §4 list): (a) unsafe branch `a b` and unsafe path
  `/x y` refused before any runner call (zero calls); (b) `--host lab` with lab's probe `Err` set →
  error carrying the `probeState` text, zero tmux/ssh calls after the probe; (c) leaf absent →
  one leaf script with `create`, parse `created|@1|%1`, then one remote-open exec with argv
  `[remoteOpen lab <leaf> --into <hubname> --project <key>]`, no `newWindowScript`, wait finds a
  scan row with `Pane=%1`, `select-window -t <local @W>` last; exactly one new-session on the
  remote (no stray anchor window: the leaf script is the only creator); (d) leaf foreign → error
  `lab/<leaf> exists but is not this project's leaf`, no remote-open exec; (e) leaf present with a
  window of the path (by root, and separately by cwd fallback) → no `newWindowScript`, pickup, wait
  on that window's first pane; (f) leaf present without the path → pickup exec BEFORE
  `newWindowScript` (order asserted), wait on the created pane; (g) wait times out (scan never
  shows the pane) → error contains `did not appear within` and `og project open`, no
  `kill-window`/`kill-session` anywhere (worktree left); (h) scan already has `DirMirror` for the
  path → no ssh at all, focus that window; (i) native window outside the leaf → `windowPanesScript`
  then remote-open with `--window @N --expect-root <path>` and `--into <hubname>`, wait matches only
  a pane in that pane set (a pre-existing mirror of another window of the same session is not
  matched); (j) local route: no ssh, `new-window -d -P -F '#{window_id}' -t '<hubid>:' -c <path>`
  with no `-n`, focus; local native window → focus it without new-window; (k) every remote-open exec
  uses the hub (`--into` = the name read by id of the hub, never the caller's session); (l)
  `ensureHostVisible` is called after the wait and before `select-window` (inject a recording
  seam); (m) `TMUX` set → `switch-client -t <hub id>` after select, and its failure does not fail
  the open; `TMUX` unset → stdout hint `attach with: tmux attach -t <name>`; (n) `stampfail` in the
  leaf output → a warning on stderr, open continues. Command: `go test ./project/ -run Open` →
  FAIL.
- [ ] **Step 16: open — implement.** (implement: escalated) `open.go`: `Open(ctx, stdout, stderr,
  cfg Config, r ScriptRunner, opt OpenOptions) int` following spec §3 "Open sequence" exactly:
  resolve project (`--project` via `Project.Matches`, else current session `@og_project` by
  `display-message -p -t "$TMUX_PANE" '#{session_id}'` → `show-options -qv -t $N @og_project`, else
  `git -C <cwd> remote get-url origin` → `NormalizeKey`); probe with `probeHosts(ctx, cfg, r,
  routeHosts(cfg, opt.Host))` (Step 9a); `Merge` over the folded probes; pick the project; `currentHost` from
  `display-message -p -t "$TMUX_PANE" '#{@bridge_host}'` (empty → `LocalHost`) when `TMUX_PANE` is
  set; `ResolveHost`; validate; `AcquireLock(LockPath(key), lockWait)`; `EnsureHub`; branch on
  route (local / native / leaf); release the lock before the wait; `waitMirror(ctx, r, match,
  opt.Wait, opt.Poll)` polling `ScanLocal`; `ensureHostVisible(host)` (package-level `var
  ensureHostVisible = func(string) {}` with a comment: P5 host-views seam, design "What P1b must
  expose" item 2); `focus`. The remote-open binary is `opt.RemoteOpen`, falling back to
  `og-remote-open` on `PATH` when empty; its stderr is relayed on failure as `og project: pickup
  failed: <stderr>`; exec under a context bounded by `lockWait + 30s`. Constants `mirrorWait =
  5 * time.Second`, `mirrorPoll = 100 * time.Millisecond`. Command: `go test -race ./project/` →
  ok.
- [ ] **Step 17: attach and detach — tests then implement.** `attach.go`: `Attach(ctx, stdout,
  stderr, cfg, r, project, host string, opt)` = resolve project + host validation, probe only
  `host` (fail fast with its state text when unreachable), lock, `EnsureHub`, `leafScript(create=false)`:
  `absent` → `no leaf for <key> on <host> — open a worktree there first: og project open --host
  <host> <branch>`; `foreign` → refuse; `present` → remote-open exec; no window creation, no wait.
  `Detach(ctx, stdout, stderr, cfg, r, project, host, opt)`: lock, `FindHub` (none → `no hub for
  <key>`, exit 0), `ScanLocal`; targets = `MirrorsOf(rows, host, LeafName(key))` ∪
  `HostMirrorsIn(rows, hub.ID, host)`; none → `nothing of <key> is mirrored from <host>`, exit 0;
  per distinct non-empty `Sock`: read `<sock>.pid` (digits only, `strconv.Atoi`, > 1), `kill(pid,
  SIGTERM)` through an injectable `signal func(pid int) error`, poll `ScanLocal` up to 2s until no
  row has that sock, then `kill-window -t <@W>` for each window still carrying it; never
  `kill-session`, never ssh. Tests: attach never calls `newWindowScript` or new-session on the
  remote and never waits; attach on absent leaf → message, no exec; detach SIGTERMs each distinct
  sock once, falls back to `kill-window` only for windows still present after the wait, never
  touches a window with another host's sock or a local native window, never calls ssh; a pidfile
  with non-digits is skipped (no signal) but its windows still get the `kill-window` fallback.
  Usage text for detach states that it also stops mirrors of that host placed in the hub by hand
  (#1106 Enter-places). Command: `go test -race ./project/ -run 'Attach|Detach'` → ok.
- [ ] **Step 18: wire the verbs.** `cmd/project/main.go`: add `case "open"`, `case "attach"`,
  `case "detach"` to the switch, each calling a small function in the same file that parses its
  flags interspersed with positionals (Go's `flag` stops at the first non-flag, so loop:
  `fs.Parse(rest)`, take `fs.Arg(0)` as the next positional, `rest = fs.Args()[1:]`, until empty;
  `open`: `--project`, `--host`, exactly one positional branch; `attach` / `detach`: exactly two
  positionals, no flags) and calls `project.Open/Attach/Detach` with `project.ExecRunner{}` and
  `opts.remoteOpen`; `--help` prints `project.Usage` like `status`. `usage.go`: add the three verbs (one line each plus the detach note) below the existing `status`
  entry, leaving the `  status [<project>]` line byte-identical (`picker/ogcli/run_test.go:239`
  pins it). Factor the open-flag parse into `parseOpenArgs(args []string) (branch, project, host
  string, err error)` and test it in `main_test.go`: `feat/x --project demo --host lab`, `--host lab
  feat/x --project demo` and `--project=demo feat/x` all give the same triple; two positionals →
  error; none → error. Also: `open` with no branch → exit 2 and usage on stderr; `attach` with one
  arg → 2; `open --help` → 0. Run `go test ./ogcli/` too. Command: `go test -race ./project/...` → ok;
  `go build ./project/cmd/project` → ok.

### D. Bats

- [ ] **Step 19: `tests/og-project-open.bats`.** Model on `tests/remote-cold-start.bats` (fake
  daemon/ctl stubs, `reap_into_daemons`, `CTL_LOG`) and `tests/og-project.bats` (setup, registry
  JSON, `OG_PROJECT_BIN`). Setup: `D=$(cd -P "$(mktemp -d /tmp/og-pj.XXXXXX)" && pwd)` (short for the unix socket
  limit, and physical: on darwin `/tmp` is a symlink to `/private/tmp`, and the probe's `cd -P` and
  git's worktree paths must equal the declared `hosts.lab.path` and the `@git_root` assertion);
  private dirs `LT=$D/l`, `RT=$D/r`; `export TMUX_TMPDIR=$D/rt CLAUDE_STATUS_DIR=$D/status
  XDG_DATA_HOME=$D/data XDG_RUNTIME_DIR=$D/xrt HOME=$D/home` (so `LockPath` and the launcher's
  `intoBaseDir` put every `og-project-*.lock` and `og-into-*.sock/.pid/.lock` under `$D`, never in
  the live runtime dir), each created with `mkdir -p`; the fixture repo gets the repo-local
  identity and `commit.gpgsign false` config exactly as `mkrepo` in `tests/og-project.bats` sets
  them, plus `GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null`; `REAL_TMUX=$(command -v tmux)`; `$FAKEBIN/tmux` = `exec "$REAL_TMUX" -f
  /dev/null -S "$LT/sock" "$@"` (local), `$REMOTEBIN/tmux` = `exec "$REAL_TMUX" -f /dev/null -S
  "$RT/sock" "$@"` (remote; `-f /dev/null` so no tmux-og config or hook ever runs on a scratch
  server; every remote-side tmux call resolves `command -v tmux` to this shim, so `TMUX_TMPDIR`
  legs never reach any other server); `unset TMUX TMUX_PANE`; `export OG_REMOTE_TMPDIR=$RT`. Fake `ssh` (first on
  `PATH`): skips options (`-o X`, `-T`, `-G` answered with `hostname <h>`), takes the host, drops a
  leading `--`; if the rest is `sh -s` or `bash -s` → `PATH="$REMOTEBIN:$PATH" exec <that shell>
  -s` (stdin passes through); else `PATH="$REMOTEBIN:$PATH" sh -c "$*" | sed 's/^I|.*/I|remote-lab|u/'`
  (the routing probe; the `I` rewrite keeps the same-machine identity from folding hosts). Fake
  `og-remote-open` → `exec bash "$BATS_TEST_DIRNAME/../scripts/og-remote-open.sh" "$@"` with
  `OG_REMOTE_LAUNCHER` exported by the check. Fake `og-remote-bridge-daemon` (bash): records `$$`
  in `$DAEMON_LOG`, writes `$OG_DAEMON_SOCK.pid`, touches `$OG_DAEMON_SOCK.live`, then loops every
  0.1 s: for each `#{window_id} #{pane_id}` of `$REMOTEBIN/tmux list-panes -s -t
  "=$OG_BRIDGE_SESSION:"` (filtered to `$OG_DAEMON_SELECT` when it is an `@N`) not yet mirrored,
  local `tmux new-window -d -t "$OG_DAEMON_INTO:" -P -F '#{window_id}'` then window-scoped
  `@bridge_sock/@bridge_host/@bridge_session/@bridge_placed=1` and pane-scoped `@bridge_pane`;
  exits on TERM. It deliberately sets no `@bridge_dir`, so a second open goes through the leaf
  inspect (the remote `@git_root` identity `og project` stamps), the path the DirMirror unit test
  (Step 15 h) does not cover. Fake ctl answers 0 while `$sock.live` exists and the pid in `$sock.pid` lives
  (the stub at remote-cold-start.bats:1545). Stubs for `og-remote-bridge-renderer`,
  `tmux-reflow-windows`. A git fixture: repo `$D/repo` with `origin git@github.com:o/demo.git` and a
  worktree `$D/wt-x` on `feat/x`; `TMUX_OG_PROJECTS` JSON declares project `demo` with
  `hosts.lab.path = $D/repo`, `bridgeHosts = ["lab"]`. Start both servers (`tmux new-session -d -s
  home` local, `$REMOTEBIN/tmux new-session -d -s keep` remote). Teardown: `reap_into_daemons`
  (pids from `$DAEMON_LOG`, TERM then KILL bounded), `"$REAL_TMUX" -S "$LT/sock" kill-server`, same
  for `$RT/sock`, `rm -rf -- "$D"` (the dir this setup created by name, never an inherited
  variable). Cases:
  1. `og project open feat/x --project demo` → exit 0; remote has one session named the leaf
     with `@og_project_leaf = github.com/o/demo` and exactly one window whose `@git_root` is
     `$D/wt-x`; local has a hub stamped `@og_project` holding one mirror window with
     `@bridge_host=lab`; `DAEMON_LOG` has one line. Run it again → still one remote window, one
     local mirror, one daemon line.
  2. From a second local session: `tmux new-session -d -s other`, set `TMUX_PANE` to its pane, run
     the open → still one daemon line, no second hub (`list-sessions` shows exactly one session
     whose `show-options -qv -t $N @og_project` is the key).
  3. `og-remote-open lab <leaf>` (dedicated) and `og-remote-open lab <leaf> --into home` → exit 1,
     stderr `lab/<leaf> is a project leaf — use og project open`, no new daemon line, no new local
     session.
  4. Hub guard: on the remote, a session `hubby` with `set-option -t '$N' @og_project
     github.com/o/demo`, a native window and a second window with `@bridge_win 1`;
     `og-remote-open lab hubby --into home` → exit 1 with the hub message; `--window @<mirror>` →
     exit 1 with the mirror message; `--window @<native>` → exit 0 and one new daemon line.
  Command: `bats tests/og-project-open.bats` from the devShell with `OG_PROJECT_BIN` and
  `OG_REMOTE_LAUNCHER` pointing at `go build` outputs → all pass.
- [ ] **Step 20: flake check.** In `flake.nix` beside `og-project-tests`, add
  `og-project-open-tests` = `runCommand` with `nativeBuildInputs = [pkgs.bats pkgs.coreutils
  pkgs.gnugrep pkgs.gnused pkgs.bash pkgs.git pkgs.util-linux (mkTmux pkgs)]` (plus `pkgs.ps` on
  darwin only if the bats needs it), `OG_PROJECT_BIN = "${pickerChecked}/bin/og-project-bin"`,
  `OG_REMOTE_LAUNCHER = "${pickerChecked}/bin/og-remote-launcher"`, copying only
  `${scriptsSrc ["og-project.sh" "og-remote-open.sh"]}` (+ whatever the launcher shim sources —
  check `scripts/og-remote-open.sh` for `source` lines and add exactly those) and
  `${testsSrc ["og-project-open.bats"]}`, `export HOME=$TMPDIR/home`, `bats
  tests/og-project-open.bats`, `touch $out`. Register it wherever `og-project-tests` is listed in
  `checks`. Command: `nix build .#checks.x86_64-linux.og-project-open-tests --accept-flake-config`
  → builds.

### E. Docs and gate

- [ ] **Step 21: docs.** `docs/agents/projects.md`: a new `## Routing (P1b)` subsection only:
  verbs and flags, hub/leaf naming and stamps, route rule, the identity stamp (`og project` writes
  `@git_root`, so routing needs no tmux-og on the remote), the lock (path, scope, 90 s), the
  bounded wait (5 s) and its error, detach scope (incl. hand-placed `#1106` mirrors of that host),
  the 3.2 deviation and why, the `ensureHostVisible` seam. `docs/agents/bridge-daemon.md`: under
  "Placed mirrors", a 3–5 line "Project leaves and hubs" pointer (the launcher guard refuses
  leaf/hub opens per `projects.md`; the daemon is unchanged). `docs/agents/scripts.md`: the
  `og-remote-open` row gains the guard (stamps read in the one probe round trip, fail-open rule,
  messages) and the internal `--project`/`--expect-root` pairs. `docs/agents/picker.md`: the
  "Remote windows" section notes project leaves and hubs are hidden by the rows formats.
  `docs/superpowers/plans/2026-11-18-multi-host-projects.md` P1b: append an "As built" bullet list
  of the spec's "Facts from current main" deviations. Command: `nix build .#lint
  --accept-flake-config` → passes (typos, markdown).
- [ ] **Step 22: full gate.** `nix build .#default --accept-flake-config`, `nix flake check
  --accept-flake-config`, `nix build .#lint --accept-flake-config` → all three succeed.

## Acceptance

| Task acceptance item | Settled by |
|---|---|
| Plan P1b steps 1-6 and 5a; Go tests for `leafguard`, `route`, `open` (fake runner), `localscan` | Steps 1-18; `go test -race ./remoteopen/... ./project/...` green; 5a: `--into` hub (Step 15 k), `ensureHostVisible` (15 l), localscan non-hub row (Step 9) |
| bats covers the spec's first four v1 acceptance bullets as worded in the task (open twice → one daemon/window; dedicated open of a leaf refused; second local session no second daemon; guard bats case) | Step 19 cases 1-4, scratch servers with private dirs, teardown kills only them |
| Existing remote bats checks pass unmodified | `git diff --stat main -- tests/remote-*.bats tests/mirror-session-name-integration.bats` empty; `nix flake check` green |
| Docs updated (projects, bridge-daemon, scripts, picker) | Step 21 |
| `nix build .#default` / `nix flake check` / `nix build .#lint` | Step 22 |
