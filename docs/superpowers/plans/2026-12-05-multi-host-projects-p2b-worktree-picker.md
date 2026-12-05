# Multi-host projects P2b: worktree picker — implementation plan (#1397)

Spec: `docs/superpowers/specs/2026-12-05-multi-host-projects-p2b-worktree-picker-design.md`
("spec Cn"). Parent: `docs/superpowers/plans/2026-11-18-multi-host-projects.md`,
P2b. The spec's "Divergences" section lists every place this plan departs from
the parent plan.

**Gate, every step that touches code:**

```bash
cd picker && go test -race ./project/... ./probekit/... . -run '<focused>'   # iterate
nix build .#default && nix flake check && nix build .#lint                     # final gate
```

**Rules every step carries:**

- Build and commit inside `nix develop`/direnv.
- Picker cells are sized with `visibleWidth`, and typed keys go through
  `printableKeyText`.
- `-F` formats are `|`-delimited with the free-form field last.
- Remote text renders only through `probekit`.
- Shell words come only from values that pass `SafePath`/`SafeBranch`/
  `validHostAlias`.
- No ssh or exec on the Update goroutine.
- Every tmux repro runs on a scratch server: `TMUX_TMPDIR=$d
  CLAUDE_STATUS_DIR=$d/status XDG_DATA_HOME=$d/data XDG_CACHE_HOME=$d/cache
  tmux -L probe …`, with `d=$(mktemp -d)`, deleted by name.
- Tests never touch the live tmux server, never `$HOME` config, and never a
  real `wt` approvals file. A test that runs `wt` sets `XDG_CONFIG_HOME` and
  `HOME` to a temp dir on the command line.

## Step 1: `probekit.SanitizeText` (spec C6)

- **Files:** `picker/probekit/sanitize.go`, `sanitize_test.go`.
- **Test first:** `SanitizeText(s, 4096)` keeps a 1000-rune template whole,
  strips ESC/CSI/OSC, C0/C1 and bidi, and collapses newlines to one space.
  `SanitizeStatusText(s) == SanitizeText(s, StatusTextMaxRunes)` holds over
  the existing table plus `testdata`; the existing tests stay green.
- **Implement:** extract the loop with a `maxRunes` parameter.
  `SanitizeStatusText` calls it.
- `implement: haiku`.

## Step 2: split the create script; approval pre-check; typed error (spec C5, C6)

- **Files:** `picker/project/newwt.go`, `newwt_test.go`,
  `tests/og-project-new.bats` (the stub `wt`; see "Divergences recorded").
- **Test first** (extend `newwt_test.go`, keeping every existing case green by
  updating its fake runner to answer two scripts):
  - **Hostile default branch**, from the fake's `symbolic-ref`: refused in the
    prep script before the fetch. Assert on the script text and the token
    mapping. The same holds for the create script's re-validation.
  - **Ordering:** prep runs, then create. A prep `err|fetch-failed` means no
    create exec. Prep `err|approval-needed` → `errors.Is(err,
    ErrApprovalNeeded)`, and `errors.AsType[*ApprovalNeededError]` yields
    `{Host, RepoPath}`. The error text names the host and repo, holds no
    remote text, and suggests `wt config approvals add`.
  - **Prep script text:** it runs `config approvals list --format=json`, and
    the match is on the state field (`"state": "approval_required"` and
    `"state":"approval_required"`), placed before `git fetch`.
  - **Create script text:** `trap "" HUP PIPE` precedes `wt switch`; the script
    has no `git fetch` and no `--yes`.
  - **Approval pre-check under real sh** (`sh` on PATH; skip if absent). Feed
    the prep script's approval-match snippet three canned JSON docs:
    approval_required → token; a template string containing the literal text
    `\"state\": \"approval_required\"` with state approved → no token; garbage
    (old wt) → no token.
  - **Cancellation:** a ctx cancelled while the fake prep runs → no create
    exec. A ctx cancelled after the prep returns but before the create starts
    → no create exec (`ctx.Err()` check). A ctx cancelled while the create
    runs → the create exec's ctx is not done (`WithoutCancel`), and its result
    is still used.
  - **Phases:** the order is `fetch`, `create`, `open`. Phase `warn|could not
    check <hosts>…` is emitted when hosts were unreachable.
- **Implement:**
  - `newPrepScript(repo)` and `newCreateScript(repo, branch)` replace
    `newWorktreeScript`. They share one Go const for the "cd + wt_bin +
    resolve/validate d" preamble.
  - The prep prints `ok|fetched`. `parsePrep` maps `err|…` through the
    existing table plus `approval-needed`.
  - The create keeps P1c's lines minus the fetch, plus `trap "" HUP PIPE`.
    `parseNewWorktree` is unchanged apart from the new token.
  - `createWorktree` runs prep under the caller's ctx and create under
    `context.WithoutCancel(ctx)`, each bounded by `newScriptTimeout`, with
    `if ctx.Err() != nil { return "", ctx.Err() }` between them.
  - `ErrApprovalNeeded` is a sentinel. `ApprovalNeededError{Host, RepoPath}`
    has `Unwrap() error { return ErrApprovalNeeded }`.
  - The CLI text is spec C6's.
  - The `create-failed` hint stays, for wt builds without `--format`.
- `implement: opus` (security-sensitive script text, cancellation).

## Step 3: error-returning entry points, `Phase`, `Client` (spec C4)

- **Files:** `picker/project/open.go`, `newwt.go`, `open_test.go`,
  `newwt_test.go`; `cmd/project/main.go` stays unchanged.
- **Test first:**
  - `RunOpen`/`RunNew` return the same errors `Open`/`New` print. `Open`/`New`
    output and exit codes are byte-identical (the existing tests stay green).
  - With `Client: "c1"`, `focus` runs `tmux switch-client -c c1 -t <sid>`.
    Without it, today's argv is unchanged.
  - `Phase` gets `probe` before discovery and `open` before `openRoute`, for
    Open. nil `Phase` is safe.
  - Warnings go to the passed stderr writer only.
- **Implement:**
  - `func RunOpen(ctx, stdout, stderr io.Writer, cfg Config, r ScriptRunner,
    opt OpenOptions) error` and `RunNew(…, opt NewOptions) error`. `Open`/`New`
    become `exitCode(stderr, RunOpen(…))`.
  - `OpenOptions`/`NewOptions` gain `Phase func(string)` and `Client string`.
    `newOpener` defaults `Phase` to a no-op. `NewOptions` forwards both.
  - `focus` adds `-c <client>` when it is set; the client is validated as
    non-empty with no leading `-`.
- `implement: sonnet`.

## Step 4: `PendingApprovals` and `ApproveHooks` (spec C6)

- **Files:** `picker/project/approvals.go`, `approvals_test.go` (new).
- **Test first** (fake `ScriptRunner`, plus a real-sh run of the script text
  where a stub `wt` on a temp PATH prints canned JSON; never the real `wt`):
  - **Parsing:** JSON `approval_required` with three commands, one already
    approved → `Approvals{Commands: 2 pending, Digest}`. Each field passes
    `SanitizeText` (ESC, `#(`, newline and bidi in a template are stripped or
    collapsed). A template over 4096 bytes → `Approvals.TooLong = true`.
  - **Malformed input:** malformed or truncated JSON → `could not read pending
    hooks on <host>`, with no remote bytes in the error. A digest failing
    `^[0-9A-Za-z ]{1,80}$` → error.
  - **Validation:** an unsafe repo path or host → error before any runner call.
  - **`ApproveHooks` script:** it re-lists, compares the digest, and runs
    `config approvals add --yes` only on a match. `--yes` appears once, on
    `approvals add`, and never on `switch`.
  - **`ApproveHooks` outcomes:** `ok|approved` → nil.
    `err|approvals-changed` → `ErrApprovalsChanged` (a sentinel) with the
    spec's text. `err|approve-failed` → `approving hooks failed on <host>`.
  - **Real sh with stub `wt`:** the stub records its argv to a file. A digest
    mismatch means the argv log has no `add`. A match means it has exactly
    `config approvals add --yes`.
  - **Remote argv:** the remote form uses `remoteScriptArgv(host)`; the local
    form uses `sh -s`. Both are bounded by `remoteScriptTimeout`.
- **Implement:**
  - The script captures `j=$(… | head -c 65536 | tr -d "\n")` and prints
    `json|$j` and `digest|$(printf "%s" "$j" | { sha256sum 2>/dev/null ||
    shasum -a 256 2>/dev/null || cksum; } | …first field…)`. The digest
    pipeline must pick one tool deterministically: test `command -v` once,
    and use the same choice in both scripts.
  - `Approvals{Host, RepoPath string; Commands []ApprovalCommand; Digest
    string; TooLong bool}` and `ApprovalCommand{Phase, Name, Template
    string}`.
- `implement: opus`.

## Step 5: lift the scope chip to a free function (spec C1, C2b)

- **Files:** `picker/render_list.go`, possibly `picker/tui.go`.
- **Test first:** none new. `scope_test.go`'s `TestHostScopeGoldenFrame` and
  the render goldens must stay byte-identical. Add one unit test of the free
  function for each scope kind.
- **Implement:** `renderScopeChip(scope hostScope, hostColor func(string)
  string, highlight imgcolor.Color) string`; `tuiModel.scopeChip` calls it.
- `implement: haiku`.

## Step 6: worktree rows (spec C2)

- **Files:** `picker/worktrees_rows.go`, `worktrees_rows_test.go` (new).
- **Test first:** build the rows from `[]project.HostCache` fixtures, plus a
  parsed local tmux read, with `now` injected.
  - **Open states** (lift `TestNoProjectRowsNeverReadsCaches`'s
    `seedHost`/`hubSnap` style):
    - local `closed`;
    - local `open` (a hub window with `@git_root` = path);
    - local `open on local (<session>)`;
    - remote `open` (a leaf window in the snapshot, or a hub mirror with
      `@bridge_host`/`@bridge_dir`);
    - remote `open on lab (dev)` (a native window in a non-leaf session).
  - **Duplicates:** the same branch on local and lab (both `Err == nil`) gives
    both rows `⚠ also on …`. A branch on one host has no flag. A detached
    worktree (`Branch ""`) is never a duplicate.
  - **Down hosts:** `State != ok`, `Offline` or `Stale` → the section is
    `dim`, and the state word is `unreachable`, `offline` or `cached <age>`.
  - **Section order:** local, then `@remote_bridge_hosts` order, then other
    cached hosts sorted.
  - **Badges:** a local `@issue_id`/`@pr_number`, or a mirror's
    `@bridge_issue_id`/`@bridge_pr_number` matched by (host, `@bridge_dir`),
    gives `<issue> #<pr>`. Hostile values (ESC, `#(`, `|`) are sanitised.
  - **Hostile cache strings:** a session name with ESC renders clean.
  - **Project choice:** keys come from all caches, deduped and sorted.
- **Implement:**
  - `type wtRow struct{host, path, branch, state, stateHost, stateSession,
    badge string; dup []string; dim, detached bool}` and `type wtSection
    struct{host, drift, word string; dim bool; rows []wtRow}`.
  - `buildWorktreeSections(caches []project.HostCache, key string, hosts
    []string, local localRead, now time.Time) []wtSection`.
  - **Local read argv** (`worktreeLocalArgv`): one tmux exec,
    `list-sessions -F 'S|#{session_id}|#{session_name}' ; list-windows -a -F
    'W|#{session_id}|#{window_id}|#{@og_project}|#{@bridge_win}|#{@bridge_host}|#{@issue_id}|#{@pr_number}|#{@bridge_issue_id}|#{@bridge_pr_number}|#{?#{@bridge_win},#{@bridge_dir},#{@git_root}}'`.
    The path is the last field, and `SafePath` rejects any path containing
    `|`, so a row whose split is the wrong length is dropped.
  - `parseLocalRead`. Ids are checked with `^[@$][0-9]+$`. `@og_project` is
    kept only when `k, ok := project.NormalizeKey(v); ok && k == v` (the same
    for the session's key in step 7).
  - The `tmuxformat` test (`go test ./tmuxformat/...`) covers the new format.
- `implement: sonnet`.

## Step 7: the worktrees model — first paint, Tab scope, filter, render (spec C1, C2, C2b, C3)

- **Files:** `picker/worktrees.go`, `worktrees_test.go` (new);
  `picker/main.go`.
- **Test first:**
  - **No exec on first paint:** a `TestProjectRowsExecuteNothing`-style stub
    PATH (`ssh`, `tailscale`, `git`, `tmux` write a marker). Building the model
    from caches, then `View()`, writes no marker. The refresh and local-read
    seams are counted: 0 calls before `Init`'s Cmds run.
  - **Init:** returns the local-read Cmd and the refresh Cmd. With no project
    resolved, there is no refresh Cmd.
  - **Refresh landing:** caches re-read, rows rebuilt, and the cursor stays on
    the same (host, path).
  - **Tab:** `TestNextScope`-style cycle `all → local → lab → all`. Chip text
    per scope comes from `renderScopeChip`. A single-host scope shows only that
    section, header kept. The cursor is kept by (host, path), else moves to the
    first selectable row. With no remote section, Tab is a no-op.
  - **Filter:** typed text matches branch, host or path. `space` works
    (`printableKeyText`).
  - **Golden frame** at 100x30, with three hosts (one unreachable), a
    duplicate and badges. Every cell is aligned (`visibleWidth`), and dim
    styling applies to the down host.
  - **Empty states:** no project keys → `No projects in the cache — run og
    project refresh`. No `@og_project`, with two keys → the choice list, and
    Enter selects a key. One key → auto-selected.
- **Implement:**
  - `RunWorktrees() error`. It reads `OG_PICKER_CURRENT_SESSION` (a `$N` id),
    `OG_PICKER_CLIENT` and `OG_PICKER_REMOTE_OPEN`. It calls
    `project.LoadConfig()` (an error → empty config, with a status note), and
    reads `readTmuxOpts()` (one call, as the other pickers do).
  - **RemoteOpen:** `OG_PICKER_REMOTE_OPEN`, else `remoteOpenBin(opts)` (the
    `@remote_open_bin` option, an absolute store path), passed as
    `RemoteOpen` in every `OpenOptions`/`NewOptions`. A test asserts the env
    value reaches `opt.RemoteOpen`.
  - **Section hosts order:** `configuredHosts(opts)` (`@remote_bridge_hosts`,
    as the session picker's scope uses), then any other cached host sorted.
    The same list feeds Tab's cycle.
  - It resolves the project with `tmux show-options -qv -t <session>
    @og_project` (`NormalizeKey` round-trip), reads the caches through
    `readProjectCaches`, and runs the program with `programOptions()`.
  - Seams: `worktreeLocalRead`, `worktreeRefresh` (default
    `project.Refresh(ctx, io.Discard, io.Discard, cfg, project.ExecRunner{},
    RefreshOptions{Tick: true})` under a 20 s timeout), and
    `worktreeRunner project.ScriptRunner = project.ExecRunner{}`.
  - `main.go`: check `--worktrees` first. Inside that branch, `--dump-first-frame`
    → `dumpWorktreesFirstFrame` (the cache-only first frame at
    `OG_PICKER_DUMP_SIZE`, for the captures and tests), else
    `RunWorktrees()`. The existing chain is untouched for every other flag
    set.
  - Theme helpers follow `linksModel` (`palette.ResolveTheme`); the hints row
    is `⏎ open · ^n new · ⇥ scope · esc quit`.
- `implement: sonnet` (UI). Load the `charm-tui` skill before writing render
  code.

## Step 8: Enter — supervised run (spec C4)

- **Files:** `picker/worktrees_run.go`, `worktrees_run_test.go` (new);
  `worktrees.go`.
- **Test first:**
  - **Enter returns immediately:** time `Update(enter)` at under 250 ms.
    `m.run != nil` and a non-nil Cmd. The fake `openFn` (seam) blocks on a
    channel and records its `OpenOptions`: `Branch`, `Project: key`, `Host:
    row.host`, `Client` from the env, a `Getenv` that hides `TMUX_PANE`, and
    writers that are not `os.Stderr`.
  - **Phases and cancel:** phase messages update the spinner text. esc →
    `cancelling…`, ctx cancelled. A second ctrl+c → `tea.Quit`. A stale
    message id is ignored.
  - **Outcomes:** success → `tea.Quit`. An error → the status line shows the
    sanitised error plus `enter to retry`, and the picker stays.
  - **Refused without a call:** a detached row; a row of a down host.
  - **Real `project.RunOpen` with a fake ScriptRunner** (the default `openFn`)
    plus a `Probe` seam returning lab with a native window `@7` in session
    `dev` at path P. A small fake modelled on `project/faketmux_test.go`
    answers hub, lock, list-windows and `windowPanesScript`:
    - **@N placement:** `windowPanesScript` returns panes → the
      og-remote-open argv is `[<bin> lab dev --into <hub> --window @7
      --expect-root P]`, and no `new-window` script ran.
    - **Stale @N:** `windowPanesScript` returns nothing → status `window @7 is
      gone on lab — the snapshot is stale, re-run`. No pickup ran.
    - **Mirror or path changed:** the fake og-remote-open exits 1 with
      `window @7 of lab/dev is a bridge mirror — refusing to mirror a mirror`
      → that text is shown sanitised. No `new-window` ran.
  - **Supervisor:** program exit with a run in flight → its ctx is cancelled,
    and the wait is bounded.
- **Implement:**
  - `wtRun{id int; ctx; cancel; phase chan string (cap 16, lossy); done chan
    wtResult; started atomic.Bool}` and `wtSupervisor`, both shaped like
    `attachRun`/`attachSupervisor`.
  - `openFn = project.RunOpen` is a seam. `Probe` is left nil in production,
    so it uses the live re-probe.
  - The spinner reuses `attachSpinnerFrames`. Rendering follows
    `renderAttachStatus`.
- `implement: sonnet`.

## Step 9: `^n` flow and the approval sub-state (spec C5, C6)

- **Files:** `picker/worktrees_new.go`, `worktrees_new_test.go` (new);
  `worktrees.go`.
- **Test first:**
  - **Branch prompt:** typing `feat/x` passes `SafeBranch`. `feat x` or `a..b`
    → Enter disabled, with `not a safe branch name`. A branch cached on lab →
    `already on lab`, and Enter is still allowed. esc → back to the list.
  - **Host list:** `local` first and selected. An unreachable or offline host
    is rendered disabled, and the cursor skips it (ctrl+j over it lands on the
    next enabled host). The drift chip shows per host. A host without a
    checkout is not listed. esc → back to the branch prompt.
  - **Run** (fake `newFn` seam recording `NewOptions` and its writers): the
    phases `fetch`, `create` and `open` render.
    - esc during `fetch` → ctx cancelled, `cancelling…`. The run returns
      `ctx.Canceled` → `cancelled — nothing was created`.
    - esc during `create` → ignored, with the hint `creating — can't cancel`,
      and no ctx cancel.
    - esc pressed while the screen shows `fetch` but the run already reached
      create → the run returns success, and the status reads `created …`
      (quit), not `cancelled`.
    - esc during `open` → cancel. The run returns an error carrying the
      created path → `created <branch> on <host>; open cancelled — enter on its
      row opens it`.
    - The `warn|…` phase shows beside the spinner.
  - **Approval:** the fake `newFn` returns `*project.ApprovalNeededError`, and
    the fake `pendingFn` returns 30 commands with hostile text.
    - The sub-state lists them sanitised and wrapped.
    - `a` before scrolling to the end is a no-op, with the hint `scroll to
      review all 30 commands`. After scrolling to the end, `a` →
      `approveFn(host, repo, digest)` is called once, then `newFn` again.
    - esc, or any other key, → `approveFn` is never called.
    - `TooLong` → `a` is refused, with the hint naming `wt config approvals
      add` on the host.
    - `approveFn` returns `ErrApprovalsChanged` → `pendingFn` is called again
      and the list is redrawn, with no `newFn` call.
  - **Approval end-to-end:** the real `project.RunNew`, `PendingApprovals` and
    `ApproveHooks` against a fake ScriptRunner whose prep script answers
    `err|approval-needed` until an approve script arrives, then `ok|fetched`.
    Without `a`, no approve script is ever sent. With `a`, the argv order is
    prep → pending → approve → prep → create → open.
- **Implement:**
  - A `wtNew` sub-state `{stage: branch|host|run|approve; branch string;
    hostCursor int; run *wtRun; approvals project.Approvals; scroll int;
    seenEnd bool; err string}`, gated in `handleKey` before the main switch,
    as `killConfirm` is.
  - Seams: `newFn = project.RunNew`, `pendingFn = project.PendingApprovals`,
    `approveFn = project.ApproveHooks`.
  - `RunNew`'s create success with a failed open has to report the created
    path. Add `type CreatedError struct{Host, Path string; Err error}` in
    `project` (returned by `opener.new` when `openRoute` fails after a
    create; `Unwrap` returns `Err`). The CLI text is unchanged: `Error()`
    returns `Err.Error()`. A project test covers it.
- `implement: opus` (the approval keypress invariant is security-relevant;
  the UI half is in the same step because the gate is the security property).

## Step 10: launcher, binding, og verb, flake assertions (spec C7)

- **Files:** `scripts/tmux-worktree-picker.sh` (new); `config/tmux.conf.nix`;
  `config/tmux.conf.tmpl`; `config/tmux.conf.reference.nix`;
  `generator/paths/paths.go`; `tests/picker-launcher.bats`; `flake.nix`.
- **Launcher script:**
  - Copy the `tmux-window-picker.sh` structure: `--client`/`--current` parse,
    one `display`, popup pinning, and the 129 guard.
  - ARGS are `--tui --worktrees`, the title ` Worktrees `.
  - `-e OG_PICKER_CURRENT_SESSION=$CURRENT`, `-e OG_PICKER_CLIENT=$CLIENT`.
  - `registry="@projects_config@"`; when it is substituted (`[[ $registry !=
    @* ]]`), add `-e TMUX_OG_PROJECTS=$registry`.
  - `remote_open="@remote_open@"`; when it is substituted, add `-e
    OG_PICKER_REMOTE_OPEN=$remote_open`. The tmux server's PATH is frozen until
    a restart, so a bare `og-remote-open` could be a stale launcher without
    `--window`/`--expect-root`. The `og-project` shim and
    `mkScriptRemotePicker` pin it for the same reason.
  - The popup runs `@picker_generate@ $ARGS`.
  - Run `shellcheck` and `shfmt` on it.
- **Nix:**
  - Add the script to `scriptNames`.
  - Add a builder, `scriptsWithWorktreePicker = ["tmux-worktree-picker"]`, that
    substitutes `@picker_generate@`, `@projects_config@` (`${projectsConfig}`)
    and `@remote_open@` (`${script.og-remote-open}/bin/og-remote-open`), in the
    `mkScript…` chain before `scriptsWithPickerBin`.
  - `generator/paths/paths.go`: add `"tmux-worktree-picker"` to
    `RequiredScripts`. In `--prefix` mode `Paths.Scripts` holds only that list,
    and `index` on a missing key renders empty silently. `paths_test` derives
    its count from the list.
  - Add `ogVerbSpec."pick worktrees" = {script = "tmux-worktree-picker";
    summary = "Worktree picker: the project's worktrees on every host";}`.
- **Key choice (D6):**
  - Build with `nix build .#default`.
  - `d=$(mktemp -d)`; run `TMUX_TMPDIR=$d CLAUDE_STATUS_DIR=$d/status
    XDG_DATA_HOME=$d/data XDG_CACHE_HOME=$d/cache ./result/bin/tmux -L probe
    new-session -d` and then `… -L probe list-keys -T prefix`.
  - Confirm `P` is unbound and record the free-key list in the PR body.
  - `kill-server` the same socket, then `rm -rf -- "$d"`.
  - If `P` is taken, pick the first free key of `e j K Q R u U X` and record
    why.
- **Template:** `bind -N 'Open worktree picker' P run-shell
  '{{index .Paths.Scripts "tmux-worktree-picker"}}
  #{?client_name,--client #{q:client_name},} --current #{q:session_id}'`. It
  passes the `$N` id, not the name, so `show-options -t` cannot resolve a
  numeric name as a pane index. `q:` escapes the `$` for `run-shell`'s `sh
  -c`. Place it after the window-picker binds.
- **`config/tmux.conf.reference.nix`:** the same bind line, with
  `${script.tmux-worktree-picker}/bin/tmux-worktree-picker`, at the matching
  position next to line 858. `tmux-conf-extraction-assertions` diffs the
  rendered template against this frozen reference (#1210 did the same).
- **`float-conf-assertions` additions:**
  - the bind exists exactly once with its `-N` note;
  - the substituted `tmux-worktree-picker` holds no surviving
    `@picker_generate@`/`@projects_config@`/`@remote_open@`.

- **`tests/picker-launcher.bats`:**
  - Extend `mk_launcher`'s `sed` with `s|@projects_config@|/reg.json|g;
    s|@remote_open@|/ro|g`. It is a no-op on the other launchers.
  - Add cases: the popup argv carries `--tui --worktrees`, `-T " Worktrees "`,
    `-e OG_PICKER_CURRENT_SESSION=$3`, `-e OG_PICKER_CLIENT=<client>`, `-e
    TMUX_OG_PROJECTS=/reg.json` and `-e OG_PICKER_REMOTE_OPEN=/ro`.
  - Unsubstituted placeholders (the raw script) → no `TMUX_OG_PROJECTS` or
    `OG_PICKER_REMOTE_OPEN` `-e`.
  - The 129 guard behaves as in the window-picker case.
  - Add `tmux-worktree-picker.sh` to the `scriptsSrc` list at `flake.nix:679`.
- **Which-key:** confirm on the scratch server that `tmux-which-key`'s
  `list-keys` row for `P` carries the note: run `--dump-first-frame
  --which-key` if it exists, else check `list-keys -N`.
- `implement: sonnet`.

## Step 11: docs, captures, gate

- **Docs** (spec C8):
  - `docs/agents/picker.md`: a new "Worktree picker (#1397)" section.
  - `docs/agents/scripts.md`: a `tmux-worktree-picker` row, `rg`-matched to
    the style of the window-picker row.
  - `docs/agents/projects.md`: the scope line, "New worktree" (prep/create
    split, pre-check, typed errors, shielded create, `trap`), "Deferred to
    P2b" replaced, and `RunOpen`/`RunNew`/`Phase`/`Client`/`CreatedError`/
    approvals.
  - `docs/agents/performance.md`: one line under "Project tick cost".
  - `docs/agents/og-dispatcher.md`: only if it lists verbs.
- **Captures** (before/after, scratch server):
  - Seed `$d/cache/tmux-og/projects/{local,lab}.json` with fixture caches,
    one host unreachable.
  - "Before" is `list-keys -T prefix P` (unbound) on a `main` build, or the
    which-key frame without the row.
  - "After" is `./result/bin/tmux -L probe` + `display-popup` → `capture-pane
    -p -e` of the picker pane. If driving a popup on a detached scratch server
    is impractical, use `og-picker --dump-first-frame --worktrees` with
    `OG_PICKER_DUMP_SIZE=100x30` under the same env.
  - Captures of the `^n` host list and the approval sub-state go through
    `send-keys` on a scratch pane running the picker directly, not in a
    popup.
  - Save them under the artifacts dir and paste them into the PR body as
    fenced text.
- **Gate:** `nix build .#default`, `nix flake check`, `nix build .#lint`, all
  green.
- `implement: sonnet` (docs), lead (captures).

## Ordering

Dependencies:

- 2 needs 3: its phase tests use `Phase`, and it shares `newwt.go` with 3.
- 4 needs 1.
- 7 needs 5 and 6.
- 8 needs 3 and 7.
- 9 needs 2, 4 and 8.
- 10 and 11 come last.

Sequence: `1 ∥ 3 ∥ 5 ∥ 6`, then `2` (after 3: same file), `4`, `7`, `8`, `9`,
`10`, `11`. Steps touching `newwt.go`/`open.go` (2, 3, and 9's
`CreatedError`) never run concurrently.

## Divergences recorded (beyond spec's list)

- **The parent plan's step 3 test** ("`^n` … nothing half-built") is
  implemented against the prep/create boundary (spec C5), not a single script.
- **`tests/og-project-new.bats`'s stub `wt`** logs every call to `WT_LOG`
  and exits 1 for anything but `switch`. The pre-check adds a `wt config
  approvals list --format=json` call. Step 2 extends the stub:
  - `config approvals list` prints `{"state": "no_commands", "commands": [],
    "stale": []}`, or the JSON in `$WT_APPROVAL_JSON` when that is set;
  - it logs to a separate `WT_CFG_LOG`, so the existing `WT_LOG` assertions
    keep meaning "switch calls".

  It adds one bats case: `WT_APPROVAL_JSON` with `approval_required` → `og
  project new` exits 1 with the approval text, `WT_LOG` has no `switch`, and
  no worktree exists. The flake check copying this bats file is unchanged
  (same files read).

## Risks

- **`wt` versions without `approvals list --format=json`** → no pre-check;
  the failure stays `create-failed` with the hint. Documented.
- **`ExecRunner`'s `Setsid` child outliving the picker** is intended for
  create only. The other phases are cancelled and waited for by the
  supervisor.
- **`display-popup` env:** `TMUX_OG_PROJECTS` and `OG_PICKER_*` reach the
  picker only through `-e`. A missing registry degrades to discovery-only (no
  declared paths), never an error.
