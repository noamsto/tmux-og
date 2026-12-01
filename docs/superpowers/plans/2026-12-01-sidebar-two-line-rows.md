# Sidebar window list: two-line rows, M-J/M-K, keyboard resize (#1360)

Design calls: no `rowLines` option (always two lines; minimal). Default width
lowered from 36 to a measured value (set in step 2). Keyboard resize is a new
script `tmux-sidebar-resize`, reached only through an `if-shell -F` format gate so
non-edge panes keep today's fork-free path.

## Steps

1. **Two-line row** (`generator/render/sidebar.go`, `sidebar_test.go`). Red tests
   first. Row = `[range=window|N (list=focus if current)] line1 [norange] #[nl]
   [range=window|N] "    " + title [norange (list=on if current)] #[nl]`. Line 1:
   index, codename, repo, host, id, icon, zoom, age, chip (repo still drops first
   when line 1 would overflow the sidebar). Line 2: 4-space indent, title via
   `#{=/(width-5)/…:@window_label_rest_long}`, hidden when budget < 2. Each line
   carries its own range so a click on either selects the window; `list=focus`
   opens on line 1 and `list=on` closes after line 2.
2. **Default width.** Build the wrapper, render ~10 windows on a private socket
   with the heaviest row (codename + repo + 4-digit issue + icons + PR chip), pick
   the smallest width where line 1 fits. Change default in
   `generator/config/config.go`, `config/tmux.conf.nix`, `modules/home-manager.nix`
   (+ any test/doc literal `36`). Keep 10-200 validation.
3. **M-J/M-K** (`config/tmux.conf.tmpl`, `config/tmux.conf.reference.nix`).
   `if-shell -F` gate: session `side-status` is `left`/`right` and
   `client_width > side-status-width` (the `clientarea.SidebarWidthFormat` test);
   true -> `next-window` / `previous-window`; false -> today's `run-shell
   tmux-window-nav` verbatim. Notes updated. Bats test: binding behaviour in
   sidebar mode vs grid mode.
4. **Keyboard resize** (`scripts/tmux-sidebar-resize.sh`, new, registered in
   `flake.nix` script list and `docs/agents/scripts.md`; `config/tmux.conf.tmpl` +
   reference for M-Left/M-Right). Third branch in each bind after the bridge and
   float checks: `if-shell -F` format gate "sidebar shown AND pane touches the
   sidebar edge AND key points along the horizontal axis" -> `run-shell -b` the
   script with `<pane_id> L|R 5`; else stock `resize-pane`. Script: read
   `side-status`, current `side-status-width`, direction; left sidebar: L narrows,
   R widens; right sidebar mirrored; step 5, clamp 10-200 and to
   `client_width - 1` so the sidebar stays drawn; `set-option -t '$sess'
   side-status-width N` (session scope by id) then refresh. Reflow never writes
   `side-status-width`; a bats test proves a reflow after the resize keeps it, and
   a config reload (global width) does not undo the session override.
   Bats tests: edge pane changes width by 5 and clamps; non-edge pane, float pane
   and bridge pane keep resizing the pane.
5. **Extraction matrix / generated vs reference conf.** Keep both confs
   byte-identical (flake matrix entries 01..15); add nothing new unless a new
   argument is introduced (none).
6. **Docs.** `docs/agents/status-bar.md` (two-line row, width, M-J/K gate, resize
   + session width persistence), `docs/agents/scripts.md` (new script row), README
   keybinding/option text.
7. **Gate.** `nix build .#default`, `nix build .#lint --accept-flake-config`,
   `nix flake check --accept-flake-config`; live capture on a private socket
   (`TMUX_TMPDIR`, `-L`, own `CLAUDE_STATUS_DIR`/`XDG_DATA_HOME`) pasted in the PR.

## Acceptance (from task)

Generator Go tests for rows; bats for M-J/K sidebar vs grid; bats for resize
(edge/clamp/non-edge/float/bridge/reflow-persist); matrix green; live capture in
PR; lint and flake check pass.

## Revision 1 (plan-critic: revise)

- **Script registration:** `tmux-sidebar-resize` is added to `scriptNames` and
  `ogInternal` (`config/tmux.conf.nix`), `RequiredScripts`
  (`generator/paths/paths.go`), and the `scriptsSrc` of the check that runs its
  bats. Invoked with plain `run-shell` (not `-b`), so repeated `-r` presses do not
  race.
- **Line 2:** `range=window|N`, then `base` style, 4 spaces, title, `norange`
  (`norange list=on` for the current window), `#[nl]`. Title budget
  `side-status-width - 6`, hidden below 2, so every line is <= width-1. Tests:
  line 2 carries the current style, both lines carry a range, line widths <=
  width-1 at 10/36/new default, `list=focus` only on line 1, `list=on` only after
  line 2. `rows()` in `sidebar_test.go` is reworked to per-window line pairs;
  `kept` is recomputed for line 1. Leading space of `@window_label_rest_long` is
  trimmed with a measured check. `reference.nix` `sideStatusRow` is regenerated
  byte for byte.
- **Resize gate (written out), after the bridge and float branches:**
  shown = `#{&&:#{||:#{==:#{side-status},left},#{==:#{side-status},right}},#{e|>:#{client_width},#{side-status-width}}}`;
  edge = left sidebar `#{==:#{pane_left},0}`, right sidebar
  `#{==:#{e|+:#{pane_right},1},#{window_width}}`; a zoomed pane counts as an edge
  pane only if it fills the window (same predicate, no special case). Script gets
  `pane_id`, `L|R`, `client_width`, session id. Else-branch stays
  `resize-pane -L/-R 5` (readiness bats asserts it).
- **Tests:** extend `tests/sidebar-live.bats` (check `sidebar-live-tests`) with a
  control-mode client at `refresh-client -C WxH`, driving the real binds: M-J/K
  sidebar (next/prev, wrap) vs grid and client <= sidebar width; edge pane +-5 with
  clamps 10/200/client_width-1; non-edge, float, bridge unchanged; `reflow --force`
  and a global reload keep the session width.
- **side-status-width consumers:** `clientarea.SidebarWidthFormat` is read by
  `readClients` (`picker/remotebridge/cmd/daemon/main.go`), `clientViewsFormat`
  (`reveal.go`), `initialMirrorArea` (`remoteopen/local.go`). They read the live
  format, so a width change is picked up on their next read; the daemon's
  clientGeoms signal is checked in `docs/agents/bridge-daemon.md` and the
  disposition (compatible, or a refresh nudge after resize) is recorded there.
- **Default-width literals:** `config.go:101`, `config_test.go`,
  `tmux.conf.nix:100`, `home-manager.nix:912`, `README.md:172`,
  `sidebar-live.bats:46`, `sidebar_test.go` constants; matrix entries 13/15 keep a
  value different from the new default. `bind -N` notes and README lines 146/238
  get sidebar-mode wording.

## Owner scope additions (bus, after plan seam)

- **Frame:** a header row or spacing so the first window row does not butt
  against the top status line; the sidebar/pane separator uses the pane-border
  line weight and the `pane-border-style`/`pane-active-border-style` colour logic
  (docs/agents/status-bar.md "Border colour"), as far as `side-status-style` /
  `-format` can draw it; the PR states what tmux cannot join. Before/after live
  capture in the PR.
- **Bridge mirrors:** after a sidebar width change a mirror's remote size must
  follow the new visible area (`clientarea.SidebarWidthFormat`, `readClients`,
  `clientGeoms`, `parseMirrorArea`). A test proves it; the sidebar resize must not
  worsen the existing mirror width behaviour.
