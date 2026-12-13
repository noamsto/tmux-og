# P5 Step 3: hide hook, holding-session lifecycle, batch flag (#1504)

Parent design: `2026-11-18-multi-host-projects-design.md`, "Host views
(post-v1)", including "Hardening from the design review (B1 to B4)" and "Notes
and risks from the review". Parent plan: `2026-11-18-multi-host-projects.md`,
P5 Step 3. Steps 1 (#1428, stamp-scoped daemon ownership) and 2 (#1492,
`picker/project/view.go` planners and the `view` verb) are merged.

## Problem

Step 2 can move a host's mirrored windows between the hub and a holding
session, but nothing keeps a hide in force:

1. A new window of a hidden host (the daemon mirrors a new remote window) is
   linked into the hub and stays there.
2. Killing the hub while a host is hidden leaks the holding session and every
   window in it (B1): no daemon kills them once the hub is gone.
3. Each moved window fires `window-unlinked`, which forks one
   `tmux-reflow-windows` per window (B4); a toggle of k windows costs k reflow
   forks instead of one.
4. The holding session is listed in the session and window pickers.
5. Step 2 writes `@og_view_hosts` *after* the moves, so once a hide hook exists,
   a show's own `move-window` into the hub would fire the hook while the host
   still reads as hidden and the hook would move the window straight back out.

## Facts measured for this step (tmux 3.8, scratch server, `-f /dev/null`)

- **window-linked context.** In a `window-linked` hook, `#{session_id}` and the
  session options are the session the window was linked into, the window
  options are the linked window's, and `#{hook_session}`/`#{hook_window}` are
  set. A daemon-style `new-window -d -a -t hub:{end} ; set-option -w -t
  hub:{end} @bridge_host h2` fires the hook **after** the whole command list:
  the hook already sees `@bridge_host=h2`. So the daemon's one-invocation
  create-and-stamp (`createMirrorWindow`) is visible to the gate.
- **`hook_session` inside a loop.** `#{S:#{?#{==:#{@og_hold_hub},#{hook_session}},#{session_id},}}`
  expands to the holding session's id in both `window-linked` and
  `session-closed` (B1's two "verify in P5" assumptions hold).
  `#{hook_session_name}` is also set in `session-closed`. A
  `session-closed[97]` hook of the §6 shape killed only the matching holding
  session and left two unrelated sessions alive.
- **Membership.** `#{m:* #{@bridge_host} *, #{@og_view_hosts} }` expands both
  sides: `h1` against `local h1` matches, `h2` does not. Host aliases are
  `[A-Za-z0-9._@:+-]` (`validHostAlias`), so no glob metacharacter reaches the
  pattern.
- **window-unlinked context is not the source session.** In `window-unlinked`,
  `#{session_id}`/`#{session_name}` resolve to tmux's fallback "best" session
  (with no client: the most recently created one), **not** the session the
  window left; `#{hook_session}` is the session it left. A gate on the source
  session must therefore read it through `#{hook_session}` in an `#{S:}` loop,
  not through a bare `#{@og_view_batch}`. (The existing reflow call passes
  `#{qs:session_name}`; that pre-existing target choice is out of scope and
  unchanged.)
- **TMUX_PANE.** `run-shell` exports no `TMUX_PANE` (repo-documented:
  `tmux.conf.tmpl:149`, `scripts.md`); a hook that runs `og project` passes it.
- **Persistence.** tmux-remux 0.12.1 (the pinned input) has no session
  exclusion: `@remux_ignore_windows` is a window-name list for the close-event
  picker only, and restore skips only dedicated bridge sessions (session-scoped
  `@bridge_host`), running ones and stale ones. A holding session is therefore
  **saved** in snapshots like any session, and `restoreMode=auto` or a manual
  restore (`prefix + R`; `restoreMode` defaults to `off`) can recreate an
  `og-hold-*` session, with its placed mirrors re-opened into it.

## Design

### 1. One operation at a time per hub; idempotent ensure-exists (Go)

Every mutating `view` operation (`toggle`, `only`, `all`, `cycle`/`<index>` when
they show, `sync`, `EnsureHostVisible`) takes an exclusive `flock` on a
per-server, per-hub lock file beside the tmux socket
(`<dir of the $TMUX socket>/og-view-<socket basename>-<hub id digits>.lock`,
bounded wait 5 s, then fail with a message) and reads the hub state **after**
taking it. Lock files are not removed: one empty file per hub id in the
user-owned socket directory, gone with it. This
serializes concurrent hook-forked `sync` runs with each other and with a toggle
(a double press, or the daemon rebuilding several windows at once), so the
`@og_view_hosts` read-modify-write and the batch flag never interleave. No
`$TMUX` (not run under tmux): no lock.

`ensureHold` becomes idempotent: when `@og_hold_id` is empty or names no live
session, it first looks for a session named `HoldName(key)`; one whose
`@og_project_hold` is the key or empty is **adopted** (stamped
`@og_project_hold`, `@og_hold_hub` and `@og_hold_id` rewritten; when no window
carries `@og_hold_anchor`, a window with no `@bridge_host` named `hold` gets it,
else a fresh `hold` window running `tail -f /dev/null` is created and stamped,
so a mirror is never made the anchor); one stamped for another key is refused
(`og-hold-<hash>: belongs to another project`). Only when no such session
exists is one created. Every lookup is exact (`=og-hold-<hash>`). This also
covers an `og-hold-*` session that a tmux-remux restore recreated.
Ensure-exists runs before a hide only: a show with no holding session has
nothing to move, so it creates nothing (D12, on demand).

### 2. Order of a mutating operation; desired state first (Go)

`@og_view_hosts` is the desired state (B4a). Each operation runs: planner
refusals (B2, B3) → `ensureHold` (hide only) → write `@og_view_hosts` → set the
batch flag → `move-window` passes. So the hide hook reads a show as shown while
its windows are relinked, and a host never reads as hidden before a holding
session for the hub exists. `only` writes its final set before its moves. A
write that marks every host in `HostOrder` writes the empty string (the D14
default, "all marked"), so after "show all" a host that connects later is not
hidden by the hook. A refused operation writes nothing.

**Exhaustion changes meaning.** Step 2 documented that an exhausted hide leaves
the host recorded as shown. Now the desired state is written first and kept: an
exhausted hide leaves the host recorded hidden and names the stragglers
(`... still in the hub: @7; og project view sync retries`); the next
`og project view sync`, or the hook on the next link, converges. An exhausted
show likewise stays recorded shown. A refusal on a later pass (the re-plan
after a failed move finds, say, the hub would now be emptied) also keeps the
written state and reports the refusal; `sync` reports it again until the
condition clears. `projects.md` is updated to say so.

### 3. `og project view sync`

A new verb, the hook's fallback and the user's converge command: for every host
that is not marked, hide that host's windows still in the hub (same planner,
refusals, ensure-exists and retry); for every marked host, show its windows
still in the holding session. It never changes `@og_view_hosts`.

### 4. Batch flag (Go)

A mutating operation that is about to run its first `move-window` sets
`@og_view_batch=<epoch seconds>` on the hub, once per process. When the process
ends (normal return, error return, or SIGTERM/SIGINT/SIGHUP), it unsets the flag
and runs one `tmux-reflow-windows --force <hub session name>` synchronously
before exiting (the name, as
every other caller passes it: the reflow lock is keyed on that string). SIGTERM
is handled by a signal-cancelled context: the in-flight `tmux` exec is
cancelled, the operation returns its error, and the deferred cleanup runs on a
context detached from the cancellation. An operation that moves nothing sets no
flag and runs no reflow. The reflow path comes from the `og-project` shim
(`@reflow@` placeholder, `--reflow` flag, like `--remote-open`); unsubstituted,
it is looked up on `PATH`; absent, the flag is still cleared and the reflow
skipped.

### 5. window-unlinked skip (conf)

The index-0 `window-unlinked` reflow hook runs only when the session the window
left (`#{hook_session}`) is neither in a batch nor a holding session:

```
set-hook -g window-unlinked { if -F '#{!:#{S:#{?#{==:#{session_id},#{hook_session}},#{?#{||:#{@og_view_batch},#{@og_project_hold}},x,},}}}' { run-shell -b "<reflow> #{qs:session_name} #{q:client_width}" } }
```

Zero forks either way (an `if -F` over a session loop). A session not found in
the loop (already destroyed) reflows as today.

### 6. Hide hook (conf)

```
set-hook -g window-linked[70] { if -F '<G>' { if -F '<HOLD>' { run-shell -C "move-window -d -s #{hook_window} -t <HOLD-ID>:" } { run-shell -b "TMUX_PANE=#{q:pane_id} <og-project> view sync >/dev/null 2>&1 || tmux display-message 'og project: view sync failed; run og project view sync'" } } }
```

(`#{pane_id}` here is the linked window's active pane; the bats case asserts the
fallback reached the right hub.)

- `<G>`, all zero-fork, on the linked-into session and the linked window:
  `#{@og_project}` set, `#{@bridge_host}` set, `#{@og_omni}` empty,
  `#{@bridge_scope}` = `stamp` (B3: only a P5 daemon's windows are ever
  hidden), `#{@og_view_hosts}` non-empty, and the host not in it
  (`#{!:#{m:* #{@bridge_host} *, #{@og_view_hosts} }}`).
- `<HOLD>` is `#{S:#{?#{==:#{@og_hold_hub},#{hook_session}},x,}}` (a holding
  session for this hub exists); `<HOLD-ID>` is the same loop yielding
  `#{session_id}`. Fast path: a native `move-window` in the hook itself, no
  fork, so the window never outlives the hook run in the hub.
- Holding session missing (deleted by hand, B2): the fallback runs
  `og project view sync` (§3) in the background with the linked window's pane
  as `TMUX_PANE`. Several windows linked at once fork several `sync`s; the
  per-hub lock (§1) serializes them, the first recreates the holding session
  and moves every straggler, the rest find nothing to move.
- The hook never fires for a hide (the holding session carries no
  `@og_project`), for a show (written first, §2), for an omni slot, for a local
  window, or for a session without `@og_project`.
- Index `[70]`: after the `[50]` dispatcher pin and `[60]` float stamp, which
  then still see the window where it was linked; remux owns `[99]`.

### 7. Hub death kills its holding session (B1, conf)

```
set-hook -g session-closed[97] { if -F '#{S:#{?#{==:#{@og_hold_hub},#{hook_session}},x,}}' { run-shell -C "#{S:#{?#{==:#{@og_hold_hub},#{hook_session}},kill-session -t #{session_id} \; ,}}" } }
```

The `scratch-` pattern (`session-closed[98]`), zero-fork gate. Killing the
holding session kills every hidden window linked nowhere else (all hidden
mirrors). The daemon-side server-pid kill (B1's second line of defence) stays an
owner decision, not built here.

### 8. Batch-flag expiry on a gated 5 s tick (B4b; generator + reference)

A dedicated `-B` monitor hook, beside `@og-sweep-tick` and on its 5 s cadence,
carries the zero-fork gate in its **monitor format**, so it costs nothing while
no session has the flag:

```
set-hook -g -B '@og-view-batch-tick::#{?#{S:#{?@og_view_batch,x,}},#{e|/|:#{T:@og_tick},5},}' 'run-shell -b "OG_TICK_SWEEP=view-batch <tmux-update-icons>"'
```

Measured on a scratch tmux 3.8 server: with no flag the format stays empty and
the hook never fires; with a flag set it fires every 5 s; clearing the flag
fires it once more (the value changes to empty), a run that finds nothing. The
hook command carries no `#{` (a `-B` command string is format-expanded and then
re-parsed by tmux before `sh` sees it, which is why `tick-floor-conf-assertions`
forbids any format there), so that invariant holds unchanged.

In `tmux-update-icons.sh`, the `OG_TICK_SWEEP` branch dispatches on the value:
`view-batch` runs `expire_view_batch` only; any other value keeps the existing
`arm_agent_detect force`. `expire_view_batch` lists the flagged sessions once
(`list-sessions -f '#{@og_view_batch}'`), and for each whose value is not all
digits or is older than 10 s against `CLAUDE_NOW` it compare-and-clears in one
tmux exec (`if -F '#{==:#{@og_view_batch},<start>}'` → unset; a newer batch's
flag is not cleared) and runs one `tmux-reflow-windows --force <session name>`.
A stranded flag therefore heals within 10 s plus one 5 s tick.

### 9. Pickers hide holding sessions

Both local picker listings (`panesSnapshotArgv`, `windowsArgv` in
`picker/main.go`) add `#{!:#{@og_project_hold}}` to their `-f` filter (a new
constant beside `notModalFilter`), so no session or window row of a holding
session is built. The panes snapshot also feeds the picker's agent-pane map, so
a hidden window's agent state leaves the picker with it: Step 3 decides that for
the picker (hidden means hidden there); whether it surfaces on the host bar is
Step 4/6's. A remote host running tmux-og can hold its own hubs and
holding sessions, so the remote formats hide them the way they hide hubs and
leaves: `remoteSessionRowsFormat` (`picker/remote.go`) and
`remoteWindowRowsFormat` (`picker/remote_wins.go`) gain a
`#{?#{@og_project_hold},M|,…}` branch, and `probeSessLatest`
(`picker/remoteopen/probe.go`) classes a holding session `p`, so remote-open
never picks one as its default target.

### 10. Docs

- `projects.md`: the hook, the holding-session lifecycle, `view sync`, the batch
  flag, the new exhaustion semantics; a host that connects while a filter is
  active is hidden on arrival; closing the last visible hub window destroys the
  hub and so (§7) every hidden window with it.
- `scripts.md`: `tmux-update-icons` sweep expiry; `og-project` `--reflow`.
- `performance.md`: the new gates are zero-fork; the toggle's batch cost and the
  hooks that fire per moved window.
- `persist.md`: the holding session is saved by tmux-remux; `restoreMode=auto`
  or a manual restore can recreate it, which `ensureHold` adopts; until a hide
  adopts it, a restored one carries no stamps, so it shows in the pickers and
  `session-closed[97]` does not kill it (tmux's own `switch-client -n/-p` and
  `choose-tree` reach holding sessions either way). The design
  said "excluded from persistence"; that needs a tmux-remux change, so the PR
  raises it as an owner decision.

### 11. Conf assertions

A new `projects-view-conf-assertions` check in `nix flake check` asserts, on the
rendered conf, that: `window-linked[70]` exists and its gate names
`@og_project`, `@bridge_host`, `@og_omni`, `@bridge_scope`, `stamp` and
`@og_view_hosts`, and its fast path targets an `@og_hold_hub` match;
`session-closed[97]` gates on `@og_hold_hub` and kills; the index-0
`window-unlinked` reflow is wrapped in an `if -F` naming `@og_view_batch`,
`@og_project_hold` and `hook_session`; the `@og-view-batch-tick` setter gates
on `@og_view_batch` in its monitor format and runs `OG_TICK_SWEEP=view-batch`;
and the bare `set-hook -gu` clears precede the setters. The
existing reference diff keeps the template and `tmux.conf.reference.nix`
byte-identical.

## Acceptance (from the task)

- AC1–AC3: the three gate commands pass.
- AC2 bats, against a scratch server loading the real generated config and the
  real `og-project`:
  - a toggle killed (SIGKILL) mid-batch leaves the flag set; within 10 s plus
    one sweep tick the flag is gone and a window unlink reflows again. The
    toggle is caught mid-batch deterministically by a PATH `tmux` shim (on the
    test's PATH only) that parks the first `move-window` until the test kills
    the process;
  - a session without `@og_project` takes zero extra forks from the new hooks
    (no `og-project` job and an unchanged reflow job count per unlink, counted
    from the `tmux -v` server log);
  - a show is not undone by the hook, and a new window of a shown host stays in
    the hub;
  - a new window of a hidden host is in the holding session as soon as the
    command that linked it returns;
  - deleting the holding session by hand: the next hide recreates it and
    rewrites `@og_hold_id`; and with the holding session deleted, several
    hidden-host windows linked back to back all end in one holding session;
  - killing the hub while a host is hidden leaves no window stamped
    `@bridge_host` and no `og-hold-*` session.
- Go tests (fake runner): operation order (§2), adopt/refuse in `ensureHold`,
  `sync`, the all-marked empty write, the lock, the batch flag set/clear and
  SIGTERM cleanup; picker filter and remote-format tests extended with a
  holding session.
- The conf-assertions check (§11).
- AC4: the PR body records the forks a hide/show toggle takes, measured per
  `performance.md`'s method, with its conditions.

## Out of scope

Host bar, click bind, `prefix + V` (Step 4); omni slots and `link-window -k`
(Step 5); the full fork table and the per-`-a`-lister decisions (Step 6); the
daemon-side server-pid kill (owner decision); a tmux-remux session exclusion
(owner decision, a change in that repo); the pre-existing `window-unlinked`
reflow target (`#{session_name}` is the fallback session, not the source); the
worktrees picker's `localRead.match` fallback to a hidden window (Step 4/6).
