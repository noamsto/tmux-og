# P1b spec: routing — hub, leaf pickup, `og project open/attach/detach`, launcher guard (#1332)

> **As built** (this file is the as-run copy of the design; where it differs from the code at HEAD, the code and `docs/agents/projects.md` "Routing (P1b)" win):
> - The no-session latest pick is one `list-sessions -F '#{?#{@og_project_leaf},p,#{?#{@og_project},p,s}}|#{session_name}'` through one awk, not two calls.
> - The remote script helper `t()` adds `</dev/null`; every remote script is bounded by an 8 s timeout (`remoteScriptTimeout`).
> - `ResolveHost(snaps, branch, currentHost, leaf, unreachable)`.
> - `localscan.go` reads 8 fixed-shape fields with the raw `@bridge_session` last, and `@bridge_dir` from a separate `#{pane_id}|#{@bridge_dir}` listing in the same tmux call, merged by pane id.
> - `--expect-root` applies, with the mirror check, whenever it is passed and the session id resolves, hub or not.
> - `ensureHostVisible` is the `OpenOptions.HostVisible` field.
> - Review hardening: the lock is opened `O_NOFOLLOW` and refused unless a regular file owned by the caller; detach with no hub prints `no hub for <key>`, exits 0 and scans nothing, and refuses any `@bridge_sock` that is not an absolute `og-into-<digits>.sock` path without signalling; a leaf is admitted only by a placed `--into … --project <key>` equal to its stamp; one filtered `--window @N` daemon per native window besides the unfiltered leaf daemon.

Parent design: `docs/superpowers/specs/2026-11-18-multi-host-projects-design.md` (cited "design N").
Parent plan: `docs/superpowers/plans/2026-11-18-multi-host-projects.md`, section P1b (cited "plan").
This spec pins P1b against the code now on main (P0, P1a-0 `probekit`, P1a `picker/project` +
`og project status` merged) and records every place the plan's text no longer fits the code.

## Goal

After P1b a user can route opens across hosts from the CLI:

- `og project open <branch> [--project <p>] [--host <H>]` opens (or focuses) the worktree's window
  on the host that owns it; a remote window lives in that host's *leaf* session and is mirrored
  into the local *hub* by one placed, unfiltered daemon per (project, host).
- `og project attach <project> <host>` starts that pickup without creating a window.
- `og project detach <project> <host>` stops that host's daemon and kills only its windows.
- `og-remote-open` refuses to mirror a leaf except for `og project`, and refuses to mirror a hub
  except as an `@N` id-selector placement of one non-mirror window.

## Non-goals (P1b)

- No snapshot cache, no tick, no picker rows for projects (P2a, a parallel worker). Routing probes
  the project's hosts live, once per invocation, in parallel (the `status` `probeAll` shape), so an
  unreachable host costs one bounded probe (ConnectTimeout 2 s inside `SnapshotProbeTimeout`) of
  wall time, not one per host; an unreachable host that does not own the branch only feeds the
  `ErrNoBranch` text.
- No `og project new` (P1c). No host views (P5); only the seams of design "What P1b must expose".
- No daemon change. No change to dedicated or filtered mirror behaviour for a session that carries
  neither project stamp.

## Facts from current main the plan must honour

| Plan text | Current code | Consequence |
|---|---|---|
| "`projectStamps(sess)` beside `hasSession`, one ssh call" | `og-remote-open` already makes exactly one ssh round trip before the daemon (`buildProbeScript` in `picker/remoteopen/probe.go`, run by `remote.probe` as `ssh … bash -s` on stdin); `tests/remote-cold-start.bats` pins "exactly one ssh call before the daemon" for every mode. A separate `projectStamps` ssh call would break those checks, which must pass unmodified. | The stamp read is **folded into the existing probe script** (zero extra round trips, so the picker's attach budget is unchanged by construction). |
| remote tmux calls through `remoteTmuxBin`/`remoteTmuxCmd` | `probekit.RemoteTmuxCmd` ORs a `/run/user/<uid>` leg and a `/tmp` leg; a failed mutation on the first leg would be retried on the second server (the reason `remoteKillScript` in `picker/remote.go` avoids it). | `og project`'s remote **mutations** never use `RemoteTmuxCmd`. Each remote step is one `ssh -o BatchMode=yes -o ConnectTimeout=2 -T <host> -- sh -s` with the script on stdin (the launcher-probe pattern, so fish never parses it), resolving the binary as `RemoteTmuxBin` does and the socket dir once per script as the launcher probe does (`Darwin` → `/tmp`, else `/run/user/$(id -u)`; `OG_REMOTE_TMPDIR`, when set, wins, as it does for the launcher). |
| `picker/project/lock.go` "modelled on `picker/remoteopen/lock.go`" | `remoteopen/lock.go` is a mkdir lock with stale-owner detection, a port of the bash launcher. | `og project` uses an `flock(2)` on a per-key lock file (released by the kernel on any exit, `O_CLOEXEC` so `og-remote-open` and the daemon never inherit it), bounded wait. Per-key is a superset of the plan's per-(host, leaf) lock: a leaf name derives from the key, and the hub is created under the same lock, which per-(host, leaf) would not cover. |
| "Internal flag for `og project` only, added in `args.go`" | `ParseArgs` is positional; the placed form is exactly 4 or 6 args. | Two trailing internal pairs: `--project <key>` (placed, no `--window`) and `--expect-root <path>` (placed, `--window @N` only). |
| `localscan.go` format without `@bridge_dir` | design 2 ("Picker open on a worktree already open"): path identity of a mirror is window-scoped `@bridge_dir`. | The scan also reads `#{@bridge_dir}` and `#{session_id}`. |
| `--into <hub id>` | the launcher's `--into` takes a session *name* (`resolveInto` exact-matches `#{session_name}`) and hands the daemon the resolved `$N`. | `og project` resolves the hub by id, reads its current name right before the exec and passes that; the daemon is still pinned to the hub's `$N`. No launcher change. |
| `ResolveHost(…) (host, ambiguous, err)` | the snapshot already carries per-worktree native windows (`Worktree.Windows`, keyed on `@git_root`, mirrors skipped). | `ResolveHost` returns a `Route` (host, worktree path, and an optional native window) so "open natively outside the leaf → mirror window `@N`" is part of the routing result. |
| `og-remote-detach` does the placed SIGTERM-then-kill-window | it is a shell script reached by PATH; `og-project-bin` only receives `--remote-open` from the shim. | `detach` implements the same two steps in Go (no shim change, so P2a's shim edits merge mechanically). |

## Design

### 1. Launcher guard (`picker/remoteopen`)

**Stamp read (probe script).** After the probe has its final `$sess` (and its window lines), it
prints, *before* the existing `printf` so a hostile value can never override `tmux=`/`tmpdir=`/…
(parse is last-wins):

```
sid=<display-message -p -t "=$sess:" '#{session_id}'>
leaf=<show-options -qv -t "$sid" @og_project_leaf>   # only when sid matches $[0-9]+
hub=<show-options -qv -t "$sid" @og_project>
```

and, only for a placed open with an id selector `@N` (already validated `^@[0-9]+$`, embedded
literally):

```
wbridge=<show-options -wqv -t @N @bridge_win>
wroot=<show-options -wqv -t @N @git_root>
```

Stamp reads are session-scoped (`show-options` without `-w`, target `$N`), never `=`-prefixed
(#474). Empty `$sess` (cold start) prints empty sid/leaf/hub (fail open).

**Decision (`leafGuard(o Opts, pr probeResult) error`, pure):**

| sid | leaf stamp | hub stamp | open | result |
|---|---|---|---|---|
| not `$N` (missing, error, old tmux) | — | — | any | allow (fail open, design 3.3 item 1) |
| `$N` | empty | empty | any | allow (unchanged behaviour) |
| `$N` | set | — | placed, `--project K`, `K == leaf` | allow |
| `$N` | set | — | anything else | refuse `<host>/<sess> is a project leaf — use og project open` |
| `$N` | empty | set | placed, `--window @N`, `wbridge` empty, and (`--expect-root` absent or `wroot == expect-root`) | allow |
| `$N` | empty | set | `--window @N` with `wbridge` set | refuse `window @N of <host>/<sess> is a bridge mirror — refusing to mirror a mirror` |
| `$N` | empty | set | `--window @N`, `--expect-root R`, `wroot != R` | refuse `window @N of <host>/<sess> no longer shows R — reopen it from the picker` |
| `$N` | empty | set | dedicated, plain `--into`, option selector | refuse `<host>/<sess> is a project hub — only --window @<id> may place one of its windows` |

A session carrying both stamps is checked by both rows (leaf first). Messages pass through the
launcher's existing `safeText` (`l.fail`), so a hostile stamp cannot inject terminal escapes.
`--expect-root` absent means "not from the project picker" (the dispatcher, the #1106 Enter-places
path): only the mirror check applies there, because design 3.5 keeps #1106 unchanged and only the
picker knows a checkout root. P2b's worktree picker will pass it.

**Placement.** `probeAndPrepare` calls `leafGuard` right after `parseProbe`, before any remote
mutation (cold start, restore, new-dir create) and before the daemon dials. The reuse path
(`placedLock` finding a live daemon for the same socket key) exits 0 before the probe, as today: an
already-admitted daemon is reused without a second check.

**Selector kind on one triple (design 3.2).** The project path cannot create the mixed case: a leaf
admits only `--project` (which forbids `--window`), a hub admits only `--window @N`. P1b therefore
does not add a general plain-vs-filtered refusal for unstamped sessions; that would change
behaviour for users with no project, which design "v1 acceptance" forbids. This deviation from
design 3.2 and the plan's `leafguard.go` line is raised to the dispatcher on the crew bus and cited
in the plan's as-built note and in `projects.md`.

**Args.** `ParseArgs` strips one trailing internal pair before its positional checks:
`--project <key>` (key charset `[A-Za-z0-9._/@+:-]{1,255}`, placed only, no `--window`) or
`--expect-root <path>` (absolute, `validRemotePath`, charset as a key, placed with an `@N`
selector only). Every existing argv keeps its exact error text.

### 2. Hidden rows (`picker/remote.go`, `picker/remote_wins.go`)

`remoteSessionRowsFormat` and `remoteWindowRowsFormat` gain an outer
`#{?#{@og_project_leaf},M|,#{?#{@og_project},M|,<existing format>}}`. An unset option expands
empty, so a plain or older remote takes the existing branch byte for byte. Cosmetic only: the
guard is the enforcement. Format unit tests updated; the `|` delimiter rule holds.

### 3. `og project` verbs (`picker/project`, new files; `cmd/project/main.go` only gains switch cases)

**Project resolution** (`open`): `--project <p>` (key, declared name or URL, the `status` query
rules via `Project.Matches`), else the current tmux session's `@og_project` (session-scoped read),
else the origin key of the cwd's repo (`git remote get-url origin` → `NormalizeKey`). None → usage
error. `attach`/`detach` take the project positionally.

**Routing** (`route.go`): `ResolveHost(snaps []Snapshot, branch, currentHost string) (Route, error)`
over the project's snapshots, where `Route{Host, Path string; Native *Window}`:

- the branch's worktree on exactly one host → that host;
- on several → `currentHost` if it is among them, else `ErrAmbiguous` naming the hosts (the CLI
  says `pass --host`);
- on none → `ErrNoBranch` (naming unreachable hosts, if any, since the branch may live there);
- a worktree with a native window in a session other than the leaf → `Native` set (the first
  window): routing never creates a second window for it. A window in the leaf leaves `Native` nil.

`currentHost` is `#{@bridge_host}` of the invoking pane's window when it is a mirror, else `local`.
`--host H` restricts both the probe and the lookup to `H`; an unreachable `H` fails fast with the
`status` state text and nothing is created anywhere (design 7).

**Local scan** (`localscan.go`): one `list-panes -a -F
'#{session_id}|#{window_id}|#{pane_id}|#{@bridge_host}|#{@bridge_session}|#{@bridge_placed}|#{@bridge_pane}|#{@bridge_dir}'`
(all sessions, pane-scoped `@bridge_pane`), parsed into rows; `mirrorsOf(host, sess)` and
`paneMirror(host, sess, remotePane)` filter it. Pipe-delimited per the repo rule; `@bridge_dir`
last since a path is the only free-form field.

**Window identity on the remote.** `@git_root` is written by the remote's own tmux-og scripts
(reconcile, issue-stamp, the icons sweep), so a remote without tmux-og, or a window younger than
that stamp delay, has none. `og project` therefore stamps window-scoped `@git_root=<path>` itself
on every window it creates (in the same `sh -s` script, addressed by the `@W` the create printed),
and the leaf inspect matches a window by `@git_root`, falling back to `#{pane_current_path}` of its
first pane when `@git_root` is empty. The value is the same one the remote's scripts would write
(a worktree's toplevel is its path), so there is no second writer conflict. No tmux-og is required
on the remote for routing; `projects.md` states this.

**Open sequence** (`open.go`), every tmux and ssh call through a `Runner` seam:

1. Validate before any runner call: `SafeBranch(branch)`, `SafePath(route.Path)`, host alias
   (`validHostAlias`). Refuse with a message otherwise.
2. Take the per-key lock (`lock.go`): `flock(2)` on
   `<dir>/og-project-<first 16 hex of sha256(key)>.lock`, `<dir>` the first non-empty of
   `$TMUX_TMPDIR`, `$XDG_RUNTIME_DIR`, `/tmp` (the launcher's `intoBaseDir` order), opened
   `O_CLOEXEC`, polled non-blocking every 100 ms for at most 90 s (the launcher's own placed
   budget: probe 15 s + listen 60 s + 15 s), then `another og project command for <key> is still
   running`. `open`, `attach` and `detach` all take it, so a detach cannot race an open's reuse.
3. Ensure the hub: a local session whose session-scoped `@og_project` equals the key (candidates
   from one `list-sessions -F '#{session_id}|#{session_name}'`, each confirmed with `show-options
   -qv -t '$N' @og_project`). Absent → `new-session -d -P -F '#{session_id}' -s <Slug> -c <local
   checkout or $HOME>`, then `set-option -t '$N' @og_project <key>` by the printed id (the
   CLAUDE.md id rule; the unstamped instant is covered by the lock). `Slug`'s `taken` is
   membership in the session names that same `list-sessions` returned.
4. **Local route**: native window showing the path anywhere locally (the snapshot's `Native`, or a
   live `list-windows -a` match on window-scoped `@git_root`) → focus it; else `new-window -d -P -F
   '#{window_id}' -t '$hub:' -c <path>` (no `-n`) and focus it.
5. **Remote route, native window outside the leaf**: one ssh `sh -s` call lists the window's panes
   (`list-panes -t @N -F '#{pane_id}'`, id-addressed; no pane → `window @N is gone on H — the
   snapshot is stale, re-run`), then exec `og-remote-open <H> <session> --into <hub name> --window
   @N --expect-root <path>`, then wait for a local pane with `@bridge_host == H`,
   `@bridge_session == session` and `@bridge_pane` in that pane set (never "any mirror of the
   session", which would match an earlier mirror of another window) and focus it.
6. **Remote route, leaf**: a mirror in the scan with `@bridge_host == H`, `@bridge_session == leaf`,
   `@bridge_dir == path` → focus it (no remote call beyond the probe). Else one ssh `sh -s` call
   inspects the leaf: resolve `$N` by `display-message -p -t "=<leaf>:" '#{session_id}'`; no `$N`
   → create it with the worktree as its first window (`new-session -d -P -F
   '#{window_id}|#{pane_id}' -s <leaf> -c <path> ";" set-option -t "<leaf>:" @og_project_leaf
   <key>`, the P0-verified chain, so the leaf is never unstamped), then `set-option -w -t <@W>
   @git_root <path>`; `$N` with stamp ≠ key → refuse (`<H>/<leaf> exists but is not this project's
   leaf`); `$N` with stamp = key → list its windows `#{window_id}|#{pane_id}|#{@git_root}|#{pane_current_path}`
   (`list-panes -s`, first pane per window) so Go can pick an existing window of the path. Then pickup: exec `og-remote-open <H> <leaf> --into <hub name>
   --project <key>` (the launcher's own socket-key dedup makes a live daemon a no-op with no ssh).
   Leaf existed and no window of the path → one ssh call `new-window -P -F
   '#{window_id}|#{pane_id}' -t "=<leaf>:" -c <path>` (no `-n`), then `set-option -w -t <@W>
   @git_root <path>` in the same script. Release the lock.
7. Wait (bounded, `mirrorWait` = 5s, 100 ms poll) for the local pane with `@bridge_host == H`,
   `@bridge_session == leaf`, `@bridge_pane == <remote pane id>`. Timeout → error naming the step
   (`window @W created on H, but its mirror did not appear within 5s — re-run og project open`);
   the remote window and worktree are left (design 7, no rollback).
8. `ensureHostVisible(host)` (no-op seam for P5), then focus: `select-window -t <local @W>`, and,
   when `$TMUX` is set, `switch-client -t <local @W's session id>`; outside tmux print
   `opened in session <name>; attach with: tmux attach -t <name>`.

**Attach**: steps 2–3, then the leaf inspect without creation (absent leaf → `no leaf for <key> on
<H> — open a worktree there first: og project open --host <H> <branch>`; foreign stamp → refuse),
then the pickup exec. No window is created, no wait.

**Detach**: take the lock; find the hub; scan for the windows to stop: mirror windows of
`(H, leaf)` in any session, plus every placed mirror window in the hub with `@bridge_host == H`
(the design 3.6 `--window @N` mirrors), so a detached host leaves nothing of it in the hub (design
3.4: detach exists so a host can be hidden). None → `nothing of <key> is mirrored from <H>` (exit
0). Else, per distinct window-scoped `@bridge_sock`: read
`<sock>.pid` (digits only), SIGTERM it, wait up to 2s until no window carries that `@bridge_sock`,
then `kill-window` each window still carrying it (the `og-remote-detach` placed rule). Never
`kill-session`, never a remote call: the leaf and its processes keep running (design 3.4).

**Usage**: `project.Usage` lists the three verbs.

### 4. Tests

- Go unit: `leafguard_test.go` (the table above, including the `=`-prefix regression: the probe
  script never contains `show-options` with a `=` target, and an unresolvable `sid` reads as "fail
  open", not "no stamp"), args tests for both pairs, golden probe files regenerated plus a new
  `placed-select-id` golden; `route_test.go`; `open_test.go` with a fake runner (unreachable host
  fails fast with nothing created; leaf created once with its first window as the target, no stray
  window; foreign-stamped leaf refused; wait timeout leaves the worktree and names the step; unsafe
  path/branch refused before any runner call; `--into` always the hub; `ensureHostVisible` called
  between wait and select); `localscan_test.go` (a stamped mirror pane in a non-hub session is
  found); `lock_test.go`; `detach_test.go`; format tests for the hidden rows.
- Bats `tests/og-project-open.bats` (new `og-project-open-tests` check): a "local" and a "remote"
  scratch tmux server, each with its own short private `TMUX_TMPDIR` (the remote reached by a
  fake `ssh` that runs the stdin script or the command against the remote's dir); the real shim,
  `og-project-bin` and `og-remote-launcher`; a fake daemon/ctl pair (the `remote-cold-start.bats`
  stub pattern: the fake daemon creates one placed-stamped local window per remote leaf pane in
  the `OG_DAEMON_INTO` session, with `@bridge_pane`, and keeps polling for new remote windows; the
  fake ctl answers `live` while that pid lives). The remote server runs no tmux-og config, so no
  remote script ever writes `@git_root`: the identity under test is the one `og project` stamps
  (and the `pane_current_path` fallback). Cases: open twice → one daemon, one window; open
  from a second local session → still one daemon; a dedicated `og-remote-open` of the leaf is
  refused with the 3.3 message; a plain `--into` of a hub is refused and an `@N` placement of a
  non-mirror hub window is allowed. Teardown kills only those two servers and the jobs it started.

### 5. Docs

`docs/agents/projects.md` (a new "Routing (P1b)" subsection only), `docs/agents/bridge-daemon.md`
(short "Project leaves and hubs" pointer under "Placed mirrors"), `docs/agents/scripts.md`
(`og-remote-open` row: the guard and the internal flags), `docs/agents/picker.md` ("Remote windows":
project sessions hidden). The parent plan's P1b section gets a short "as built" note listing the
deviations in the table above.

## Acceptance

- Design "v1 acceptance" bullets 1–3 pass in bats (open creates/selects; twice or from a second
  session → one daemon, one window; leaf/hub refusals), and the guard has both a Go unit test and a
  bats case.
- Existing remote bats checks pass unmodified; existing Go tests change only where a pinned format
  or golden probe script now carries the new lines.
- No new hook, tick or probe for a user with no project.
- Gate: `nix build .#default`, `nix flake check`, `nix build .#lint` (all `--accept-flake-config`).

## Risks

- The probe script change touches every `og-remote-open`. Mitigation: the added lines are
  read-only, guarded by `2>/dev/null`, and print before the existing fields; goldens + the
  unmodified bats checks pin the rest.
- A remote that reports `$N` but cannot read options (very old tmux) reads as "no stamp": allowed,
  as design 3.3 accepts for hand-made sessions.
- The mirror wait depends on the daemon stamping `@bridge_pane`; a slow host gets the bounded error
  and a re-run, never a hang.
- Detach SIGTERMs a pid read from a launcher-written pidfile, as `og-remote-detach` does; a stale
  pidfile pointing at a recycled pid is the same accepted residual.
