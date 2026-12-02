# Plan: top bar re-renders the window grid while the side-status list is on (#1361)

## Root cause

`scripts/tmux-reflow-windows.sh` decides sidebar-vs-grid from one signal: the global
`@og_side_status` marker (fast-path `display-message` field `SIDE`),
`[[ $SIDE == left || $SIDE == right ]]`. The session's live `side-status` is never consulted, and
neither is tmux's draw rule. Consequences:

1. **Grid + sidebar coexist (the reported symptom).** When the marker is empty/unset while the
   session's `side-status` is still `left`/`right`, `SIDEBAR=0`, so reflow takes the grid branch:
   it writes the session `status-format[1..4]` and `status N`, and — because `case $SIDE` names
   only `left|right|off` — **never clears `side-status`**. The next non-forced reflow computes the
   same key (`N:W:H`, no marker) and cache-hits, pinning the grid over the drawn sidebar.
   Reproduced on a scratch server (next-3.9, shipped conf): after `set -g -u @og_side_status`,
   `tmux-reflow-windows S 120` leaves `side-status left`, `status 5`, session `status-format[1]` =
   the `#{@window_split}` grid, `@reflow_key 8:120:40`; a second run cache-hits.
2. **The mode ignores tmux's draw rule.** tmux refuses the sidebar for a client no wider than
   `side-status-width` (`CLIENT_SIDESTATUSOFF`); the top bar is session-wide, so when the sidebar
   is requested but no attached client is wide enough, reflow should show the fallback grid
   (requirement 2: grid only when no attached client shows the sidebar).

## Fix

Effective side = marker (`left|right|off`) if non-empty, else the live `#{side-status}`
(`left|right` wins, then `off`); a tmux without the option reads both empty. `SIDEBAR=1` when the
effective side is `left`/`right` **and** tmux draws it: no non-control client is attached, or the
widest attached non-control client is wider than `side-status-width` (same `>` as `clientarea`).
Sidebar mode sets the session `side-status` and unsets `status-format`; grid mode drops the session
`side-status` when the marker is non-empty (a tmux known to support it), so the two cannot coexist.
A tmux without side-status (both empty) is untouched, as today.

Cache token keeps the pinned shapes and adds the mode only where it can change:
`N:W:H` (unsupported, or marker empty + live `off` — the config-less default), `N:W:H:off`
(marker off), `N:W:H:left:1` (sidebar), `N:W:H:left:0` (requested, no client wide enough → grid).
So the marker/session divergence busts the cache instead of pinning the grid, while
`8:30:0`, `3:200:0` and `10:36:0:off` stay byte-identical.

A pure `reflow_pick_side` in `lib-reflow.sh` owns the decision so it unit-tests on a plain tmux.
`tmux-status-autofold.sh` gets the same gate for its early exit (a marker-left session in grid mode
must still fold on a covering float).

## File list

- `scripts/lib-reflow.sh` — new `reflow_pick_side MARKER LIVE_SIDE HAS_CLIENT MAX_CW SIDE_W` →
  `REPLY_SIDE`, `REPLY_SIDEBAR`; pure.
- `scripts/tmux-reflow-windows.sh` — read `#{side-status}` / `#{side-status-width}` in the fast-path
  read (before `@bridge_nudge`); collect non-control widths (min → `WIDTH`, max → gate); call
  `reflow_pick_side`; drive the `side-status` writes and the key suffix from it.
- `scripts/tmux-status-autofold.sh` — read `#{side-status}` / `#{side-status-width}`; early-exit
  only when the sidebar is actually drawn.
- `tests/reflow.bats` — unit cases for `reflow_pick_side`.
- `tests/reflow-sidebar.bats` — integration: divergence reconciled; narrow client → grid, wide →
  sidebar; autofold folds in the narrow-client grid; updated key pins.
- `tests/status-autofold.bats` — confirm unchanged (no marker/live → autofold proceeds as today).
- `docs/agents/status-bar.md`, `scripts.md`, `performance.md`, `bridge-daemon.md` — rule + key.
- `docs/superpowers/plans/2026-12-01-top-bar-grid-flip-side-status.md` — this plan (committed).
- `docs/diagrams/2026-12-01-feat-1361-top-bar-grid-flip-side-status-{issue,plan}.d2` — diagrams.

## Steps

- [ ] **Step 1: unit-test the decision (red).** `tests/reflow.bats` cases for `reflow_pick_side`:
  marker `left`, live `off`, no client → `REPLY_SIDE left`, `REPLY_SIDEBAR 1`; marker empty, live
  `left` → `left`/`1` (divergence); marker empty, live `off` (config-less default) → `off`/`0`;
  marker empty, live empty (unsupported) → ``/`0`; marker `off` → `off`/`0`; marker `right`,
  client 200, width 36 → `right`/`1`; client 30, width 36 → `right`/`0`; client 36, width 36 →
  `0` (boundary: tmux refuses at `<=`). Run
  `nix build .#checks.x86_64-linux.reflow-tests --accept-flake-config` → **red**.
- [ ] **Step 2: implement `reflow_pick_side`.** `scripts/lib-reflow.sh` per Step 1. Re-run →
  green.
- [ ] **Step 3: red integration — the divergence stays sidebar.** `tests/reflow-sidebar.bats`:
  `reflow --force` with no marker (config-less grid, key `8:30:0`); `tmux set -g @og_side_status
  left`; `reflow --force` (sidebar, key `8:30:0:left:1`); `tmux set -g -u @og_side_status`; write
  the bad state an old grid pass leaves — `tmux set -t S status 5`,
  `tmux set -t S status-format[1] "#[align=left] ╰─ #{W:#{window_index}}"`,
  `tmux set -t S @reflow_key 8:30:0`; non-forced `reflow`. Assert `side-status` `left`, `status`
  `on`, session `status-format` unset. Run
  `nix build .#checks.x86_64-linux.reflow-sidebar-tests --accept-flake-config` → **red** (cache hit
  leaves the grid).
- [ ] **Step 4: integration — client width gates the grid.** Add an outer/inner attach to
  `tests/reflow-sidebar.bats`: in `setup()` `OUT="og-reflow-sidebar-out-${BATS_TEST_NUMBER}"`,
  `outer() { tmux -L "$OUT" "$@"; }`, and copy dwindle.bats' `wait_for` loop;
  `attach_client() { outer new-session -d -x 200 -y 50 "env -u TMUX tmux attach -t S"; wait_for
  'tmux list-clients -t S' }`, and `outer kill-server` in `teardown`. With `@og_side_status left`
  and `tmux set -g side-status-width 250` (> the 200-wide client) → `reflow --force` leaves the
  grid (`status` not `on`, session `side-status` unset/`off`; do **not** assert session
  `status-format` — at 200 columns 8 short windows may take the single-line path); with
  `side-status-width 36` → sidebar (`status on`, no session `status-format`, `side-status left`,
  key `…:left:1`). Run the same check.
- [ ] **Step 5: implement the reflow wiring.** Add the two fields; collect `max_cw`/`has_client`
  in the min-client loop; call `reflow_pick_side`, then `EFFECTIVE_SIDE=$REPLY_SIDE;
  SIDEBAR=$REPLY_SIDEBAR` so every existing `SIDEBAR` consumer keeps working (auto-fold clear
  ~:190, `status_lines` ~:813, `status-format` unset guard ~:843, render branch ~:955). Use
  `EFFECTIVE_SIDE` for the `side-status` writes, and apply the suffix rule to **both**
  `cache_key` (~:140) and `applied_key` (~:408): `left|right` → `:${EFFECTIVE_SIDE}:${SIDEBAR}`;
  marker `off` → `:off`; marker empty → no suffix. Run steps 3-4 → **green**.
- [ ] **Step 6: autofold.** `scripts/tmux-status-autofold.sh`: read `#{side-status}` and
  `#{side-status-width}`; skip fold only when `(marker or live side left/right)` and (`side_w`
  empty or `width` empty or `width > side_w`). Add a `tests/reflow-sidebar.bats` case: marker left,
  `side-status-width 250`, `width 30`, a covering float → the bar folds (today it never does);
  marker left, `side-status-width 36`, `width 100` → no fold (unchanged). Document the
  single-client assumption (autofold sees the invoking client's width, reflow gates on the widest)
  in `docs/agents/status-bar.md`. Run
  `nix build .#checks.x86_64-linux.reflow-sidebar-tests --accept-flake-config`.
- [ ] **Step 7: existing suite.** Update `tests/reflow-sidebar.bats` pins
  (`8:30:0:left` → `8:30:0:left:1`). Confirm `reflow-tests`, `reflow-sidebar-tests`,
  `reflow-fanout-tests` (`3:200:0`), `status-fold-tests`, `status-autofold-tests`,
  `tmux-next38-readiness-tests` (`10:36:0:off`) stay green.
- [ ] **Step 8: mirror width (Req 3).** `cd picker && go test ./clientarea/... ./remoteopen/...
  ./remotebridge/...`. The sidebar subtraction is pinned by `TestContentWidth`,
  `TestReadClientsSubtractsTheSidebarWidth`, `TestClientGeomsAndActivityRowsSidebarField`,
  `TestLocalParseMirrorArea`. If a gap shows, add a `reveal_test.go` case: a `left → off → left`
  toggle moves `clientGeoms`' value each time (the geometry signal the daemon re-sizes on). The
  keyboard sidebar resize (`set-option -t $sess side-status-width`, no re-size propagation) is
  #1360's `scripts/tmux-sidebar-resize.sh` on a separate branch; if this diff cannot fix it,
  `docs/agents/bridge-daemon.md` gets the one-line disposition and it is reported under
  `## Follow-ups (untracked)` with the `side-status-width` evidence.
- [ ] **Step 9: docs + diagrams.** Update the four docs; write `plan.d2`; `d2` is absent, so
  commit the `.d2` sources and carry a fenced `d2` block in the PR body (`WORKER_SHIP`).
- [ ] **Step 10: full gate.** `nix build .#default`, `nix build .#lint --accept-flake-config`,
  `nix flake check --accept-flake-config`.

## Acceptance checklist

- [ ] Red-before-green regression test for the identified trigger (marker/session divergence
  leaves grid over the sidebar) — steps 1, 3, 5; raw red output in `## Testing`.
- [ ] Mirror width: existing Go coverage re-run (step 8); a live/manual test or a follow-up entry.
- [ ] `nix build .#lint --accept-flake-config` passes — step 10.
- [ ] `nix flake check --accept-flake-config` passes — step 10.
- [ ] Fallback grid unchanged for a tmux without side-status and placement = top — step 7.
- [ ] A client tmux refuses the sidebar for shows the grid — step 4.
