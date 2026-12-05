# Multi-host projects P2b: worktree picker and new-worktree flow (#1397)

Parent design: `docs/superpowers/specs/2026-11-18-multi-host-projects-design.md`
("design N" below), sections 2, 3.6, 5.1, 5.3, 5.4 and D3/D4/D6. Parent plan:
`docs/superpowers/plans/2026-11-18-multi-host-projects.md` → "P2b". Built on
P1a–P2a as shipped (`docs/agents/projects.md`).

## Goal

The everyday flow for a multi-host project is a picker, not the CLI. One popup
lists every worktree of the current project on every host, and does two things:

- Enter focuses the worktree's window, or opens one on the host that owns the
  worktree.
- `^n` creates a new worktree from a freshly fetched origin on a host you
  choose, then opens it.

The owner's bar is "no friction worktrees like we have today, or better". So
the flow must also get past the one place `og project new` stops today: a repo
whose worktrunk project hooks are not yet approved on the target host.

## Non-goals

- No change to the session picker beyond, at most, an entry point. The design
  does not call for one, so P2b adds none (see Divergences).
- Adopting native windows into the leaf (design D2, post-v1), sticky host
  defaults (design 5.4), host-grouped tabs (P3).
- No `--force` from the picker. The same-branch refusal (design D4) is shown as
  an error; overriding it stays a CLI flag (`og project new --force`).
- Opening a detached-HEAD worktree. It has no branch for `og project open` to
  route by, so its row is listed but Enter refuses it with a message.

## Components

### C1. `--worktrees` mode: a separate bubbletea program

The new mode is `picker/worktrees.go` (`RunWorktrees`), dispatched from
`main.go` on `--worktrees`, the way `--links` and `--which-key` are. It is not a
mode flag inside `tuiModel` (`tui.go`, 4.5k lines).

Two shapes were weighed:

- (a) A `worktreeMode` bool inside `tuiModel` shares the chrome and the attach
  plumbing, but every key, render and scope path in the session and window
  pickers would grow a new branch. That is a regression risk against the "do
  not change the session picker" constraint.
- (b) A separate model reuses the pure helpers: `hostScope`/`nextScope`, scope
  chip rendering, `visibleWidth`, `printableKeyText`, `hostcolor`, the attach
  spinner frames and status styling. It owns only its own keys and rows.

(b) is chosen. Where a helper is a method on `tuiModel` today (for example
`scopeChip`), it is lifted into a free function taking the values it needs, and
`tuiModel` calls the free function. The output must be byte-identical; the
existing golden and scope tests pin it.

### C2. Rows (cache-only first paint)

- **Project:**
  - The project is the launching session's session-scoped `@og_project`. The
    launcher passes the session as `OG_PICKER_CURRENT_SESSION`, and the picker
    reads it with one local `tmux display-message`. This is the same project
    resolution as `og project open`, minus the cwd fallback.
  - No `@og_project` → a project choice list built from the keys present in the
    caches (sorted; a single key is auto-selected).
  - No cached project at all → an empty state: `No projects in the cache — run
    og project refresh`.
- **Data:** `project.ReadAllCaches()` only, through a seam variable like
  `readProjectCaches`. First paint makes no ssh, `tailscale` or `git` exec; a
  test asserts it the way `TestProjectRowsExecuteNothing` does. A `HostCache` is
  `down` when `State != ok || Offline`, and `stale` when `project.Stale`.
- **Layout:**
  - One section per host: `local` first, then the configured hosts in
    `@remote_bridge_hosts` order, then any other cached host (sorted).
  - Section header: host tag in its host colour (`hostcolor`; `local` uses the
    local colour as in `projectrows.go`), the host's drift chip
    (`Snapshot.DriftChip`), and a state word: empty when fresh, `unreachable`,
    `offline`, or `cached <age>`.
  - A down or stale host renders its header and rows dimmed.
- **One row per worktree with a non-bare path.** Cells, each sized with
  `visibleWidth`:
  - branch (`(detached)` when empty);
  - open state;
  - issue/PR badge;
  - `⚠ also on <host>[, <host>]` when the branch is a non-empty worktree branch
    on another host whose snapshot has no `Err`. This is `project.Duplicates`'
    rule applied per row.
- **Open state:**
  - `open`: a window exists in this project's hub (local host), or in the leaf
    (remote host; `LeafName(key)`).
  - `open on <host> (<session>)`: the only windows are in another session on
    that host.
  - `closed`: no window.
  - The hub is the local session whose `@og_project` equals the key. It is
    found with the same local read as the badges (below), never with ssh.
- **Badges:** one local `tmux list-windows -a` read, started from `Init` off the
  first-frame path and merged when it lands. It takes, per window:
  - for local windows: `@git_root`, `@issue_id` and `@pr_number`;
  - for mirror windows: `@bridge_host`, `@bridge_dir`, `@bridge_issue_id` and
    `@bridge_pr_number`;
  - plus the session-scoped `@og_project`, to find the hub.

  A local window's badge applies to the local row whose path equals its
  `@git_root`. A mirror's badge applies to the row whose (host, path) equals
  (`@bridge_host`, `@bridge_dir`). The read also upgrades a remote row's open
  state to `open` when a hub mirror exists for it. All values pass
  `probekit.SanitizeStatusText` before any width math. Formats are `|`-delimited with the free-form field
  last (`tmuxformat`).
- **Sanitising:** every cache-derived string (host, branch, path, session) goes
  through `probekit.DisplayName` or `SanitizeStatusText` before render. The cache
  reader already sanitises; the picker sanitises again because `Window.Session`
  stays raw in the cache.
- **Filtering:** typed text filters rows by branch, host or path substring, as
  in the other pickers (`printableKeyText`, backspace).

### C2b. Tab host scope

The scope works like the session picker's (`hostScope`, `nextScope`, scope chip).

- **Scope hosts.** The cycle hosts are the non-local section hosts in section
  order: configured hosts first, then other cached hosts.
- **Default scope.** The picker opens in `all` scope, because it is a
  cross-host view. Tab then cycles `nextScope`'s order: `all → local → each
  host → all`. With no non-local section, Tab is a no-op.
- **Chip.** The lifted scope chip renders left of the search row as in the
  session picker: the host in its host colour, `all hosts` in the highlight
  colour, nothing for `local`. A chip wider than the row is dropped, as there.
- **Filtering.** A single-host scope (`local` or one host) shows only that
  host's section. The section header stays, because it carries drift and
  reachability, which the chip does not.
- **Cursor.** After a scope change it stays on the same (host, path) when that
  row is still visible, else moves to the first selectable row. The typed
  filter persists across scope changes.
- **Interactions.** Scope does not seed `^n`'s default host: that is always
  `local` (D3). The async refresh (C3) updates every host's rows whatever the
  scope.
- **Test.** The cycle order, chip text per scope, section filtering, the
  cursor kept by (host, path), and the Tab no-op with no remote sections.

### C3. Async refresh after first paint (design 5.1, deferred here by P2a)

`Init` starts one background `project.Refresh(Tick: true)`, in-process,
through a seam. It is exactly one tick: the tick host set (local, declared
hosts and configured cached hosts with a checkout), snapshot only, no heads
call, silent, one `tailscale`/`list-sessions` gate. It runs off the Update
goroutine. When it returns, the rows are rebuilt from the re-read caches,
keeping the cursor on the same (host, path).

- With no project resolved, no refresh starts.
- The test asserts that the first frame is painted before the refresh seam is
  called, and that no runner call happens outside the seam.
- `performance.md` prices it as one extra tick per popup open.

### C4. Enter: focus or open

Enter on a row runs `og project open`'s routing in-process: `project.Open`
logic with `Branch: row.branch, Project: key, Host: row.host`. It runs under a
supervised, cancellable runner modelled on `attachRun`:

- The Update returns immediately, with a spinner, the phase and the elapsed time.
- esc cancels; a second ctrl+c quits.
- A supervisor stops the run when the program exits.

Routing re-probes only `row.host` live. It never trusts the cached `@N`:

- **Local host** → `openLocal`: focus an existing local window whose `@git_root`
  is the path, else create one in the hub.
- **Remote host, window in a non-leaf session** → `openNative`: one
  `--window @N --expect-root <path>` pickup, the id selector. It is never a
  create. The `@N` comes from the live probe. A stale `@N` is refused:
  - `windowPanesScript` finds no window → `window @N is gone on H`;
  - the launcher's `--expect-root` check sees a different `@git_root` → refused;
  - the window is a `@bridge_win` mirror → refused, since the probe skips
    mirrors and the launcher refuses them.
- **Remote host, no native window** → `openLeaf`: the hub mirror is focused if
  it exists, else the leaf window is created or found, then picked up.

Rows Enter refuses without any call:

- a detached row (`no branch to open`);
- a row of a host whose cache state is down (`<host> is unreachable — cached
  <age> ago`).

The refusal shows in the status line.

On success the program quits. The focus step targets the launching client: the
launcher passes `--client`, and `OpenOptions` gains a `Client` used as
`switch-client -c`. Without a client the behaviour is today's, unchanged for the
CLI. On failure the status line shows the sanitised error, `enter to retry`, and
the picker stays open.

`project` package changes for C4 and C5:

- **Error-returning variants.** `OpenErr`/`NewErr` (exact names are a plan
  choice) return `error` instead of writing to stderr, so the picker gets typed
  errors. The existing `Open`/`New` become thin wrappers; CLI output does not
  change.
- **`Phase func(string)`** on `OpenOptions`/`NewOptions`, nil-safe.
- **`Client string`** on `OpenOptions`/`NewOptions` (see above).
- **Capturing writers.** The picker never hands `os.Stdout`/`os.Stderr` to a
  job, which would corrupt the bubbletea screen: the job's stdout and stderr
  go to `io.Discard`. Warnings travel as `warn|<text>` phases instead:
  - a `warn|` phase emitted after `open` (the `@git_root` stamp and focus
    failures; `wtResult.openWarn`, recorded in `wtRun.exec`) holds the popup
    open, showing the sanitised warning with "esc to close"; otherwise a
    success quits;
  - a warning before `open` (`New`'s `could not check <hosts> … may be
    checked out there`) shows on the run line beside the spinner, since it
    matters for the duplicate-branch check, and does not hold the popup;
  - `Merge` declaration errors are never shown.
- **Caller context.** Inside the popup `TMUX_PANE` is the popup's pane, and
  `callerContext` must not need it. The picker passes `Project` and `Host`
  explicitly, and a `Getenv` that hides `TMUX_PANE`.

### C5. `^n`: new worktree

A multi-step sub-state of the worktrees model, with a key gate before the main
switch like `killConfirm`:

1. **Branch prompt.**
   - A text field (`printableKeyText`, backspace), validated on every keystroke
     with `project.SafeBranch`. An invalid name greys out Enter and shows
     `not a safe branch name`.
   - A branch present as a worktree on any cached host shows `already on
     <hosts>`. Enter is still allowed: the live same-branch check in `New` is
     authoritative and refuses.
   - esc leaves the flow.
2. **Host list.**
   - `local` first and selected by default (D3), then the hosts holding the
     project in the cache, in section order.
   - Each row shows its drift chip and state. Down hosts (unreachable, offline)
     are disabled: the cursor skips them and Enter on them is impossible.
   - Hosts without a checkout of the project are not listed: `New` would refuse
     them with `no checkout of <key> on <host>`.
   - esc returns to the branch prompt.
3. **Run** `New` in-process (`Branch`, `Project: key`, `Host`, no `Force`)
   under the same supervised runner. The phases, reported through `Phase`:
   - `fetch`: the discovery probe plus the **prep script**.
   - `create`: the **create script**.
   - `open`: `openRoute`.

   **Two scripts, not one.** P1c's single create script is split so that the
   cancellable part and the uncancellable part are separate execs:

   - **prep script** (`newPrepScript`, run under the caller's ctx, bounded by
     `newScriptTimeout`). It does the `cd`, finds `wt`, runs the approval
     pre-check (C6), resolves and validates the default branch, and runs the
     credential-prompt-free `git fetch`. It ends `ok|fetched`. Errors are the
     existing fixed tokens.
   - **create script** (`newCreateScript`, run under
     `context.WithoutCancel(ctx)` bounded by `newScriptTimeout`). It does the
     `cd`, finds `wt`, re-resolves and re-validates the default branch (same
     lines; no fetch), runs `trap "" HUP PIPE`, then `unset TMUX TMUX_PANE`,
     `wt switch -c … --base "origin/$d" --no-cd`, and finally
     `git worktree list --porcelain`.

   This costs one more `ssh`/`sh` exec per `og project new`, the CLI included.
   It is accepted: it buys a deterministic boundary instead of a race on a
   streamed marker.

**Cancellation:**

- **During `fetch`**, esc cancels the ctx. `ExecRunner` group-kills the prep
  exec, and `New` checks `ctx.Err()` before starting the create script, so a
  cancel that lands as the prep exits still creates nothing. Only
  `refs/remotes/origin/<default>` may have moved; a fetch is not a half-built
  worktree.
- **During `create`**, esc is ignored, with the hint `creating — can't
  cancel`. The create exec's ctx cannot be cancelled (`WithoutCancel`), so no
  key path can group-kill `wt switch`. A second ctrl+c quits the picker with
  the create still running, and the status line says so.
- **At program exit during `create`** (popup closed, SIGHUP, ctrl+c), the
  supervisor cancels only the run's ctx, which the create exec ignores. The
  `Setsid` child outlives the picker:
  - Locally, `sh` finishes `wt switch` (its output goes to `/dev/null`) and
    dies of SIGPIPE only at the final `git worktree list`.
  - Remotely, ssh exits on the broken pipe and sshd's SIGHUP to the remote
    `sh` is ignored (`trap "" HUP PIPE`, inherited by `wt`).

  The worktree is created and not opened; a re-run opens it.
- **Phase lag.** The screen's phase lags the run, so an esc pressed while the
  screen shows `fetch` may land after `New` passed its `ctx.Err()` check. esc
  therefore shows `cancelling…`, never `cancelled`, until the run returns. A
  run that returns a created worktree reports `created <branch> on <host>`
  (and, if the open was then cut short, the `open cancelled` text below), never
  `cancelled`.
- The CLI runs under `context.Background()`, so the shield changes nothing
  there.
- **Test.** A fake runner records each exec's ctx. esc in `fetch` → the prep
  ctx is cancelled and no create exec happens. esc delivered with the phase
  already `create` → no cancel reaches the create exec's ctx. A cancel racing
  the prep's exit → no create exec. An esc processed while the screen still
  shows `fetch` but the run has already started the create → the result reads
  `created …`, not `cancelled`.
- During `open`, esc cancels the open. The worktree stays (design 7: never
  rolled back), and the status line says `created <branch> on <host>; open
  cancelled — enter on its row opens it`.

On success the program quits, and the window is focused as in C4. On error the
sub-state shows the sanitised error with `enter retry · esc back`. Retrying
re-runs `New` from scratch, live same-branch check included.

### C6. Hook approval (owner decision, beyond the parent plan)

Behaviour verified on wt 0.83.0 (scratch repo, isolated `XDG_CONFIG_HOME`):

- A non-interactive `wt switch -c` in a repo with unapproved project hooks
  exits 1 (`Cannot prompt for approval in non-interactive environment`) and
  creates no worktree.
- `wt config approvals list --format=json` reads state without prompting.
  Its `state` field is one of `no_commands`, `approval_required` or `approved`,
  and `commands[]` carries `{phase, name?, template, approved}`.
- `wt config approvals add --yes` saves approvals for that project (keyed by
  its origin), after which the same `wt switch` succeeds.
- `wt switch -c … --base origin/<d>` reads the project hooks from the checkout
  it runs in, not from the fresh base. A hook added upstream and fetched but
  absent from the checkout neither ran nor appeared in `approvals list`. So
  the pre-check in that checkout sees exactly the commands switch would ask
  about.

Design:

- **Pre-check in the prep script, before the fetch.**
  `"$wt_bin" config approvals list --format=json 2>/dev/null` is matched in sh
  against the state field itself: `*'"state": "approval_required"'*` or
  `*'"state":"approval_required"'*` (wt 0.83 pretty-prints with `": "`). A
  template containing that text cannot match, because inside a JSON string its
  quotes are escaped as `\"`. A match prints the fixed token
  `err|approval-needed` and exits 0. Only a fixed token crosses the wire. On an
  older wt without `--format` the command fails, nothing matches, and the run
  proceeds (the failure then surfaces as `create-failed`, with the existing
  hint). `parseNewWorktree` maps `approval-needed` to a typed error,
  `*project.ApprovalNeededError{Host, RepoPath}`, which matches the sentinel
  `project.ErrApprovalNeeded` under `errors.Is`. CLI text: `<host>: <repo>
  has unapproved worktrunk project hooks — approve them there with 'wt config
  approvals add' (or from the worktree picker), then re-run`.
- **`project.PendingApprovals(ctx, r, host, repoPath) (Approvals, error)`.**
  - One script over the same runner (`sh -s` locally, `remoteScriptArgv`
    remotely) with `remoteScriptTimeout`.
  - It `cd`s into the `SafePath`-validated repo and captures
    `j=$(wt config approvals list --format=json | head -c 65536 | tr -d "\n")`.
  - It prints `json|$j` and `digest|<d>`, where `<d>` is the first field of
    `sha256sum`, else `shasum -a 256` (with neither the prelude prints
    `err|no-digest` and the picker refuses), over `printf "%s" "$j"`:
    the exact bytes Go parses.
  - A truncated document fails to parse and is an error, so the user can never
    approve something cut off.
  - Go parses the JSON with `encoding/json` and keeps the `approved == false`
    commands. `phase` and `name` pass `probekit.SanitizeStatusText` for
    display. `approvalReviewable` is an allowlist: a raw phase, name or template is
    reviewable only if every byte is printable ASCII (0x20-0x7E), tab or
    newline; anything else, invalid UTF-8 included, marks the list
    `Unreviewable`. Invisible combining marks, blank-glyph letters and
    homoglyphs render misleadingly (a `#` after an invisible mark is not a
    comment start), so the list could show different text from what
    `add --yes` approves. A reviewable template is
    shown verbatim (newlines kept, no 200-rune cap, no tab expansion); an
    unreviewable one is replaced by a fixed placeholder,
    `(contains control, non-ASCII or trailing-whitespace characters — review on the host)`.
    A template is unreviewable if it contains `\t`, a space immediately before
    `\n`, or a trailing space (phase and name keep the byte allowlist only):
    rows are space-padded, so trailing spaces are invisible; a tab ends a `<<-`
    heredoc; and `\ ` before a newline is an escaped space, not a continuation.
  - The digest must match `^[0-9A-Za-z ]{1,80}$`, else the result is an error.
    Malformed JSON → `could not read pending hooks on <host>`, with no remote
    text echoed.
- **The approval sub-state.** It shows `<host>: <N> project hook command(s)
  need approval before wt can create a worktree`, then each `phase name:
  template` as a **scrollable** list (`ctrl+j`/`ctrl+k`/arrows), then the keys
  `a approve on <host> and retry · esc back`.
  - `a` is accepted only once every command has been on screen, that is, the
    list was scrolled to its end or fits. Until then the hint reads `scroll to
    review all N commands`, and `a` is a no-op.
  - A template wider than the popup wraps onto continuation lines (each line
    sized with `visibleWidth`) rather than truncating, so every byte that will
    be approved is shown, under a 4096-byte per-template ceiling. A template above the ceiling makes the
    list refuse approval: `a template is too long to review here — approve
    on <host> with wt config approvals add`.
  - Only the literal `a` key approves; esc and every other non-scroll key
    leave the sub-state with nothing approved.
- **`project.ApproveHooks(ctx, r, host, repoPath, digest) error`.** It
  re-reads `approvals list --format=json` in the same checkout and recomputes
  the digest the same way:
  - Different digest → `err|approvals-changed`, mapped to `the pending hooks
    changed on <host> — review them again`. The approval sub-state is
    re-entered with a fresh `PendingApprovals`.
  - Same digest → `"$wt_bin" config approvals add --yes </dev/null >/dev/null
    2>&1`, printing `ok|approved` or `err|approve-failed`.

  Same runner and timeout as `PendingApprovals`. On success the picker re-runs
  `New` (the C5 run step, from `fetch`).
- **Invariants:**
  - Nothing is ever approved without the `a` keypress in that sub-state.
  - `--yes` is never passed to `wt switch`; it is passed only to `wt config
    approvals add`, after the keypress.
  - Remote text reaches the screen only through the sanitiser.
  - The repo path and host pass `SafePath` and `validHostAlias` before any
    script is built.

### C7. Launcher, binding, which-key

- **`scripts/tmux-worktree-picker.sh`** is a copy of the
  `tmux-window-picker.sh` shape: `--client`/`--current` parsing, one `display`
  round-trip, client pinning, and the 129 handling. Its ARGS are
  `--tui --worktrees`, its title ` Worktrees `, and it passes
  `-e OG_PICKER_CURRENT_SESSION=<session id>`.
  - It exports the env the picker needs to reach the `project` package:
    `TMUX_OG_PROJECTS` (the `@projects_config@` substitution, as the
    `og-project` shim does) and the `og-remote-open` store path (the
    `@remote_open@` substitution, passed as `OG_PICKER_REMOTE_OPEN`, falling
    back to the `@remote_open_bin` option).
  - It is wired into the script lists in `config/tmux.conf.nix` (the
    `@picker_generate@` substitution) and covered by the `float-conf`
    placeholder assertion.
- **Binding.** One new `prefix + <key>` with `-N 'Open worktree picker'`. Per
  D6, the key is chosen against `list-keys -T prefix` on a scratch server
  running the built wrapper (CLAUDE.md repro rule). The candidate is `P`
  ("project"); `V` stays reserved for P5 (design D11). The picker launches only
  on a keypress, so no background fork or ssh is added for anyone.
- **Which-key** has no separate description table. Its rows come from live
  `list-keys`, and the `-N` note is the description (`whichkey.go`
  `listKeysRows`, `describedRank`). The note is the whole change; a test pins
  that the bind carries it.
- **`og pick worktrees`.** `ogPartitionOk` (`config/tmux.conf.nix`) requires
  every script to be either an `ogVerbSpec` verb or `ogInternal`. Every other
  human-run picker has a `pick <x>` verb, so `tmux-worktree-picker` gets
  `"pick worktrees"`. `mkOg` generates the table and completion from
  `ogVerbSpec`, so nothing else changes.

### C8. Docs

- `docs/agents/picker.md`: a "Worktree picker (#1397)" section covering rows,
  keys, sub-states, cache-only first paint, async refresh and approval.
- `docs/agents/scripts.md`: a `tmux-worktree-picker` row.
- `docs/agents/projects.md`: scope line; the prep/create script split; the
  approval pre-check and error mapping; `Phase`/`Client`; the shielded create;
  "Deferred to P2b" replaced by what shipped.
- `docs/agents/performance.md`: one line. The picker adds no `-B` hook; its
  async refresh is one `Refresh(Tick: true)` per popup open, priced as one
  extra tick (the "Project tick cost" table).
- This spec and the P2b plan are committed under `docs/superpowers/`.

## Security

- Every remote-derived string renders only after `probekit` sanitising: hosts,
  branches, paths, sessions, badges, pending hook templates and error text.
- Shell words come only from values passing `SafePath`/`SafeBranch`/
  `validHostAlias`. Scripts go to `sh -s` on stdin, so no remote login shell
  parses them.
- A remote error never echoes remote text. Each one is a fixed token mapped in
  Go.
- The `@N` used to place a native window comes from the live probe at Enter,
  never the cache, and is guarded by `--expect-root` and the launcher's mirror
  check.
- Approvals need an explicit `a` keypress, and are bound by digest to the
  command list on screen.

## Divergences from the parent plan (as written before P1b/P1c shipped)

1. **"Modify `picker/tui.go`" for Enter/Tab/`^n`** → a separate program in
   `picker/worktrees.go`. `tui.go` changes only where a render helper is lifted
   to a free function, with byte-identical output.
2. **"`@N` placement passes the snapshot worktree path"** → Enter re-probes
   the row's host and routes through `project.Open`'s `openNative`, which
   already passes `--expect-root`. The cached `@N` is never used for an action.
3. **"Add it to the which-key description table"** → which-key has no table.
   The bind's `-N` note is what it reads.
4. **"`^n` runs `og project new`"** → it runs in-process through `project`'s
   error-returning variant of `New`, with phases and the approval flow. Same
   code path, no subprocess. P1c's single create script becomes prep + create
   (C5), an extra exec for the CLI too.
5. **Hook approval (C6)** is new: an owner decision beyond the plan.
6. **Async refresh (C3)** ships here, as `projects.md` deferred it from P2a.
7. **Session picker entry point:** none. The design does not call for one.

## Acceptance (from the task, mapped)

| Task criterion | Spec |
| --- | --- |
| Rows: closed / open in hub / open natively (Enter plans `@N`) / duplicate / unreachable dimmed / no ssh first paint | C2, C4 |
| Enter: stale `@N` / mirror refused; returns immediately | C4 |
| Tab host scope consistent with the session picker (must-have 3) | C2b |
| `^n`: default local, unreachable disabled, drift, esc nothing half-built; approval shows commands, `a` approves then retries; no keypress → nothing approved | C5, C6 |
| Keybinding via scratch `list-keys`, which-key | C7 |
| Before/after captures on a scratch server | plan (execute) |
| Gate: `nix build .#default`, `nix flake check`, `nix build .#lint` | plan |
