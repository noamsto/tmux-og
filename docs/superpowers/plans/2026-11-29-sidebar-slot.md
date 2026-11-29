# Plan: sidebar slot for the crew dash and the image carousel (#1305)

Spec: `docs/superpowers/specs/2026-11-29-sidebar-slot-design.md` (accepted).
`SYS` below is the current system, `x86_64-linux`. Bats suites need the pinned
next-3.9 tmux, so they run only as flake checks:
`nix build .#checks.$SYS.<check> -L`.

## File list

| File | Purpose |
|---|---|
| `scripts/tmux-sidebar.sh` (new) | Slot logic: `tmux-sidebar [--bridged] <dash\|images\|toggle> [pane-id]`, local + mirror + remote (`--bridged`) modes |
| `tests/sidebar.bats` (new) | Real script against a scratch `-f /dev/null` server with stubbed crew, aeye toggle, crew-dash and ctl |
| `flake.nix` | New `sidebar-tests` check; `bridge-carousel-bind-assertions` rewritten for the new H/I/B binds and `@sidebar_bin` |
| `config/tmux.conf.nix` | `tmux-sidebar` in `scriptNames` and `ogInternal`; `mkScriptSidebar` substituting `@crew_dash@`, `@bridge_ctl@`, `@carousel_toggle@` |
| `generator/paths/paths.go` (+ `paths_test.go` fixture if it enumerates scripts) | `tmux-sidebar` in `RequiredScripts` |
| `config/tmux.conf.tmpl` | H/h/B binds; `set -g @sidebar_bin` |
| `config/tmux.conf.reference.nix` | Same binds and `@sidebar_bin`, byte-identical to the template's output |
| `generator/render/keys.go` (+ its test) | `carouselBind` → `tmux-sidebar images` |
| `scripts/tmux-apply-theme-colors.sh` | Sidebar tab-strip branch; slot border colour |
| `tests/pane-border-format.bats` | Tab-strip cases |
| `picker/remotebridge/daemon/ctl.go` | `sidebar` verb + `sidebarScript` |
| `picker/remotebridge/daemon/carouselprobe.go` | Verdicts `nocrew`, `nosidebar` + messages |
| `picker/remotebridge/daemon/agentstatus.go` | `@og_sidebar` field → `@bridge_sidebar_view` |
| `picker/remotebridge/daemon/ctl_test.go`, `carouselprobe_test.go`, `agentstatus_test.go` | Tests for the three above |
| `picker/remotebridge/wire/protocol.go` | Comment: the unknown-verb-fallback exception (version stays `11`) |
| `docs/agents/scripts.md`, `bridge-graphics-paste.md`, `bridge-shipped-state.md`, `bridge-daemon.md`, `status-bar.md` | Docs |
| `docs/diagrams/2026-11-29-feat-1305-sidebar-slot-dash-and-carousel-share-one-{issue,plan}.d2` | Diagrams (d2 CLI is not installed: sources only, PR body falls back to fenced blocks) |

## Components and ordering

A (script + bats) ∥ C (tab strip) ∥ D (daemon) → B (build/binds, needs A's file) → E (docs) → gate.

## Steps

### A. `tmux-sidebar` (local, mirror, `--bridged`)

- [ ] **Step 1: Write `tests/sidebar.bats` (red).** Files: `tests/sidebar.bats`.
  Setup copies `crew-dash-launch.bats`'s isolation (private `TMUX_TMPDIR`,
  `CLAUDE_STATUS_DIR`, `XDG_DATA_HOME`, `unset TMUX TMUX_PANE`, `-f /dev/null`
  server `-x 200 -y 50`, display-message logging tmux shim, teardown kills only
  the server it made via `$REAL_TMUX`). Stubs in `$BATS_TEST_TMPDIR/bin`:
  - `crew`: `dash --help` lists `--narrow`; else long-lived `exec -a "crew $*"`.
    Removed from PATH by a test that needs "no crew" (`STUB_NO_CREW` →
    the test rebuilds PATH without the stub dir copy that holds crew).
  - toggle (`OG_CAROUSEL_TOGGLE_BIN`): `--resolve` prints
    `${STUB_MODE:-tmux}\t<srv>-<pane#>\t$MANIFESTS/<key>.jsonl` (srv from
    `$TMUX`); a launch logs `AEYE_SPLIT AEYE_FLOAT AEYE_BRIDGED TMUX_PANE` to
    `$TOGGLE_LOG`, then behaves like aeye's `launch_tmux`: a session pane with
    the same `@claude_img_src` is killed and the stub returns; with
    `STUB_NO_VIEWER` it opens nothing; else `split-window -h -t $TMUX_PANE
    -P -F '#{pane_id}' 'sleep 3600'` and stamps `@claude_img_src <key>`,
    `@claude_img_axis side`.
  - crew-dash (`OG_CREW_DASH_BIN`) and ctl (`OG_BRIDGE_CTL_BIN`): log argv;
    ctl prints `$STUB_CTL_ERR` to stderr and exits 1 when set.
  Helpers: `tiled_panes` (non-float pane count), `opt <pane> <@opt>`,
  `msg_logged <text>`.
  Cases (each one `@test`):
  1. H opens a dash slot right of the pressed pane: 2 tiled panes; slot has
     `@og_sidebar dash`, `@pane_label crew-dash-side`, `@og_sidebar_owner`
     = pressed pane, `@pane_pref_width 32,50,80,80`; width 64 (32% of 200);
     window `@og_sidebar_view dash`; `pane_left` = owner right edge + 2.
  2. H twice hides the slot (1 tiled pane), `@og_sidebar_view` stays `dash`.
  3. H then I switches in place: still 2 tiled panes; new pane `@og_sidebar
     images`, `@og_sidebar_owner` kept, width 64, `@pane_pref_width
     32,50,80,80`, same `pane_left`; toggle log shows `AEYE_SPLIT=side
     AEYE_FLOAT=never TMUX_PANE=<owner>`; `@og_sidebar_view images`.
  4. I then H keeps the carousel width and carries `40,20,0,40`.
  5. I pressed inside a dash slot targets the owner's images (toggle log
     `TMUX_PANE=<owner>`), not the slot's.
  6. B hides an open slot; a second B restores the last view (`images` after
     an I→B); B with nothing recorded opens `dash` when `@crew_name` is set,
     `images` when not; with no crew on PATH and `@crew_name` set, B opens
     `images`.
  7. Unavailable views leave the slot alone: I with an empty manifest logs
     `no images yet for this pane` and the dash slot survives; H with no crew
     logs `crew is not on PATH` and opens nothing; I with
     `OG_CAROUSEL_TOGGLE_BIN=@carousel_toggle@` logs `image carousel is not
     installed`.
  8. `STUB_MODE=kitty`: I runs the toggle without `AEYE_SPLIT`, the dash slot
     survives untouched.
  9. A bottom-axis viewer for the owner's key in the session is killed before
     the launch and the slot opens; `STUB_NO_VIEWER=1` logs `could not open the
     image carousel`.
  10. Adoption: a tiled `crew-dash-side` pane made by hand (no `@og_sidebar`),
      then I → still 2 tiled panes, images slot at its width; a hand-stamped
      side carousel (`@claude_img_src <srv>-<owner#>`), then H → switched; a
      bottom-axis carousel is not adopted (H opens a dash beside it).
  11. Fallbacks: `@crew_grid 1` → H calls crew-dash stub with `<pane>`, I
      runs the toggle without `AEYE_SPLIT`; a zoomed window → same; a
      120-column window → H falls back to crew-dash (owner would keep < 80).
  12. Mirror (`@bridge_win 1`, `@bridge_pane %9`, `@bridge_sock S` (the bare
      socket path, as the daemon stamps it), `@bridge_dir /d` on the window):
      H → ctl log `--sock S sidebar %9 dash /d`, no local pane; I/B send `images`
      / `toggle`. `STUB_CTL_ERR='og-remote-bridge-ctl: unknown verb "sidebar"'`:
      H → crew-dash stub called with `<pane>`; I → ctl log `carousel %9`; B →
      message `this bridge predates the sidebar — reopen it`. Another error →
      message containing it.
  13. `--bridged`: open stamps `@og_carousel ok` on the target pane, no
      display-message logged; empty manifest → `noimages`; placeholder toggle
      → `nobin`; no crew → `nocrew`; toggle log shows `AEYE_BRIDGED=1`.
  14. Width survives a switch with the production width guard armed: load
      the `window-layout-changed[30]`, `window-resized[30]` and
      `after-resize-pane[10]` lines exactly as `tests/pane-pref-width.bats`'s
      `guard_hook_lines`/`arm_guard_hooks` do (from `$TMUX_OG_CONF`, else the
      template; guard path → a recorder that execs
      `scripts/tmux-pane-pref-width.sh`), on a 250-column window. I opens a
      ~124-column carousel (stub split = 50%); H switches → after the guard
      settles (poll `pane_width` and the recorder log until unchanged for
      0.5 s, cap 5 s) the dash slot is still the carried width (> 80, outside
      the dash band) with `@pane_pref_width 40,20,0,40`; then I switches back
      → width and pref unchanged. Dash-first variant: H (~80 wide, pref
      `32,50,80,80`), then I → after settling the images slot keeps
      `32,50,80,80` and its width (aeye splits before the script stamps, so
      this catches a guard fork stamping the carousel default over P). A positive control first proves the hooks
      are armed (an unstamped `crew-dash-side` tile of 120 columns is pulled
      into 50..80).
  Proof: Step 2's check fails (script empty).

- [ ] **Step 2: Wire `sidebar-tests` in `flake.nix` and see it red.** Files:
  `flake.nix`. Next to `crew-dash-launch-tests`: `nativeBuildInputs = [bats
  coreutils procps (mkTmux pkgs)]`, `cp -r ${scriptsSrc ["tmux-sidebar.sh"]}
  scripts`, `cp -r ${testsSrc ["sidebar.bats"]} tests`, `bats
  tests/sidebar.bats`; also `TMUX_OG_CONF = tmuxConfig.tmuxConf`, the guard
  (`tmux-pane-pref-width.sh`, plus `coreScripts` as `pane-pref-width-tests`
  copies) and `cp -r ${./config} config` for case 14. Create an empty
  executable `scripts/tmux-sidebar.sh` stub (`#!/usr/bin/env bash`) and `git
  add -N scripts/tmux-sidebar.sh tests/sidebar.bats` (the flake sees only
  tracked files). Command: `nix build .#checks.$SYS.sidebar-tests -L` → bats
  failures (not an eval error).

- [ ] **Step 3: Implement `scripts/tmux-sidebar.sh` (green).** Files:
  `scripts/tmux-sidebar.sh`. Header comment in the `tmux-crew-dash.sh` style
  (usage, why store paths, test seams). Structure:
  - args: `--bridged`, view, `%N` pane (else `$TMUX_PANE`); bad view → exit 0.
  - `report <verdict> <message>`: `--bridged` → `tmux set-option -p -t
    "$pane" @og_carousel <verdict>`; else `tmux display-message
    "tmux-sidebar: <message>"` (no message for `ok`). `--bridged` clears
    `@og_carousel` on entry.
  - one `display-message -p` for window id, `@bridge_win`, zoom, `@crew_grid`,
    `@crew_name`, `@og_sidebar_view`, pane width/floating, window width,
    cwd last (a `|` in it stays in the last field).
  - mirror branch (not `--bridged`, `@bridge_win` with pane+sock): as spec;
    ctl stderr captured; legacy fallbacks; `exit 0`.
  - `find_slot`: one `list-panes -s -t "$win"`-free `list-panes -t "$win" -F
    '#{pane_id}|#{pane_floating_flag}|#{@og_sidebar}|#{@pane_label}|#{@claude_img_src}|#{@claude_img_axis}|#{@og_sidebar_owner}|#{pane_width}|#{@pane_pref_width}'`
    (floats skipped; marked > candidate showing requested view > first
    candidate).
  - availability: `dash_ok` (`command -v crew`, absolute path kept);
    `images_probe` (toggle `-x`, `env TMUX_PANE=<owner> "$toggle" --resolve`,
    MODE/KEY/MANIFEST split on tab, `-s` manifest).
  - Stamp before any resize, in the split's own command list, so the width
    guard's layout hook never sees an unstamped `crew-dash-side` or carousel
    pane (its gate stamps the view default and pulls the pane into that band):
    dash is one tmux invocation `split-window … -P -F '#{pane_id}' <cmd> \;
    set-option -p @pane_label crew-dash-side \; set-option -p
    @pane_pref_width <P> \; set-option -p @og_sidebar dash \; set-option -p
    @og_sidebar_owner <O> \; set-option -p @remux_relaunch …` (split-window
    makes the new pane the current target for the rest of the list; case 1
    asserts the stamps landed on the new pane, not the owner). Images: aeye's
    launcher splits on its own, so the script stamps P/`@og_sidebar`/owner in
    one invocation right after locating the viewer and only then
    `resize-pane -x W` (case 14 is the proof under the armed guard).
  - `open_dash W`, `open_images` (kill stray `@claude_img_src == KEY` panes
    session-wide except the slot, run toggle with `AEYE_SPLIT=side
    AEYE_FLOAT=never` and `AEYE_BRIDGED=1` under `--bridged`, find viewer in
    the window), `stamp_slot <id> <view> <owner> <pref>`; dash
    `@remux_relaunch` mirrors `tmux-crew-dash --side`'s, plus
    `tmux set -p @og_sidebar dash`.
  - hide / open / switch per spec; record `@og_sidebar_view` with `set-option
    -w -t "$win"`.
  - fallbacks exec `$CREW_DASH "$pane"` / the plain toggle with
    `TMUX_PANE=<pane>`.
  Commands: `shellcheck scripts/tmux-sidebar.sh` (clean), `shfmt -d
  scripts/tmux-sidebar.sh` (no diff), `nix build .#checks.$SYS.sidebar-tests
  -L` → all pass.

### C. Tab strip

- [ ] **Step 4: Add tab-strip cases to `tests/pane-border-format.bats` (red).**
  Files: `tests/pane-border-format.bats`. Evaluate `$FMT` per pane via `tmux
  -u display-message -p -t <pane> -F "$FMT"`, as the existing cases do. Cases:
  a 100-wide pane with `@og_sidebar dash` → contains `● dash`, `images`, `B
  hide · H/I switch` (with `@carousel_bin` set globally); `@og_sidebar
  images` → `● images`, no `● dash`; width 30 → tab names present, no `B hide`;
  `@carousel_bin` unset → `B hide · H dash`; a pane with `@bridge_sidebar_view
  dash` → `● dash`; a pane with only `@bridge_img_src 1` → the `aeye` branch; unmarked pane with `@claude_img_src x`,
  `@claude_img_axis side` → `● images`; same with axis `bottom` → `aeye`
  branch text; a tiled `@pane_label crew-dash-side` → `● dash`; active-border
  style for an `@og_sidebar` pane with `@crew_role_color` set evaluates to
  mauve, not the role colour. Re-run the active-highlight case with the Latte
  `@thm_*` values (light theme) to prove colours come from the theme vars.
  Command: `nix build .#checks.$SYS.pane-border-format-tests -L` → new
  cases fail.

- [ ] **Step 5: Implement the branch in `scripts/tmux-apply-theme-colors.sh`
  (green).** Files: `scripts/tmux-apply-theme-colors.sh`. Add `SIDEBAR_VIEW`
  (spec expression; its adoptable-images clause reads the local
  `@claude_img_src` only, not the whole `AEYE` test: a mirrored carousel ships
  no axis, so `@bridge_img_src` would paint a bottom-axis remote viewer as a
  slot; a mirrored slot is drawn from `@bridge_sidebar_view`), `TAB_DASH`/`TAB_IMAGES` (active: `#[fg=
  mauve]#[bold]● name#[nobold]`, inactive `#[fg=og_dim]name`, each followed by
  the frame colour reset), `SIDEBAR_HINT` (`#{?#{e|>|:#{pane_width},40}, …,}`,
  text chosen on `@carousel_bin`), `SIDEBAR_BRANCH`; insert `#{?${SIDEBAR_VIEW},${SIDEBAR_BRANCH},…}`
  right after the float branch; extend both border styles' aeye test to
  `#{||:${AEYE},${SIDEBAR_VIEW}}`. One attribute per `#[...]`. Update the
  branch-order comment. Commands: `shellcheck` clean;
  `nix build .#checks.$SYS.pane-border-format-tests -L` and
  `nix build .#checks.$SYS.status-colors-tests -L` pass.

### D. Daemon

- [ ] **Step 6: Daemon tests (red).** Files: `ctl_test.go`,
  `carouselprobe_test.go`, `agentstatus_test.go`.
  - `TestParseCtlSidebarFlags`: `parseCtl([v,"sidebar","%3","dash"])` sets
    `wantLayout`, `invalidate`, `probePane`, queues the claim/press env as
    carousel does (`TestParseCtlCarouselPublishesPressEnvFirst` pattern);
    `"sidebar","%3","bogus"` → error containing `unknown view`; 0 or 3 args →
    arity error.
  - `TestSidebarVerbBuild`: two commands in order — `carouselClearCmd(%3)`,
    then the `if-shell` line (asserted as the last element): it starts `if-shell -F -t %3`, condition
    `'#{@sidebar_bin}'`; primary branch has `run-shell -b -t %3` and
    `--bridged dash %3`; legacy for `images` contains the `carousel` verb's
    build line verbatim, for `dash` the `floatToolCommand(pane, win,
    "crew-dash", cwd, true)` line, for `toggle` `@og_carousel nosidebar`;
    optional cwd arg goes through `remoteToolCwd`.
  - `TestSidebarScriptHasNoSingleQuote` and a run of the script under `sh`
    with a fake `tmux` on PATH (follow `TestCarouselResolveScriptPrefersCarouselBin`):
    `@sidebar_bin` → stub that logs argv: argv is `--bridged images %3`;
    a non-executable `@sidebar_bin` → stamps `nosidebar`.
  - `TestSidebarVerbParsesOnRealTmux` (skip when `tmux` is absent, scratch
    `-L` server with its own `TMUX_TMPDIR` under `t.TempDir()`): source the
    built `dash`/`images`/`toggle` lines with `@sidebar_bin` unset and set,
    asserting no parse error (follow the existing real-tmux helper in
    `ctl_test.go`).
  - carouselprobe: `nocrew` → `crew is not on PATH on <host>`; `nosidebar` →
    `tmux-sidebar is not installed on <host> — update tmux-og there`.
  - agentstatus: a row whose `@og_sidebar` field is `images` stamps
    `@bridge_sidebar_view images`; `junk` and `dash|x` stamp nothing; dropping
    the field unsets it (tombstone pattern of
    `TestAgentShipperClearsAfterForgetWhilePaneSurvives`); fixture rows use
    `agentStatusFields`.
  Command: `cd picker && go test ./remotebridge/daemon/ -run
  'Sidebar|CarouselProbe|AgentShipper'` → compile/assert failures.

- [ ] **Step 7: Implement the daemon side (green).** Files: `ctl.go`,
  `carouselprobe.go`, `agentstatus.go`, `wire/protocol.go`.
  - `ctl.go`: `"sidebar": {args: 1, optArgs: 1, layout, moves, needsView,
    probe, publishesEnv, build}`; closed view set; `sidebarScript(pane,
    view)` (PATH restore copied from `toolResolveScript`'s first line,
    `bin=$(tmux show-options -gqv @sidebar_bin)`, `-x` guard → stamp
    `nosidebar`, else `exec "$bin" --bridged <view> <pane>`); legacy branches
    as tested; line `if-shell -F -t <pane> '#{@sidebar_bin}' <tmuxQuote(primary)>
    <tmuxQuote(legacy)>` preceded by `carouselClearCmd(pane)`. Comment block
    in the house style (why `if-shell -F`, why legacy branches, quoting rules).
  - `carouselprobe.go`: `carouselVerdictNoCrew = "nocrew"`,
    `carouselVerdictNoSidebar = "nosidebar"` + message cases.
  - `agentstatus.go`: insert `#{s/[|]/ /:@og_sidebar}` before
    `#{@claude_task}`; `agentStatusFields = 12`; `paneStatus.sidebarView` set
    only for `dash`/`images`; `bridgePaneOptions` row `@bridge_sidebar_view`;
    update the format comment.
  - `wire/protocol.go`: comment gains the exception (a verb whose every
    caller falls back on `unknown verb` may skip the bump); value unchanged.
  Commands: `cd picker && go test -race ./remotebridge/... && go vet
  ./remotebridge/...` pass.

### B. Build wiring and binds

- [ ] **Step 8: Build `tmux-sidebar`.** Files: `config/tmux.conf.nix`,
  `generator/paths/paths.go` (and `paths_test.go` if its fixture lists
  scripts). Add `"tmux-sidebar"` to `scriptNames` and `ogInternal`;
  `mkScriptSidebar` = `replaceStrings ["@crew_dash@" "@bridge_ctl@"
  "@carousel_toggle@"] ["${script.tmux-crew-dash}/bin/tmux-crew-dash"
  picker-bridge-ctl-bin (if carousel-toggle != null then
  "${carousel-toggle}/bin/tmux-claude-images" else "@carousel_toggle@")]`;
  dispatch arm `else if name == "tmux-sidebar" then mkScriptSidebar name`.
  `RequiredScripts` gains `"tmux-sidebar"`. Commands: `nix build .#default`
  succeeds; `grep -c @carousel_toggle@ $(readlink -f
  result)/…/tmux-sidebar` → 0 (find the store path via
  `nix eval --raw .#…` or `rg tmux-sidebar result/share/tmux*/tmux.conf`);
  `cd generator && go test ./paths/...` passes.

- [ ] **Step 9: Binds and `@sidebar_bin`.** Files: `config/tmux.conf.tmpl`,
  `config/tmux.conf.reference.nix`, `generator/render/keys.go` (+ test),
  `flake.nix`.
  - `config/tmux.conf.reference.nix` has its own `carouselBind` let-binding
    (the I bind, ~line 451): rewrite it to the same `tmux-sidebar images` line
    as `keys.go` and update its comment.
  - tmpl/reference: `bind -N 'Sidebar: crew dash' H run-shell '<sidebar>
    dash #{q:pane_id}'`; `bind -N 'Toggle crew dash float' h run-shell
    '<crew-dash> #{q:pane_id}'`; `bind -N 'Toggle sidebar' B run-shell
    '<sidebar> toggle #{q:pane_id}'`; `set -g @sidebar_bin "<sidebar>"` beside
    `@reflow_bin`; update the comment above H.
  - `keys.go` `carouselBind`: `bind -N 'Sidebar: image carousel' I
    run-shell '<sidebar> images #{q:pane_id}'` (still empty without
    `CarouselToggle`); doc comment rewritten; adjust its unit test.
  - `flake.nix` `bridge-carousel-bind-assertions`: assert `bind( -N
    '[^']*')? I run-shell '.*tmux-sidebar images`, same for H (`dash`) and B
    (`toggle`), and `set -g @sidebar_bin "/nix/store/.*tmux-sidebar"`; update
    its comment (the mirror branch now lives in `tmux-sidebar`, covered by
    `sidebar-tests`).
  Commands: `cd generator && go test ./...`; `nix build .#default`;
  `nix build .#checks.$SYS.bridge-carousel-bind-assertions
  .#checks.$SYS.bind-note-assertions -L`; the template/reference parity
  check (find it with `rg -n 'reference.nix' flake.nix`, build it) passes.

### E. Docs and diagrams

- [ ] **Step 10: Docs.** Files: `docs/agents/scripts.md` (new `tmux-sidebar`
  row: invokers H/I/B and the remote `sidebar` verb, options it owns
  `@og_sidebar`/`@og_sidebar_owner`/`@og_sidebar_view`, guards, fallbacks;
  `tmux-crew-dash` row: H→h); `docs/agents/bridge-daemon.md` (`sidebar` verb
  row, if-shell gate, legacy branches, verdicts, protocol exception);
  `docs/agents/bridge-graphics-paste.md` (carousel opens through the slot:
  `AEYE_SPLIT=side AEYE_FLOAT=never`, kitty mode, relaunch on return, no
  start position); `docs/agents/bridge-shipped-state.md`
  (`@bridge_sidebar_view` next to `@bridge_img_src`); `docs/agents/status-bar.md`
  (border branch list gains the sidebar item, colour rule). Command: `nix
  build .#lint` (typos, markdown hooks) passes.

- [ ] **Step 11: Diagrams.** Write `plan.d2` in the artifacts dir; copy
  `issue.d2`/`plan.d2` to `docs/diagrams/2026-11-29-feat-1305-sidebar-slot-dash-and-carousel-share-one-{issue,plan}.d2`
  (d2 CLI absent: sources only). Command: `ls docs/diagrams`.

### Gate

- [ ] **Step 12: Full gate.** `nix build .#default`, `nix flake check`,
  `nix build .#lint` — all green.

## Acceptance

| Task acceptance item | Evidence |
|---|---|
| H/I open, switch, hide one slot; B hides and restores; never a second side pane; width survives a switch | `sidebar-tests` cases 1–7, 10 (pane counts, widths, `pane_left`) |
| Same keys on a mirror with panes on the remote; old daemon → today's H/I | `sidebar-tests` 12–13; `TestSidebarVerb*`, `TestSidebarVerbParsesOnRealTmux`; legacy-branch assertions |
| Border shows both names, active highlighted, hint over threshold, light and dark, local and mirror | `pane-border-format-tests` Step 4 cases (dark + Latte values, `@bridge_sidebar_view`), `TestAgentShipper*` sidebar case |
| Docs updated (scripts, bridge-graphics-paste, bridge-shipped-state, bridge-daemon) | Step 10 diff |
| `nix build .#default`, `nix flake check`, `nix build .#lint` pass | Step 12 output |
